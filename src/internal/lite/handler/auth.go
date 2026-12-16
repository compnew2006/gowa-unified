package handler

import (
	"errors"
	"math"
	"strconv"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Auth routes (PR3): login/logout/sessions, passcode bootstrap, auth
// status, preferences, WS ticket. Response envelope mirrors Lite
// ({code, message, results}) — the vendored UI reads results.token /
// results.user from login and setup, and the gowa_session cookie set
// alongside. GET /api/me/ratings is EXCLUDED here (PR12 owns it).

// publicUserResponse is Lite's PublicUser wire shape (toPublicUser),
// plus the tenant scope this repo adds: tenant_id is null for the
// platform super-admin. The password hash is never rendered.
// allowed_device_ids / allowed_device_pairs are always present (empty
// arrays when the user has no grants — PR9 hydrates them from
// user_device_access): Lite's PublicUser declares them and the
// vendored UI dereferences allowed_device_ids unconditionally in
// hasSameAccessScope (src/stores/auth.ts), so omitting them throws a
// TypeError after login (review round 1, Critical 1).
type publicUserResponse struct {
	ID                 int64    `json:"id"`
	TenantID           *string  `json:"tenant_id"`
	Username           string   `json:"username"`
	DisplayName        string   `json:"display_name"`
	Role               string   `json:"role"`
	RoleID             *int64   `json:"role_id"`
	RoleSlug           string   `json:"role_slug"`
	RoleName           string   `json:"role_name"`
	Permissions        []string `json:"permissions"`
	AllowedDeviceIDs   []string `json:"allowed_device_ids"`
	AllowedDevicePairs []string `json:"allowed_device_pairs"`
	IsActive           bool     `json:"is_active"`
	// TenantExpiresAt is the tenant's subscription expiry (F-9):
	// the UI warns inside the last 7 days. Null = never expires /
	// super-admin. Set only on self responses (login/me/status/
	// preferences) via withTenantExpiry; user lists leave it null.
	TenantExpiresAt *string `json:"tenant_expires_at"`
	CreatedAt       string  `json:"created_at"`
	Theme           string  `json:"theme"`
	Language        string  `json:"language"`
}

func toPublicUserResponse(su *store.SessionUser) publicUserResponse {
	perms := su.Permissions
	if perms == nil {
		perms = []string{}
	}
	ids := su.AllowedDeviceIDs
	if ids == nil {
		ids = []string{}
	}
	pairs := su.AllowedDevicePairs
	if pairs == nil {
		pairs = []string{}
	}
	return publicUserResponse{
		ID: su.User.ID, TenantID: su.TenantID, Username: su.User.Username,
		DisplayName: su.User.DisplayName, Role: su.User.Role, RoleID: su.User.RoleID,
		RoleSlug: su.RoleSlug, RoleName: su.RoleName, Permissions: perms,
		AllowedDeviceIDs: ids, AllowedDevicePairs: pairs,
		IsActive: su.User.IsActive, CreatedAt: formatTime(su.User.CreatedAt),
		Theme: su.Theme, Language: su.Language,
	}
}

// withTenantExpiry stamps the tenant expiry onto a self response
// (F-9 countdown). Best-effort: a lookup failure leaves it null.
func withTenantExpiry(c fiber.Ctx, svc *service.AuthService, su *store.SessionUser) publicUserResponse {
	resp := toPublicUserResponse(su)
	if expiresAt := svc.TenantExpiresAt(c.Context(), su); expiresAt != nil {
		formatted := formatTime(*expiresAt)
		resp.TenantExpiresAt = &formatted
	}
	return resp
}

// writeAuthError maps auth errors to Lite's stable codes. Shared
// writeError (tenancy.go) already maps TenantExpiredError → 403
// TENANT_EXPIRED and ValidationError → 400; the auth-only cases live
// here so tenancy.go stays free of auth imports.
func writeAuthError(c fiber.Ctx, err error) error {
	var rateErr *service.RateLimitError
	switch {
	case errors.As(err, &rateErr):
		// Audit L-06: same {code, message} envelope as every other
		// auth error, plus Retry-After (whole seconds, at least 1).
		retryAfter := int(math.Ceil(rateErr.RetryAfter.Seconds()))
		if retryAfter < 1 {
			retryAfter = 1
		}
		c.Set("Retry-After", strconv.Itoa(retryAfter))
		return c.Status(fiber.StatusTooManyRequests).JSON(fiber.Map{
			"code": "RATE_LIMITED", "message": "too many attempts, please try again later",
		})
	case errors.Is(err, store.ErrInvalidCredentials):
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code": "INVALID_CREDENTIALS", "message": "invalid username or password",
		})
	case errors.Is(err, service.ErrAlreadyBootstrapped):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "ALREADY_INITIALIZED", "message": "the system is already set up, please log in",
		})
	case errors.Is(err, service.ErrSetupDisabled):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code":    "SETUP_DISABLED",
			"message": "setup is disabled: ADMIN_PASSCODE is not configured on the server; set it and restart, then complete setup with that passcode",
		})
	case errors.Is(err, service.ErrInvalidPasscode):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "INVALID_PASSCODE", "message": "invalid admin passcode",
		})
	default:
		return writeError(c, err)
	}
}

