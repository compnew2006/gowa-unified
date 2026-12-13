package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Instinct PR #97 evaluation (2026-12-13): pinned chats sat below
// unpinned ones on a single page and only rose after «load more»,
// because pinned-first was a UI re-sort applied only when merging
// pages — and that re-sort also diverged from the API's parsed-time
// order. Pinned-first is the established design (audit §6: WhatsApp
// order, UI merge sort pinned → pinned_at → time), so it now lives
// in the backend sort, before pagination: single-page and
// multi-page agree, and a size-N walk yields the full order once.
func TestListChatsPinnedFirstBeforePagination(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	// Six unpinned, newest first; two pinned older than all of them.
	var unpinned []string
	for i := 0; i < 6; i++ {
		jid := fmt.Sprintf("7000000000%d@s.whatsapp.net", i)
		ts := base.Add(-time.Duration(i) * time.Hour)
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: fmt.Sprintf("Unpinned %d", i),
			LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
		unpinned = append(unpinned, jid)
	}
	const (
		pinnedOlderPin = "70000000010@s.whatsapp.net" // pinned earlier
		pinnedNewerPin = "70000000011@s.whatsapp.net" // pinned later, older message
	)
	for _, seed := range []struct {
		jid string
		ts  time.Time
	}{
		{pinnedOlderPin, base.Add(-24 * time.Hour)},
		{pinnedNewerPin, base.Add(-48 * time.Hour)},
	} {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: seed.jid, Name: "Pinned " + seed.jid,
			LastMessageTime: seed.ts, CreatedAt: seed.ts, UpdatedAt: seed.ts,
		}))
	}
	_, err := env.st.SetChatPinState(ctx, env.tenantA.ID, "", inboxDevA, pinnedOlderPin, true, 1_700_000_000_000)
	require.NoError(t, err)
	_, err = env.st.SetChatPinState(ctx, env.tenantA.ID, "", inboxDevA, pinnedNewerPin, true, 1_700_000_500_000)
	require.NoError(t, err)

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	// Universe: Alice + Bob (seeded, ~now, unpinned) + the 8 above.
	require.Equal(t, 10, res.Total)
	// Pinned first on the single page, most-recently-pinned first
	// (the old UI merge order), ahead of every unpinned chat —
	// including the seeded ~now ones.
	require.Equal(t, pinnedNewerPin, res.Data[0].JID)
	require.Equal(t, pinnedOlderPin, res.Data[1].JID)
	require.True(t, res.Data[0].IsPinned && res.Data[1].IsPinned)
	var gotUnpinned []string
	for _, c := range res.Data[2:] {
		require.False(t, c.IsPinned)
		for _, jid := range unpinned {
			if c.JID == jid {
				gotUnpinned = append(gotUnpinned, c.JID)
			}
		}
	}
	require.Equal(t, unpinned, gotUnpinned, "unpinned keep parsed-time order")

	// Size-2 pagination walks the same order exactly once — the
	// pinned pair leads page 1 and never repeats on later pages.
	var walked []string
	for offset := 0; ; offset += 2 {
		page, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 2, Offset: offset})
		require.NoError(t, err)
		if len(page.Data) == 0 {
			break
		}
		for _, c := range page.Data {
			walked = append(walked, c.JID)
		}
		require.Less(t, offset, 20, "pagination must terminate")
	}
	var full []string
	for _, c := range res.Data {
		full = append(full, c.JID)
	}
	require.Equal(t, full, walked)

	// Cross-tenant: tenant B's list is untouched by A's pins.
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 1, resB.Total)
	require.Equal(t, inboxChatB1, resB.Data[0].JID)
	require.False(t, resB.Data[0].IsPinned)
}

// A pinned chat older than the per-device collection cap (1000
// newest matching DMs) must still lead the first page: pinned-first
// is global, not "pinned among the collected window". Pin state is
// batched before the scan, so collection can exempt pinned chats
// from the cap the way favourites/unread already filter ahead of it.
func TestListChatsPinnedBeyondCollectionCapStillFirst(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	const pinnedOld = "70000000999@s.whatsapp.net"
	old := base.Add(-24 * 365 * time.Hour)
	require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: inboxDevA, JID: pinnedOld, Name: "Pinned Old",
		LastMessageTime: old, CreatedAt: old, UpdatedAt: old,
	}))
	_, err := env.st.SetChatPinState(ctx, env.tenantA.ID, "", inboxDevA, pinnedOld, true, 1_700_000_000_000)
	require.NoError(t, err)
	for i := 0; i < 1005; i++ {
		ts := base.Add(-time.Duration(i) * time.Minute)
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID:        inboxDevA,
			JID:             fmt.Sprintf("8%09d@s.whatsapp.net", i),
			Name:            fmt.Sprintf("Bulk %d", i),
			LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 1005+1+2, res.Total) // bulk + pinned + seeded Alice/Bob
	require.Equal(t, pinnedOld, res.Data[0].JID)
	require.True(t, res.Data[0].IsPinned)
}
