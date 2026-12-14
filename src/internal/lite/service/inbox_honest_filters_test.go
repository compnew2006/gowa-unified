package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Chats-list audit P1-6 (2026-12-13): the unread/favourites chips
// filtered only the loaded pages, and search promised "name or
// number" while the backend matched name only (GOWA name-LIKE /
// gateway search). Pins the server-side semantics: chips intersect
// tab/search for data+total, tab_counts keep their search/media
// scope (chips not applied, like list_id/assigned_to), phone search
// matches JID digits in the Lite scan (no GOWA SQL), an @lid is
// never matched as a phone, and everything stays tenant-scoped.
func TestListChatsHonestFiltersAndPhoneSearch(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	// Account older than the seeded history so the unread fallback
	// boundary admits it (as in the P0-2 test).
	env.userA.CreatedAt = now.Add(-24 * time.Hour)

	const (
		cairoChat = "201001234567@s.whatsapp.net"
		lidChat   = "999888777666@lid"
	)
	for jid, name := range map[string]string{cairoChat: "Cairo Shop", lidChat: "Lid Person"} {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: name,
			LastMessageTime: now.Add(-3 * time.Hour), CreatedAt: now, UpdatedAt: now,
		}))
	}

	list := func(q service.ChatListQuery) *service.UnifiedChatsResult {
		res, err := env.svc.ListChats(env.ctxA, env.sessionA(), q)
		require.NoError(t, err)
		return res
	}
	jids := func(res *service.UnifiedChatsResult) []string {
		out := []string{}
		for _, c := range res.Data {
			out = append(out, c.JID)
		}
		return out
	}

	// Phone search: full, partial, formatted, trunk-0, 00-prefix and
	// Arabic-Indic digits all find the number; name search is
	// unchanged and case-insensitive.
	for _, q := range []string{
		"201001234567", "1001234", "+20 100 123 4567", "01001234567",
		"00201001234567", "٢٠١٠٠١٢٣٤٥٦٧",
	} {
		res := list(service.ChatListQuery{Limit: 100, Search: q})
		require.Equal(t, []string{cairoChat}, jids(res), "search %q", q)
		require.Equal(t, 1, res.Total, "search %q", q)
		require.Equal(t, 1, res.TabCounts["all"], "search %q scopes tab_counts", q)
	}
	require.Equal(t, []string{inboxChatA1},
		jids(list(service.ChatListQuery{Limit: 100, Search: "ali"})))

	// An @lid is a linked identity, not a phone: its digits never
	// match a number search, its name still does.
	res := list(service.ChatListQuery{Limit: 100, Search: "999888777"})
	require.Empty(t, res.Data)
	require.Equal(t, 0, res.Total)
	require.Equal(t, []string{lidChat},
		jids(list(service.ChatListQuery{Limit: 100, Search: "Lid Person"})))

	// Cross-tenant: tenant A cannot find tenant B's number or name;
	// tenant B finds its own by number.
	res = list(service.ChatListQuery{Limit: 100, Search: "5555555555"})
	require.Empty(t, res.Data)
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(),
		service.ChatListQuery{Limit: 100, Search: "5555"})
	require.NoError(t, err)
	require.Equal(t, []string{inboxChatB1}, jids(resB))

	// Favourites chip: server-side over the whole set, total is the
	// chip-filtered truth, tab_counts keep their un-chipped scope.
	require.NoError(t, env.svc.SetChatFavourite(env.ctxA, &store.SessionUser{User: env.userA},
		inboxDevA, inboxChatA2, "", true))
	res = list(service.ChatListQuery{Limit: 100, FavouritesOnly: true})
	require.Equal(t, []string{inboxChatA2}, jids(res))
	require.Equal(t, 1, res.Total)
	require.Equal(t, 4, res.TabCounts["all"], "tab_counts ignore the chips")
	// Chips intersect search.
	res = list(service.ChatListQuery{Limit: 100, FavouritesOnly: true, Search: "3333"})
	require.Empty(t, res.Data)
	require.Equal(t, 0, res.Total)

	// Unread chip: Alice (3) and Bob (1) are unread via the
	// GOWA-store fallback; Cairo/LID have no messages. Reading Bob
	// drops him; a manual-unread flag brings him back.
	res = list(service.ChatListQuery{Limit: 100, UnreadOnly: true})
	require.ElementsMatch(t, []string{inboxChatA1, inboxChatA2}, jids(res))
	require.Equal(t, 2, res.Total)
	require.Equal(t, 4, res.TabCounts["all"], "tab_counts ignore the chips")
	require.NoError(t, env.st.MarkChatRead(ctx, env.tenantA.ID, env.userA.ID,
		"", inboxDevA, inboxChatA2, 0, now))
	res = list(service.ChatListQuery{Limit: 100, UnreadOnly: true})
	require.Equal(t, []string{inboxChatA1}, jids(res))
	require.Equal(t, 1, res.Total)
	require.NoError(t, env.svc.MarkChatUnread(env.ctxA, &store.SessionUser{User: env.userA},
		inboxDevA, inboxChatA2, ""))
	res = list(service.ChatListQuery{Limit: 100, UnreadOnly: true})
	require.ElementsMatch(t, []string{inboxChatA1, inboxChatA2}, jids(res))
	require.Equal(t, 2, res.Total)
	// Both chips together intersect.
	res = list(service.ChatListQuery{Limit: 100, UnreadOnly: true, FavouritesOnly: true})
	require.Equal(t, []string{inboxChatA2}, jids(res))
	require.Equal(t, 1, res.Total)
}

// The unread chip must see past the per-device collection cap: an
// old unread chat behind 1001 newer read chats is exactly the row
// the old loaded-page client filter could never show.
func TestListChatsUnreadOnlyPastCollectionCap(t *testing.T) {
	env := newInboxEnv(t)
	now := time.Now().UTC()
	env.userA.CreatedAt = now.Add(-48 * time.Hour)

	oldUnread := "201099988877@s.whatsapp.net"
	require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: inboxDevA, JID: oldUnread, Name: "Old Unread",
		LastMessageTime: now.Add(-30 * time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
		ID: "old-unread-1", ChatJID: oldUnread, DeviceID: inboxDevA,
		Sender: oldUnread, Content: "still waiting",
		Timestamp: now.Add(-30 * time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	for i := 0; i < 1001; i++ {
		jid := fmt.Sprintf("2011%08d@s.whatsapp.net", i)
		ts := now.Add(-time.Duration(i) * time.Minute)
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: fmt.Sprintf("Read %d", i),
			LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 100, UnreadOnly: true, Search: "Old Unread"})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, oldUnread, res.Data[0].JID)
	require.Equal(t, 1, res.Total)

	// Without the search narrowing, the chip still finds it among
	// the seeded unread chats and total counts only unread.
	res, err = env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 100, UnreadOnly: true})
	require.NoError(t, err)
	require.Equal(t, 3, res.Total) // Alice, Bob, Old Unread
	found := false
	for _, c := range res.Data {
		if c.JID == oldUnread {
			found = true
			require.Equal(t, 1, c.UnreadCount)
		}
	}
	require.True(t, found, "old unread chat past the cap must be listed")
}
