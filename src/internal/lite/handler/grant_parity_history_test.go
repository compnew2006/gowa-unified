package handler_test

// Grant parity for the chat-history request over HTTP.
//
// Oracle: Gowa-Lite (tmp/Gowa-Lite @ 3226c39)
//   server/routes/inbox-messages.ts:107-112 — the history route is
//   behind requireDeviceParamAccess, so an ungranted in-tenant device
//   answers 403 DEVICE_FORBIDDEN with Lite's exact Arabic message.
//
// The service asserts the grant (service/send.go, RequestHistory); this
// test locks the HTTP contract: the code, the exact Arabic copy, that
// the gateway is never reached, that the granted device still works,
// that an empty grant stays unrestricted, and that cross-tenant stays
// 404 (tenancy resolves before the grant).

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
	"testing"
	"time"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// countingChatter records the history gateway calls, so a refused
// request can be proven to never reach the gateway.
type countingChatter struct {
	mu    sync.Mutex
	calls int
}

func (c *countingChatter) RequestChatHistory(_ context.Context, req domainChat.RequestChatHistoryRequest) (domainChat.RequestChatHistoryResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return domainChat.RequestChatHistoryResponse{
		Status: "ok", ChatJID: req.ChatJID, RequestedCount: req.Count,
	}, nil
}

func TestHistoryGrantParityHTTP(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	db, err := sql.Open(sqlite.DriverName, ":memory:")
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
	now := time.Now().UTC()
	for _, seed := range []struct{ dev, jid string }{{devA, chatA}, {devB, chatB}} {
		require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: seed.dev, JID: seed.jid, Name: "Chat",
			LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
		}))
	}

	fake := newHandlerFakeDevices()
	for _, slot := range []struct{ id, jid, phone string }{
		{"main-a", devA, "1111111111"}, {"main-b3", devB, "1212121212"},
	} {
		dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: slot.id})
		require.NoError(t, err)
		fake.setLoggedIn(dev.ID, slot.jid, slot.phone)
	}

	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	chatter := &countingChatter{}
	sendSvc := service.NewSendService(st, tenants, devices, gateways, inbox,
		&handlerFakeSender{}, handlerFakeMessenger{}, chatter, &handlerFakeHub{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	// The real policy enforcer, as cmd/rest.go wires it.
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	sendSvc.SetPolicyEnforcer(lifecycle.EnforceSendPolicy)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterSendRoutes(authed, sendSvc)

	tokenA := mustTenantAdmin(t, app, st, 0, "grant-hist-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "grant-hist-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, devA, tenantA, "Line A"))
	require.NoError(t, st.MapDevice(ctx, devB, tenantA, "Line B"))

	restricted := mustLimitedToken(t, app, st, tokenA, "Grant History", "grant-hist",
		[]string{"chats:read", "chats:write"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: devA})

	// Ungranted in-tenant device: 403 DEVICE_FORBIDDEN with Lite's
	// Arabic message, and the gateway is never reached.
	status, body, _ := doReq(t, app, "POST", "/api/unified/chats/"+devB+"/"+chatB+"/history",
		map[string]any{"count": 10}, restricted)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "DEVICE_FORBIDDEN", body["code"])
	require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", body["message"])
	require.Equal(t, 0, chatter.calls, "the history gateway must not be called")

	// Granted device: works.
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devA+"/"+chatA+"/history",
		map[string]any{"count": 10}, restricted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, 1, chatter.calls)

	// Empty grant = unrestricted (the tenant admin).
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devB+"/"+chatB+"/history",
		map[string]any{"count": 10}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, 2, chatter.calls)

	// Cross-tenant stays 404 NOT_FOUND, never 403.
	restrictTokenToDevices(t, st, tokenB,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: devA})
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devA+"/"+chatA+"/history",
		map[string]any{"count": 10}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
}
