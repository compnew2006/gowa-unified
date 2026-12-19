package service_test

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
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

	// A full queue drops (never blocks the whatsmeow event loop) —
	// and the drop is counted and recorded durably, not only logged
	// (L-05).
	small := service.NewEventIngest(env.st, service.NewTenantService(env.st),
		&fakeBroadcaster{}, service.WithQueueSize(1))
	require.True(t, small.Enqueue(service.IngestEvent{DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "q1", "one", false)}))
	require.False(t, small.Enqueue(service.IngestEvent{DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "q2", "two", false)}))
	require.Equal(t, int64(1), small.DroppedEvents())
	require.Equal(t, int64(0), small.DroppedUnrecordedEvents())
	require.Eventually(t, func() bool {
		drops, err := env.st.ListIngestDrops(context.Background(), env.tenantA.ID, 10)
		return err == nil && len(drops) == 1 &&
			drops[0].MessageID == "q2" && drops[0].Reason == "queue_full" &&
			drops[0].DeviceID == inboxDevA && drops[0].ChatJID == inboxChatA1 &&
			drops[0].Code == "MESSAGE_RECEIVED" && drops[0].DroppedAtMs > 0
	}, 5*time.Second, 10*time.Millisecond)
	// Stop (never Started) drains the accepted q1 and flushes drops.
	small.Stop()
	got, err = env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, "q1")
	require.NoError(t, err)
	require.Equal(t, "one", got.Content)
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

	// GOWA v10 envelope: device_id is the REST slot id and the account
	// JID moved to device_jid. Ingest must resolve the storage JID, or
	// every v10 remote webhook drops as an unknown device.
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message", DeviceID: "slot-1", DeviceJID: inboxDevA,
		Payload: map[string]any{
			"id": "wh2", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
			"sender_display_name": "N", "timestamp": time.Now().UTC().Format(time.RFC3339),
			"is_from_me": false, "body": "via v10 webhook",
		},
	})
	require.NoError(t, err)
	got, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "wh2")
	require.NoError(t, err)
	require.Equal(t, "via v10 webhook", got.Content)
	require.Len(t, env.framesFor(env.tenantA.ID), 2)

	// Unknown event codes are ignored (204-style no-op, no error).
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "presence", DeviceID: inboxDevA, Payload: map[string]any{},
	})
	require.NoError(t, err)
	require.Len(t, env.framesFor(env.tenantA.ID), 2)

	// A webhook reaction maps to MESSAGE_REACTION.
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message.reaction", DeviceID: inboxDevA,
		Payload: map[string]any{
			"chat_id": inboxChatA1, "reacted_message_id": "wh1", "reaction": "❤️",
			"from": "999@s.whatsapp.net", "timestamp": time.Now().UTC().Format(time.RFC3339),
		},
	})
	require.NoError(t, err)
	require.Len(t, env.framesFor(env.tenantA.ID), 3)
	require.Equal(t, "MESSAGE_REACTION", env.framesFor(env.tenantA.ID)[2].Code)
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
	res, err := ienv.svc.ListChats(ienv.ctxA, ienv.sessionA(), service.ChatListQuery{Limit: 100})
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
	seq, err := ienv.svc.MarkChatRead(ienv.ctxA, &store.SessionUser{User: ienv.userA}, inboxDevA, inboxChatA1, "")
	require.NoError(t, err)
	require.Greater(t, seq, int64(0))
	res, err = ienv.svc.ListChats(ienv.ctxA, ienv.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		if c.JID == inboxChatA1 {
			require.Equal(t, 0, c.UnreadCount)
			require.Equal(t, "hello list", c.LastMessageText)
		}
	}
}

