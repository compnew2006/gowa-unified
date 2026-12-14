package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"
)

// AuthService owns login, sessions, the passcode bootstrap, preferences,
// and WS tickets (spec D6/D13/D18). It is the single session authority
// for the Lite API: RequireAuth validates the session token (Bearer or
// the gowa_session cookie) and resolves the tenant, so every later PR
// guards its routes with it.
//
// Session cookie name and lifetime mirror Lite
// (server/security.ts SESSION_COOKIE_NAME, server/middleware/auth.ts):
// the cookie is set by the handler on login/setup, read here.
// BcryptCost is the cost for every Lite password hash. Production
// keeps bcrypt.DefaultCost; tests lower it to bcrypt.MinCost in
// TestMain so the handler/service suites can run under -race in CI
// (F-18: DefaultCost in nearly every test setup blew Fiber's 1s
// app.Test timeout and pushed the service suite past 20m).
var BcryptCost = bcrypt.DefaultCost

const (
	// SessionCookieName is the cookie the vendored Lite UI login expects.
	SessionCookieName = "gowa_session"
	// SessionCookieMaxAgeSec is the 7-day cookie lifetime.
	SessionCookieMaxAgeSec = 7 * 24 * 60 * 60
)

// wsTicketTTL mirrors Lite's TICKET_TTL_MS (ws-bridge/tickets.ts): a
// ticket is single-use and lives 30 seconds.
const wsTicketTTL = 30 * time.Second

// F-16 ticket caps: outstanding (unconsumed, unexpired) tickets are
// bounded per session and globally. Without a cap one authenticated
// session could mint tickets for the whole 30s TTL at request rate,
// growing the map (and the O(n) expiry sweep on every issue)
// without bound. 16 per session covers tabs + reconnect storms;
// past either cap IssueWsTicket answers RateLimitError (429).
const (
	maxWsTicketsPerSession = 16
	maxWsTickets           = 8192
)

type wsTicket struct {
	userID      int64
	sessionHash string
	expiresAt   time.Time
}

// AuthService is the Lite auth authority: login/logout/sessions, the
// passcode bootstrap (platform super-admin), preferences, WS tickets,
// and the RequireAuth / RequireSuperAdmin middleware.
type AuthService struct {
	store   *store.Store
	tenants *TenantService
	limiter *attemptLimiter
	// Attempt caps per window (audit L-06, ratelimit.go). Fields, not
	// consts, so tests can shrink them instead of paying full-cost
	// bcrypt compares for every attempt up to the production cap.
	loginUserLimit int
	loginIPLimit   int
	setupLimit     int
	// Self-change caps (F-12), fields for the same test reason.
	passwordChangeUserLimit int
	passwordChangeIPLimit   int

	ticketsMu sync.Mutex
	tickets   map[string]wsTicket
}

// NewAuthService builds an AuthService over a Lite store. tenants is the
// PR2 TenantService (tenant expiry validation + super-admin bootstrap).
func NewAuthService(s *store.Store, tenants *TenantService) *AuthService {
	return &AuthService{
		store: s, tenants: tenants,
		limiter:                 newAttemptLimiter(defaultLoginWindow),
		loginUserLimit:          defaultLoginUserLimit,
		loginIPLimit:            defaultLoginIPLimit,
		setupLimit:              defaultSetupLimit,
		passwordChangeUserLimit: defaultPasswordChangeUserLimit,
		passwordChangeIPLimit:   defaultPasswordChangeIPLimit,
		tickets:                 make(map[string]wsTicket),
	}
}

// Store returns the underlying Lite store (used by tests to force a
// state the HTTP layer cannot produce — e.g. deactivating every
// super-admin out-of-band to exercise the Setup recovery path).
func (a *AuthService) Store() *store.Store { return a.store }

