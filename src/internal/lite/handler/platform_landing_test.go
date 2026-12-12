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

// PR24 (spec D23 R-L4): the first-run landing contract the Lite UI
// relies on. Setup creates the platform super-admin and returns it
// platform-scoped (tenant_id null — the signal the UI branches on);
// that session can reach the /api/admin surface it is landed on
// (tenants/plans CRUD); R20 stands — the same session is still
// denied at tenant gates (analytics 403); and a tenant admin created
// through /api/admin logs in tenant-scoped (tenant_id set) with its
// own dashboard numbers loading, while /api/admin stays closed to it.

// testPlatformLandingApp mirrors the registerLiteAPI mount for the
// routes this contract touches: auth public, analytics behind
// RequireAuth (its handlers carry the RequirePermission gate),
// /api/admin behind RequireAuth + RequireSuperAdmin, last.
func testPlatformLandingApp(st *store.Store) *fiber.App {
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	analytics := service.NewAnalyticsService(st)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterAnalyticsRoutes(authed, analytics)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func TestPlatformLandingContract(t *testing.T) {
	st := openTestStore(t)
	app := testPlatformLandingApp(st)
	t.Setenv("ADMIN_PASSCODE", "landing-passcode")

	// Setup (empty DB, passcode set): the created user is
	// platform-scoped — tenant_id present and null.
	status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": "landing-passcode", "username": "root",
		"password": "password123", "display_name": "Root",
	}, "")
	require.Equal(t, http.StatusCreated, status, "setup body: %v", body)
	results, _ := body["results"].(map[string]any)
	rootToken, _ := results["token"].(string)
	require.NotEmpty(t, rootToken)
	rootUser, _ := results["user"].(map[string]any)
	tenantID, present := rootUser["tenant_id"]
	require.True(t, present, "setup user must carry tenant_id: %v", rootUser)
	require.Nil(t, tenantID, "super-admin is platform-scoped (tenant_id null)")

	// The landing target works: /api/admin tenants/plans reachable
	// with the Setup session, raw (non-enveloped) shapes the UI reads.
	status, body, _ = doReq(t, app, "GET", "/api/admin/plans", nil, rootToken)
	require.Equal(t, http.StatusOK, status, "plans body: %v", body)
	require.Equal(t, []any{}, body["plans"])
	status, body, _ = doReq(t, app, "GET", "/api/admin/tenants", nil, rootToken)
	require.Equal(t, http.StatusOK, status, "tenants body: %v", body)
	require.Equal(t, []any{}, body["tenants"])

	// Create a plan (both quotas round-trip distinctly) and a tenant
	// with its first admin through the same surface.
	status, body, _ = doReq(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Starter", "max_devices": 2, "max_users": 5,
		"storage_quota_bytes": 111, "disk_quota_bytes": 222, "duration_days": 30,
	}, rootToken)
	require.Equal(t, http.StatusCreated, status, "create plan body: %v", body)
	planID, _ := body["id"].(string)
	require.NotEmpty(t, planID)
	require.Equal(t, float64(111), body["storage_quota_bytes"])
	require.Equal(t, float64(222), body["disk_quota_bytes"])

	status, body, _ = doReq(t, app, "POST", "/api/admin/tenants", map[string]any{
		"name": "Landing Co", "plan_id": planID,
		"admin_username": "landing-admin", "admin_password": "password123",
		"admin_display_name": "Landing Admin",
	}, rootToken)
	require.Equal(t, http.StatusCreated, status, "create tenant body: %v", body)
	tenant, _ := body["tenant"].(map[string]any)
	require.Equal(t, planID, tenant["plan_id"])

	// R20 unchanged: the super-admin is still denied at the tenant
	// analytics gate — the fix is the landing, not the gate.
	for _, path := range []string{"/api/analytics/overview", "/api/analytics/agents"} {
		status, _, _ = doReq(t, app, "GET", path, nil, rootToken)
		require.Equal(t, http.StatusForbidden, status, path)
	}

	// Login as the super-admin returns the same platform scope (the
	// UI branches the login redirect on it too), and /api/auth/status
	// carries it for refresh/direct-link boots.
	status, body, _ = doReq(t, app, "POST", "/api/auth/login", map[string]any{
		"username": "root", "password": "password123",
	}, "")
	require.Equal(t, http.StatusOK, status, "root login body: %v", body)
	results, _ = body["results"].(map[string]any)
	rootUser, _ = results["user"].(map[string]any)
	require.Nil(t, rootUser["tenant_id"])

	status, body, _ = doReq(t, app, "GET", "/api/auth/status", nil, rootToken)
	require.Equal(t, http.StatusOK, status, "status body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["authenticated"])
	rootUser, _ = results["user"].(map[string]any)
	require.Nil(t, rootUser["tenant_id"])

	// The tenant admin is tenant-scoped, its dashboard numbers load,
	// and the platform surface stays closed to it.
	status, body, _ = doReq(t, app, "POST", "/api/auth/login", map[string]any{
		"username": "landing-admin", "password": "password123",
	}, "")
	require.Equal(t, http.StatusOK, status, "tenant login body: %v", body)
	results, _ = body["results"].(map[string]any)
	tenantToken, _ := results["token"].(string)
	require.NotEmpty(t, tenantToken)
	tenantUser, _ := results["user"].(map[string]any)
	require.NotNil(t, tenantUser["tenant_id"], "tenant admin carries its tenant_id")

	status, body, _ = doReq(t, app, "GET", "/api/analytics/overview", nil, tenantToken)
	require.Equal(t, http.StatusOK, status, "tenant overview body: %v", body)
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, tenantToken)
	require.Equal(t, http.StatusForbidden, status, "tenant admin must not reach /api/admin")
	status, _, _ = doReq(t, app, "GET", "/api/admin/tenants", nil, "")
	require.Equal(t, http.StatusUnauthorized, status, "anonymous must not reach /api/admin")
}