// L-03: a persist failure must not consume the fingerprint claim —
// the redelivery persists, broadcasts and hooks exactly once.
func TestIngestPersistFailureRedeliverySucceeds(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	hooks := 0
	env.ingest.BusinessHoursHook = func(context.Context, string, service.IngestEvent) { hooks++ }
	env.ingest.CloseRatingHook = func(context.Context, string, service.IngestEvent) { hooks++ }

	// Deterministic persist failure: a trigger aborting the insert.
	_, err := env.st.ExecForTest(ctx, `
CREATE TRIGGER l03_fail_insert BEFORE INSERT ON cached_messages
WHEN NEW.id = 'l03-boom'
BEGIN SELECT RAISE(ABORT, 'l03 injected persist failure'); END`)
	require.NoError(t, err)

	evt := service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "l03-boom", "retry me", false),
	}
	require.Error(t, env.ingest.Ingest(ctx, evt))
	require.Empty(t, env.framesFor(env.tenantA.ID))
	require.Equal(t, 0, hooks)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "l03-boom")
	require.ErrorIs(t, err, store.ErrNotFound)

	_, err = env.st.ExecForTest(ctx, `DROP TRIGGER l03_fail_insert`)
	require.NoError(t, err)

	// Redelivery succeeds: claim was rolled back with the failed persist.
	require.NoError(t, env.ingest.Ingest(ctx, evt))
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "l03-boom")
	require.NoError(t, err)
	require.Equal(t, "retry me", got.Content)
	require.Len(t, env.framesFor(env.tenantA.ID), 1)
	require.Equal(t, 2, hooks) // both hooks, once each, after commit
}

// L-03: a duplicate redelivery has no side effects — no second
// broadcast, no hooks, no content change. The same message ID on
// another tenant's device is independent, and neither tenant can see
// the other's row.
func TestIngestDuplicateNoSideEffectsCrossTenantIndependent(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	hooks := 0
	env.ingest.BusinessHoursHook = func(context.Context, string, service.IngestEvent) { hooks++ }
	env.ingest.CloseRatingHook = func(context.Context, string, service.IngestEvent) { hooks++ }

	evtA := service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "dup-1", "once", false),
	}
	require.NoError(t, env.ingest.Ingest(ctx, evtA))
	evtA.Message = inboundMsg(inboxDevA, inboxChatA1, "dup-1", "twice", false)
	require.NoError(t, env.ingest.Ingest(ctx, evtA))
	require.Len(t, env.framesFor(env.tenantA.ID), 1)
	require.Equal(t, 2, hooks)
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "dup-1")
	require.NoError(t, err)
	require.Equal(t, "once", got.Content)

	// Same message ID + chat on tenant B's device: independent claim.
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevB, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevB, inboxChatA1, "dup-1", "b copy", false),
	}))
	require.Len(t, env.framesFor(env.tenantB.ID), 1)
	gotB, err := env.st.GetCachedMessage(ctx, env.tenantB.ID, "", inboxDevB, inboxChatA1, "dup-1")
	require.NoError(t, err)
	require.Equal(t, "b copy", gotB.Content)
	// Cross-tenant reads are indistinguishable from missing.
	_, err = env.st.GetCachedMessage(ctx, env.tenantB.ID, "", inboxDevA, inboxChatA1, "dup-1")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevB, inboxChatA1, "dup-1")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// L-03 tombstone: a late message for a deleted chat is dropped (no
// row, no broadcast, no hooks) and its redelivery stays dropped; a
// message newer than the deletion persists and broadcasts.
func TestIngestTombstoneLateDroppedNewerPersists(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	hooks := 0
	env.ingest.BusinessHoursHook = func(context.Context, string, service.IngestEvent) { hooks++ }
	env.ingest.CloseRatingHook = func(context.Context, string, service.IngestEvent) { hooks++ }

	deletedAt := time.Now().Add(-time.Hour)
	_, err := env.st.ExecForTest(ctx, `
INSERT INTO deleted_chats (tenant_id, connection_id, device_id, chat_jid, deleted_at_ms, deleted_by_name, created_at)
VALUES (?, '', ?, ?, ?, 'test', ?)`,
		env.tenantA.ID, inboxDevA, inboxChatA1, deletedAt.UnixMilli(), deletedAt.Unix())
	require.NoError(t, err)

	lateMsg := inboundMsg(inboxDevA, inboxChatA1, "late-1", "late", false)
	lateMsg.Timestamp = deletedAt.Add(-time.Minute).UTC().Format(time.RFC3339)
	lateMsg.TimestampMs = deletedAt.Add(-time.Minute).UnixMilli()
	late := service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1, Message: lateMsg,
	}
	require.NoError(t, env.ingest.Ingest(ctx, late))
	require.NoError(t, env.ingest.Ingest(ctx, late)) // redelivery stays dropped
	require.Empty(t, env.framesFor(env.tenantA.ID))
	require.Equal(t, 0, hooks)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "late-1")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Newer than the deletion: persists, broadcasts, hooks.
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "fresh-1", "back", false),
	}))
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "fresh-1")
	require.NoError(t, err)
	require.Equal(t, "back", got.Content)
	require.Len(t, env.framesFor(env.tenantA.ID), 1)
	require.Equal(t, 2, hooks)
}