// Login authenticates a user and opens a session. The user is resolved
// globally by username (before any tenant is known); the tenant comes
// from the user row. An expired tenant blocks login with
// *TenantExpiredError (spec D18/R-T6, data retained); a super-admin
// login is platform-scoped (tenant_id NULL, spec D13). The raw passcode
// is never a login password — only bcrypt-hashed user passwords open a
// session (Lite Task 1.4/S7).
//
// Attempts are rate-limited (audit L-06, see ratelimit.go): per
// username and per client IP, *RateLimitError past the cap — checked
// before the bcrypt compare, identically for unknown usernames.
// clientIP may be "" (no IP key then; the username key still caps).
// A correct password clears the username counter and refunds the IP
// reservation, even if the tenant then blocks the session.
func (a *AuthService) Login(ctx context.Context, username, password, clientIP string) (string, *store.SessionUser, error) {
	userKey := loginUserKey(username)
	keys := []limitKey{{key: userKey, limit: a.loginUserLimit}}
	if clientIP != "" {
		keys = append(keys, limitKey{key: loginIPKey(clientIP), limit: a.loginIPLimit})
	}
	res, err := a.limiter.reserve(keys)
	if err != nil {
		return "", nil, err
	}
	user, err := a.store.AuthenticateUser(ctx, username, password)
	if err != nil {
		return "", nil, err
	}
	a.limiter.reset(res, userKey)
	if clientIP != "" {
		a.limiter.refund(res, loginIPKey(clientIP))
	}
	if err := a.tenants.ValidateUserSession(ctx, user.ID); err != nil {
		return "", nil, err
	}
	token, err := a.store.CreateSession(ctx, user.ID)
	if err != nil {
		return "", nil, err
	}
	su, err := a.store.GetSessionUser(ctx, token)
	if err != nil {
		return "", nil, err
	}
	return token, su, nil
}

// Logout revokes one session (by raw token) and drops its WS tickets.
func (a *AuthService) Logout(ctx context.Context, rawToken string) error {
	a.revokeWsTickets(store.HashSessionToken(rawToken))
	return a.store.DeleteSession(ctx, rawToken)
}

// LogoutEverywhere revokes every session of a user except the one that
// made the call (keepRawToken ""; pass "" to revoke all). It returns
// how many sessions were revoked. Scoped to the user: another tenant's
// sessions are never touched (spec D16/R-T4).
func (a *AuthService) LogoutEverywhere(ctx context.Context, userID int64, keepRawToken string) (int64, error) {
	keep := ""
	if keepRawToken != "" {
		keep = store.HashSessionToken(keepRawToken)
	}
	return a.store.DeleteAllSessionsForUser(ctx, userID, keep)
}

// validateNewPassword is the F-12 rule for a password being set by
// change/reset: the existing 8-character minimum plus bcrypt's
// 72-byte input limit (signup already refuses longer instead of
// truncating silently).
func validateNewPassword(password string) error {
	if len(password) < 8 {
		return &ValidationError{Msg: "password must be at least 8 characters"}
	}
	if len(password) > 72 {
		return &ValidationError{Msg: "password must be at most 72 characters"}
	}
	return nil
}

// ChangePassword is self-service password change (F-12), open to
// every authenticated user including the super-admin (GateSelf): the
// current password must verify, the new one must differ, and on
// success EVERY session is revoked in the same transaction as the
// hash update — then a fresh session is issued for this caller
// (rotation: the old token is dead, the user is not logged out).
// Returns the new raw token and how many sessions were revoked.
//
// Guessing the current password is rate-limited like login (per
// user + per IP, reserved before the bcrypt compare; only failures
// accumulate — success clears the user counter and refunds the IP).
// A wrong current password is ErrInvalidCredentials, the same code
// as a wrong login password. No audit-log table exists in Lite, so
// the audit entry is a server log line (ids only, never passwords).
func (a *AuthService) ChangePassword(ctx context.Context, userID int64, currentPassword, newPassword, rawToken, clientIP string) (string, int64, error) {
	if err := validateNewPassword(newPassword); err != nil {
		return "", 0, err
	}
	if newPassword == currentPassword {
		return "", 0, &ValidationError{Msg: "new password must differ from the current password"}
	}
	userKey := passwordChangeUserKey(userID)
	keys := []limitKey{{key: userKey, limit: a.passwordChangeUserLimit}}
	if clientIP != "" {
		keys = append(keys, limitKey{key: passwordChangeIPKey(clientIP), limit: a.passwordChangeIPLimit})
	}
	res, err := a.limiter.reserve(keys)
	if err != nil {
		return "", 0, err
	}
	user, err := a.store.GetUserByID(ctx, userID)
	if err != nil {
		return "", 0, err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(currentPassword)); err != nil {
		return "", 0, store.ErrInvalidCredentials
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), BcryptCost)
	if err != nil {
		return "", 0, err
	}
	revoked, err := a.store.ChangeOwnPassword(ctx, userID, user.PasswordHash, string(hash))
	if err != nil {
		return "", 0, err
	}
	a.limiter.reset(res, userKey)
	if clientIP != "" {
		a.limiter.refund(res, passwordChangeIPKey(clientIP))
	}
	a.revokeWsTickets(store.HashSessionToken(rawToken))
	token, err := a.store.CreateSession(ctx, userID)
	if err != nil {
		return "", revoked, err
	}
	log.Printf("lite audit: password changed by user %d (self), %d session(s) revoked", userID, revoked)
	return token, revoked, nil
}

