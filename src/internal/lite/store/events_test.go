package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR6 (send/WS) store tests: cached_messages population (real seqs),
// seq-based unread counts, last-message previews, gateway-event dedup.
// Mirrors Lite server/db/messages-repo.ts (upsertCachedMessages,
// nextMessageSeq), messages-unread.ts (countUnreadScoped) and
// messages-previews.ts (getLastMessagePreviews).

const (
	evTenantA = "tnt_ev_a"
	evTenantB = "tnt_ev_b"
	evDevice  = "111@s.whatsapp.net"
	evChat1   = "333@s.whatsapp.net"
	evChat2   = "444@s.whatsapp.net"
)

func evMsg(id, chat, content string, fromMe bool, ts time.Time) store.CachedMessage {
	return store.CachedMessage{
		ConnectionID: "", DeviceID: evDevice, ChatJID: chat, ID: id,
		SenderJID: "999@s.whatsapp.net", SenderDisplayName: "N",
		Content: content, Timestamp: ts.UTC().Format(time.RFC3339),
		TimestampMs: ts.UnixMilli(), IsFromMe: fromMe,
	}
}

func TestCachedMessagesAssignGlobalSeqs(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()

	stored, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "hello", false, now.Add(-time.Minute)),
		evMsg("m2", evChat1, "world", false, now),
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)
	require.Len(t, stored, 2)
	require.Greater(t, stored[0].Seq, int64(0))
	require.Equal(t, stored[0].Seq+1, stored[1].Seq)

	// Re-upserting the same message keeps its seq (no new row, no new seq).
	stored2, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "hello edited", false, now.Add(-time.Minute)),
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Len(t, stored2, 1)
	require.Equal(t, stored[0].Seq, stored2[0].Seq)
	require.Equal(t, "hello edited", stored2[0].Content)

	// The global max seq is the read-seq source (Lite markChatReadForUser).
	max, err := st.MaxCachedSeq(ctx)
	require.NoError(t, err)
	require.Equal(t, stored[1].Seq, max)

	// A second tenant's messages continue the same global seq space.
	storedB, err := st.UpsertCachedMessages(ctx, evTenantB, []store.CachedMessage{
		evMsg("mb1", evChat1, "other tenant", false, now),
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Equal(t, max+1, storedB[0].Seq)
}

func TestCachedMessagesUnreadCandidateAndRevoke(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()

	// From-me messages are never unread candidates; inbound ones are.
	_, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "inbound", false, now.Add(-time.Minute)),
		evMsg("m2", evChat1, "mine", true, now),
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	// Revoking the inbound message removes it from unread counts.
	revoked, err := st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "m1", "me", now, true)
	require.NoError(t, err)
	require.True(t, revoked)
	got, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "m1")
	require.NoError(t, err)
	require.True(t, got.IsRevoked)
	require.Equal(t, "me", got.RevokedBy)

	// A delete-for-me of a message that was never cached is a no-op (false).
	revoked, err = st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "nope", "me", now, false)
	require.NoError(t, err)
	require.False(t, revoked)
}

func TestUnreadCountsAreSeqBased(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	mustUserWithID(t, st, 7, evTenantA)

	// Chat 1: two inbound messages; chat 2: one inbound + one from-me.
	_, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "one", false, now.Add(-3*time.Minute)),
		evMsg("m2", evChat1, "two", false, now.Add(-2*time.Minute)),
		evMsg("m3", evChat2, "three", false, now.Add(-time.Minute)),
		evMsg("m4", evChat2, "mine", true, now),
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	refs := []store.CachedChatRef{
		{ConnectionID: "", DeviceID: evDevice, ChatJID: evChat1},
		{ConnectionID: "", DeviceID: evDevice, ChatJID: evChat2},
	}
	// No read-state row yet: Lite counts every unread candidate cached
	// after the user was created (messages-unread.ts). The test user
	// does not exist in users, so created_at is 0 and all candidates
	// count: chat 1 has two inbound, chat 2 has one (m4 is from-me).
	counts, err := st.GetUnreadCounts(ctx, evTenantA, 7, refs)
	require.NoError(t, err)
	require.Equal(t, 2, counts["::"+evDevice+"::"+evChat1])
	require.Equal(t, 1, counts["::"+evDevice+"::"+evChat2])

	// Read chat 1 up to the global max: its unread drops to 0, chat 2 stays 1.
	max, err := st.MaxCachedSeq(ctx)
	require.NoError(t, err)
	require.NoError(t, st.MarkChatRead(ctx, evTenantA, 7, "", evDevice, evChat1, max, now))
	counts, err = st.GetUnreadCounts(ctx, evTenantA, 7, refs)
	require.NoError(t, err)
	require.Equal(t, 0, counts["::"+evDevice+"::"+evChat1])
	require.Equal(t, 1, counts["::"+evDevice+"::"+evChat2])

	// A new inbound message in chat 1 (higher seq) is unread again.
	_, err = st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m5", evChat1, "later", false, now.Add(time.Minute)),
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)
	counts, err = st.GetUnreadCounts(ctx, evTenantA, 7, refs)
	require.NoError(t, err)
	require.Equal(t, 1, counts["::"+evDevice+"::"+evChat1])

	// Manual unread forces at least 1 even after a read.
	require.NoError(t, st.MarkChatUnread(ctx, evTenantA, 7, "", evDevice, evChat2))
	counts, err = st.GetUnreadCounts(ctx, evTenantA, 7, refs)
	require.NoError(t, err)
	require.Equal(t, 1, counts["::"+evDevice+"::"+evChat2])

	// Tenant B sees none of tenant A's unread counts.
	counts, err = st.GetUnreadCounts(ctx, evTenantB, 8, refs)
	require.NoError(t, err)
	require.Equal(t, 0, counts["::"+evDevice+"::"+evChat1])
	require.Equal(t, 0, counts["::"+evDevice+"::"+evChat2])
}

