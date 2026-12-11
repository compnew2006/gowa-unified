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
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// PR6 (send/WS) event tests: inbound WhatsApp events land in the Lite
// store (cached_messages with real seqs) and fan out to the owning
// tenant's WS subscribers only. Mirrors Lite server/ws-bridge/
// upstream-relay.ts (relayScopedEvent + claimGatewayEvent) and
// server/db/messages-repo.ts (upsertCachedMessages).

type ingestEnv struct {
	st      *store.Store
	ingest  *service.EventIngest
	ctxA    context.Context
	ctxB    context.Context
	tenantA *store.Tenant
	tenantB *store.Tenant
	userA   *store.User
	userB   *store.User
	mu      sync.Mutex
	frames  []broadcastedFrame
}

type broadcastedFrame struct {
	tenantID string
	event    ws.WsEvent
}

func newIngestEnv(t *testing.T) *ingestEnv {
	t.Helper()
	ienv := newInboxEnv(t)
	env := &ingestEnv{
		st: ienv.st, ctxA: ienv.ctxA, ctxB: ienv.ctxB,
		tenantA: ienv.tenantA, tenantB: ienv.tenantB,
		userA: ienv.userA, userB: ienv.userB,
	}
	hub := &fakeBroadcaster{onBroadcast: func(tenantID string, ev ws.WsEvent) {
		env.mu.Lock()
		defer env.mu.Unlock()
		env.frames = append(env.frames, broadcastedFrame{tenantID, ev})
	}}
	env.ingest = service.NewEventIngest(ienv.st, service.NewTenantService(ienv.st), hub)
	return env
}

func (e *ingestEnv) framesFor(tenantID string) []ws.WsEvent {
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

func inboundMsg(deviceID, chatJID, id, content string, fromMe bool) *store.CachedMessage {
	return &store.CachedMessage{
		ConnectionID: "", DeviceID: deviceID, ChatJID: chatJID, ID: id,
		SenderJID: "999@s.whatsapp.net", SenderDisplayName: "N",
		Content: content, Timestamp: time.Now().UTC().Format(time.RFC3339),
		TimestampMs: time.Now().UnixMilli(), IsFromMe: fromMe,
	}
}

func TestIngestInboundMessageCachesAndBroadcasts(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	err := env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "w1", "hello", false),
	})
	require.NoError(t, err)

	// Cached with a real seq, marked as an unread candidate.
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "w1")
	require.NoError(t, err)
	require.Equal(t, "hello", got.Content)
	require.Greater(t, got.Seq, int64(0))
	require.True(t, got.IsUnreadCandidate)

	// Broadcast to tenant A only, as a MESSAGE_RECEIVED frame.
	frames := env.framesFor(env.tenantA.ID)
	require.Len(t, frames, 1)
	require.Equal(t, "MESSAGE_RECEIVED", frames[0].Code)
	require.Equal(t, inboxDevA, frames[0].DeviceID)
	require.Empty(t, env.framesFor(env.tenantB.ID))
}

func TestIngestDedupsRedelivery(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	evt := service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "w2", "once", false),
	}
	require.NoError(t, env.ingest.Ingest(ctx, evt))
	// A redelivery (gateway retry, or a restart followed by a replay)
	// is claimed by fingerprint and dropped: no second broadcast.
	require.NoError(t, env.ingest.Ingest(ctx, evt))
	require.Len(t, env.framesFor(env.tenantA.ID), 1)
}

