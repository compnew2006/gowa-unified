package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// testAuthApp mirrors the registerLiteAPI mount in src/cmd/rest.go: auth
// routes public, public landing routes (landing PR2) next — before the
// authed group, like production — tenancy behind RequireAuth,
// /api/admin behind RequireAuth + RequireSuperAdmin.
func testAuthApp(st *store.Store) *fiber.App {
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	handler.RegisterPublicRoutes(api, service.NewPublicService(st))
	handler.RegisterTenancyRoutes(api.Group("", auth.RequireAuth), tenants)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func doReq(t *testing.T, app *fiber.App, method, path string, body any, token string) (int, map[string]any, http.Header) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var decoded map[string]any
	if len(raw) > 0 {
		require.NoError(t, json.Unmarshal(raw, &decoded), "body: %s", raw)
	}
	return resp.StatusCode, decoded, resp.Header
}

func loginAs(t *testing.T, app *fiber.App, username, password string) string {
	t.Helper()
	status, body, _ := doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": username, "password": password}, "")
	require.Equal(t, http.StatusOK, status, "login body: %v", body)
	results, _ := body["results"].(map[string]any)
	token, _ := results["token"].(string)
	require.NotEmpty(t, token)
	return token
}

func setupSuperAdmin(t *testing.T, app *fiber.App, passcode string) string {
	t.Helper()
	t.Setenv("ADMIN_PASSCODE", passcode)
	status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": passcode, "username": "root",
		"password": "password123", "display_name": "Root",
	}, "")
	require.Equal(t, http.StatusCreated, status, "setup body: %v", body)
	results, _ := body["results"].(map[string]any)
	token, _ := results["token"].(string)
	require.NotEmpty(t, token)
	user, _ := results["user"].(map[string]any)
	requireDeviceScopeFields(t, user)
	return token
}

// requireDeviceScopeFields asserts Lite's PublicUser device-scope
// fields are present as empty arrays (review round 1, Critical 1):
// the vendored UI dereferences allowed_device_ids unconditionally in
// hasSameAccessScope, so a missing field throws after login. Device
// scoping itself lands in a later PR; until then both are [].
func requireDeviceScopeFields(t *testing.T, user map[string]any) {
	t.Helper()
	require.Equal(t, []any{}, user["allowed_device_ids"])
	require.Equal(t, []any{}, user["allowed_device_pairs"])
}

func mustTenantAdminHTTP(t *testing.T, st *store.Store, name, username string, expiresAt *time.Time) {
	t.Helper()
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	plan, err := plans.CreatePlan(context.Background(), &store.Plan{Name: "plan-" + name})
	require.NoError(t, err)
	_, _, err = tenants.CreateTenantWithAdmin(
		context.Background(), name, plan.ID, expiresAt, username, "password123", username)
	require.NoError(t, err)
}

func TestAuthLoginFlow(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Login Co", "login-admin", nil)

	status, body, headers := doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "login-admin", "password": "password123"}, "")
	require.Equal(t, http.StatusOK, status)
	results, _ := body["results"].(map[string]any)
	token, _ := results["token"].(string)
	require.NotEmpty(t, token)
	user, _ := results["user"].(map[string]any)
	require.Equal(t, "login-admin", user["username"])
	require.NotContains(t, user, "password_hash")
	requireDeviceScopeFields(t, user)
	// The vendored Lite UI login expects the gowa_session cookie
	// (Lite server/middleware/auth.ts) AND the token in the body
	// (src/lib/http.ts sends Bearer from the auth store).
	cookie := headers.Get("Set-Cookie")
	require.Contains(t, cookie, "gowa_session=")
	require.Contains(t, cookie, "HttpOnly")

	status, me, _ := doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusOK, status)
	meUser, _ := me["results"].(map[string]any)
	require.Equal(t, "login-admin", meUser["username"])
	require.NotNil(t, meUser["tenant_id"])
	require.NotContains(t, meUser, "password_hash")
	requireDeviceScopeFields(t, meUser)

	// Wrong password → 401 INVALID_CREDENTIALS (Lite semantics).
	status, body, _ = doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "login-admin", "password": "nope"}, "")
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, "INVALID_CREDENTIALS", body["code"])
}

func TestAuthMeRequiresSession(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)

	status, body, _ := doReq(t, app, "GET", "/api/auth/me", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, "UNAUTHORIZED", body["code"])

	// A request without a valid Lite session reaching /api gets 401 —
	// a garbage token is not a session.
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, "not-a-real-token")
	require.Equal(t, http.StatusUnauthorized, status)
}

func TestAuthSetupOnlyOnce(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)

	setupSuperAdmin(t, app, "bootstrap-passcode")

	// Second setup is refused, even with the right passcode.
	status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": "bootstrap-passcode", "username": "root2",
		"password": "password123", "display_name": "Root 2",
	}, "")
	require.Equal(t, http.StatusConflict, status)
	require.Equal(t, "ALREADY_INITIALIZED", body["code"])
}