// ValidateSession resolves a raw token to its session user, re-checking
// the tenant expiry on every call (spec D18): an expired tenant's
// sessions stop working until the super-admin renews. It is what
// RequireAuth calls, and what Me delegates to.
func (a *AuthService) ValidateSession(ctx context.Context, rawToken string) (*store.SessionUser, error) {
	return a.validateSession(ctx, rawToken, false)
}

// validateSession is ValidateSession with the F-9 logout exception:
// allowExpired returns the session user alongside the
// *TenantExpiredError so the one self-service exit (POST
// /api/auth/logout) still works for an expired tenant — the expiry
// screen's logout path must revoke the session, not 403 forever.
// Every other caller keeps the hard block.
func (a *AuthService) validateSession(ctx context.Context, rawToken string, allowExpired bool) (*store.SessionUser, error) {
	su, err := a.store.GetSessionUser(ctx, rawToken)
	if err != nil {
		return nil, err
	}
	if err := a.tenants.ValidateUserSession(ctx, su.User.ID); err != nil {
		var expErr *TenantExpiredError
		if allowExpired && errors.As(err, &expErr) {
			return su, err
		}
		return nil, err
	}
	return su, nil
}

// Me returns the session user for a raw token (GET /api/auth/me).
func (a *AuthService) Me(ctx context.Context, rawToken string) (*store.SessionUser, error) {
	return a.ValidateSession(ctx, rawToken)
}

// AuthStatus reports the bootstrap signals and, when a valid session
// token is supplied, the authenticated user. An invalid token is not
// an error here: it just means "not authenticated".
//   - initialized: an ACTIVE super-admin exists (the platform has
//     been bootstrapped). A passcode in the environment does NOT count
//     (owner defect D2: it used to, so a virgin DB with ADMIN_PASSCODE
//     set showed login instead of first-admin setup).
//   - setup_available: Setup would accept a bootstrap attempt — no
//     active super-admin exists AND ADMIN_PASSCODE is set. Tenant
//     (e.g. trial-signup) users never lock setup: availability is
//     counted by super-admins only, not by all users.
//   - passcode_required: Setup would DEMAND the bootstrap passcode —
//     identical to setup_available now that setup always requires
//     the passcode (D34 field on the Setup page).
//   - setup_disabled: no active super-admin exists AND no
//     ADMIN_PASSCODE is configured, so setup is disabled and the
//     operator must configure the passcode first. The UI shows an
//     explanatory screen instead of a login nobody can pass.
//
// AuthStatus also reports tenantExpired + tenantExpiresAt (F-9):
// a session whose tenant has expired is not "authenticated", but
// the boot gate must show the expiry screen (with logout), not
// bounce to landing/login as if the session simply vanished.
func (a *AuthService) AuthStatus(ctx context.Context, rawToken string) (initialized, setupAvailable, passcodeRequired, setupDisabled, tenantExpired bool, tenantExpiresAt *time.Time, user *store.SessionUser, err error) {
	nSuper, err := a.store.CountSuperAdmins(ctx)
	if err != nil {
		return false, false, false, false, false, nil, nil, err
	}
	initialized = nSuper > 0
	if !initialized {
		if os.Getenv("ADMIN_PASSCODE") != "" {
			setupAvailable = true
			passcodeRequired = true
		} else {
			setupDisabled = true
		}
	}
	if rawToken == "" {
		return initialized, setupAvailable, passcodeRequired, setupDisabled, false, nil, nil, nil
	}
	su, err := a.validateSession(ctx, rawToken, true)
	if err != nil {
		var expErr *TenantExpiredError
		if su != nil && errors.As(err, &expErr) {
			expiresAt := expErr.ExpiresAt
			return initialized, setupAvailable, passcodeRequired, setupDisabled, true, &expiresAt, nil, nil
		}
		return initialized, setupAvailable, passcodeRequired, setupDisabled, false, nil, nil, nil
	}
	return initialized, setupAvailable, passcodeRequired, setupDisabled, false, nil, su, nil
}

