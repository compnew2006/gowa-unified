package handler_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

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

// PR5 (inbox read) handler tests: HTTP-level auth + tenancy on the inbox
// routes, with a seeded temp chat-storage DB behind the service.

const (
	hInboxDevA   = "1111111111@s.whatsapp.net"
	hInboxChatA1 = "3333333333@s.whatsapp.net"
)

func testInboxApp(t *testing.T, st *store.Store, fake *handlerFakeDevices, repo domainChatStorage.IChatStorageRepository) *fiber.App {
	t.Helper()
	return testInboxAppWithFetchers(t, st, fake, repo,
		func(_ context.Context, _, _, _ string) (string, string, int64, error) {
			return "", "", 0, fmt.Errorf("no media in handler tests")
		},
		func(_ context.Context, _, _ string) (string, []byte, error) {
			return "", nil, fmt.Errorf("no avatar in handler tests")
		},
	)
}

func testInboxAppWithFetchers(t *testing.T, st *store.Store, fake *handlerFakeDevices, repo domainChatStorage.IChatStorageRepository, mediaFetch service.EmbeddedMediaFetcher, avatarFetch service.EmbeddedAvatarFetcher) *fiber.App {
	t.Helper()
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, mediaFetch, avatarFetch)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterGatewayRoutes(authed, gateways)
	handler.RegisterInboxRoutes(authed, inbox)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func TestInboxRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	app := testInboxApp(t, st, newHandlerFakeDevices(), repo)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/unified/chats"},
		{"GET", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/messages"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/read"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/unread"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/favourite"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/mute"},
		{"GET", "/api/unified/chat-lists"},
		{"POST", "/api/unified/chat-lists"},
		{"DELETE", "/api/unified/chat-lists/1"},
		{"PUT", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/lists"},
		{"GET", "/api/unified/media/download?deviceId=x&messageId=m&phone=p"},
		{"GET", "/api/unified/media/thumbnail?deviceId=x&messageId=m&phone=p"},
		{"GET", "/api/unified/media/file?deviceId=x&chatJid=p&messageId=m"},
		{"GET", "/api/unified/avatar?deviceId=x&jid=y"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestInboxHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: hInboxDevA, JID: hInboxChatA1, Name: "Alice",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
		ID: "hm1", ChatJID: hInboxChatA1, DeviceID: hInboxDevA, Sender: hInboxChatA1,
		Content: "hello http", Timestamp: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	app := testInboxApp(t, st, fake, repo)
	tokenA := mustTenantAdmin(t, app, st, 0, "inbox-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "inbox-b")

	// Map the device to tenant A (the HTTP device-create path is covered
	// by the device tests; here the mapping is the precondition for the
	// inbox reads).
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))

	// List chats: tenant A sees its chat; tenant B sees none.
	status, body, _ := doReq(t, app, "GET", "/api/unified/chats?limit=100", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)

	status, body, _ = doReq(t, app, "GET", "/api/unified/chats?limit=100", nil, tokenB)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ = results["data"].([]any)
	require.Empty(t, data)

	// Messages: tenant A reads; tenant B gets 404.
	status, body, _ = doReq(t, app, "GET", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages?limit=50", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ = results["data"].([]any)
	require.Len(t, data, 1)

	status, body, _ = doReq(t, app, "GET", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages?limit=50", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	// Chat lists: create + list + assign + delete over HTTP.
	status, body, _ = doReq(t, app, "POST", "/api/unified/chat-lists", map[string]any{"name": "Family"}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	listID := int64(results["id"].(float64))

	status, body, _ = doReq(t, app, "PUT", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/lists",
		map[string]any{"list_ids": []int64{listID}}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	status, body, _ = doReq(t, app, "DELETE", fmt.Sprintf("/api/unified/chat-lists/%d", listID), nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Read/unread + favourite + mute over HTTP.
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/read", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/unread", map[string]any{"unread": true}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/favourite", map[string]any{"favourite": true}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/mute", map[string]any{"duration": "8h"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Same mutations from tenant B → 404.
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/read", map[string]any{}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	// Media download validation: missing params → 400.
	status, body, _ = doReq(t, app, "GET", "/api/unified/media/download?deviceId="+hInboxDevA, nil, tokenA)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	// Avatar for status@broadcast → 204.
	req := httptest.NewRequest("GET", "/api/unified/avatar?deviceId="+hInboxDevA+"&jid=status@broadcast", nil)
	req.Header.Set("Authorization", "Bearer "+tokenA)
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

// Fix round 1 (I5): GET .../messages is any-of chats:read |
// groups:read (Lite inbox-messages.ts:77), not chats:read alone — a
// role holding groups:read without chats:read must read messages.
func TestInboxMessagesGateLimitedRole(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: hInboxDevA, JID: hInboxChatA1, Name: "Alice",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
		ID: "hm-gate", ChatJID: hInboxChatA1, DeviceID: hInboxDevA, Sender: hInboxChatA1,
		Content: "hello http", Timestamp: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	app := testInboxApp(t, st, fake, repo)
	tokenA := mustTenantAdmin(t, app, st, 0, "inbox-gate-a")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))

	msgs := "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/messages?limit=50"
	groupsToken := mustLimitedToken(t, app, st, tokenA, "Inbox Groups", "inbox-groups", []string{"groups:read"})
	status, body, _ := doReq(t, app, "GET", msgs, nil, groupsToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	neitherToken := mustLimitedToken(t, app, st, tokenA, "Inbox Notes", "inbox-notes", []string{"notes:read"})
	status, _, _ = doReq(t, app, "GET", msgs, nil, neitherToken)
	require.Equal(t, http.StatusForbidden, status)
}

// tenantIDForToken resolves the tenant id behind a bearer token via /me.
func tenantIDForToken(t *testing.T, app *fiber.App, token string) string {
	t.Helper()
	status, body, _ := doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	user, _ := body["results"].(map[string]any)
	tenantID, _ := user["tenant_id"].(string)
	require.NotEmpty(t, tenantID)
	return tenantID
}

// Fix round 1 (Critical 1): the proxy_url /download returns must round
// trip through GET /unified/media/file. mediaProxyURL used to emit
// snake_case keys (device_id/chat_jid/message_id) while /file reads
// camelCase (deviceId/chatJid/messageId), so every proxy fetch 400d.
func TestInboxMediaProxyRoundTrip(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	// A real 2x2 PNG on disk, standing in for the file the message
	// usecase download writes.
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var pngBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, img))
	f, err := os.CreateTemp("", "inbox-proxy-*.png")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	_, err = f.Write(pngBuf.Bytes())
	require.NoError(t, err)
	require.NoError(t, f.Close())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: hInboxDevA, JID: hInboxChatA1, Name: "Alice",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
		ID: "hm3", ChatJID: hInboxChatA1, DeviceID: hInboxDevA, Sender: hInboxChatA1,
		Content: "a photo", Timestamp: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
		MediaType: "image", Filename: "photo.png", FileLength: uint64(pngBuf.Len()),
	}))
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	app := testInboxAppWithFetchers(t, st, fake, repo,
		func(_ context.Context, _, _, _ string) (string, string, int64, error) {
			return "image/png", f.Name(), int64(pngBuf.Len()), nil
		},
		func(_ context.Context, _, _ string) (string, []byte, error) {
			return "", nil, fmt.Errorf("no avatar in handler tests")
		},
	)
	tokenA := mustTenantAdmin(t, app, st, 0, "inbox-proxy-a")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))

	// /download returns the proxy URL.
	downloadPath := "/api/unified/media/download?deviceId=" + url.QueryEscape(hInboxDevA) +
		"&messageId=hm3&phone=" + url.QueryEscape(hInboxChatA1)
	status, body, _ := doReq(t, app, "GET", downloadPath, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	proxyURL, _ := results["proxy_url"].(string)
	require.NotEmpty(t, proxyURL)

	// The proxy URL must carry the camelCase keys the /file handler
	// reads — and none of the old snake_case ones.
	parsed, err := url.Parse(proxyURL)
	require.NoError(t, err)
	require.Equal(t, "/api/unified/media/file", parsed.Path)
	q := parsed.Query()
	require.Equal(t, hInboxDevA, q.Get("deviceId"))
	require.Equal(t, hInboxChatA1, q.Get("chatJid"))
	require.Equal(t, "hm3", q.Get("messageId"))
	require.Equal(t, "", q.Get("device_id"))
	require.Equal(t, "", q.Get("chat_jid"))
	require.Equal(t, "", q.Get("message_id"))

	// Fetch the proxy URL verbatim through the app, as the frontend does.
	status, raw, header := doReqRaw(t, app, "GET", proxyURL, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "image/png", header.Get("Content-Type"))
	require.Equal(t, pngBuf.Bytes(), raw)
}

// D27 repair (Instinct PR26 failures 2/4/5): has_media must filter
// the chat list, pagination total/offset must reflect all chats (not
// just the fetched page), and percent-encoded JIDs (%40, as the Lite
// UI sends via encodeURIComponent) must resolve like literal ones.
func TestInboxD27MediaPaginationEncodedJID(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	// Six chats; only the last has a media message, the rest text.
	for i := 0; i < 6; i++ {
		jid := fmt.Sprintf("333333333%d@s.whatsapp.net", i)
		require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: hInboxDevA, JID: jid, Name: fmt.Sprintf("QA %02d", i),
			LastMessageTime: now.Add(-time.Duration(i) * time.Hour), CreatedAt: now, UpdatedAt: now,
		}))
		msg := &domainChatStorage.Message{
			ID: fmt.Sprintf("d27m%d", i), ChatJID: jid, DeviceID: hInboxDevA, Sender: jid,
			Content: "text", Timestamp: now, CreatedAt: now, UpdatedAt: now,
		}
		if i == 5 {
			msg.MediaType = "image"
			msg.Content = ""
		}
		require.NoError(t, repo.StoreMessage(msg))
	}
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	app := testInboxApp(t, st, fake, repo)
	tokenA := mustTenantAdmin(t, app, st, 0, "inbox-d27")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))

	page := func(path string) (map[string]any, []any, map[string]any) {
		status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
		require.Equal(t, http.StatusOK, status, "body: %v", body)
		results, _ := body["results"].(map[string]any)
		data, _ := results["data"].([]any)
		pagination, _ := results["pagination"].(map[string]any)
		return results, data, pagination
	}

	// Pagination: limit=2 of 6 → total 6, has_more; offset=4 → last 2.
	results, data, pagination := page("/api/unified/chats?limit=2&offset=0")
	require.Len(t, data, 2)
	require.Equal(t, float64(6), results["total"])
	require.Equal(t, float64(6), pagination["total"])
	require.Equal(t, true, pagination["has_more"])
	require.Equal(t, float64(2), pagination["next_offset"])
	_, data, pagination = page("/api/unified/chats?limit=2&offset=4")
	require.Len(t, data, 2, "offset page must not be empty")
	require.Equal(t, float64(6), pagination["total"])
	require.Equal(t, false, pagination["has_more"])

	// Media only: only the image chat survives, total counts it alone.
	results, data, pagination = page("/api/unified/chats?limit=100&has_media=true")
	require.Len(t, data, 1, "has_media must drop text-only chats")
	require.Equal(t, float64(1), results["total"])
	require.Equal(t, float64(1), pagination["total"])
	row, _ := data[0].(map[string]any)
	require.Equal(t, "3333333335@s.whatsapp.net", row["jid"])

	// Encoded JIDs: %40 in device and chat params resolves (200),
	// exactly like the literal form.
	enc := "/api/unified/chats/1111111111%40s.whatsapp.net/3333333330%40s.whatsapp.net/messages?limit=50"
	status, body, _ := doReq(t, app, "GET", enc, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ = results["data"].([]any)
	require.Len(t, data, 1)

	// Encoded favourite mutation hits the same chat (not a phantom).
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/1111111111%40s.whatsapp.net/3333333330%40s.whatsapp.net/favourite",
		map[string]any{"favourite": true}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	_, data, _ = page("/api/unified/chats?limit=100")
	found := false
	for _, r := range data {
		row, _ := r.(map[string]any)
		if row["jid"] == "3333333330@s.whatsapp.net" {
			found = true
			require.Equal(t, true, row["is_favourite"])
		}
	}
	require.True(t, found)
}

