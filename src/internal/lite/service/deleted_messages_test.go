package service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// Deleted-for-everyone retention (owner order): the message stays
// visible on our side with its content, flagged is_revoked +
// revoked_at, in the message list (GOWA deletes its own row, so
// the merge comes from cache), in search, and in the chat-list
// snippet — for exactly the callers who could see it before
// (content redaction + device grant unchanged). An unknown
// message leaves an empty deleted placeholder; a delete-for-me
// of an unknown message leaves nothing.
type delEnv struct {
	*inboxEnv
	ingest *service.EventIngest
	mu     sync.Mutex
	frames []broadcastedFrame
}

func newDelEnv(t *testing.T) *delEnv {
	t.Helper()
	ienv := newInboxEnv(t)
	env := &delEnv{inboxEnv: ienv}
	hub := &fakeBroadcaster{onBroadcast: func(tenantID string, ev ws.WsEvent) {
		env.mu.Lock()
		defer env.mu.Unlock()
		env.frames = append(env.frames, broadcastedFrame{tenantID, ev})
	}}
	env.ingest = service.NewEventIngest(ienv.st, service.NewTenantService(ienv.st), hub)
	return env
}

func (e *delEnv) framesFor(tenantID string) []ws.WsEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []ws.WsEvent
	for _, f := range e.frames {
		if f.tenantID == tenantID {
			out = append(out, f.event)
		}
	}
	return out
}

func TestDeletedMessageRetainedEndToEnd(t *testing.T) {
	env := newDelEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Inbound message cached, then deleted for everyone. The live
	// GOWA store never held it in this env (ingest-only), which
	// mirrors post-revoke reality: only the cache has it.
	msg := inboundMsg(inboxDevA, inboxChatA1, "del1", "retained secret", false)
	msg.Timestamp = now.Add(-time.Hour).Format(time.RFC3339)
	msg.TimestampMs = now.Add(-time.Hour).UnixMilli()
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1, Message: msg,
	}))
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_REVOKED", ChatJID: inboxChatA1,
		Revoke: &service.RevokeChange{
			ChatJID: inboxChatA1, MessageID: "del1",
			RevokedBy: "999@s.whatsapp.net", RevokedAt: now, ForEveryone: true,
		},
	}))

	// Broadcast carries flag + timestamp, never the content.
	frames := env.framesFor(env.tenantA.ID)
	last := frames[len(frames)-1]
	require.Equal(t, "MESSAGE_REVOKED", last.Code)
	result, ok := last.Result.(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, result["is_revoked"])
	require.Equal(t, now.Format(time.RFC3339), result["revoked_at"])
	require.NotContains(t, result, "content")

	// Supervisor message list: retained content, flagged.
	inbox := env.svc
	res, err := inbox.ListMessagesForUser(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	var del *service.UnifiedMessage
	for i := range res.Data {
		if res.Data[i].ID == "del1" {
			del = &res.Data[i]
		}
	}
	require.NotNil(t, del, "revoked message must stay in the list")
	require.Equal(t, "retained secret", del.Content)
	require.True(t, del.IsRevoked)
	require.Equal(t, now.Format(time.RFC3339), del.RevokedAt)

	// Search finds retained content for the same viewer.
	res, err = inbox.ListMessagesForUser(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "", 50, 0, "retained", false)
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, "del1", res.Data[0].ID)

	// Snippet: latest cached message is the revoked one (seeded
	// live rows are older / uncached), flagged with retained text.
	chats, err := inbox.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	var chat *service.UnifiedChat
	for i := range chats.Data {
		if chats.Data[i].JID == inboxChatA1 {
			chat = &chats.Data[i]
		}
	}
	require.NotNil(t, chat)
	require.True(t, chat.LastMessageRevoked)
	require.Equal(t, "retained secret", chat.LastMessageText)
	require.Equal(t, now.Format(time.RFC3339), chat.LastMessageRevokedAt)

	// Plain agent on a pending (unassigned) chat: redacted page,
	// snippet text withheld, flag metadata only — no new viewer.
	agent := mustAgentUser(t, env.st, env.tenantA.ID, "del-agent")
	res, err = inbox.ListMessagesForUser(env.ctxA, agent, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	require.True(t, res.ContentRedacted)
	require.Empty(t, res.Data)
	chats, err = inbox.ListChats(env.ctxA, agent, service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range chats.Data {
		if c.JID == inboxChatA1 {
			require.Empty(t, c.LastMessageText, "retained snippet must not leak to a non-viewer")
			require.True(t, c.LastMessageRevoked)
		}
	}

	// Device grant: an agent granted only another device gets
	// DEVICE_FORBIDDEN, never the retained content.
	restricted := mustAgentUser(t, env.st, env.tenantA.ID, "del-restricted")
	restricted.AllowedDevicePairs = []string{"::9999999999@s.whatsapp.net"}
	_, err = inbox.ListMessagesForUser(env.ctxA, restricted, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
}

func TestDeletedUnknownMessagePlaceholder(t *testing.T) {
	env := newDelEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Delete-for-everyone of a never-cached message -> placeholder.
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_REVOKED", ChatJID: inboxChatA1,
		Revoke: &service.RevokeChange{
			ChatJID: inboxChatA1, MessageID: "ghost1",
			RevokedBy: "999@s.whatsapp.net", RevokedAt: now, ForEveryone: true,
		},
	}))
	// Delete-for-me of a never-cached message -> nothing.
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_REVOKED", ChatJID: inboxChatA1,
		Revoke: &service.RevokeChange{
			ChatJID: inboxChatA1, MessageID: "ghost2",
			RevokedBy: "999@s.whatsapp.net", RevokedAt: now, ForEveryone: false,
		},
	}))

	inbox := env.svc
	res, err := inbox.ListMessagesForUser(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	ids := map[string]service.UnifiedMessage{}
	for _, m := range res.Data {
		ids[m.ID] = m
	}
	ghost, ok := ids["ghost1"]
	require.True(t, ok, "placeholder must be visible")
	require.True(t, ghost.IsRevoked)
	require.Empty(t, ghost.Content, "no invented content")
	require.Empty(t, ghost.MediaType)
	require.Equal(t, now.Format(time.RFC3339), ghost.RevokedAt)
	_, ok = ids["ghost2"]
	require.False(t, ok, "delete-for-me unknown leaves no placeholder")

	// Webhook split: message.revoked placeholders, message.deleted
	// does not. Device/tenant wiring mirrors IngestWebhook tests:
	// embedded device, empty connection.
	require.NoError(t, env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message.revoked", DeviceID: inboxDevA,
		Payload: map[string]any{
			"chat_id": inboxChatA1, "id": "ghost3",
			"from": "999@s.whatsapp.net", "timestamp": now.Format(time.RFC3339),
		},
	}))
	require.NoError(t, env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message.deleted", DeviceID: inboxDevA,
		Payload: map[string]any{
			"chat_id": inboxChatA1, "id": "ghost4",
			"from": "999@s.whatsapp.net", "timestamp": now.Format(time.RFC3339),
		},
	}))
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "ghost3")
	require.NoError(t, err)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "ghost4")
	require.ErrorIs(t, err, store.ErrNotFound)
}