// TenantExpiresAt returns the session user's tenant expiry (nil =
// never expires / super-admin), for the UI's 7-day countdown (F-9).
func (a *AuthService) TenantExpiresAt(ctx context.Context, su *store.SessionUser) *time.Time {
	if su == nil || su.TenantID == nil {
		return nil
	}
	expiresAt, err := a.tenants.TenantExpiresAt(ctx, *su.TenantID)
	if err != nil {
		return nil
	}
	return expiresAt
}

// Setup creates the PLATFORM super-admin (tenant_id NULL, spec D13)
// from the bootstrap passcode. It works only while NO active
// super-admin exists (spec D6, Lite Task 1.4/S7): afterwards the
// passcode is dead — Setup refuses with ErrAlreadyBootstrapped and
// Login never accepts the passcode as a password.
//
// The passcode is ALWAYS required. With no ADMIN_PASSCODE configured
// setup is disabled (ErrSetupDisabled) — the first visitor of a
// hosted deployment must never become super-admin by racing to
// POST /api/auth/setup, and a trial signup landing first must not
// lock the operator out either: availability is counted by
// super-admins only, so tenant users do not affect it.
//
// Passcode guesses are rate-limited like login (audit L-06): a
// global + per-IP cap, *RateLimitError past it. Only wrong passcodes
// consume the budget — a correct passcode refunds its reservation
// whatever happens later.
func (a *AuthService) Setup(ctx context.Context, passcode, username, password, displayName, clientIP string) (string, *store.SessionUser, error) {
	if n, err := a.store.CountSuperAdmins(ctx); err != nil {
		return "", nil, err
	} else if n > 0 {
		return "", nil, ErrAlreadyBootstrapped
	}
	envPasscode := os.Getenv("ADMIN_PASSCODE")
	if envPasscode == "" {
		return "", nil, ErrSetupDisabled
	}
	keys := []limitKey{{key: setupGlobalKey, limit: a.setupLimit}}
	if clientIP != "" {
		keys = append(keys, limitKey{key: setupIPKey(clientIP), limit: a.setupLimit})
	}
	res, err := a.limiter.reserve(keys)
	if err != nil {
		return "", nil, err
	}
	if subtle.ConstantTimeCompare([]byte(passcode), []byte(envPasscode)) != 1 {
		return "", nil, ErrInvalidPasscode
	}
	for _, k := range keys {
		a.limiter.refund(res, k.key)
	}
	if strings.TrimSpace(username) == "" {
		return "", nil, &ValidationError{Msg: "super-admin username is required"}
	}
	if len(password) < 8 {
		return "", nil, &ValidationError{Msg: "super-admin password must be at least 8 characters"}
	}
	if displayName == "" {
		displayName = username
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return "", nil, err
	}
	user, err := a.store.CreateSuperAdmin(ctx, &store.User{
		Username: username, DisplayName: displayName,
		PasswordHash: string(hash), IsActive: true,
	})
	if errors.Is(err, store.ErrSuperAdminExists) {
		return "", nil, ErrAlreadyBootstrapped
	}
	if err != nil {
		return "", nil, err
	}
	token, err := a.store.CreateSession(ctx, user.ID)
	if err != nil {
		return "", nil, err
	}
	su, err := a.store.GetSessionUser(ctx, token)
	if err != nil {
		return "", nil, err
	}
	return token, su, nil
}

