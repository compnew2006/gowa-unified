package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// Grant parity PR-B over HTTP: send, schedule create/list/cancel
// and lifecycle close on an ungranted in-tenant account return 403
// DEVICE_FORBIDDEN with Lite's Arabic message; granted and
// empty-grant calls succeed; cross-tenant stays 404. Wiring mirrors
// cmd/rest.go (real LifecycleService policy enforcer).
func TestGrantParitySendHTTP(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	const (
		devA  = "1111111111@s.whatsapp.net"
		devB  = "1212121212@s.whatsapp.net"
		chatA = "3333333333@s.whatsapp.net"
		chatB = "8888888888@s.whatsapp.net"
	)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, seed := range []struct{ dev, jid string }{{devA, chatA}, {devB, chatB}} {
		require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: seed.dev, JID: seed.jid, Name: "Chat",
			LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
		}))
	}
	fake := newHandlerFakeDevices()
	for _, slot := range []struct{ id, jid, phone string }{
		{"main-a", devA, "1111111111"}, {"main-b2", devB, "1212121212"},
	} {
		dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: slot.id})
		require.NoError(t, err)
		fake.setLoggedIn(dev.ID, slot.jid, slot.phone)
	}

	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	sender := &handlerFakeSender{nextID: "3EB0GRANT"}
	sendSvc := service.NewSendService(st, tenants, devices, gateways, inbox,
		sender, handlerFakeMessenger{}, handlerFakeChatter{}, &handlerFakeHub{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	sendSvc.SetPolicyEnforcer(lifecycle.EnforceSendPolicy)
	schedules := service.NewScheduleService(st, devices, newHandlerFakeScheduleBackend(), &handlerFakeHub{})
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterSendRoutes(authed, sendSvc)
	handler.RegisterLifecycleRoutes(authed, lifecycle)
	handler.RegisterScheduleRoutes(authed, schedules)

	tokenA := mustTenantAdmin(t, app, st, 0, "grant-send-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "grant-send-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, devA, tenantA, "Line A"))
	require.NoError(t, st.MapDevice(ctx, devB, tenantA, "Line B2"))

	restricted := mustLimitedToken(t, app, st, tokenA, "Grant Send", "grant-send",
		[]string{"chats:read", "chats:write", "chats:close", "chats:assign",
			"schedules:read", "schedules:write", "schedules:manage"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: devA})

	forbidden := func(method, path string, body any, label string) {
		t.Helper()
		status, respBody, _ := doReq(t, app, method, path, body, restricted)
		require.Equal(t, http.StatusForbidden, status, "%s body: %v", label, respBody)
		require.Equal(t, "DEVICE_FORBIDDEN", respBody["code"], label)
		require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", respBody["message"], label)
	}

	// Send + close + schedules on ungranted acct B.
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/send",
		map[string]any{"message": "hi", "idempotency_key": "http-grant-1"}, "send B")
	require.Equal(t, 0, sender.textCalls, "gateway untouched for restricted send")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/close", map[string]any{}, "close B")
	forbidden("GET", "/api/devices/"+devB+"/schedules", nil, "schedule list B")
	forbidden("POST", "/api/devices/"+devB+"/schedules", map[string]any{
		"phone": "628123456789", "message": "later",
		"scheduled_at": now.Add(2 * time.Hour).Format(time.RFC3339), "timezone": "UTC",
	}, "schedule create B")
	forbidden("POST", "/api/devices/"+devB+"/schedules/sch-1/cancel", nil, "schedule cancel B")

	// Granted acct A works.
	status, body, _ := doReq(t, app, "POST", "/api/unified/chats/"+devA+"/"+chatA+"/send",
		map[string]any{"message": "hi A", "idempotency_key": "http-grant-2"}, restricted)
	require.Equal(t, http.StatusOK, status, "send A body: %v", body)
	require.Equal(t, 1, sender.textCalls)
	status, body, _ = doReq(t, app, "GET", "/api/devices/"+devA+"/schedules", nil, restricted)
	require.Equal(t, http.StatusOK, status, "schedule list A body: %v", body)

	// Empty grant = unrestricted (tenant admin on acct B).
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devB+"/"+chatB+"/send",
		map[string]any{"message": "hi B admin", "idempotency_key": "http-grant-3"}, tokenA)
	require.Equal(t, http.StatusOK, status, "admin send B body: %v", body)

	// Cross-tenant stays 404 NOT_FOUND, never 403.
	restrictTokenToDevices(t, st, tokenB,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "1313131313@s.whatsapp.net"})
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devB+"/"+chatB+"/send",
		map[string]any{"message": "hi", "idempotency_key": "http-grant-4"}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "cross-tenant body: %v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
}
