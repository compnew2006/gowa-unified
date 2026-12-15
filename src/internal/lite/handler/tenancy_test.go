package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// testApp mounts the full Lite /api group (see testAuthApp in
// auth_test.go — the same mount registerLiteAPI builds): auth routes,
// tenancy behind RequireAuth, /api/admin behind RequireAuth +
// RequireSuperAdmin.
func testApp(st *store.Store) *fiber.App {
	return testAuthApp(st)
}

// doJSONAs is doJSON with a Bearer session token (super-admin token
// from setupSuperAdmin for the /api/admin calls below).
func doJSONAs(t *testing.T, app *fiber.App, method, path string, body any, token string) (int, map[string]any) {
	t.Helper()
	status, decoded, _ := doReq(t, app, method, path, body, token)
	return status, decoded
}

func doJSON(t *testing.T, app *fiber.App, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var decoded map[string]any
	if len(raw) > 0 {
		require.NoError(t, json.Unmarshal(raw, &decoded), "body: %s", raw)
	}
	return resp.StatusCode, decoded
}

func TestAdminPlanWithOmittedLimitsIsUnlimited(t *testing.T) {
	st := openTestStore(t)
	app := testApp(st)
	ctx := context.Background()
	token := setupSuperAdmin(t, app, "test-passcode")

	// A plan created with only a name decodes every limit as 0 — and 0
	// means UNLIMITED (coordinator ruling, fix round 1, Finding 2), so
	// the plan must be usable, not silently dead.
	status, plan := doJSONAs(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Bare", "max_devices": 0, "max_users": 0, "storage_quota_bytes": 0, "disk_quota_bytes": 0, "duration_days": 0,
	}, token)
	require.Equal(t, http.StatusCreated, status)
	planID, _ := plan["id"].(string)
	require.NotEmpty(t, planID)
	require.Equal(t, float64(0), plan["max_devices"])
	require.Equal(t, float64(0), plan["max_users"])
	require.Equal(t, float64(0), plan["storage_quota_bytes"])

	status, tenant := doJSONAs(t, app, "POST", "/api/admin/tenants", map[string]any{
		"name": "Bare Co", "plan_id": planID,
	}, token)
	require.Equal(t, http.StatusCreated, status)
	tenantID, _ := tenant["id"].(string)

	tenants := service.NewTenantService(st)
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenantID, ""))
	require.NoError(t, tenants.CheckDeviceQuota(ctx, tenantID))
	require.NoError(t, tenants.CheckUserQuota(ctx, tenantID))
	require.NoError(t, tenants.CheckStorageQuota(ctx, tenantID, 1<<30))
}

func TestAdminPlanCRUD(t *testing.T) {
	app := testApp(openTestStore(t))
	token := setupSuperAdmin(t, app, "test-passcode")

	status, created := doJSONAs(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Starter", "max_devices": 2, "max_users": 5,
		"storage_quota_bytes": 1073741824, "disk_quota_bytes": 0, "duration_days": 365,
	}, token)
	require.Equal(t, http.StatusCreated, status)
	planID, _ := created["id"].(string)
	require.NotEmpty(t, planID)
	require.Equal(t, "Starter", created["name"])

	status, got := doJSONAs(t, app, "GET", "/api/admin/plans/"+planID, nil, token)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, float64(2), got["max_devices"])

	status, list := doJSONAs(t, app, "GET", "/api/admin/plans", nil, token)
	require.Equal(t, http.StatusOK, status)
	plans, _ := list["plans"].([]any)
	require.Len(t, plans, 1)

	// Unknown plan → 404 (never a 500, never another tenant's data).
	status, _ = doJSONAs(t, app, "GET", "/api/admin/plans/no-such-plan", nil, token)
	require.Equal(t, http.StatusNotFound, status)
}

func TestAdminTenantCRUDWithAdmin(t *testing.T) {
	st := openTestStore(t)
	app := testApp(st)
	token := setupSuperAdmin(t, app, "test-passcode")

	// A plan first, then a tenant + its admin in one call.
	status, plan := doJSONAs(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Pro", "max_devices": 5, "max_users": 10,
		"storage_quota_bytes": 5368709120, "disk_quota_bytes": 0, "duration_days": 365,
	}, token)
	require.Equal(t, http.StatusCreated, status)
	planID, _ := plan["id"].(string)

	status, tenant := doJSONAs(t, app, "POST", "/api/admin/tenants", map[string]any{
		"name": "Acme", "plan_id": planID,
		"admin_username": "acme-admin", "admin_password": "admin-password",
		"admin_display_name": "Acme Admin",
	}, token)
	require.Equal(t, http.StatusCreated, status)
	tenantObj, _ := tenant["tenant"].(map[string]any)
	tenantID, _ := tenantObj["id"].(string)
	require.NotEmpty(t, tenantID)
	adminObj, _ := tenant["admin"].(map[string]any)
	require.Equal(t, "acme-admin", adminObj["username"])

	// The tenant admin exists in the store, scoped to the new tenant.
	admin, err := st.GetUserByUsername(context.Background(), "acme-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.Equal(t, tenantID, *admin.TenantID)

	// Assign a different plan + extend expiry through the admin routes.
	status, plan2 := doJSONAs(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Enterprise", "max_devices": 50, "max_users": 100,
		"storage_quota_bytes": 107374182400, "disk_quota_bytes": 0, "duration_days": 730,
	}, token)
	require.Equal(t, http.StatusCreated, status)
	plan2ID, _ := plan2["id"].(string)

	status, updated := doJSONAs(t, app, "PUT", "/api/admin/tenants/"+tenantID+"/plan",
		map[string]any{"plan_id": plan2ID}, token)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, plan2ID, updated["plan_id"])

	status, updated = doJSONAs(t, app, "PUT", "/api/admin/tenants/"+tenantID+"/expiry",
		map[string]any{"expires_at": "2027-12-31T00:00:00Z"}, token)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "2027-12-31T00:00:00Z", updated["expires_at"])

	// Unknown tenant → 404.
	status, _ = doJSONAs(t, app, "GET", "/api/admin/tenants/no-such-tenant", nil, token)
	require.Equal(t, http.StatusNotFound, status)
}

func TestTenancyRouteRequiresTenant(t *testing.T) {
	app := testApp(openTestStore(t))

	// No session at all → 401 (RequireAuth runs before RequireTenant).
	req := httptest.NewRequest("GET", "/api/tenancy", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	_ = resp.Body.Close()
}