// UpdatePreferences stores a user's theme/language (Lite
// updatePreferencesSchema: theme light/dark/system, language ar/en, at
// least one field required). It returns the refreshed session user.
func (a *AuthService) UpdatePreferences(ctx context.Context, userID int64, theme, language *string) (*store.SessionUser, error) {
	if theme == nil && language == nil {
		return nil, &ValidationError{Msg: "at least one preference is required"}
	}
	if theme != nil {
		switch *theme {
		case "light", "dark", "system":
		default:
			return nil, &ValidationError{Msg: "theme must be light, dark, or system"}
		}
	}
	if language != nil {
		switch *language {
		case "ar", "en":
		default:
			return nil, &ValidationError{Msg: "language must be ar or en"}
		}
	}
	user, err := a.store.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	t, l := "", ""
	if theme != nil {
		t = *theme
	}
	if language != nil {
		l = *language
	}
	if err := a.store.SetUserPreferences(ctx, userID, t, l); err != nil {
		return nil, err
	}
	return a.store.SessionUserForUser(ctx, user)
}

// IssueWsTicket issues a single-use, 30s WS ticket bound to a live
// session (Lite ws-bridge/tickets.ts). PR6 owns the WS handshake that
// consumes it; PR3 only issues. The ticket is validated against the
// session that issued it, so revoking the session kills the ticket.
func (a *AuthService) IssueWsTicket(ctx context.Context, userID int64, rawToken string) (string, error) {
	su, err := a.ValidateSession(ctx, rawToken)
	if err != nil {
		return "", err
	}
	if su.User.ID != userID {
		return "", store.ErrInvalidCredentials
	}
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	ticket := hex.EncodeToString(raw[:])
	sessionHash := store.HashSessionToken(rawToken)
	a.ticketsMu.Lock()
	defer a.ticketsMu.Unlock()
	now := time.Now()
	sessionTickets := 0
	for k, entry := range a.tickets {
		if entry.expiresAt.Before(now) {
			delete(a.tickets, k)
			continue
		}
		if entry.sessionHash == sessionHash {
			sessionTickets++
		}
	}
	if sessionTickets >= maxWsTicketsPerSession || len(a.tickets) >= maxWsTickets {
		return "", &RateLimitError{RetryAfter: wsTicketTTL}
	}
	a.tickets[ticket] = wsTicket{
		userID:      userID,
		sessionHash: sessionHash,
		expiresAt:   now.Add(wsTicketTTL),
	}
	return ticket, nil
}

// ConsumeWsTicket consumes a ticket (single-use, PR6's WS handshake).
// It returns the user the ticket was issued to, or ok=false when the
// ticket is unknown, expired, or its session is gone.
//
// The returned check is the hub's L-11 session revalidation: it
// stays true only while the issuing session row is live AND the
// user/tenant still validate. Every revocation path funnels into
// one of the two — logout, logout-everywhere, password/role/
// device-access change, and deactivation delete the session rows
// (UpdateUser), deletion cascades them, session expiry fails
// HasActiveSession, and tenant expiry (which leaves the row) fails
// ValidateUserSession, which also re-checks IsActive.
func (a *AuthService) ConsumeWsTicket(ticket string) (userID int64, check ws.SessionCheck, ok bool) {
	a.ticketsMu.Lock()
	entry, exists := a.tickets[ticket]
	if exists {
		delete(a.tickets, ticket)
	}
	a.ticketsMu.Unlock()
	if !exists {
		return 0, nil, false
	}
	if time.Now().After(entry.expiresAt) {
		return 0, nil, false
	}
	check = func() bool {
		return a.store.HasActiveSession(context.Background(), entry.sessionHash, entry.userID) &&
			a.tenants.ValidateUserSession(context.Background(), entry.userID) == nil
	}
	if !check() {
		return 0, nil, false
	}
	return entry.userID, check, true
}

func (a *AuthService) revokeWsTickets(sessionHash string) {
	a.ticketsMu.Lock()
	defer a.ticketsMu.Unlock()
	for ticket, entry := range a.tickets {
		if entry.sessionHash == sessionHash {
			delete(a.tickets, ticket)
		}
	}
}

// --- Middleware (Fiber) ---

type tokenSource string

const (
	tokenBearer tokenSource = "bearer"
	tokenCookie tokenSource = "cookie"
	tokenNone   tokenSource = "none"
)