// L-03 lifecycle: Start runs the dedup purge (expired gateway
// fingerprints + idempotency keys, all tenants; fresh rows survive),
// Stop ends it — no purge after Stop, no leaked goroutine.
func TestEventIngestPurgeLifecycle(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	seedGateway := func(tenantID, fingerprint string, receivedAt time.Time) {
		t.Helper()
		claimed, err := env.st.ClaimGatewayEvent(ctx, tenantID, fingerprint)
		require.NoError(t, err)
		require.True(t, claimed)
		_, err = env.st.ExecForTest(ctx,
			`UPDATE processed_gateway_events SET received_at = ? WHERE tenant_id = ? AND fingerprint = ?`,
			receivedAt.UnixMilli(), tenantID, fingerprint)
		require.NoError(t, err)
	}
	seedGateway(env.tenantA.ID, "fp-purge-a", now.Add(-25*time.Hour))
	seedGateway(env.tenantB.ID, "fp-purge-b", now.Add(-25*time.Hour))
	seedGateway(env.tenantA.ID, "fp-keep-a", now.Add(-time.Hour))

	// Expired pending idempotency key (claiming it reports in-progress
	// until the purge removes it, then it claims fresh).
	meta := store.IdempotencyMeta{UserID: env.userA.ID, DeviceID: inboxDevA, ChatJID: inboxChatA1, Kind: "text"}
	outcome, _, err := env.st.ClaimIdempotencyKey(ctx, env.tenantA.ID, "k-purge", meta)
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
	_, err = env.st.ExecForTest(ctx,
		`UPDATE sent_message_idempotency SET expires_at = ? WHERE tenant_id = ? AND idempotency_key = ?`,
		now.Add(-time.Hour).UnixMilli(), env.tenantA.ID, "k-purge")
	require.NoError(t, err)

	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st),
		&fakeBroadcaster{}, service.WithDedupPurgeInterval(10*time.Millisecond))
	ingest.Start()

	// Expired rows purge across tenants (claimable again afterwards).
	require.Eventually(t, func() bool {
		claimed, err := env.st.ClaimGatewayEvent(ctx, env.tenantA.ID, "fp-purge-a")
		return err == nil && claimed
	}, 5*time.Second, 10*time.Millisecond)
	// Tenant B too — Eventually, not immediately: the purge walks
	// tenants sequentially (not one atomic delete), so tenant A
	// becoming claimable does not prove tenant B's row is gone
	// yet. The immediate claim was the merge-CI flake on #263
	// (TestEventIngestPurgeLifecycle, events_test.go:562).
	require.Eventually(t, func() bool {
		claimed, err := env.st.ClaimGatewayEvent(ctx, env.tenantB.ID, "fp-purge-b")
		return err == nil && claimed
	}, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		outcome, _, err := env.st.ClaimIdempotencyKey(ctx, env.tenantA.ID, "k-purge", meta)
		return err == nil && outcome == store.ClaimClaimed
	}, 5*time.Second, 10*time.Millisecond)
	// The fresh fingerprint survived the purge.
	claimed, err := env.st.ClaimGatewayEvent(ctx, env.tenantA.ID, "fp-keep-a")
	require.NoError(t, err)
	require.False(t, claimed)

	ingest.Stop()

	// After Stop nothing purges: a newly expired row stays claimed
	// across several would-be intervals.
	seedGateway(env.tenantA.ID, "fp-after-stop", now.Add(-25*time.Hour))
	time.Sleep(60 * time.Millisecond)
	claimed, err = env.st.ClaimGatewayEvent(ctx, env.tenantA.ID, "fp-after-stop")
	require.NoError(t, err)
	require.False(t, claimed)
}

