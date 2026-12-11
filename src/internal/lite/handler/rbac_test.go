package handler_test

import (
	"net/http"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// PR9 (RBAC) enforcement probes: RequirePermission applied to the
// already-implemented lite routes, per the inventory (inventory.md).
// Routes whose inventory column is "auth: session" ONLY must NOT gain
// a permission gate (R19) — e.g. GET /api/canned-responses stays open
// to any logged-in user, and GET /api/unified/accounts likewise.
// R20: the platform super-admin does NOT bypass RequirePermission —
// it passes the gate on its all-keys session set and the tenant
// services fail closed for it exactly as in PR4–PR8 (create 400 /
// list empty / by-id 404).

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

	// /api/unified/accounts has NO permission gate (inventory: auth
	// only) — the agent may call it.
	status, _, _ = doReq(t, app, "GET", "/api/unified/accounts", nil, agentToken)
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
	// R20: the super-admin's authority is /api/admin only. On tenant
	// routes it passes the permission gate (its session holds all
	// keys) and the tenant services fail closed exactly as in PR4–PR8:
	// create 400 / list empty / by-id 404.
	st := openTestStore(t)
	app := testRBACApp(st)
	superToken := setupSuperAdmin(t, app, "rbac-super-passcode")

	status, body, _ := doReq(t, app, "GET", "/api/canned-responses", nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	list, _ := body["results"].([]any)
	require.Empty(t, list)

	status, body, _ = doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": "Hi", "body": "Hello"}, superToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	status, body, _ = doReq(t, app, "GET", "/api/users", nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	list, _ = body["results"].([]any)
	require.Empty(t, list)

	status, body, _ = doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "x", "display_name": "X", "password": "password123"}, superToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	status, _, _ = doReq(t, app, "DELETE", "/api/users/1", nil, superToken)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "DELETE", "/api/canned-responses/1", nil, superToken)
	require.Equal(t, http.StatusNotFound, status)

	// ... while /api/admin still answers for the super-admin.
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, superToken)
	require.Equal(t, http.StatusOK, status)
}
