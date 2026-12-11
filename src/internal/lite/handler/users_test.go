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
)

// PR9 (RBAC) user-route tests: the brief's Step-1 cases (agent POST
// /api/users → 403, admin → 201, cross-tenant → 404, max_users quota)
// plus the full user CRUD over HTTP.

// testUsersApp mirrors the registerLiteAPI mount for the user + role
// routes: auth public, users/roles behind RequireAuth on the shared
// authed group, with RequirePermission per the inventory.
func testUsersApp(st *store.Store) *fiber.App {
	tenants := service.NewTenantService(st)
	auth := service.NewAuthService(st, tenants)
	users := service.NewUserService(st, tenants)
	roles := service.NewRoleService(st)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterUserRoutes(authed, users)
	handler.RegisterRoleRoutes(authed, roles)
	return app
}

// mustAgentToken creates an agent user in the admin's tenant via the
// API and returns a login token for it.
func mustAgentToken(t *testing.T, app *fiber.App, adminToken, username string) string {
	t.Helper()
	status, body, _ := doReq(t, app, "POST", "/api/users",
		map[string]any{"username": username, "display_name": username, "password": "password123", "role": "agent"}, adminToken)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	return loginAs(t, app, username, "password123")
}

// mustManagerToken creates a manager-role user via the API (role by
// id — Lite's role enum only allows admin/agent) and returns its token.
func mustManagerToken(t *testing.T, app *fiber.App, adminToken, username string) string {
	t.Helper()
	status, body, _ := doReq(t, app, "GET", "/api/roles", nil, adminToken)
	require.Equal(t, http.StatusOK, status, "roles body: %v", body)
	list, _ := body["results"].([]any)
	var managerID float64
	for _, raw := range list {
		row, _ := raw.(map[string]any)
		if row["slug"] == "manager" {
			managerID, _ = row["id"].(float64)
		}
	}
	require.NotZero(t, managerID)
	status, body, _ = doReq(t, app, "POST", "/api/users",
		map[string]any{"username": username, "display_name": username, "password": "password123", "role_id": managerID}, adminToken)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	return loginAs(t, app, username, "password123")
}

func TestUserRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testUsersApp(st)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/users"},
		{"POST", "/api/users"},
		{"PATCH", "/api/users/1"},
		{"DELETE", "/api/users/1"},
		{"GET", "/api/permissions"},
		{"GET", "/api/roles"},
		{"POST", "/api/roles"},
		{"PATCH", "/api/roles/1"},
		{"DELETE", "/api/roles/1"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestUserRoutesCRUD(t *testing.T) {
	st := openTestStore(t)
	app := testUsersApp(st)
	mustTenantAdminHTTP(t, st, "Users HTTP Co", "users-http-admin", nil)
	adminToken := loginAs(t, app, "users-http-admin", "password123")
	agentToken := mustAgentToken(t, app, adminToken, "users-http-agent")

	// Brief Step 1: agent without users:write POSTs /api/users → 403.
	status, body, _ := doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "nope", "display_name": "Nope", "password": "password123"}, agentToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "FORBIDDEN", body["code"])

	// ... admin → 201, Lite envelope, PublicUser shape.
	status, body, _ = doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "created-one", "display_name": "Created One", "password": "password123", "role": "agent"}, adminToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "created-one", results["username"])
	require.Equal(t, "agent", results["role_slug"])
	require.Equal(t, []any{}, results["allowed_device_ids"])
	require.NotContains(t, results, "password_hash")
	id, _ := results["id"].(float64)
	require.NotZero(t, id)
	path := "/api/users/" + itoaID(id)

	// Agent lists users → 403 (no users:read); admin lists → 200.
	status, _, _ = doReq(t, app, "GET", "/api/users", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status)
	status, body, _ = doReq(t, app, "GET", "/api/users", nil, adminToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	list, _ := body["results"].([]any)
	require.Len(t, list, 3) // admin + agent + created-one

	// Update → 200, display name changed.
	status, body, _ = doReq(t, app, "PATCH", path,
		map[string]any{"display_name": "Renamed One"}, adminToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "Renamed One", results["display_name"])

	// Unknown id → 404; bad id → 400.
	status, _, _ = doReq(t, app, "PATCH", "/api/users/999999",
		map[string]any{"display_name": "Ghost"}, adminToken)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "PATCH", "/api/users/abc",
		map[string]any{"display_name": "Ghost"}, adminToken)
	require.Equal(t, http.StatusBadRequest, status)

	// Delete → 200; the user is gone afterwards.
	status, body, _ = doReq(t, app, "DELETE", path, nil, adminToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "GET", "/api/users", nil, adminToken)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].([]any)
	require.Len(t, list, 2)

	// Deleting again → 404; deleting yourself → 400.
	status, _, _ = doReq(t, app, "DELETE", path, nil, adminToken)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "GET", "/api/auth/me", nil, adminToken)
	require.Equal(t, http.StatusOK, status)
	me, _ := body["results"].(map[string]any)
	adminID, _ := me["id"].(float64)
	status, body, _ = doReq(t, app, "DELETE", "/api/users/"+itoaID(adminID), nil, adminToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "CANNOT_DELETE_SELF", body["code"])
}

func TestUserRoutesCrossTenantAndQuota(t *testing.T) {
	st := openTestStore(t)
	app := testUsersApp(st)
	mustTenantAdminHTTP(t, st, "Users A HTTP", "users-a-admin", nil)
	mustTenantAdminHTTP(t, st, "Users B HTTP", "users-b-admin", nil)
	tokenA := loginAs(t, app, "users-a-admin", "password123")
	tokenB := loginAs(t, app, "users-b-admin", "password123")

	// Tenant B creates a user; tenant A's admin cannot see or touch it.
	status, body, _ := doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "b-only", "display_name": "B Only", "password": "password123"}, tokenB)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	id, _ := results["id"].(float64)
	path := "/api/users/" + itoaID(id)

	status, body, _ = doReq(t, app, "GET", "/api/users", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].([]any)
	require.Len(t, list, 1, "tenant A sees only its own admin")

	// Brief Step 1: tenant A's admin PATCHes tenant B's user → 404.
	status, _, _ = doReq(t, app, "PATCH", path,
		map[string]any{"display_name": "Hijack"}, tokenA)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "DELETE", path, nil, tokenA)
	require.Equal(t, http.StatusNotFound, status)

	// B's user survives A's attempts.
	status, body, _ = doReq(t, app, "GET", "/api/users", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].([]any)
	require.Len(t, list, 2)

	// Quota: a tenant whose plan allows max_users=1 (just its admin)
	// refuses a second user with QUOTA_EXCEEDED.
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	plan, err := plans.CreatePlan(context.Background(), &store.Plan{Name: "plan-quota-http", MaxUsers: 1})
	require.NoError(t, err)
	_, _, err = tenants.CreateTenantWithAdmin(context.Background(), "Quota HTTP Co", plan.ID, nil, "quota-http-admin", "password123", "Quota")
	require.NoError(t, err)
	quotaToken := loginAs(t, app, "quota-http-admin", "password123")
	status, body, _ = doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "over-quota", "display_name": "Over", "password": "password123"}, quotaToken)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "QUOTA_EXCEEDED", body["code"])
}
