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
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/require"
)

// Deleted-for-everyone retention over HTTP: the messages endpoint
// serves the retained content flagged is_revoked + revoked_at
// (plus an empty placeholder for an unknown message), the chat
// list snippet is flagged last_message_revoked, and another
// tenant sees none of it.
func TestDeletedMessageRetainedHTTP(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: hInboxDevA, JID: hInboxChatA1, Name: "Alice",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	app := testInboxApp(t, st, fake, repo)
	tokenA := mustTenantAdmin(t, app, st, 0, "del-http-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "del-http-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))

	// Cached inbound, then deleted for everyone; plus an unknown
	// delete-for-everyone placeholder. Neither exists in the live
	// GOWA store (deleted there), only in cached_messages.
	_, err = st.UpsertCachedMessages(ctx, tenantA, []store.CachedMessage{{
		DeviceID: hInboxDevA, ChatJID: hInboxChatA1, ID: "del-http-1",
		SenderJID: hInboxChatA1, Content: "http retained",
		Timestamp:   now.Add(-time.Hour).Format(time.RFC3339),
		TimestampMs: now.Add(-time.Hour).UnixMilli(),
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	_, err = st.MarkCachedMessageRevoked(ctx, tenantA, "", hInboxDevA, hInboxChatA1, "del-http-1", hInboxChatA1, now, true)
	require.NoError(t, err)
	_, err = st.MarkCachedMessageRevoked(ctx, tenantA, "", hInboxDevA, hInboxChatA1, "del-http-ghost", hInboxChatA1, now.Add(time.Minute), true)
	require.NoError(t, err)

	status, body, _ := doReq(t, app, "GET", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages?limit=50", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	byID := map[string]map[string]any{}
	for _, raw := range data {
		m, _ := raw.(map[string]any)
		byID[m["id"].(string)] = m
	}
	retained, ok := byID["del-http-1"]
	require.True(t, ok, "retained message in API page: %v", byID)
	require.Equal(t, "http retained", retained["content"])
	require.Equal(t, true, retained["is_revoked"])
	require.Equal(t, now.Format(time.RFC3339), retained["revoked_at"])
	ghost, ok := byID["del-http-ghost"]
	require.True(t, ok, "placeholder in API page")
	require.Equal(t, true, ghost["is_revoked"])
	require.Equal(t, "", ghost["content"])

	// Snippet flagged; placeholder is latest so text is empty.
	status, body, _ = doReq(t, app, "GET", "/api/unified/chats?limit=100", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ = results["data"].([]any)
	require.Len(t, data, 1)
	chat, _ := data[0].(map[string]any)
	require.Equal(t, true, chat["last_message_revoked"])
	require.Equal(t, now.Add(time.Minute).Format(time.RFC3339), chat["last_message_revoked_at"])

	// Tenant B: 404 on messages, empty list — no retained leak.
	status, _, _ = doReq(t, app, "GET", "/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages?limit=50", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "GET", "/api/unified/chats?limit=100", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].(map[string]any)
	data, _ = results["data"].([]any)
	require.Empty(t, data)
}