func TestIngestUnknownDeviceIsDropped(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	// No tenant owns this device: drop silently, no broadcast, no row.
	err := env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: "000@s.whatsapp.net", Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg("000@s.whatsapp.net", inboxChatA1, "w3", "ghost", false),
	})
	require.NoError(t, err)
	require.Empty(t, env.framesFor(env.tenantA.ID))
	require.Empty(t, env.framesFor(env.tenantB.ID))
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", "000@s.whatsapp.net", inboxChatA1, "w3")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestIngestRevokeAndReaction(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "w4", "to revoke", false),
	}))

	// A revoke marks the cached row revoked and broadcasts MESSAGE_REVOKED.
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_REVOKED", ChatJID: inboxChatA1,
		Revoke: &service.RevokeChange{ChatJID: inboxChatA1, MessageID: "w4", RevokedBy: "me", RevokedAt: time.Now()},
	}))
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "w4")
	require.NoError(t, err)
	require.True(t, got.IsRevoked)
	frames := env.framesFor(env.tenantA.ID)
	require.Len(t, frames, 2)
	require.Equal(t, "MESSAGE_REVOKED", frames[1].Code)

	// A reaction records the change and broadcasts MESSAGE_REACTION.
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_REACTION", ChatJID: inboxChatA1,
		Reaction: &service.ReactionChange{
			ChatJID: inboxChatA1, MessageID: "w4", ActorJID: "999@s.whatsapp.net",
			Emoji: "👍", IsFromMe: false, Timestamp: time.Now(),
		},
	}))
	frames = env.framesFor(env.tenantA.ID)
	require.Len(t, frames, 3)
	require.Equal(t, "MESSAGE_REACTION", frames[2].Code)
}

func TestIngestEditUpdatesContent(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "w5", "original", false),
	}))
	edited := inboundMsg(inboxDevA, inboxChatA1, "w5", "edited", false)
	edited.IsEdited = true
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_EDITED", ChatJID: inboxChatA1, Message: edited,
	}))
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "w5")
	require.NoError(t, err)
	require.Equal(t, "edited", got.Content)
	require.True(t, got.IsEdited)
	frames := env.framesFor(env.tenantA.ID)
	require.Equal(t, "MESSAGE_EDITED", frames[len(frames)-1].Code)
}

func TestIngestEnqueuesFromWhatsmeowWithoutBlocking(t *testing.T) {
	env := newIngestEnv(t)
	env.ingest.Start()
	defer env.ingest.Stop()

	// A raw whatsmeow message event is normalized and enqueued; the
	// worker persists + broadcasts it asynchronously.
	env.ingest.HandleWhatsmeowEvent(inboxDevA, &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:   types.NewJID("3333333333", types.DefaultUserServer),
				Sender: types.NewJID("9999999999", types.DefaultUserServer),
			},
			ID: "w6", Timestamp: time.Now(), PushName: "N",
		},
		Message: &waE2E.Message{Conversation: proto.String("via whatsmeow")},
	})
	require.Eventually(t, func() bool {
		return len(env.framesFor(env.tenantA.ID)) == 1
	}, 5*time.Second, 10*time.Millisecond)
	got, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, "w6")
	require.NoError(t, err)
	require.Equal(t, "via whatsmeow", got.Content)

	// A full queue drops (never blocks the whatsmeow event loop).
	small := service.NewEventIngest(env.st, service.NewTenantService(env.st),
		&fakeBroadcaster{}, service.WithQueueSize(1))
	small.Enqueue(service.IngestEvent{DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "q1", "one", false)})
	require.False(t, small.Enqueue(service.IngestEvent{DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "q2", "two", false)}))
}

func TestIngestWebhookEnvelope(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	// A GOWA-format webhook payload (docs/webhook-payload.md) flows
	// through the same store path as the live event sink.
	err := env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message", DeviceID: inboxDevA,
		Payload: map[string]any{
			"id": "wh1", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
			"sender_display_name": "N", "timestamp": time.Now().UTC().Format(time.RFC3339),
			"is_from_me": false, "body": "via webhook",
		},
	})
	require.NoError(t, err)
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "wh1")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)
	require.Len(t, env.framesFor(env.tenantA.ID), 1)

	// Unknown event codes are ignored (204-style no-op, no error).
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "presence", DeviceID: inboxDevA, Payload: map[string]any{},
	})
	require.NoError(t, err)
	require.Len(t, env.framesFor(env.tenantA.ID), 1)

	// A webhook reaction maps to MESSAGE_REACTION.
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message.reaction", DeviceID: inboxDevA,
		Payload: map[string]any{
			"chat_id": inboxChatA1, "reacted_message_id": "wh1", "reaction": "❤️",
			"from": "999@s.whatsapp.net", "timestamp": time.Now().UTC().Format(time.RFC3339),
		},
	})
	require.NoError(t, err)
	require.Len(t, env.framesFor(env.tenantA.ID), 2)
	require.Equal(t, "MESSAGE_REACTION", env.framesFor(env.tenantA.ID)[1].Code)
}

