package handler_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// Unknown-route honesty (S8): a tenant user on an unregistered /api
// path gets 404 NOT_FOUND, not the admin group's 403 "super-admin
// only" that masked the missing misc routes.
func TestUnknownAPIRouteIs404NotSuperAdmin403(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Tenant Co", "tenant-admin", nil)
	tenantToken := loginAs(t, app, "tenant-admin", "password123")
	superToken := setupSuperAdmin(t, app, "bootstrap-passcode")

	for _, path := range []string{
		"/api/misc/channels",                    // never a Lite route
		"/api/devices/dev-a/newsletters/follow", // unregistered subroute
		"/api/nope",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, tenantToken)
		require.Equal(t, http.StatusNotFound, status, path)
		require.Equal(t, "NOT_FOUND", body["code"], path)

		status, body, _ = doReq(t, app, "GET", path, nil, superToken)
		require.Equal(t, http.StatusNotFound, status, path)
		require.Equal(t, "NOT_FOUND", body["code"], path)
	}

	// Admin routes keep their semantics: tenant 403, super 200,
	// no session 401 (also on unknown paths).
	status, body, _ := doReq(t, app, "GET", "/api/admin/plans", nil, tenantToken)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "FORBIDDEN", body["code"])
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, superToken)
	require.Equal(t, http.StatusOK, status)
	status, _, _ = doReq(t, app, "GET", "/api/nope", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// The misc routes exist behind RequireAuth + misc:* permissions: the
// tenant admin (all tenant permissions) gets the SUCCESS envelope on
// statuses and an honest 404 for an unmapped device's newsletters —
// never 403 "super-admin only". An unwired embedded capability is
// 501 NOT_AVAILABLE.
func TestMiscRoutesRegistered(t *testing.T) {
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	misc := service.NewMiscService(st, devices, nil, nil, nil, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterMiscRoutes(authed, misc)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)

	mustTenantAdminHTTP(t, st, "Misc Co", "misc-admin", nil)
	token := loginAs(t, app, "misc-admin", "password123")

	status, body, _ := doReq(t, app, "GET", "/api/misc/statuses", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.NotNil(t, results["data"])
	require.NotNil(t, results["accounts"])
	require.NotNil(t, results["device_errors"])

	// dev-a exists in the fake manager but is not mapped to this
	// tenant: honest 404, not super-admin 403.
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/newsletters", nil, token)
	require.Equal(t, http.StatusNotFound, status, "%v", body)
	require.Equal(t, "NOT_FOUND", body["code"])

	status, _, _ = doReq(t, app, "GET", "/api/devices/dev-a/calls", nil, token)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/call/reject",
		map[string]any{"caller_jid": "3333333333@s.whatsapp.net", "call_id": "C1"}, token)
	require.Equal(t, http.StatusNotFound, status, "%v", body)

	// Validation before device resolution: missing ids → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/call/reject",
		map[string]any{}, token)
	require.Equal(t, http.StatusBadRequest, status, "%v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])

	// No session → 401.
	status, _, _ = doReq(t, app, "GET", "/api/misc/statuses", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// stubPrivacyUser is the embedded user usecase for the privacy route.
type stubPrivacyUser struct{}

func (stubPrivacyUser) MyListNewsletter(_ context.Context, _ pagination.Request) (domainUser.MyListNewsletterResponse, error) {
	return domainUser.MyListNewsletterResponse{}, nil
}

func (stubPrivacyUser) MyPrivacySetting(_ context.Context) (domainUser.MyPrivacySettingResponse, error) {
	return domainUser.MyPrivacySettingResponse{
		GroupAdd: "contacts", LastSeen: "contacts", Status: "all",
		Profile: "contacts", ReadReceipts: "all",
	}, nil
}

// Account privacy route: embedded device (connection_id omitted and
// explicit "") → 200 with the UI PrivacyResponse fields; missing
// accounts:read → 403; cross-tenant → 404; super-admin denied at the
// RequirePermission gate (R20, like every tenant route).
func TestAccountPrivacyRoute(t *testing.T) {
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	misc := service.NewMiscService(st, devices, nil, nil, stubPrivacyUser{}, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterMiscRoutes(authed, misc)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)

	mustTenantAdminHTTP(t, st, "Privacy Co", "privacy-admin", nil)
	token := loginAs(t, app, "privacy-admin", "password123")
	adminSU, err := st.GetSessionUser(context.Background(), token)
	require.NoError(t, err)
	require.NotNil(t, adminSU.TenantID)
	// dev-a (fake manager) is mapped to this tenant by its JID.
	require.NoError(t, st.MapDevice(context.Background(),
		"111111111111@s.whatsapp.net", *adminSU.TenantID, "Line A"))

	for _, path := range []string{
		"/api/devices/dev-a/user/privacy",
		"/api/devices/dev-a/user/privacy?connection_id=",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, token)
		require.Equal(t, http.StatusOK, status, "%s %v", path, body)
		require.Equal(t, "SUCCESS", body["code"])
		results, _ := body["results"].(map[string]any)
		require.Equal(t, "contacts", results["group_add"])
		require.Equal(t, "contacts", results["last_seen"])
		require.Equal(t, "all", results["status"])
		require.Equal(t, "contacts", results["profile"])
		require.Equal(t, "all", results["read_receipts"])
	}

	// Missing accounts:read → 403 at the gate.
	limited := mustLimitedToken(t, app, st, token, "No Accounts", "privacy-limited", []string{"notes:read"})
	status, body, _ := doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, limited)
	require.Equal(t, http.StatusForbidden, status, "%v", body)
	require.Equal(t, "FORBIDDEN", body["code"])

	// Cross-tenant admin → 404 NOT_FOUND, never 403.
	mustTenantAdminHTTP(t, st, "Privacy Other Co", "privacy-other", nil)
	other := loginAs(t, app, "privacy-other", "password123")
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, other)
	require.Equal(t, http.StatusNotFound, status, "%v", body)
	require.Equal(t, "NOT_FOUND", body["code"])

	// Super-admin: denied at the tenant gate (R20).
	superToken := setupSuperAdmin(t, app, "privacy-passcode")
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "%v", body)
	require.Equal(t, "FORBIDDEN", body["code"])

	// No session → 401.
	status, _, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}
