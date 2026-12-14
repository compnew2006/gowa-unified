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

// Grant parity PR-D over HTTP: groups directory + per-device group
// operations, analytics, chat-state, lifecycle
// claim/assign/release/reopen, read/favourite/mute and
// assignable-agents on an ungranted in-tenant account return 403
// DEVICE_FORBIDDEN with Lite's Arabic message; granted and
// empty-grant calls succeed; cross-tenant stays 404; directory and
// analytics filter/scope to the grant.
func TestGrantParityGroupsHTTP(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	const (
		devA   = "1111111111@s.whatsapp.net"
		devB   = "1212121212@s.whatsapp.net"
		chatA  = "3333333333@s.whatsapp.net"
		chatB  = "8888888888@s.whatsapp.net"
		groupB = "222222222222-2222222222@g.us"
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
	groupFake := newFakeGroupHandlerUsecase()
	groupFake.groups["main-a"] = groupFake.groups["dev-a"]
	groupFake.groups[devA] = groupFake.groups["dev-a"]
	bravo := map[string]*fakeGroupHandlerState{
		groupB: {jid: groupB, name: "Bravo Group",
			participants: []string{"966500000001@s.whatsapp.net"}},
	}
	groupFake.groups["main-b2"] = bravo
	groupFake.groups[devB] = bravo

	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	groups := service.NewGroupService(st, devices, groupFake, groupFake, testGroupDeviceCtx)
	analytics := service.NewAnalyticsService(st)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterInboxRoutes(authed, inbox)
	handler.RegisterLifecycleRoutes(authed, lifecycle)
	handler.RegisterGroupRoutes(authed, groups)
	handler.RegisterAnalyticsRoutes(authed, analytics)

	tokenA := mustTenantAdmin(t, app, st, 0, "grant-groups-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "grant-groups-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, devA, tenantA, "Line A"))
	require.NoError(t, st.MapDevice(ctx, devB, tenantA, "Line B2"))

	restricted := mustLimitedToken(t, app, st, tokenA, "Grant Groups", "grant-groups",
		[]string{"groups:read", "groups:write", "groups:manage", "analytics:read",
			"chats:read", "chats:write", "chats:revoke", "chats:assign", "chats:close"})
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

	// Per-device groups on ungranted acct B.
	forbidden("GET", "/api/devices/"+devB+"/groups", nil, "group list B")
	forbidden("POST", "/api/devices/"+devB+"/groups", map[string]any{"title": "Sneaky"}, "group create B")
	forbidden("GET", "/api/devices/"+devB+"/groups/info?group_id="+groupB, nil, "group info B")
	forbidden("POST", "/api/devices/"+devB+"/groups/name",
		map[string]any{"group_id": groupB, "name": "Hacked"}, "group rename B")
	forbidden("POST", "/api/devices/"+devB+"/groups/leave",
		map[string]any{"group_id": groupB}, "group leave B")
	forbidden("GET", "/api/unified/groups?deviceIds="+devB, nil, "directory select B")
	forbidden("POST", "/api/unified/groups/"+devB+"/"+groupB+"/read", nil, "group read B")

	// Chat-state + lifecycle + read/favourite/mute on acct B.
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/archive",
		map[string]any{"archived": true}, "archive B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/pin",
		map[string]any{"pinned": true}, "pin B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/block",
		map[string]any{"blocked": true}, "block B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/clear", nil, "clear B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/delete", nil, "delete B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/claim", map[string]any{}, "claim B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/release", map[string]any{}, "release B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/reopen", map[string]any{}, "reopen B")
	forbidden("GET", "/api/unified/chats/"+devB+"/"+chatB+"/lifecycle", nil, "lifecycle get B")
	forbidden("GET", "/api/unified/assignable-agents?deviceId="+devB, nil, "assignable B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/read", nil, "read B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/unread", map[string]any{}, "unread B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/favourite",
		map[string]any{"favourite": true}, "favourite B")
	forbidden("POST", "/api/unified/chats/"+devB+"/"+chatB+"/mute",
		map[string]any{"duration": "always"}, "mute B")

	// Directory + analytics scope to the grant.
	body := ok("GET", "/api/unified/groups", nil, restricted, "directory restricted")
	resMap, _ := body["results"].(map[string]any)
	items, _ := resMap["items"].([]any)
	require.Len(t, items, 1, "only granted group listed: %v", body)
	accounts, _ := resMap["accounts"].([]any)
	require.Len(t, accounts, 1)
	ok("GET", "/api/analytics/overview", nil, restricted, "analytics overview restricted")
	ok("GET", "/api/analytics/agents", nil, restricted, "analytics agents restricted")

	// Granted acct A works.
	ok("GET", "/api/devices/"+devA+"/groups", nil, restricted, "group list A")
	ok("POST", "/api/unified/chats/"+devA+"/"+chatA+"/archive",
		map[string]any{"archived": true}, restricted, "archive A")
	ok("POST", "/api/unified/chats/"+devA+"/"+chatA+"/claim", map[string]any{}, restricted, "claim A")
	ok("POST", "/api/unified/chats/"+devA+"/"+chatA+"/release", map[string]any{}, restricted, "release A")
	ok("GET", "/api/unified/assignable-agents?deviceId="+devA, nil, restricted, "assignable A")
	ok("POST", "/api/unified/chats/"+devA+"/"+chatA+"/read", nil, restricted, "read A")
	ok("POST", "/api/unified/chats/"+devA+"/"+chatA+"/favourite",
		map[string]any{"favourite": true}, restricted, "favourite A")
	ok("POST", "/api/unified/chats/"+devA+"/"+chatA+"/mute",
		map[string]any{"duration": "always"}, restricted, "mute A")

	// Empty grant = unrestricted (tenant admin on acct B).
	ok("GET", "/api/devices/"+devB+"/groups", nil, tokenA, "admin group list B")
	body = ok("GET", "/api/unified/groups", nil, tokenA, "admin directory")
	resMap, _ = body["results"].(map[string]any)
	items, _ = resMap["items"].([]any)
	require.Len(t, items, 2)

	// Cross-tenant stays 404 NOT_FOUND, never 403.
	restrictTokenToDevices(t, st, tokenB,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "1313131313@s.whatsapp.net"})
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/devices/" + devB + "/groups"},
		{"POST", "/api/unified/chats/" + devB + "/" + chatB + "/archive"},
		{"POST", "/api/unified/chats/" + devB + "/" + chatB + "/claim"},
		{"POST", "/api/unified/chats/" + devB + "/" + chatB + "/read"},
		{"GET", "/api/unified/assignable-agents?deviceId=" + devB},
	} {
		var reqBody any
		if tc.method == "POST" {
			reqBody = map[string]any{"archived": true}
		}
		status, respBody, _ := doReq(t, app, tc.method, tc.path, reqBody, tokenB)
		require.Equal(t, http.StatusNotFound, status, "%s %s body: %v", tc.method, tc.path, respBody)
		require.Equal(t, "NOT_FOUND", respBody["code"], tc.path)
	}
}