func TestIngestWebhookCrossTenantIsDropped(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	// A connection owned by tenant B, and a webhook naming tenant A's
	// device: the secret verified the delivery, but the device belongs
	// to another tenant — the event is dropped, never cached, never
	// broadcast (fix round 1, I2).
	gateways := service.NewGatewayService(env.st)
	connB, err := gateways.CreateConnection(env.ctxB, service.GatewayConnectionInput{
		Name: "Beta Remote", URL: "http://127.0.0.1:9/", WebhookSecret: "beta-secret", Enabled: false,
	})
	require.NoError(t, err)
	err = env.ingest.IngestWebhook(ctx, connB.ID, service.GowaWebhookEnvelope{
		Event: "message", DeviceID: inboxDevA,
		Payload: map[string]any{
			"id": "wh-x", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
			"sender_display_name": "N", "timestamp": time.Now().UTC().Format(time.RFC3339),
			"is_from_me": false, "body": "forged",
		},
	})
	require.NoError(t, err)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, connB.ID, inboxDevA, inboxChatA1, "wh-x")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "wh-x")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, env.framesFor(env.tenantA.ID))
	require.Empty(t, env.framesFor(env.tenantB.ID))
}

func TestIngestWebhookStampsConnectionID(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	// A webhook verified by tenant A's own connection is cached under
	// that connection's id (fix round 1, M4): enrichment/lookup keys
	// built from the scoped device (connection, device, chat) must
	// find it — caching under "" would miss them.
	gateways := service.NewGatewayService(env.st)
	connA, err := gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Acme Remote", URL: "http://127.0.0.1:9/", WebhookSecret: "acme-secret", Enabled: false,
	})
	require.NoError(t, err)
	err = env.ingest.IngestWebhook(ctx, connA.ID, service.GowaWebhookEnvelope{
		Event: "message", DeviceID: inboxDevA,
		Payload: map[string]any{
			"id": "wh-s", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
			"sender_display_name": "N", "timestamp": time.Now().UTC().Format(time.RFC3339),
			"is_from_me": false, "body": "stamped",
		},
	})
	require.NoError(t, err)
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, connA.ID, inboxDevA, inboxChatA1, "wh-s")
	require.NoError(t, err)
	require.Equal(t, "stamped", got.Content)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "wh-s")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestIngestFeedsInboxList(t *testing.T) {
	ienv := newInboxEnv(t)
	ingest := service.NewEventIngest(ienv.st, service.NewTenantService(ienv.st), &fakeBroadcaster{})
	ctx := context.Background()

	// A live inbound message lands in the list with its exact unread
	// count and last-message text (PR5 proxies replaced by PR6 seqs).
	require.NoError(t, ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "w-list", "hello list", false),
	}))
	res, err := ienv.svc.ListChats(ienv.ctxA, ienv.userA.ID, service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	found := false
	for _, c := range res.Data {
		if c.JID == inboxChatA1 {
			found = true
			require.Equal(t, 1, c.UnreadCount)
			require.Equal(t, "hello list", c.LastMessageText)
		}
	}
	require.True(t, found, "chat %s not in list", inboxChatA1)

	// Marking the chat read clears the unread count (read seq = the
	// global max cached seq).
	seq, err := ienv.svc.MarkChatRead(ienv.ctxA, ienv.userA.ID, inboxDevA, inboxChatA1, "")
	require.NoError(t, err)
	require.Greater(t, seq, int64(0))
	res, err = ienv.svc.ListChats(ienv.ctxA, ienv.userA.ID, service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		if c.JID == inboxChatA1 {
			require.Equal(t, 0, c.UnreadCount)
			require.Equal(t, "hello list", c.LastMessageText)
		}
	}
}
