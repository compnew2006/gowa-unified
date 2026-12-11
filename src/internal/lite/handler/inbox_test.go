package handler_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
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
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo,
		func(_ context.Context, _, _, _ string) (string, string, int64, error) {
			return "", "", 0, fmt.Errorf("no media in handler tests")
		},
		func(_ context.Context, _, _ string) (string, []byte, error) {
			return "", nil, fmt.Errorf("no avatar in handler tests")
		},
	)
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
	dev, err := fake.AddDevice(ctx, "main-a", nil)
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