// L-05: Stop drains queued events — everything accepted before Stop
// is persisted and broadcast before Stop returns, with no waiting
// afterwards. Stop is idempotent.
func TestEventIngestStopDrainsQueuedEvents(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st),
		&fakeBroadcaster{onBroadcast: func(tenantID string, ev ws.WsEvent) {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.frames = append(env.frames, broadcastedFrame{tenantID, ev})
		}}, service.WithQueueSize(8))
	ingest.Start()
	for _, id := range []string{"drain-1", "drain-2", "drain-3"} {
		require.True(t, ingest.Enqueue(service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
			Message: inboundMsg(inboxDevA, inboxChatA1, id, "queued "+id, false),
		}))
	}
	ingest.Stop()

	// No Eventually: by the time Stop returned, all three landed.
	for _, id := range []string{"drain-1", "drain-2", "drain-3"} {
		got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, id)
		require.NoError(t, err)
		require.Equal(t, "queued "+id, got.Content)
	}
	require.Len(t, env.framesFor(env.tenantA.ID), 3)
	require.Equal(t, int64(0), ingest.DroppedEvents())

	ingest.Stop() // repeated Stop: safe, no panic, no re-drain
	require.Len(t, env.framesFor(env.tenantA.ID), 3)
}

// L-05: enqueue after Stop is refused, counted and recorded durably
// (reason "stopped"); Stop before Start is safe and also drains.
func TestEventIngestEnqueueAfterStopDroppedAndRecorded(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st), &fakeBroadcaster{})
	ingest.Start()
	ingest.Stop()

	require.False(t, ingest.Enqueue(service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "after-stop", "late", false),
	}))
	require.Equal(t, int64(1), ingest.DroppedEvents())
	// The record is written asynchronously even though the pipeline
	// is stopped; a repeated Stop also flushes it deterministically.
	ingest.Stop()
	drops, err := env.st.ListIngestDrops(ctx, env.tenantA.ID, 10)
	require.NoError(t, err)
	require.Len(t, drops, 1)
	require.Equal(t, "after-stop", drops[0].MessageID)
	require.Equal(t, "stopped", drops[0].Reason)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "after-stop")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Stop before Start: safe, drains what was accepted, and a later
	// Start does not resurrect the pipeline.
	never := service.NewEventIngest(env.st, service.NewTenantService(env.st), &fakeBroadcaster{})
	require.True(t, never.Enqueue(service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "pre-start", "queued", false),
	}))
	never.Stop()
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "pre-start")
	require.NoError(t, err)
	require.Equal(t, "queued", got.Content)
	never.Start()
	require.False(t, never.Enqueue(service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "post-stop-start", "late", false),
	}))
	never.Stop()
	require.Equal(t, int64(1), never.DroppedEvents())
}

// L-05 cross-tenant: tenant A's drop records are invisible to tenant
// B (list and count), tenant B's own drops are its own, and an
// unknown-device drop leaks into neither tenant.
func TestIngestDropsCrossTenantInvisible(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	// Queue size 1, never started: first enqueue fills it, the rest
	// drop — one per tenant device plus one unknown device.
	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st),
		&fakeBroadcaster{}, service.WithQueueSize(1))
	require.True(t, ingest.Enqueue(service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "fill", "fill", false),
	}))
	for _, tc := range []struct{ device, id string }{
		{inboxDevA, "drop-a"},
		{inboxDevB, "drop-b"},
		{"000@s.whatsapp.net", "drop-unknown"},
	} {
		require.False(t, ingest.Enqueue(service.IngestEvent{
			DeviceID: tc.device, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
			Message: inboundMsg(tc.device, inboxChatA1, tc.id, "lost", false),
		}))
	}
	require.Equal(t, int64(3), ingest.DroppedEvents())
	ingest.Stop() // drains "fill", flushes all three drop records
	require.Equal(t, int64(0), ingest.DroppedUnrecordedEvents())

	dropsA, err := env.st.ListIngestDrops(ctx, env.tenantA.ID, 10)
	require.NoError(t, err)
	require.Len(t, dropsA, 1)
	require.Equal(t, "drop-a", dropsA[0].MessageID)
	require.Equal(t, env.tenantA.ID, dropsA[0].TenantID)

	dropsB, err := env.st.ListIngestDrops(ctx, env.tenantB.ID, 10)
	require.NoError(t, err)
	require.Len(t, dropsB, 1)
	require.Equal(t, "drop-b", dropsB[0].MessageID)

	countA, err := env.st.CountIngestDrops(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), countA)
	countB, err := env.st.CountIngestDrops(ctx, env.tenantB.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), countB)
	// The unknown-device drop exists durably but under no tenant:
	// neither list above contains it, and the counts sum to 2 of 3.
}

