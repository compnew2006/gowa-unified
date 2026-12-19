package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// F-14 default-deny gate: the full Lite surface mounted in
// deliberately WRONG registration order — admin group first, then
// the authed group, public/webhook/auth last. Before F-14 this
// order silently broke routes (RequireSuperAdmin path-sniffing
// 404'd tenant routes registered after it; RequireAuth leaked
// onto public/webhook routes registered after the authed group).
// The declarative gate table must make order irrelevant.
func testGateApp(t *testing.T, st *store.Store) *fiber.App {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newHandlerFakeDevices(), gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	sendSvc := service.NewSendService(st, tenants, devices, gateways, inbox,
		&handlerFakeSender{nextID: "3EB0GATE"}, handlerFakeMessenger{}, handlerFakeChatter{},
		&handlerFakeHub{}, func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	groupsFake := newFakeGroupHandlerUsecase()

	app := fiber.New()
	api := app.Group("/api")
	// Wrong order on purpose: admin first...
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	// ...then every tenant route on the authed group...
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterGatewayRoutes(authed, gateways)
	handler.RegisterInboxRoutes(authed, inbox)
	handler.RegisterSendRoutes(authed, sendSvc)
	handler.RegisterBusinessHoursRoutes(authed, service.NewBusinessHoursService(st, devices, nil, nil))
	handler.RegisterScheduleRoutes(authed,
		service.NewScheduleService(st, devices, newHandlerFakeScheduleBackend(), &handlerFakeHub{}))
	handler.RegisterCannedRoutes(authed, service.NewCannedService(st))
	handler.RegisterUserRoutes(authed, service.NewUserService(st, tenants))
	handler.RegisterRoleRoutes(authed, service.NewRoleService(st))
	handler.RegisterAnalyticsRoutes(authed, service.NewAnalyticsService(st))
	handler.RegisterGroupRoutes(authed,
		service.NewGroupService(st, devices, groupsFake, groupsFake, testGroupDeviceCtx))
	handler.RegisterLifecycleRoutes(authed, lifecycle)
	handler.RegisterSettingsRoutes(authed, service.NewSettingsService(st, gateways, devices))
	handler.RegisterMiscRoutes(authed, service.NewMiscService(st, devices, nil, nil, nil, repo,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }))
	// ...and public/webhook/auth last, behind both leaked groups.
	handler.RegisterWebhookRoutes(api, service.NewEventIngest(st, tenants, &handlerFakeHub{}), gateways)
	handler.RegisterPublicRoutes(api, service.NewPublicService(st))
	handler.RegisterAuthRoutes(api, auth)
	return app
}

// TestGateTableCoversEveryRegisteredRoute: every route the full
// app registers has a declared gate, and every declared gate is
// registered (no stale table entries). A route added without a
// gate entry fails here (and panics at registration).
func TestGateTableCoversEveryRegisteredRoute(t *testing.T) {
	st := openTestStore(t)
	app := testGateApp(t, st)

	registered := map[string]bool{}
	for _, route := range app.GetRoutes(true) {
		if !strings.HasPrefix(route.Path, "/api") {
			continue
		}
		method := route.Method
		if method == http.MethodHead {
			method = http.MethodGet // Fiber serves HEAD from the GET route
		}
		path := strings.TrimSuffix(route.Path, "/")
		registered[method+" "+path] = true
		gate, ok := service.DeclaredGate(method, path)
		require.True(t, ok, "registered route %s %s has no declared gate", route.Method, path)
		require.NotEqual(t, service.GateUndeclared, gate.Kind,
			"route %s %s declares no gate kind", route.Method, path)
		if gate.Kind == service.GatePermission {
			require.NotEmpty(t, gate.Keys, "permission route %s %s declares no keys", route.Method, path)
		}
	}
	for _, gate := range service.RouteGateTable() {
		require.True(t, registered[gate.Method+" "+gate.Pattern],
			"declared gate %s %s is not registered (stale table entry)", gate.Method, gate.Pattern)
	}
}

// TestSuperAdminSweepDeniedOnTenantSurfaces: the platform
// super-admin is denied (403) on EVERY tenant/permission route —
// all content surfaces included (chats, messages, media, notes,
// schedules, groups, statuses, canned, ratings) — while its
// allowlist (GateSelf + GateSuperAdmin) still works, and public
// routes stay public despite the wrong registration order.
func TestSuperAdminSweepDeniedOnTenantSurfaces(t *testing.T) {
	st := openTestStore(t)
	app := testGateApp(t, st)
	mustTenantAdminHTTP(t, st, "Gate Co", "gate-admin", nil)
	superToken := setupSuperAdmin(t, app, "gate-passcode")

	paramValue := map[string]string{
		":deviceId": "dev-x", ":jid": "123456789@s.whatsapp.net",
		":id": "1", ":noteId": "1", ":messageId": "msg-1",
		":action": "pause", ":decision": "approve", ":phone": "966500000001",
	}
	swept := 0
	for _, gate := range service.RouteGateTable() {
		if gate.Kind != service.GateTenant && gate.Kind != service.GatePermission {
			continue
		}
		path := gate.Pattern
		for param, value := range paramValue {
			path = strings.ReplaceAll(path, param, value)
		}
		require.NotContains(t, path, ":", "unsubstituted param in %s", gate.Pattern)
		var body any
		if gate.Method != http.MethodGet {
			body = map[string]any{}
		}
		status, respBody, _ := doReq(t, app, gate.Method, path, body, superToken)
		require.Equal(t, http.StatusForbidden, status,
			"super-admin must be denied on %s %s, body: %v", gate.Method, gate.Pattern, respBody)
		require.Equal(t, "FORBIDDEN", respBody["code"],
			"denial body must not be overwritten by the handler on %s %s", gate.Method, gate.Pattern)
		swept++
	}
	require.Greater(t, swept, 100, "sweep must cover the tenant surface")

	// Allowlist: self-service + platform routes still answer.
	for _, path := range []string{"/api/auth/me", "/api/tenancy", "/api/admin/plans", "/api/admin/tenants"} {
		status, body, _ := doReq(t, app, "GET", path, nil, superToken)
		require.Equal(t, http.StatusOK, status, "allowlisted %s body: %v", path, body)
	}
	// Public routes stay public even registered after both groups.
	for _, path := range []string{"/api/auth/status", "/api/public/plans", "/api/public/trial"} {
		status, body, _ := doReq(t, app, "GET", path, nil, "")
		require.Equal(t, http.StatusOK, status, "public %s body: %v", path, body)
	}
	// Webhook: no session, signature check answers (not the
	// leaked RequireAuth 401 UNAUTHORIZED).
	status, body, _ := doReq(t, app, "POST", "/api/webhooks/gowa", map[string]any{}, "")
	require.NotEqual(t, "UNAUTHORIZED", body["code"],
		"webhook must reach its HMAC check, got %d %v", status, body)

	// Unknown routes: 404 with a session, 401 without (S8 kept).
	tenantToken := loginAs(t, app, "gate-admin", "password123")
	for _, token := range []string{tenantToken, superToken} {
		status, body, _ := doReq(t, app, "GET", "/api/nope", nil, token)
		require.Equal(t, http.StatusNotFound, status)
		require.Equal(t, "NOT_FOUND", body["code"])
	}
	status, _, _ = doReq(t, app, "GET", "/api/nope", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}
