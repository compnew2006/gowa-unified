// PR13 handler tests: HTTP-level auth + tenancy + error codes on the
// business-hours routes.
package handler_test

import (
	"context"
	"net/http"
	"testing"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func testBusinessHoursApp(t *testing.T, st *store.Store, fake *handlerFakeDevices) *fiber.App {
	t.Helper()
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	businessHours := service.NewBusinessHoursService(st, devices, nil, nil)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterBusinessHoursRoutes(authed, businessHours)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func TestBusinessHoursRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testBusinessHoursApp(t, st, newHandlerFakeDevices())
	path := "/api/accounts/" + hLifeDevA + "/business-hours"
	for _, tc := range []struct{ method string }{{"GET"}, {"PUT"}} {
		status, _, _ := doReq(t, app, tc.method, path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, path)
	}
}

func TestBusinessHoursHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testBusinessHoursApp(t, st, fake)
	tokenA := mustTenantAdmin(t, app, st, 0, "bh-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "bh-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))
	path := "/api/accounts/" + hLifeDevA + "/business-hours"

	// GET defaults: disabled, Riyadh offset, library windows.
	status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])
	require.Equal(t, float64(180), results["utc_offset_min"])
	windows, _ := results["windows"].([]any)
	require.Len(t, windows, 3)

	// PUT round-trip, Lite's Arabic success message.
	status, body, _ = doReq(t, app, "PUT", path, map[string]any{
		"enabled": true, "utc_offset_min": 180,
		"away_messages": []string{"Away, back {open_time}"},
		"min_delay_min": 2, "max_delay_min": 5,
		"windows": []map[string]any{
			{"days": []int{1}, "start_time": "08:00", "end_time": "15:00"},
		},
	}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "تم حفظ إعدادات ساعات العمل والرد التلقائي", body["message"])
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	windows, _ = results["windows"].([]any)
	require.Len(t, windows, 1)

	// GET reads the saved row back.
	status, body, _ = doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])

	// PUT with an invalid body → 400 VALIDATION_ERROR.
	status, body, _ = doReq(t, app, "PUT", path, map[string]any{
		"enabled": true, "utc_offset_min": 900,
		"away_messages": []string{"x"},
		"min_delay_min": 0, "max_delay_min": 5,
		"windows": []any{},
	}, tokenA)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])

	// Cross-tenant: tenant B reads tenant A's device → 404, never 403.
	status, body, _ = doReq(t, app, "GET", path, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	status, body, _ = doReq(t, app, "PUT", path, map[string]any{
		"enabled": true, "utc_offset_min": 180,
		"away_messages": []string{"x"},
		"min_delay_min": 0, "max_delay_min": 5,
		"windows": []any{},
	}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
}