// L-05 fix round: a producer enqueueing continuously through Stop
// must not hang Stop (flush waits only for its snapshot, not for
// quiescence), accepted events are all ingested (none abandoned),
// and once the producer halts every refused drop is accounted:
// durable rows + unrecorded == DroppedEvents.
func TestEventIngestStopReturnsUnderContinuousProducer(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()

	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st),
		&fakeBroadcaster{onBroadcast: func(tenantID string, ev ws.WsEvent) {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.frames = append(env.frames, broadcastedFrame{tenantID, ev})
		}}, service.WithQueueSize(4))
	ingest.Start()

	var accepted, refused atomic.Int64
	halt := make(chan struct{})
	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		for i := 0; ; i++ {
			select {
			case <-halt:
				return
			default:
			}
			id := fmt.Sprintf("prod-%d", i)
			if ingest.Enqueue(service.IngestEvent{
				DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
				Message: inboundMsg(inboxDevA, inboxChatA1, id, "x", false),
			}) {
				accepted.Add(1)
			} else {
				refused.Add(1)
			}
			runtime.Gosched()
		}
	}()

	// Let the producer fill the queue and start dropping, then Stop
	// while it is still enqueueing: Stop must return within the
	// bound despite continuous post-Stop refusals.
	require.Eventually(t, func() bool { return refused.Load() > 0 },
		5*time.Second, time.Millisecond)
	stopped := make(chan struct{})
	go func() {
		ingest.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return under continuous producer")
	}

	// Producer is still refusing after Stop returned (snapshot
	// semantics: those drops are async, they did not block Stop).
	refusedAtStop := refused.Load()
	require.Eventually(t, func() bool { return refused.Load() > refusedAtStop },
		5*time.Second, time.Millisecond)
	close(halt)
	<-producerDone

	// Final Stop flushes every remaining refusal; accounting is
	// exact and every accepted event was ingested + broadcast.
	ingest.Stop()
	require.Equal(t, refused.Load(), ingest.DroppedEvents())
	durable, err := env.st.CountIngestDrops(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, ingest.DroppedEvents(), durable+ingest.DroppedUnrecordedEvents(),
		"durable %d + unrecorded %d != dropped %d",
		durable, ingest.DroppedUnrecordedEvents(), ingest.DroppedEvents())
	require.Equal(t, accepted.Load(), int64(len(env.framesFor(env.tenantA.ID))),
		"accepted events must all be ingested before Stop returns")
}