// extractAuthToken reads the session token like Lite's extractAuthToken:
// Authorization: Bearer first, the gowa_session cookie second.
func extractAuthToken(c fiber.Ctx) (string, tokenSource) {
	if h := c.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		if token := strings.TrimSpace(strings.TrimPrefix(h, "Bearer ")); token != "" {
			return token, tokenBearer
		}
	}
	if token := strings.TrimSpace(c.Cookies(SessionCookieName)); token != "" {
		return token, tokenCookie
	}
	return "", tokenNone
}

// isSafeCookieMutationRequest is Lite's CSRF guard for cookie-auth
// mutations (middleware/auth.ts): a cookie-authenticated state-changing
// request must carry an Origin/Referer whose host matches the request
// host. Bearer-authenticated requests are not cookie-bound and skip it.
func isSafeCookieMutationRequest(c fiber.Ctx) bool {
	origin := c.Get("Origin")
	if origin == "" {
		origin = c.Get("Referer")
	}
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Hostname(), c.Hostname())
}

// RequireAuth is the session middleware for all Lite API routes (usable
// by every later PR). It validates the session, resolves the tenant
// (platform scope for the super-admin), and records both on the request
// locals + context. No/invalid session → 401; expired tenant → 403
// TENANT_EXPIRED.
//
// F-14: RequireAuth consults the declarative gate table
// (service/gate.go). A declared public/webhook route passes without
// a session even when Fiber group middleware leaks RequireAuth onto
// it (registration order no longer decides), and after the session
// validates the declared gate is enforced here too — the
// super-admin reaches only GateSelf/GateSuperAdmin routes (R20 by
// default, not per-route opt-in). An undeclared path still requires
// a session, then falls through to the unknown-route 404.
func (a *AuthService) RequireAuth(c fiber.Ctx) error {
	gate, declared := gateForRequest(c.Method(), c.Path())
	if declared && (gate.Kind == GatePublic || gate.Kind == GateWebhook) {
		return c.Next()
	}
	token, source := extractAuthToken(c)
	if token == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code": "UNAUTHORIZED", "message": "authentication required",
		})
	}
	if source == tokenCookie {
		switch c.Method() {
		case fiber.MethodPost, fiber.MethodPut, fiber.MethodPatch, fiber.MethodDelete:
			if !isSafeCookieMutationRequest(c) {
				return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
					"code": "CSRF_CHECK_FAILED", "message": "request rejected for security reasons",
				})
			}
		}
	}
	// F-9 logout path: POST /api/auth/logout is the one route an
	// expired tenant may still use, so the expiry screen can
	// revoke the session instead of stranding it.
	isLogout := c.Method() == fiber.MethodPost && c.Path() == "/api/auth/logout"
	su, err := a.validateSession(c.Context(), token, isLogout)
	if err != nil {
		var expErr *TenantExpiredError
		if errors.As(err, &expErr) && su == nil {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"code": "TENANT_EXPIRED", "message": expErr.Error(),
				"expires_at": expErr.ExpiresAt.UTC().Format(time.RFC3339),
			})
		}
		if su == nil {
			// F-19: only an authoritative refusal (unknown/expired
			// session, inactive or tenant-less user) is a 401 and
			// clears the cookie. A store failure must not masquerade
			// as session expiry or log everyone out during a
			// transient outage — answer 503 and keep the cookie so
			// the session survives the outage.
			if errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrSessionInvalid) {
				if source == tokenCookie {
					ClearSessionCookie(c)
				}
				return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
					"code": "SESSION_EXPIRED", "message": "session expired, please log in again",
				})
			}
			log.Printf("lite auth: session validation failed (store unavailable?): %v", err)
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
				"code": "SERVICE_UNAVAILABLE", "message": "service temporarily unavailable, please retry",
			})
		}
	}
	tenantID := ""
	if su.TenantID != nil {
		tenantID = *su.TenantID
	}
	SetTenantLocals(c, tenantID, su.IsSuperAdmin)
	c.Locals("lite_user", su)
	c.Locals("lite_user_id", su.User.ID)
	c.Locals("lite_raw_token", token)
	c.SetContext(WithTenant(c.Context(), tenantID, su.IsSuperAdmin))
	if declared && !enforceGate(c, gate) {
		return nil // denial already written; stop the chain
	}
	return c.Next()
}

