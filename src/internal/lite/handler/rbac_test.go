package handler_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// PR9 (RBAC) enforcement probes: RequirePermission applied to the
// already-implemented lite routes, per the inventory (inventory.md).
// Routes whose inventory column is "auth: session" ONLY must NOT gain
// a permission gate (R19) — e.g. GET /api/canned-responses stays open
// to any logged-in user. GET /api/unified/accounts is NOT one of
// those: Lite gates it with a ten-key any-of (fix round 1, I4).
// R20 (fix round 1, I1): the platform super-admin is denied AT THE
// GATE on tenant routes (403) — its all-keys session is not implicit
// tenant permission. Its authority is /api/admin only.

// testRBACApp mounts the auth + tenancy + users + roles + canned +
// devices + gateway routes on the shared authed group, mirroring
// registerLiteAPI.
func testRBACApp(st *store.Store) *fiber.App {
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	users := service.NewUserService(st, tenants)
	roles := service.NewRoleService(st)
	canned := service.NewCannedService(st)
	gateways := service.NewGatewayService(st)
	fake := newHandlerFakeDevices()
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterUserRoutes(authed, users)
	handler.RegisterRoleRoutes(authed, roles)
	handler.RegisterCannedRoutes(authed, canned)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterGatewayRoutes(authed, gateways)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

// mustLimitedToken creates a custom role holding exactly keys in the
// admin's tenant, creates a user on that role, and returns a login
// token for it (fix round 1: limited-role HTTP probes for the
// inbox/send/schedules/unified-accounts gates).
func mustLimitedToken(t *testing.T, app *fiber.App, st *store.Store, adminToken, roleName, username string, keys []string) string {
	t.Helper()
	ctx := context.Background()
	adminSU, err := st.GetSessionUser(ctx, adminToken)
	require.NoError(t, err)
	require.NotNil(t, adminSU.TenantID)
	tenantID := *adminSU.TenantID
	roles := service.NewRoleService(st)
	role, err := roles.CreateRole(service.WithTenant(ctx, tenantID, false), adminSU, service.RoleInput{
		Name: roleName, Permissions: keys,
	})
	require.NoError(t, err)
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	_, err = st.CreateUser(ctx, &store.User{
		TenantID: &tenantID, Username: username, DisplayName: username,
		Role: "agent", RoleID: &role.ID, PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return loginAs(t, app, username, "password123")
}

func TestRBACEnforcementOnExistingRoutes(t *testing.T) {
	st := openTestStore(t)
	app := testRBACApp(st)
	mustTenantAdminHTTP(t, st, "RBAC HTTP Co", "rbac-http-admin", nil)
	adminToken := loginAs(t, app, "rbac-http-admin", "password123")
	agentToken := mustAgentToken(t, app, adminToken, "rbac-http-agent")

	// Devices (accounts:read/write): agent reads (holds accounts:read)
	// but may not write.
	status, body, _ := doReq(t, app, "GET", "/api/devices", nil, agentToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "dev-1"}, agentToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "FORBIDDEN", body["code"])
	// The status route's gate is accounts:read too — the agent passes
	// the gate and the service answers 404 for the unknown device
	// (a 403 here would mean the gate blocked it).
	status, _, _ = doReq(t, app, "GET", "/api/devices/whatever/status", nil, agentToken)
	require.Equal(t, http.StatusNotFound, status)

	// Gateways (settings:read/write): agent holds neither.
	status, _, _ = doReq(t, app, "GET", "/api/settings/gateways", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status)
	status, body, _ = doReq(t, app, "GET", "/api/settings/gateways", nil, adminToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, _, _ = doReq(t, app, "POST", "/api/settings/gateways/test",
		map[string]any{"url": "http://127.0.0.1:9"}, agentToken)
	require.Equal(t, http.StatusForbidden, status)

	// /api/unified/accounts: Lite's ten-key any-of gate (fix round 1,
	// I4) — the agent holds accounts:read, so it still passes; a user
	// holding none of the ten keys → 403; a user holding one → 200.
	status, _, _ = doReq(t, app, "GET", "/api/unified/accounts", nil, agentToken)
	require.Equal(t, http.StatusOK, status)
	noneToken := mustLimitedToken(t, app, st, adminToken, "No Ten Keys", "rbac-no-ten", []string{"notes:read"})
	status, _, _ = doReq(t, app, "GET", "/api/unified/accounts", nil, noneToken)
	require.Equal(t, http.StatusForbidden, status)
	oneToken := mustLimitedToken(t, app, st, adminToken, "One Of Ten", "rbac-one-ten", []string{"groups:read"})
	status, _, _ = doReq(t, app, "GET", "/api/unified/accounts", nil, oneToken)
	require.Equal(t, http.StatusOK, status)

	// /api/users/assignable-accounts: any-permission users:read |
	// users:write | accounts:assign — the agent holds none of the three.
	status, _, _ = doReq(t, app, "GET", "/api/users/assignable-accounts", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status)
	status, _, _ = doReq(t, app, "GET", "/api/users/assignable-accounts", nil, adminToken)
	require.Equal(t, http.StatusOK, status)

	// Canned responses (R19): GET is open to any logged-in user;
	// writes need settings:write.
	status, _, _ = doReq(t, app, "GET", "/api/canned-responses", nil, agentToken)
	require.Equal(t, http.StatusOK, status)
	status, body, _ = doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": "Hi", "body": "Hello"}, agentToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": "Hi", "body": "Hello"}, adminToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	id, _ := results["id"].(float64)
	status, _, _ = doReq(t, app, "PUT", "/api/canned-responses/"+itoaID(id),
		map[string]any{"title": "Hijack"}, agentToken)
	require.Equal(t, http.StatusForbidden, status)
	status, _, _ = doReq(t, app, "DELETE", "/api/canned-responses/"+itoaID(id), nil, agentToken)
	require.Equal(t, http.StatusForbidden, status)
}

func TestSuperAdminFailsClosedOnTenantRoutes(t *testing.T) {
	// R20 (fix round 1, I1): the super-admin's authority is /api/admin
	// only. On tenant routes it is denied AT THE GATE (403) — its
	// all-keys session is not implicit tenant permission, and the
	// pre-R20 fail-closed outcomes (create 400 / list empty / by-id
	// 404) no longer apply. F-14: GET /api/canned-responses is
	// R19 session-only for tenant users, but the default-deny gate
	// now denies the super-admin there too (previously 200-empty).
	st := openTestStore(t)
	app := testRBACApp(st)
	superToken := setupSuperAdmin(t, app, "rbac-super-passcode")

	status, body, _ := doReq(t, app, "GET", "/api/canned-responses", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)

	status, body, _ = doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": "Hi", "body": "Hello"}, superToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)

	status, body, _ = doReq(t, app, "GET", "/api/users", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)

	status, body, _ = doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "x", "display_name": "X", "password": "password123"}, superToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)

	status, _, _ = doReq(t, app, "DELETE", "/api/users/1", nil, superToken)
	require.Equal(t, http.StatusForbidden, status)
	status, _, _ = doReq(t, app, "DELETE", "/api/canned-responses/1", nil, superToken)
	require.Equal(t, http.StatusForbidden, status)

	// ... while /api/admin still answers for the super-admin.
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, superToken)
	require.Equal(t, http.StatusOK, status)
}
