package service

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"golang.org/x/crypto/bcrypt"
)

// PublicService owns the unauthenticated landing surface (landing
// PR2, spec D-L5/D-L6): the visible pricing plans, the trial terms,
// and self-service trial signup. Nothing here is tenant-scoped —
// there is no session yet — so every read is limited to data the
// owner explicitly published (visible_on_landing plans, trial
// terms) and signup can only ever create a brand-new tenant with
// its own admin (never a super-admin, never into an existing
// tenant).
type PublicService struct {
	store   *store.Store
	limiter *attemptLimiter
	// Signup caps per window (spec D-L6, ratelimit.go). Fields, not
	// consts, so tests can shrink them.
	signupIPLimit     int
	signupGlobalLimit int
}

// NewPublicService builds a PublicService over a Lite store. The
// signup limiter is its own attemptLimiter (hour window, separate
// from the login limiter's 15 minutes).
func NewPublicService(s *store.Store) *PublicService {
	return &PublicService{
		store:             s,
		limiter:           newAttemptLimiter(defaultSignupWindow),
		signupIPLimit:     defaultSignupIPLimit,
		signupGlobalLimit: defaultSignupGlobalLimit,
	}
}

// ListLandingPlans returns the plans the landing page may show:
// visible_on_landing only, trial snapshots always excluded, in
// sort_order (store.ListLandingPlans). No tenant data.
func (s *PublicService) ListLandingPlans(ctx context.Context) ([]*store.Plan, error) {
	return s.store.ListLandingPlans(ctx)
}

// TrialTerms returns the current trial offer for the landing CTA.
// The terms are public by design (they are the offer); when trials
// are disabled Enabled=false and the landing hides the CTA.
func (s *PublicService) TrialTerms(ctx context.Context) (*store.TrialSettings, error) {
	return s.store.GetTrialSettings(ctx)
}

// SignupInput is the public signup payload (spec D-L5). There is
// deliberately no role/plan/tenant field: signup always creates a
// new tenant on a fresh trial snapshot with the caller as its
// admin, so extra JSON fields a client sends are ignored.
type SignupInput struct {
	TenantName  string
	Username    string
	Password    string
	DisplayName string // optional; defaults to Username
	Email       string // optional; stored unverified (spec D-L6)
}

// SignupResult is a completed signup: the snapshot plan, the new
// tenant (expiry set), its admin, and an auto-login session
// (spec D-L5 prefers auto-login over a login redirect — same
// session issuance as login/setup: raw token + resolved user).
type SignupResult struct {
	Plan        *store.Plan
	Tenant      *store.Tenant
	Admin       *store.User
	Token       string
	SessionUser *store.SessionUser
}

// validateSignup checks a signup payload before any rate-limit
// budget or bcrypt work is spent. Rules reuse the existing ones:
// username 3–32 [a-zA-Z0-9._-] (usernameRegexp, PR9) and password
// at least 8 characters (the existing minimum in users.go/auth.go
// Setup — spec D-L6's min-10 fallback applies only when no rule
// exists). Tenant/display names are length-capped so the public
// endpoint cannot store unbounded text; email, when given, must
// parse as a single address.
func validateSignup(input *SignupInput) error {
	input.TenantName = strings.TrimSpace(input.TenantName)
	if n := utf8.RuneCountInString(input.TenantName); n < 2 || n > 100 {
		return &ValidationError{Msg: "tenant_name must be 2-100 characters"}
	}
	if !usernameRegexp.MatchString(input.Username) {
		return &ValidationError{Msg: "username must be 3-32 characters and contain only letters, digits, '.', '_' or '-'"}
	}
	if len(input.Password) < 8 {
		return &ValidationError{Msg: "password must be at least 8 characters"}
	}
	if len(input.Password) > 72 {
		// bcrypt's input limit; refusing beats a 500 from hashing.
		return &ValidationError{Msg: "password must be at most 72 characters"}
	}
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	if input.DisplayName == "" {
		input.DisplayName = input.Username
	}
	if n := utf8.RuneCountInString(input.DisplayName); n < 2 || n > 100 {
		return &ValidationError{Msg: "display_name must be 2-100 characters"}
	}
	input.Email = strings.TrimSpace(input.Email)
	if input.Email != "" {
		addr, err := mail.ParseAddress(input.Email)
		if err != nil || addr.Address != input.Email || len(input.Email) > 254 {
			return &ValidationError{Msg: "email must be a valid email address"}
		}
	}
	return nil
}

// Signup creates a trial tenant + its admin and auto-logs the admin
// in (spec D-L5). Order matters for abuse resistance (D-L6):
// validate (cheap) → trial-enabled pre-check (cheap read, so a
// disabled trial never burns rate-limit budget or bcrypt) →
// per-IP + global rate limit (reserved before hashing, so a
// concurrent burst cannot slip past) → bcrypt → the atomic store
// write, which re-checks the trial settings inside its transaction
// (store.CreateTrialSignup) and rolls back snapshot+tenant+admin
// together on any failure. clientIP may be "" (no IP key then; the
// global cap still applies).
//
// Every attempt that reaches the limiter counts against the caps,
// success or failure (duplicate-username spam is exactly what the
// cap exists for). A session-issuance failure after the tenant is
// created is returned as an error; the account exists and the user
// can simply log in.
func (s *PublicService) Signup(ctx context.Context, input SignupInput, clientIP string) (*SignupResult, error) {
	if err := validateSignup(&input); err != nil {
		return nil, err
	}
	ts, err := s.store.GetTrialSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !ts.Enabled || ts.DurationDays < 1 {
		return nil, ErrTrialDisabled
	}
	keys := []limitKey{{key: signupGlobalKey, limit: s.signupGlobalLimit}}
	if clientIP != "" {
		keys = append(keys, limitKey{key: signupIPKey(clientIP), limit: s.signupIPLimit})
	}
	if _, err := s.limiter.reserve(keys); err != nil {
		return nil, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("lite service: hash signup password: %w", err)
	}
	plan, tenant, admin, err := s.store.CreateTrialSignup(ctx, input.TenantName, &store.User{
		Username:     input.Username,
		DisplayName:  input.DisplayName,
		Role:         "admin",
		PasswordHash: string(hash),
		IsActive:     true,
		Email:        input.Email,
	})
	if err != nil {
		return nil, err
	}
	token, err := s.store.CreateSession(ctx, admin.ID)
	if err != nil {
		return nil, err
	}
	su, err := s.store.GetSessionUser(ctx, token)
	if err != nil {
		return nil, err
	}
	return &SignupResult{
		Plan: plan, Tenant: tenant, Admin: admin,
		Token: token, SessionUser: su,
	}, nil
}