// TestIngestWebhookErrorClassification pins the L-29 classification
// at the service seam: permanent drops return nil (route answers
// 200/204), malformed envelopes wrap ErrWebhookMalformed (400), and
// transient store failures propagate as plain errors (503, sender
// redelivers) instead of being masked as unknown-device drops.
func TestIngestWebhookErrorClassification(t *testing.T) {
	ctx := context.Background()
	msgEnv := func(deviceID string) service.GowaWebhookEnvelope {
		return service.GowaWebhookEnvelope{
			Event: "message", DeviceID: deviceID,
			Payload: map[string]any{
				"id": "wh-cls", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
				"timestamp":  time.Now().UTC().Format(time.RFC3339),
				"is_from_me": false, "body": "classified",
			},
		}
	}

	// Permanent: unknown device, no connection scope → nil drop.
	env := newIngestEnv(t)
	require.NoError(t, env.ingest.IngestWebhook(ctx, "", msgEnv("0000000000@s.whatsapp.net")))
	require.Empty(t, env.framesFor(env.tenantA.ID))

	// Malformed: message payload without an id, and envelope
	// without a device id → ErrWebhookMalformed.
	noID := msgEnv(inboxDevA)
	delete(noID.Payload, "id")
	err := env.ingest.IngestWebhook(ctx, "", noID)
	require.ErrorIs(t, err, service.ErrWebhookMalformed)
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{Event: "message"})
	require.ErrorIs(t, err, service.ErrWebhookMalformed)

	// Transient: device-tenant lookup failure inside Ingest must
	// propagate, not drop as "unknown device". Dropping the table
	// makes the lookup fail with a store error, not ErrNotFound.
	envLookup := newIngestEnv(t)
	_, err = envLookup.st.ExecForTest(ctx, "DROP TABLE tenant_devices")
	require.NoError(t, err)
	err = envLookup.ingest.IngestWebhook(ctx, "", msgEnv(inboxDevA))
	require.Error(t, err)
	require.NotErrorIs(t, err, service.ErrWebhookMalformed)

	// Transient: connection-tenant lookup failure in the
	// cross-tenant guard must propagate, not drop as cross-tenant.
	envConn := newIngestEnv(t)
	gateways := service.NewGatewayService(envConn.st)
	connA, err := gateways.CreateConnection(envConn.ctxA, service.GatewayConnectionInput{
		Name: "Acme Remote", URL: "http://127.0.0.1:9/", WebhookSecret: "acme-secret", Enabled: false,
	})
	require.NoError(t, err)
	_, err = envConn.st.ExecForTest(ctx, "DROP TABLE gowa_connections")
	require.NoError(t, err)
	err = envConn.ingest.IngestWebhook(ctx, connA.ID, msgEnv(inboxDevA))
	require.Error(t, err)
	require.NotErrorIs(t, err, service.ErrWebhookMalformed)
	require.Empty(t, envConn.framesFor(envConn.tenantA.ID))
}

// reactionEvt is one inbound reaction from the same actor, for the
// B1 redelivery tests below.
func reactionEvt(messageID, emoji string, ts time.Time) service.IngestEvent {
	return service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_REACTION", ChatJID: inboxChatA1,
		Reaction: &service.ReactionChange{
			ChatJID: inboxChatA1, MessageID: messageID, ActorJID: "999@s.whatsapp.net",
			Emoji: emoji, IsFromMe: false, Timestamp: ts,
		},
	}
}

// failReactionMerge installs an aborting trigger on cached_messages
// UPDATEs so the reactions_json merge fails after the change row has
// persisted (the L-29 partial-failure shape); the returned func
// clears the fault.
func failReactionMerge(t *testing.T, env *ingestEnv) func() {
	t.Helper()
	ctx := context.Background()
	_, err := env.st.ExecForTest(ctx, `CREATE TRIGGER lite_test_reaction_merge_fault
		BEFORE UPDATE ON cached_messages
		BEGIN SELECT RAISE(ABORT, 'injected merge failure'); END`)
	require.NoError(t, err)
	return func() {
		_, err := env.st.ExecForTest(ctx, "DROP TRIGGER lite_test_reaction_merge_fault")
		require.NoError(t, err)
	}
}

// TestReactionMergeFailureRedeliveryCompletesMerge is B1 test (a):
// the first delivery persists the change row but the cached merge
// fails, so Ingest errors (the webhook route answers 503); the
// redelivery sees the change as unchanged yet must still complete
// the merge into reactions_json.
func TestReactionMergeFailureRedeliveryCompletesMerge(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "r1", "react to me", false),
	}))

	ts := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clearFault := failReactionMerge(t, env)
	require.Error(t, env.ingest.Ingest(ctx, reactionEvt("r1", "👍", ts)))
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "r1")
	require.NoError(t, err)
	require.NotContains(t, got.ReactionsJSON, "👍")

	// Fault clears: redelivery of the same event completes the merge.
	clearFault()
	require.NoError(t, env.ingest.Ingest(ctx, reactionEvt("r1", "👍", ts)))
	got, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "r1")
	require.NoError(t, err)
	require.Contains(t, got.ReactionsJSON, "👍")

	// A reaction on a message that was never cached is not an error:
	// the change row alone is enough.
	require.NoError(t, env.ingest.Ingest(ctx, reactionEvt("never-cached", "👍", ts)))
}

