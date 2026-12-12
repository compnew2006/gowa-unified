// PR15 handler tests: HTTP-level auth + tenancy + error codes on
// the settings routes (GOWA settings, inbox policy, close ratings,
// call auto-reject).
package handler_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func testSettingsApp(t *testing.T, st *store.Store, fake *handlerFakeDevices) *fiber.App {
	t.Helper()
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	settings := service.NewSettingsService(st, gateways, devices)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterSettingsRoutes(authed, settings)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func TestSettingsRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testSettingsApp(t, st, newHandlerFakeDevices())
	dev := url.PathEscape(hLifeDevA)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/settings/gowa"},
		{"PUT", "/api/settings/gowa"},
		{"POST", "/api/settings/gowa/test"},
		{"GET", "/api/settings/inbox-policy"},
		{"PUT", "/api/settings/inbox-policy"},
		{"GET", "/api/devices/" + dev + "/close-ratings"},
		{"PUT", "/api/devices/" + dev + "/close-ratings"},
		{"GET", "/api/devices/" + dev + "/call/auto-reject"},
		{"PUT", "/api/devices/" + dev + "/call/auto-reject"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestSettingsGowaHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	app := testSettingsApp(t, st, newHandlerFakeDevices())
	token := mustTenantAdmin(t, app, st, 0, "set-gowa")

	status, body, _ := doReq(t, app, "GET", "/api/settings/gowa", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "", results["gowa_url"])
	require.Equal(t, false, results["has_password"])

	status, body, _ = doReq(t, app, "PUT", "/api/settings/gowa", map[string]any{
		"gowa_url": "http://127.0.0.1:3000", "gowa_username": "admin", "gowa_password": "s3cret",
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "تم حفظ إعدادات خادم gowa", body["message"])
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "http://127.0.0.1:3000", results["gowa_url"])
	require.Equal(t, true, results["has_password"])

	// The test endpoint probes (PR4 probe, no second prober): an
	// unreachable URL reports ok:false with HTTP 200.
	status, body, _ = doReq(t, app, "POST", "/api/settings/gowa/test", map[string]any{
		"gowa_url": "http://127.0.0.1:9",
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, false, results["ok"])
}

func TestSettingsInboxPolicyHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	app := testSettingsApp(t, st, newHandlerFakeDevices())
	token := mustTenantAdmin(t, app, st, 0, "set-pol")

	status, body, _ := doReq(t, app, "GET", "/api/settings/inbox-policy", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "auto_claim", results["unassigned_reply_policy"])
	require.Equal(t, "block", results["closed_reply_policy"])

	status, body, _ = doReq(t, app, "PUT", "/api/settings/inbox-policy", map[string]any{
		"unassigned_reply_policy": "require_claim",
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "require_claim", results["unassigned_reply_policy"])
	require.Equal(t, "block", results["closed_reply_policy"])

	status, body, _ = doReq(t, app, "PUT", "/api/settings/inbox-policy", map[string]any{
		"closed_reply_policy": "bogus",
	}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])
}

func TestSettingsDeviceRoutesHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testSettingsApp(t, st, fake)
	tokenA := mustTenantAdmin(t, app, st, 0, "set-dev-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "set-dev-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))

	ratingsPath := "/api/devices/" + hLifeDevA + "/close-ratings"
	status, body, _ := doReq(t, app, "GET", ratingsPath, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])

	status, body, _ = doReq(t, app, "PUT", ratingsPath, map[string]any{
		"enabled": true, "prompt_message": "قيّم خدمتنا",
	}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, "قيّم خدمتنا", results["prompt_message"])

	// Cross-tenant: tenant B reads tenant A's device → 404, never 403.
	status, body, _ = doReq(t, app, "GET", ratingsPath, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	status, body, _ = doReq(t, app, "PUT", ratingsPath, map[string]any{"enabled": true}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	rejectPath := "/api/devices/" + hLifeDevA + "/call/auto-reject"
	status, body, _ = doReq(t, app, "GET", rejectPath, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])

	status, body, _ = doReq(t, app, "PUT", rejectPath, map[string]any{
		"enabled": true, "reply_message": "لا نستقبل مكالمات",
	}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "تم حفظ إعدادات الرفض التلقائي للمكالمات", body["message"])
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, "لا نستقبل مكالمات", results["reply_message"])

	status, body, _ = doReq(t, app, "GET", rejectPath, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
}
