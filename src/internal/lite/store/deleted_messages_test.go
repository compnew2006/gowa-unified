package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Deleted-for-everyone retention (owner order): content stays,
// flagged + timestamped; an unknown message leaves an empty
// placeholder; a delete-for-me of an unknown message leaves
// nothing; cleared history never resurrects; retained payload is
// immutable against later upserts/edits.
func TestDeletedMessageRetentionStore(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	_, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("known", evChat1, "secret price 500", false, now.Add(-time.Hour)),
		evMsg("older", evChat1, "older text", false, now.Add(-2*time.Hour)),
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	changed, err := st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "known", "999@s.whatsapp.net", now, true)
	require.NoError(t, err)
	require.True(t, changed)
	got, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "known")
	require.NoError(t, err)
	require.True(t, got.IsRevoked)
	require.Equal(t, "secret price 500", got.Content, "content retained")
	require.Equal(t, now.Format(time.RFC3339), got.RevokedAt)
	require.Equal(t, "999@s.whatsapp.net", got.RevokedBy)
	require.False(t, got.IsUnreadCandidate)

	// Idempotent: a second revoke keeps the first stamp.
	changed, err = st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "known", "other@s.whatsapp.net", now.Add(time.Hour), true)
	require.NoError(t, err)
	require.False(t, changed)
	got, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "known")
	require.NoError(t, err)
	require.Equal(t, now.Format(time.RFC3339), got.RevokedAt)

	// Edit-after-delete cannot overwrite the retained payload,
	// neither via upsert nor via the edit marker path.
	_, err = st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("known", evChat1, "tampered", false, now.Add(-time.Hour)),
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	edited, err := st.MarkCachedMessageEdited(ctx, evTenantA, "", evDevice, evChat1, "known", "tampered", now)
	require.NoError(t, err)
	require.False(t, edited)
	got, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "known")
	require.NoError(t, err)
	require.Equal(t, "secret price 500", got.Content)

	// Unknown delete-for-everyone: empty placeholder, no invented
	// content, sender = revoker, timestamp = revoke instant.
	changed, err = st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "ghost", "999@s.whatsapp.net", now.Add(time.Minute), true)
	require.NoError(t, err)
	require.True(t, changed)
	ghost, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "ghost")
	require.NoError(t, err)
	require.True(t, ghost.IsRevoked)
	require.Empty(t, ghost.Content)
	require.Empty(t, ghost.MediaType)
	require.Equal(t, "999@s.whatsapp.net", ghost.SenderJID)
	require.Equal(t, now.Add(time.Minute).Format(time.RFC3339), ghost.Timestamp)
	require.False(t, ghost.IsUnreadCandidate)

	// Unknown delete-for-me: no placeholder.
	changed, err = st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "ghost-me", "999@s.whatsapp.net", now, false)
	require.NoError(t, err)
	require.False(t, changed)
	_, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "ghost-me")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Cross-tenant revoke touches nothing.
	changed, err = st.MarkCachedMessageRevoked(ctx, evTenantB, "", evDevice, evChat1, "known", "x@s.whatsapp.net", now, false)
	require.NoError(t, err)
	require.False(t, changed)

	// Preview: latest is the placeholder -> flagged, empty text.
	previews, err := st.GetLastMessagePreviews(ctx, evTenantA, []store.CachedChatRef{
		{ConnectionID: "", DeviceID: evDevice, ChatJID: evChat1},
	})
	require.NoError(t, err)
	p := previews[store.CachedChatKey(store.CachedChatRef{ConnectionID: "", DeviceID: evDevice, ChatJID: evChat1})]
	require.True(t, p.IsRevoked)
	require.Empty(t, p.Text)
	require.Equal(t, now.Add(time.Minute).Format(time.RFC3339), p.RevokedAt)

	// Revoked list, newest first.
	revoked, err := st.ListRevokedCachedMessages(ctx, evTenantA, "", evDevice, evChat1)
	require.NoError(t, err)
	require.Len(t, revoked, 2)
	require.Equal(t, "ghost", revoked[0].ID)
	require.Equal(t, "known", revoked[1].ID)
}

func TestDeletedPlaceholderRespectsClearedHistory(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := st.UpsertCachedMessages(ctx, evTenantA, []store.CachedMessage{
		evMsg("m1", evChat1, "before clear", false, now.Add(-time.Hour)),
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	_, _, err = st.ClearChatData(ctx, evTenantA, "", evDevice, evChat1, now.UnixMilli())
	require.NoError(t, err)

	// A revoke stamped before the clear must not resurrect a stub.
	changed, err := st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "m1", "999@s.whatsapp.net", now.Add(-time.Minute), true)
	require.NoError(t, err)
	require.False(t, changed)
	_, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "m1")
	require.ErrorIs(t, err, store.ErrNotFound)

	// A revoke after the clear (new activity) does leave a stub.
	changed, err = st.MarkCachedMessageRevoked(ctx, evTenantA, "", evDevice, evChat1, "m2", "999@s.whatsapp.net", now.Add(time.Minute), true)
	require.NoError(t, err)
	require.True(t, changed)
}