// TestStaleReactionRedeliveryDoesNotRegress is B1 test (b), the exact
// reviewer sequence: 👍 at ts1 fails its merge (503), ❤️ at ts2
// merges fine, then the redelivered ts1 must not regress
// reactions_json (or the broadcast) back to 👍.
func TestStaleReactionRedeliveryDoesNotRegress(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "r2", "react to me", false),
	}))

	ts1 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ts2 := ts1.Add(time.Minute)

	clearFault := failReactionMerge(t, env)
	require.Error(t, env.ingest.Ingest(ctx, reactionEvt("r2", "👍", ts1)))
	clearFault()

	require.NoError(t, env.ingest.Ingest(ctx, reactionEvt("r2", "❤️", ts2)))
	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "r2")
	require.NoError(t, err)
	require.Contains(t, got.ReactionsJSON, "❤️")

	// The stale ts1 redelivery: acknowledged, but the display stays ❤️.
	require.NoError(t, env.ingest.Ingest(ctx, reactionEvt("r2", "👍", ts1)))
	got, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "r2")
	require.NoError(t, err)
	require.Contains(t, got.ReactionsJSON, "❤️")
	require.NotContains(t, got.ReactionsJSON, "👍")

	frames := env.framesFor(env.tenantA.ID)
	last := frames[len(frames)-1]
	require.Equal(t, "MESSAGE_REACTION", last.Code)
	result, ok := last.Result.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "❤️", result["emoji"],
		"stale redelivery must broadcast the persisted emoji, not its own payload")
}

// TestIngestWebhookStripsRawPayload is the service-layer half of the
// defensive strip: even a direct IngestWebhook caller cannot carry
// payload.raw (upstream WHATSAPP_WEBHOOK_INCLUDE_RAW: media keys,
// messageSecret, no tenant isolation) into storage or WS broadcast.
// The envelope map itself is cleaned, other fields ingest as before,
// and a no-raw event is unaffected.
func TestIngestWebhookStripsRawPayload(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	const sentinel = "FAKE-RAW-SECRET-DO-NOT-LEAK"

	payload := map[string]any{
		"id": "wh-raw", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
		"sender_display_name": "N", "timestamp": time.Now().UTC().Format(time.RFC3339),
		"is_from_me": false, "body": "via webhook",
		"raw": map[string]any{
			"info": map[string]any{"ID": "wh-raw"},
			"message": map[string]any{
				"imageMessage":  map[string]any{"mediaKey": sentinel},
				"messageSecret": sentinel,
			},
		},
	}
	err := env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message", DeviceID: inboxDevA, Payload: payload,
	})
	require.NoError(t, err)
	_, hasRaw := payload["raw"]
	require.False(t, hasRaw, "payload.raw must be stripped from the envelope")

	got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "wh-raw")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)
	require.NotContains(t, fmt.Sprintf("%+v", got), sentinel)

	frames := env.framesFor(env.tenantA.ID)
	require.Len(t, frames, 1)
	require.Equal(t, "MESSAGE_RECEIVED", frames[0].Code)
	require.NotContains(t, fmt.Sprintf("%+v", frames), sentinel)
	require.Empty(t, env.framesFor(env.tenantB.ID))

	// An event without raw ingests exactly as before.
	err = env.ingest.IngestWebhook(ctx, "", service.GowaWebhookEnvelope{
		Event: "message", DeviceID: inboxDevA,
		Payload: map[string]any{
			"id": "wh-plain", "chat_id": inboxChatA1, "from": "999@s.whatsapp.net",
			"timestamp":  time.Now().UTC().Format(time.RFC3339),
			"is_from_me": false, "body": "plain",
		},
	})
	require.NoError(t, err)
	got, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "wh-plain")
	require.NoError(t, err)
	require.Equal(t, "plain", got.Content)
	require.Len(t, env.framesFor(env.tenantA.ID), 2)
}