func TestAuthSetupWrongPasscode(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": "wrong", "username": "root",
		"password": "password123", "display_name": "Root",
	}, "")
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "INVALID_PASSCODE", body["code"])
}

// Hosted bootstrap race (P0): no ADMIN_PASSCODE configured → the
// first visitor's POST /api/auth/setup is refused with a clear
// SETUP_DISABLED error and creates nothing.
func TestAuthSetupDisabledWithoutPasscode(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	t.Setenv("ADMIN_PASSCODE", "")

	status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"username": "root", "password": "password123", "display_name": "Root",
	}, "")
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "SETUP_DISABLED", body["code"])
	require.Contains(t, body["message"], "ADMIN_PASSCODE")

	n, err := st.CountSuperAdmins(context.Background())
	require.NoError(t, err)
	require.Zero(t, n)
}

// Inverse race: tenant (trial) users already exist, passcode set →
// setup still works once; the second attempt is refused.
func TestAuthSetupAfterTenantUsers(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Trial Co", "trial-admin", nil)
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": "bootstrap-passcode", "username": "root",
		"password": "password123", "display_name": "Root",
	}, "")
	require.Equal(t, http.StatusCreated, status, "setup body: %v", body)

	status, body, _ = doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": "bootstrap-passcode", "username": "root2",
		"password": "password123", "display_name": "Root 2",
	}, "")
	require.Equal(t, http.StatusConflict, status)
	require.Equal(t, "ALREADY_INITIALIZED", body["code"])
}

func TestAuthStatusEndpoint(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	statusResults := func(t *testing.T) map[string]any {
		t.Helper()
		status, body, _ := doReq(t, app, "GET", "/api/auth/status", nil, "")
		require.Equal(t, http.StatusOK, status, "status body: %v", body)
		results, _ := body["results"].(map[string]any)
		require.NotNil(t, results)
		return results
	}

	// D2: virgin DB + passcode set → setup offered, NOT initialized.
	results := statusResults(t)
	require.Equal(t, false, results["initialized"])
	require.Equal(t, true, results["setup_available"])
	require.Equal(t, false, results["authenticated"])
	// D34: virgin DB + passcode set → the Setup page must show the
	// «رمز الإعداد» field.
	require.Equal(t, true, results["passcode_required"])
	require.Equal(t, false, results["setup_disabled"])

	// Once the super-admin exists, the status flips to login.
	setupSuperAdmin(t, app, "bootstrap-passcode")
	results = statusResults(t)
	require.Equal(t, true, results["initialized"])
	require.Equal(t, false, results["setup_available"])
	require.Equal(t, false, results["authenticated"])
	require.Equal(t, false, results["passcode_required"])
	require.Equal(t, false, results["setup_disabled"])
}

func TestAuthExpiredTenantLogin(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	past := time.Now().Add(-time.Hour)
	mustTenantAdminHTTP(t, st, "Expired Co", "expired-admin", &past)

	status, body, _ := doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "expired-admin", "password": "password123"}, "")
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "TENANT_EXPIRED", body["code"])
	require.Contains(t, strings.ToLower(body["message"].(string)), "renew")
}

func TestAdminRoutesRequireSuperAdmin(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Tenant Co", "tenant-admin", nil)
	tenantToken := loginAs(t, app, "tenant-admin", "password123")
	superToken := setupSuperAdmin(t, app, "bootstrap-passcode")

	// No session → 401.
	status, _, _ := doReq(t, app, "GET", "/api/admin/plans", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)

	// Tenant admin → 403 (the route exists; the caller is not platform).
	status, body, _ := doReq(t, app, "GET", "/api/admin/plans", nil, tenantToken)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "FORBIDDEN", body["code"])

	// Super-admin → 200. This closes the PR2 interim where /api/admin
	// was unauthenticated.
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, superToken)
	require.Equal(t, http.StatusOK, status)
}