// RegisterAuthRoutes mounts the auth routes on the Lite /api group (r).
// login, setup and status are PUBLIC (no session yet); everything else
// runs behind svc.RequireAuth. The raw session token is returned in the
// login/setup body (results.token, like Lite) AND set as the
// gowa_session cookie — the UI sends Bearer from its auth store and
// the cookie via withCredentials.
func RegisterAuthRoutes(r fiber.Router, svc *service.AuthService) {
	r = gated(r) // F-14: every route must declare its gate
	auth := r.Group("/auth")
	auth.Post("/login", func(c fiber.Ctx) error {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		if req.Username == "" || req.Password == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "username and password are required",
			})
		}
		token, su, err := svc.Login(c.Context(), req.Username, req.Password, c.IP())
		if err != nil {
			return writeAuthError(c, err)
		}
		service.SetSessionCookie(c, token)
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "logged in",
			"results": fiber.Map{"token": token, "user": withTenantExpiry(c, svc, su)},
		})
	})

	auth.Post("/logout", svc.RequireAuth, func(c fiber.Ctx) error {
		// L-13: a failed revocation is a failed logout — surface it
		// (generic 500 via writeError, like logout-everywhere below)
		// instead of claiming SUCCESS while the session row survives.
		// The cookie is deliberately NOT cleared on failure: the
		// session is still live server-side, so clearing it would
		// hide the failure and strand the client without a
		// credential to retry with. Unknown/expired tokens never
		// reach here (RequireAuth 401s) and DeleteSession is
		// idempotent for them anyway, so double logout is safe.
		if err := svc.Logout(c.Context(), service.RawTokenFromLocals(c)); err != nil {
			return writeError(c, err)
		}
		// Expire the session cookie (Lite clearSessionCookie),
		// mirroring the https attributes it was set with.
		service.ClearSessionCookie(c)
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "logged out"})
	})

	auth.Post("/logout-everywhere", svc.RequireAuth, func(c fiber.Ctx) error {
		su := service.SessionUserFromLocals(c)
		revoked, err := svc.LogoutEverywhere(c.Context(), su.User.ID, service.RawTokenFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "logged out everywhere else",
			"results": fiber.Map{"revokedCount": revoked},
		})
	})

	auth.Get("/me", svc.RequireAuth, func(c fiber.Ctx) error {
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok",
			"results": withTenantExpiry(c, svc, service.SessionUserFromLocals(c)),
		})
	})

	auth.Get("/status", func(c fiber.Ctx) error {
		token, _ := extractToken(c)
		initialized, setupAvailable, passcodeRequired, setupDisabled, tenantExpired, tenantExpiresAt, su, err := svc.AuthStatus(c.Context(), token)
		if err != nil {
			return writeError(c, err)
		}
		var user any
		if su != nil {
			user = withTenantExpiry(c, svc, su)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{
				"initialized":       initialized,
				"setup_available":   setupAvailable,
				"passcode_required": passcodeRequired,
				"setup_disabled":    setupDisabled,
				"authenticated":     su != nil,
				"tenant_expired":    tenantExpired,
				// F-13: a token was supplied but no longer
				// validates (expired/revoked/inactive) and the
				// tenant is not merely expired — the UI routes
				// to login with the reason, not the landing.
				"session_expired":   token != "" && su == nil && !tenantExpired,
				"tenant_expires_at": formatTimePtr(tenantExpiresAt),
				"user":              user,
				// The embedded GOWA device manager is the default
				// connection, so GOWA is always configured here.
				"gowaConfigured": true,
			},
		})
	})

	auth.Post("/setup", func(c fiber.Ctx) error {
		var req struct {
			Passcode    string `json:"passcode"`
			Username    string `json:"username"`
			Password    string `json:"password"`
			DisplayName string `json:"display_name"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		token, su, err := svc.Setup(c.Context(), req.Passcode, req.Username, req.Password, req.DisplayName, c.IP())
		if err != nil {
			return writeAuthError(c, err)
		}
		service.SetSessionCookie(c, token)
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "super-admin created",
			"results": fiber.Map{"token": token, "user": toPublicUserResponse(su)},
		})
	})

	// Self-service password change (F-12): every authenticated user,
	// super-admin included. All sessions are revoked and a fresh
	// token is issued (rotation) — returned like login and set as
	// the cookie, so the caller swaps its credential instead of
	// being logged out. Wrong current password → 401
	// INVALID_CREDENTIALS; guessing is rate-limited (429).
	auth.Post("/change-password", svc.RequireAuth, func(c fiber.Ctx) error {
		var req struct {
			CurrentPassword string `json:"current_password"`
			NewPassword     string `json:"new_password"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		su := service.SessionUserFromLocals(c)
		token, revoked, err := svc.ChangePassword(c.Context(), su.User.ID,
			req.CurrentPassword, req.NewPassword, service.RawTokenFromLocals(c), c.IP())
		if err != nil {
			return writeAuthError(c, err)
		}
		service.SetSessionCookie(c, token)
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "password changed",
			"results": fiber.Map{"token": token, "revokedCount": revoked},
		})
	})

	auth.Post("/ws-ticket", svc.RequireAuth, func(c fiber.Ctx) error {
		su := service.SessionUserFromLocals(c)
		ticket, err := svc.IssueWsTicket(c.Context(), su.User.ID, service.RawTokenFromLocals(c))
		if err != nil {
			return writeAuthError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"ticket": ticket},
		})
	})

	// PUT /api/me/preferences (Lite route, grouped under /me).
	r.Put("/me/preferences", svc.RequireAuth, func(c fiber.Ctx) error {
		var req struct {
			Theme    *string `json:"theme"`
			Language *string `json:"language"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		su := service.SessionUserFromLocals(c)
		updated, err := svc.UpdatePreferences(c.Context(), su.User.ID, req.Theme, req.Language)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "preferences saved",
			"results": withTenantExpiry(c, svc, updated),
		})
	})
}

// extractToken reads a session token from the request without
// validating it (for /api/auth/status): Bearer first, cookie second.
func extractToken(c fiber.Ctx) (string, bool) {
	if h := c.Get("Authorization"); len(h) > 7 && h[:7] == "Bearer " {
		if token := h[7:]; token != "" {
			return token, true
		}
	}
	if token := c.Cookies(service.SessionCookieName); token != "" {
		return token, true
	}
	return "", false
}