func TestLastMessagePreviews(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()

	_, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "old", false, now.Add(-3*time.Minute)),
		evMsg("m2", evChat1, "new", false, now.Add(-time.Minute)),
		evMsg("m3", evChat2, "only", true, now.Add(-2*time.Minute)),
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	// Revoke the newest message of chat 1: retention keeps it as
	// the preview, flagged revoked with its content.
	_, err = st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "m2", "me", now, true)
	require.NoError(t, err)

	refs := []store.CachedChatRef{
		{ConnectionID: "", DeviceID: evDevice, ChatJID: evChat1},
		{ConnectionID: "", DeviceID: evDevice, ChatJID: evChat2},
	}
	previews, err := st.GetLastMessagePreviews(ctx, evTenantA, refs)
	require.NoError(t, err)
	require.Equal(t, "new", previews["::"+evDevice+"::"+evChat1].Text)
	require.True(t, previews["::"+evDevice+"::"+evChat1].IsRevoked)
	require.NotEmpty(t, previews["::"+evDevice+"::"+evChat1].RevokedAt)
	require.Equal(t, "only", previews["::"+evDevice+"::"+evChat2].Text)

	// A media-only message (empty content, non-empty media_type) is a preview.
	media := evMsg("m4", evChat2, "", false, now)
	media.MediaType = "image"
	_, err = st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{media}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	previews, err = st.GetLastMessagePreviews(ctx, evTenantA, refs)
	require.NoError(t, err)
	require.Equal(t, "image", previews["::"+evDevice+"::"+evChat2].MediaType)

	// Tenant B gets no previews for tenant A's chats.
	previews, err = st.GetLastMessagePreviews(ctx, evTenantB, refs)
	require.NoError(t, err)
	require.Empty(t, previews)
}

func TestGatewayEventClaimDedups(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// First sight claims the fingerprint; a redelivery is dropped.
	claimed, err := st.ClaimGatewayEvent(ctx, evTenantA, "fp-a")
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = st.ClaimGatewayEvent(ctx, evTenantA, "fp-a")
	require.NoError(t, err)
	require.False(t, claimed)

	// The same fingerprint in another tenant is independent.
	claimed, err = st.ClaimGatewayEvent(ctx, evTenantB, "fp-a")
	require.NoError(t, err)
	require.True(t, claimed)

	// Old fingerprints purge (24h retention, Lite gateway-events-repo.ts).
	n, err := st.PurgeExpiredGatewayEvents(ctx, evTenantA, time.Now().Add(-25*time.Hour))
	require.NoError(t, err)
	require.Equal(t, int64(0), n)
	_, err = st.ExecForTest(ctx,
		"UPDATE processed_gateway_events SET received_at = ? WHERE tenant_id = ? AND fingerprint = ?",
		time.Now().Add(-25*time.Hour).UnixMilli(), evTenantA, "fp-a")
	require.NoError(t, err)
	n, err = st.PurgeExpiredGatewayEvents(ctx, evTenantA, time.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

func TestRecordSentMessageMarksRead(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	mustUserWithID(t, st, 7, evTenantA)

	// Two inbound messages, then a sent message: the send marks the chat
	// read up to and including the sent message's seq.
	_, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "inbound", false, now.Add(-time.Minute)),
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)
	seq, err := st.RecordSentMessage(ctx, evTenantA, 7, evMsg("sent-1", evChat1, "reply", true, now))
	require.NoError(t, err)
	require.Greater(t, seq, int64(0))

	rs, err := st.GetChatReadState(ctx, evTenantA, 7, "", evDevice, evChat1)
	require.NoError(t, err)
	require.NotNil(t, rs)
	require.Equal(t, seq, rs.LastReadSeq)
	require.False(t, rs.ManualUnread)

	// The sent message itself is cached with is_from_me.
	got, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "sent-1")
	require.NoError(t, err)
	require.True(t, got.IsFromMe)
	require.Equal(t, "reply", got.Content)
}