func TestAuthCrossTenantIsolation(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Tenant A", "admin-a", nil)
	mustTenantAdminHTTP(t, st, "Tenant B", "admin-b", nil)
	tokenA := loginAs(t, app, "admin-a", "password123")

	// Tenant A's session resolves only A's tenant and user — /api/me
	// and /api/tenancy never expose B.
	status, me, _ := doReq(t, app, "GET", "/api/auth/me", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	meUser, _ := me["results"].(map[string]any)
	require.Equal(t, "admin-a", meUser["username"])

	status, tenancy, _ := doReq(t, app, "GET", "/api/tenancy", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	tenant, _ := tenancy["tenant"].(map[string]any)
	require.Equal(t, "Tenant A", tenant["name"])
	require.Equal(t, meUser["tenant_id"], tenant["id"])
}

func TestAuthLogoutAndPreferencesAndTicket(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Prefs Co", "prefs-admin", nil)
	token := loginAs(t, app, "prefs-admin", "password123")

	// Preferences: theme/language persist and round-trip through /me.
	status, body, _ := doReq(t, app, "PUT", "/api/me/preferences",
		map[string]any{"theme": "dark", "language": "en"}, token)
	require.Equal(t, http.StatusOK, status)
	updated, _ := body["results"].(map[string]any)
	require.Equal(t, "dark", updated["theme"])
	require.Equal(t, "en", updated["language"])

	status, _, _ = doReq(t, app, "PUT", "/api/me/preferences",
		map[string]any{"theme": "neon"}, token)
	require.Equal(t, http.StatusBadRequest, status)

	// WS ticket: an authenticated session gets a single-use ticket.
	status, body, _ = doReq(t, app, "POST", "/api/auth/ws-ticket", nil, token)
	require.Equal(t, http.StatusOK, status)
	results, _ := body["results"].(map[string]any)
	require.NotEmpty(t, results["ticket"])

	// Logout revokes the session: /me goes 401 afterwards.
	status, _, _ = doReq(t, app, "POST", "/api/auth/logout", nil, token)
	require.Equal(t, http.StatusOK, status)
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusUnauthorized, status)
}

// L-13: a store failure while revoking the session must surface as a
// generic 500, never SUCCESS — the session row survives, so telling
// the client "logged out" (and clearing its cookie) would leave a
// still-valid token behind a false sense of logout. The cookie is
// NOT cleared on failure: the session is still live server-side, so
// the client keeps its credential and can retry. Double logout is
// pinned too: the second call never reaches the handler —
// RequireAuth 401s the already-revoked token (SESSION_EXPIRED) —
// while the store delete itself is idempotent for unknown tokens.
func TestAuthLogoutStoreFailure(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Logout Fail Co", "logout-fail-admin", nil)
	token := loginAs(t, app, "logout-fail-admin", "password123")

	// Fault injection (webhook_test.go pattern): reads still pass
	// RequireAuth, the session DELETE aborts.
	_, err := st.ExecForTest(context.Background(), `CREATE TRIGGER lite_test_logout_fault
		BEFORE DELETE ON sessions
		BEGIN SELECT RAISE(ABORT, 'injected logout failure'); END`)
	require.NoError(t, err)

	status, body, headers := doReq(t, app, "POST", "/api/auth/logout", nil, token)
	require.Equal(t, http.StatusInternalServerError, status, "body: %v", body)
	require.Equal(t, "INTERNAL_ERROR", body["code"])
	require.NotContains(t, headers.Get("Set-Cookie"), "gowa_session=",
		"cookie must not be cleared when the session was not revoked")
	// The session really is still live — the 500 was truthful.
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusOK, status)

	// Fault clears: logout succeeds and clears the cookie.
	_, err = st.ExecForTest(context.Background(), "DROP TRIGGER lite_test_logout_fault")
	require.NoError(t, err)
	status, body, headers = doReq(t, app, "POST", "/api/auth/logout", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	require.Contains(t, headers.Get("Set-Cookie"), "gowa_session=;")

	// Double logout: already-revoked token 401s at RequireAuth.
	status, body, _ = doReq(t, app, "POST", "/api/auth/logout", nil, token)
	require.Equal(t, http.StatusUnauthorized, status, "body: %v", body)
	require.Equal(t, "SESSION_EXPIRED", body["code"])
}

func TestAuthStatus(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	t.Setenv("ADMIN_PASSCODE", "")

	status, body, _ := doReq(t, app, "GET", "/api/auth/status", nil, "")
	require.Equal(t, http.StatusOK, status)
	results, _ := body["results"].(map[string]any)
	// Virgin DB, no passcode: setup DISABLED (hosted bootstrap
	// race) — never offered to the first visitor.
	require.Equal(t, false, results["initialized"])
	require.Equal(t, false, results["setup_available"])
	require.Equal(t, false, results["authenticated"])
	require.Equal(t, false, results["passcode_required"])
	require.Equal(t, true, results["setup_disabled"])

	mustTenantAdminHTTP(t, st, "Status Co", "status-admin", nil)
	_, body, _ = doReq(t, app, "GET", "/api/auth/status", nil, "")
	results, _ = body["results"].(map[string]any)
	// A tenant admin is not a super-admin: still not initialized,
	// and setup stays disabled while no passcode is set.
	require.Equal(t, false, results["initialized"])
	require.Equal(t, false, results["setup_available"])
	require.Equal(t, false, results["passcode_required"])
	require.Equal(t, true, results["setup_disabled"])

	token := loginAs(t, app, "status-admin", "password123")
	_, body, _ = doReq(t, app, "GET", "/api/auth/status", nil, token)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["authenticated"])
	user, _ := results["user"].(map[string]any)
	require.Equal(t, "status-admin", user["username"])
}