// S1 (scenario round 1): lifecycle tabs/filters over HTTP. The Lite UI
// sends tab + assignedTo (camelCase); the scenario harness sends
// assigned_to. Both spellings must filter, tab_counts must carry the
// UI shape {all, me, open, pending, closed}, and unknown values 400.
func TestInboxChatsTabsHTTP(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	const (
		chatPending = "3333333331@s.whatsapp.net"
		chatOpen    = "3333333332@s.whatsapp.net"
		chatClosed  = "3333333333@s.whatsapp.net"
	)
	for _, jid := range []string{chatPending, chatOpen, chatClosed} {
		require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: hInboxDevA, JID: jid, Name: jid,
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
		}))
	}
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	app := testInboxApp(t, st, fake, repo)
	tokenA := mustTenantAdmin(t, app, st, 0, "inbox-tabs-a")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))

	agent, err := st.CreateUser(ctx, &store.User{
		TenantID: &tenantA, Username: "tabs-agent", DisplayName: "Tabs Agent",
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	agentID := agent.ID
	_, _, err = st.SaveAssignmentEventCAS(ctx, tenantA, store.AssignmentState{},
		&store.ChatAssignment{DeviceID: hInboxDevA, ChatJID: chatOpen,
			Status: "open", AssignedUserID: &agentID},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)
	_, _, err = st.SaveAssignmentEventCAS(ctx, tenantA, store.AssignmentState{},
		&store.ChatAssignment{DeviceID: hInboxDevA, ChatJID: chatClosed,
			Status: "closed", ClosedByID: &agentID},
		&store.LifecycleEvent{EventType: "closed", ActorName: "test"})
	require.NoError(t, err)
	// chatPending: no assignment row.

	jidsOf := func(path string) ([]string, map[string]any) {
		status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
		require.Equal(t, http.StatusOK, status, "%s body: %v", path, body)
		results, _ := body["results"].(map[string]any)
		data, _ := results["data"].([]any)
		out := make([]string, 0, len(data))
		for _, r := range data {
			row, _ := r.(map[string]any)
			jid, _ := row["jid"].(string)
			out = append(out, jid)
		}
		return out, results
	}

	// Supervisor (tenant admin): each tab holds exactly its chat.
	got, results := jidsOf("/api/unified/chats?limit=100&tab=all")
	require.Len(t, got, 3)
	counts, _ := results["tab_counts"].(map[string]any)
	require.Equal(t, map[string]any{
		"all": float64(3), "pending": float64(1), "me": float64(0),
		"open": float64(1), "closed": float64(1),
	}, counts)
	got, _ = jidsOf("/api/unified/chats?limit=100&tab=pending")
	require.Equal(t, []string{chatPending}, got)
	got, _ = jidsOf("/api/unified/chats?limit=100&tab=open")
	require.Equal(t, []string{chatOpen}, got)
	got, _ = jidsOf("/api/unified/chats?limit=100&tab=closed")
	require.Equal(t, []string{chatClosed}, got)
	got, _ = jidsOf("/api/unified/chats?limit=100&tab=me")
	require.Empty(t, got, "admin claimed nothing")

	// Both assigned spellings filter; unassigned = pending set.
	got, _ = jidsOf("/api/unified/chats?limit=100&assignedTo=" + fmt.Sprint(agentID))
	require.Equal(t, []string{chatOpen}, got, "UI camelCase assignedTo")
	got, _ = jidsOf("/api/unified/chats?limit=100&assigned_to=" + fmt.Sprint(agentID))
	require.Equal(t, []string{chatOpen}, got, "snake_case assigned_to")
	got, _ = jidsOf("/api/unified/chats?limit=100&assigned_to=unassigned")
	require.Equal(t, []string{chatPending}, got)
	got, _ = jidsOf("/api/unified/chats?limit=100&tab=open&assignedTo=all")
	require.Equal(t, []string{chatOpen}, got, "UI supervisor open tab shape")

	// Unknown tab / assigned values are 400, not an empty list.
	for _, path := range []string{
		"/api/unified/chats?tab=bogus",
		"/api/unified/chats?assignedTo=bogus",
		"/api/unified/chats?assigned_to=-1",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
		require.Equal(t, http.StatusBadRequest, status, "%s body: %v", path, body)
	}
}

// Grant parity PR-A over HTTP (owner chose full filtering): a user
// restricted to acct A lists only acct-A chats (rows + total +
// tab_counts + accounts) and gets 403 DEVICE_FORBIDDEN with Lite's
// Arabic message reading acct-B messages; empty grant is
// unrestricted; cross-tenant stays 404 NOT_FOUND.
func TestInboxGrantParityHTTP(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	const (
		devB  = "1212121212@s.whatsapp.net"
		chatB = "8888888888@s.whatsapp.net"
	)
	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	for _, seed := range []struct{ dev, jid, name string }{
		{hInboxDevA, hInboxChatA1, "Alice"},
		{devB, chatB, "BravoSecret"},
	} {
		require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: seed.dev, JID: seed.jid, Name: seed.name,
			LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
		}))
		require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
			ID: "m-" + seed.jid, ChatJID: seed.jid, DeviceID: seed.dev, Sender: seed.jid,
			Content: "hello " + seed.name, Timestamp: now.Add(-time.Hour),
			CreatedAt: now, UpdatedAt: now,
		}))
	}
	devA, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(devA.ID, hInboxDevA, "1111111111")
	devBSlot, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-b2"})
	require.NoError(t, err)
	fake.setLoggedIn(devBSlot.ID, devB, "1212121212")

	app := testInboxApp(t, st, fake, repo)
	tokenA := mustTenantAdmin(t, app, st, 0, "grant-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "grant-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))
	require.NoError(t, st.MapDevice(ctx, devB, tenantA, "Line B2"))

	restricted := mustLimitedToken(t, app, st, tokenA, "Grant Chats", "grant-chats",
		[]string{"chats:read", "chats:view_all"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: hInboxDevA})

	// List: only acct A — row, total, tab_counts, accounts.
	status, body, _ := doReq(t, app, "GET", "/api/unified/chats?limit=100", nil, restricted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)
	require.Equal(t, hInboxChatA1, data[0].(map[string]any)["jid"])
	require.Equal(t, float64(1), results["total"])
	tabCounts, _ := results["tab_counts"].(map[string]any)
	require.Equal(t, float64(1), tabCounts["all"])
	accounts, _ := results["accounts"].([]any)
	require.Len(t, accounts, 1)
	require.Equal(t, hInboxDevA, accounts[0].(map[string]any)["id"])

	// Search for the ungranted chat: nothing.
	status, body, _ = doReq(t, app, "GET", "/api/unified/chats?limit=100&search=BravoSecret", nil, restricted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Empty(t, results["data"])
	require.Equal(t, float64(0), results["total"])

	// Messages on the ungranted device: 403 DEVICE_FORBIDDEN + Arabic.
	status, body, _ = doReq(t, app, "GET",
		"/api/unified/chats/"+devB+"/"+chatB+"/messages?limit=50", nil, restricted)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "DEVICE_FORBIDDEN", body["code"])
	require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", body["message"])

	// Messages on the granted device: 200.
	status, body, _ = doReq(t, app, "GET",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages?limit=50", nil, restricted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Empty grant = unrestricted: both accounts listed, acct-B read OK.
	unrestricted := mustLimitedToken(t, app, st, tokenA, "Grant None", "grant-none",
		[]string{"chats:read", "chats:view_all"})
	status, body, _ = doReq(t, app, "GET", "/api/unified/chats?limit=100", nil, unrestricted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(2), results["total"])
	status, _, _ = doReq(t, app, "GET",
		"/api/unified/chats/"+devB+"/"+chatB+"/messages?limit=50", nil, unrestricted)
	require.Equal(t, http.StatusOK, status)

	// Cross-tenant restricted admin: 404 NOT_FOUND, never 403.
	restrictTokenToDevices(t, st, tokenB,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "1313131313@s.whatsapp.net"})
	status, body, _ = doReq(t, app, "GET",
		"/api/unified/chats/"+devB+"/"+chatB+"/messages?limit=50", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
}