// TestRecordSentMessageSystemUserZero (S4 cache blocker): a system
// send (away reply / rating prompt) has no user, so userID 0 must
// cache the message WITHOUT a user_chat_read_states row — that
// table's user_id FK to users(id) otherwise rolls the whole
// transaction back and the sent message row is lost.
func TestRecordSentMessageSystemUserZero(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()

	seq, err := st.RecordSentMessage(ctx, evTenantA, 0, evMsg("sys-1", evChat1, "away reply", true, now))
	require.NoError(t, err)
	require.Greater(t, seq, int64(0))

	got, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "sys-1")
	require.NoError(t, err, "system-sent message must stay cached")
	require.True(t, got.IsFromMe)
	require.Equal(t, "away reply", got.Content)

	_, err = st.GetChatReadState(ctx, evTenantA, 0, "", evDevice, evChat1)
	require.ErrorIs(t, err, store.ErrNotFound, "no read-state row may be written for user 0")
}

// TestPruneCachedMessagesForRemovedDevices (PR18, spec D32 R-B5):
// rows whose device_id has no tenant_devices row for the tenant are
// pruned; rows for a mapped (live) device are kept; another tenant's
// rows are never touched.
func TestPruneCachedMessagesForRemovedDevices(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()

	const (
		liveA  = "live-dev-a"
		goneA  = "gone-dev-a"
		liveB  = "live-dev-b"
		goneB  = "gone-dev-b"
		groupA = "111111111111-1111111111@g.us"
		groupB = "222222222222-2222222222@g.us"
		chatA  = "333@s.whatsapp.net"
	)
	require.NoError(t, st.MapDevice(ctx, liveA, evTenantA, ""))
	require.NoError(t, st.MapDevice(ctx, liveB, evTenantB, ""))

	seed := func(tenant, device, chat, id string) {
		_, err := st.UpsertCachedMessages(ctx, tenant, []store.CachedMessage{
			{ConnectionID: "", DeviceID: device, ChatJID: chat, ID: id,
				Content: "hi", TimestampMs: now.UnixMilli()},
		}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
		require.NoError(t, err)
	}
	// Tenant A: live group + live 1:1, stale group + stale 1:1.
	seed(evTenantA, liveA, groupA, "a-live-group")
	seed(evTenantA, liveA, chatA, "a-live-dm")
	seed(evTenantA, goneA, groupA, "a-gone-group")
	seed(evTenantA, goneA, chatA, "a-gone-dm")
	// Tenant B: live group + stale group (must survive A's prune).
	seed(evTenantB, liveB, groupB, "b-live-group")
	seed(evTenantB, goneB, groupB, "b-gone-group")

	refsA, err := st.ListCachedGroupChatRefs(ctx, evTenantA, nil)
	require.NoError(t, err)
	require.Len(t, refsA, 2) // live + stale group refs before pruning

	pruned, err := st.PruneCachedMessagesForRemovedDevices(ctx, evTenantA)
	require.NoError(t, err)
	require.Equal(t, int64(2), pruned) // the stale device's 2 rows

	// Stale rows gone, live rows kept (group ref + direct read).
	refsA, err = st.ListCachedGroupChatRefs(ctx, evTenantA, nil)
	require.NoError(t, err)
	require.Len(t, refsA, 1)
	require.Equal(t, liveA, refsA[0].DeviceID)
	_, err = st.GetCachedMessage(ctx, evTenantA, "", goneA, groupA, "a-gone-group")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetCachedMessage(ctx, evTenantA, "", goneA, chatA, "a-gone-dm")
	require.ErrorIs(t, err, store.ErrNotFound)
	kept, err := st.GetCachedMessage(ctx, evTenantA, "", liveA, chatA, "a-live-dm")
	require.NoError(t, err)
	require.Equal(t, "hi", kept.Content)

	// Tenant B untouched: its stale group ref is still there.
	refsB, err := st.ListCachedGroupChatRefs(ctx, evTenantB, nil)
	require.NoError(t, err)
	require.Len(t, refsB, 2)

	// Second run is a no-op (idempotent).
	pruned, err = st.PruneCachedMessagesForRemovedDevices(ctx, evTenantA)
	require.NoError(t, err)
	require.Equal(t, int64(0), pruned)
}
