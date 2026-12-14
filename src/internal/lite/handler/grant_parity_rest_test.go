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

// Grant parity PR-C over HTTP: device manage, newsletters,
// statuses/calls, notes/media/lists/business-hours on an
// ungranted in-tenant account return 403 DEVICE_FORBIDDEN with
// Lite's Arabic message; granted and empty-grant calls succeed;
// cross-tenant stays 404; list surfaces filter to the grant.
func TestGrantParityRestHTTP(t *testing.T) {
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
		require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
			ID: "img-" + seed.dev[:4], ChatJID: seed.jid, DeviceID: seed.dev,
			Sender: seed.jid, Content: "photo", MediaType: "image",
			Timestamp: now, CreatedAt: now, UpdatedAt: now,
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
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	misc := service.NewMiscService(st, devices, nil, nil, nil, repo,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	businessHours := service.NewBusinessHoursService(st, devices, nil, nil)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterInboxRoutes(authed, inbox)
	handler.RegisterLifecycleRoutes(authed, lifecycle)
	handler.RegisterMiscRoutes(authed, misc)
	handler.RegisterBusinessHoursRoutes(authed, businessHours)

	tokenA := mustTenantAdmin(t, app, st, 0, "grant-rest-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "grant-rest-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, devA, tenantA, "Line A"))
	require.NoError(t, st.MapDevice(ctx, devB, tenantA, "Line B2"))

	restricted := mustLimitedToken(t, app, st, tokenA, "Grant Rest", "grant-rest",
		[]string{"accounts:read", "accounts:write", "chats:read",
			"notes:read", "notes:write", "notes:delete",
			"misc:status.read", "misc:channels.manage", "misc:calls.reject"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: devA})

	forbidden := func(method, path string, body any, label string) {
		t.Helper()
		status, respBody, _ := doReq(t, app, method, path, body, restricted)
		require.Equal(t, http.StatusForbidden, status, "%s body: %v", label, respBody)
		require.Equal(t, "DEVICE_FORBIDDEN", respBody["code"], label)
		require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", respBody["message"], label)
	}
	ok := func(method, path string, body any, token, label string) map[string]any {
		t.Helper()
		status, respBody, _ := doReq(t, app, method, path, body, token)
		require.Equal(t, http.StatusOK, status, "%s body: %v", label, respBody)
		return respBody
	}

	// Device manage on ungranted acct B.
	forbidden("GET", "/api/devices/"+devB+"/status", nil, "device status B")
	forbidden("PATCH", "/api/devices/"+devB+"/alias", map[string]any{"alias": "Hacked"}, "alias B")
	forbidden("GET", "/api/devices/"+devB+"/login", nil, "login QR B")
	forbidden("POST", "/api/devices/"+devB+"/login/code", map[string]any{"phone": "1212121212"}, "login code B")
	forbidden("POST", "/api/devices/"+devB+"/logout", nil, "logout B")
	forbidden("POST", "/api/devices/"+devB+"/reconnect", nil, "reconnect B")
	forbidden("DELETE", "/api/devices/"+devB, nil, "delete B")
	forbidden("POST", "/api/devices", map[string]any{"device_id": "new-line"}, "create restricted")
	// Newsletters / calls / statuses selection.
	forbidden("GET", "/api/devices/"+devB+"/newsletters", nil, "newsletters B")
	forbidden("GET", "/api/devices/"+devB+"/newsletters/directory", nil, "newsletter directory B")
	forbidden("GET", "/api/devices/"+devB+"/calls", nil, "calls B")
	forbidden("POST", "/api/devices/"+devB+"/call/reject",
		map[string]any{"caller_jid": chatB, "call_id": "C1"}, "reject B")
	forbidden("GET", "/api/misc/statuses?deviceIds="+devB, nil, "statuses select B")
	// Notes / media / lists / business-hours.
	forbidden("GET", "/api/unified/chats/"+devB+"/"+chatB+"/notes", nil, "notes list B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/notes",
		map[string]any{"content": "secret"}, "note create B")
	forbidden("GET", "/api/unified/media/download?deviceId="+devB+"&messageId=img-1212&phone="+chatB,
		nil, "media download B")
	forbidden("PUT", "/api/unified/chats/"+devB+"/"+chatB+"/lists",
		map[string]any{"list_ids": []int64{}}, "list membership B")
	forbidden("GET", "/api/accounts/"+devB+"/business-hours", nil, "business-hours get B")
	forbidden("PUT", "/api/accounts/"+devB+"/business-hours", map[string]any{
		"enabled": true, "utc_offset_min": 180,
		"away_messages": []string{"Away"}, "min_delay_min": 2, "max_delay_min": 5,
		"windows": []map[string]any{{"days": []int{1}, "start_time": "08:00", "end_time": "15:00"}},
	}, "business-hours put B")

	// List surfaces filter to the grant.
	body := ok("GET", "/api/devices", nil, restricted, "devices list restricted")
	results, _ := body["results"].([]any)
	require.Len(t, results, 1, "only granted device listed: %v", body)
	body = ok("GET", "/api/unified/accounts", nil, restricted, "accounts restricted")
	results, _ = body["results"].([]any)
	require.Len(t, results, 1)
	body = ok("GET", "/api/misc/statuses", nil, restricted, "statuses restricted")
	resMap, _ := body["results"].(map[string]any)
	accounts, _ := resMap["accounts"].([]any)
	require.Len(t, accounts, 1, "status accounts filtered: %v", body)

	// Granted acct A works.
	ok("GET", "/api/devices/"+devA+"/status", nil, restricted, "device status A")
	ok("GET", "/api/accounts/"+devA+"/business-hours", nil, restricted, "business-hours A")
	ok("GET", "/api/unified/chats/"+devA+"/"+chatA+"/notes", nil, restricted, "notes A")

	// Empty grant = unrestricted (tenant admin on acct B).
	ok("GET", "/api/devices/"+devB+"/status", nil, tokenA, "admin status B")
	body = ok("GET", "/api/devices", nil, tokenA, "admin devices list")
	results, _ = body["results"].([]any)
	require.Len(t, results, 2)

	// Cross-tenant stays 404 NOT_FOUND, never 403.
	restrictTokenToDevices(t, st, tokenB,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "1313131313@s.whatsapp.net"})
	for _, path := range []string{
		"/api/devices/" + devB + "/status",
		"/api/devices/" + devB + "/newsletters",
		"/api/accounts/" + devB + "/business-hours",
		"/api/unified/chats/" + devB + "/" + chatB + "/notes",
	} {
		status, respBody, _ := doReq(t, app, "GET", path, nil, tokenB)
		require.Equal(t, http.StatusNotFound, status, "%s body: %v", path, respBody)
		require.Equal(t, "NOT_FOUND", respBody["code"], path)
	}
}