// RequireSuperAdmin allows only the platform super-admin through (spec
// D20/R-T8). It must run after RequireAuth: no session → 401, a tenant
// user on an admin route → 403 FORBIDDEN (the route exists; the caller
// is not platform).
//
// F-14: the decision comes from the declarative gate table, not
// from sniffing the path for an /admin prefix. The admin group is
// Fiber "use" middleware on the whole /api prefix, so it also runs
// for routes registered after it and for unknown paths: a declared
// non-admin route passes through to its own gate (registration
// order cannot silently shadow it), an undeclared path answers 404
// NOT_FOUND (S8 — never mask a missing route as 403), and only a
// declared GateSuperAdmin route requires the super-admin.
func (a *AuthService) RequireSuperAdmin(c fiber.Ctx) error {
	gate, declared := gateForRequest(c.Method(), c.Path())
	if !declared {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"code": "NOT_FOUND", "message": "not found",
		})
	}
	if gate.Kind != GateSuperAdmin {
		return c.Next()
	}
	if !enforceGate(c, gate) {
		return nil // denial already written; stop the chain
	}
	return c.Next()
}

// SessionUserFromLocals returns the session user RequireAuth stored on
// the request, or nil when the request is unauthenticated.
func SessionUserFromLocals(c fiber.Ctx) *store.SessionUser {
	su, _ := c.Locals("lite_user").(*store.SessionUser)
	return su
}

// SetSessionCookie writes the gowa_session cookie the vendored Lite UI
// login expects (middleware/auth.ts setSessionCookie): Path=/,
// 7-day Max-Age, HttpOnly; https adds Secure + SameSite=None +
// Partitioned, http uses SameSite=Lax.
//
// The scheme test must be Ctx.Scheme(), not Ctx.Protocol(): in Fiber
// v3 Protocol() is the HTTP version ("HTTP/1.1"), so comparing it to
// "https" never matched and the cookie was never Secure. Scheme() is
// "https" on a direct TLS connection; behind a proxy it honors
// X-Forwarded-Proto only when the peer is a trusted proxy (rest.go
// restFiberConfig: TrustProxy with APP_TRUSTED_PROXIES), so an
// untrusted client cannot spoof https with that header.
func SetSessionCookie(c fiber.Ctx, token string) {
	if c.Scheme() == "https" {
		// Fiber's Cookie has no Partitioned field in v3.7; the
		// attribute is appended via the raw Set-Cookie header.
		c.Set("Set-Cookie", sessionCookieHeader(token, true, SessionCookieMaxAgeSec))
		return
	}
	c.Cookie(&fiber.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   SessionCookieMaxAgeSec,
		HTTPOnly: true,
		SameSite: "Lax",
	})
}

// sessionCookieHeader renders the full Set-Cookie line (used for the
// https variant, which needs the Partitioned attribute Fiber cannot
// express as a struct field).
func sessionCookieHeader(token string, secure bool, maxAge int) string {
	h := SessionCookieName + "=" + url.QueryEscape(token) +
		"; Path=/; Max-Age=" + strconv.Itoa(maxAge) + "; HttpOnly"
	if secure {
		h += "; Secure; SameSite=None; Partitioned"
	} else {
		h += "; SameSite=Lax"
	}
	return h
}

// ClearSessionCookie expires the gowa_session cookie (logout / expired
// session, Lite clearSessionCookie). It mirrors SetSessionCookie's
// scheme split: an https session cookie is Secure + SameSite=None +
// Partitioned, and only a clear carrying the same attributes deletes
// that partitioned cookie — a plain SameSite=Lax clear would leave it
// in the browser (holding a revoked token) until its 7-day expiry.
func ClearSessionCookie(c fiber.Ctx) {
	if c.Scheme() == "https" {
		c.Set("Set-Cookie", sessionCookieHeader("", true, 0))
		return
	}
	c.Cookie(&fiber.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   0,
		HTTPOnly: true,
		SameSite: "Lax",
	})
}

// RawTokenFromLocals returns the raw session token of the current
// request (stored by the handler after RequireAuth). Handlers that
// need it (logout, ws-ticket) read it from here; it is never logged.
func RawTokenFromLocals(c fiber.Ctx) string {
	token, _ := c.Locals("lite_raw_token").(string)
	return token
}
