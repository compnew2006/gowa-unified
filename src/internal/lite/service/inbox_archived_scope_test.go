package service_test

import (
	"context"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Chats-list audit P2-7 (2026-12-13): archived chats were hidden
// client-side in the plain inbox while the server total/tab_counts
// still counted them, so the showing counter and tab badges
// promised rows the user could not see, and the archived folder
// only ever saw archived rows inside the loaded pages. Decision:
// exclude server-side for the plain inbox (archiving keeps the
// inbox clear), archived-only for the folder, include for
// search/chips (the UI's mode choice) and for legacy callers that
// send no mode (forward picker, nav badge). archived_count is the
// exact folder badge over the whole scope. The effective archived
// state is the Lite override when one was set (archive sync can
// fail offline; the local write still applies), else the source
// row's flag.
func TestListChatsArchivedScope(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		archivedChat  = "201000000101@s.whatsapp.net" // source row archived
		overrideChat  = "201000000102@s.whatsapp.net" // row live, override archived
		unarchivedRow = "201000000103@s.whatsapp.net" // row archived, override live
	)
	seed := func(jid, name string, archived bool, ago time.Duration) {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: name, Archived: archived,
			LastMessageTime: now.Add(-ago), CreatedAt: now, UpdatedAt: now,
		}))
	}
	seed(archivedChat, "Archived One", true, 10*time.Minute)
	seed(overrideChat, "Override Archived", false, 20*time.Minute)
	seed(unarchivedRow, "Override Live", true, 30*time.Minute)
	_, err := env.st.SetChatArchiveOverride(ctx, env.tenantA.ID, "", inboxDevA,
		overrideChat, true, now.UnixMilli())
	require.NoError(t, err)
	_, err = env.st.SetChatArchiveOverride(ctx, env.tenantA.ID, "", inboxDevA,
		unarchivedRow, false, now.UnixMilli())
	require.NoError(t, err)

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
	archivedByJID := func(res *service.UnifiedChatsResult) map[string]bool {
		out := map[string]bool{}
		for _, c := range res.Data {
			out[c.JID] = c.Archived
		}
		return out
	}

	// Legacy/include: every chat, effective archived flags, exact
	// archived_count (Alice + Bob + the three seeded = 5).
	for _, mode := range []string{"", "include"} {
		res := list(service.ChatListQuery{Limit: 100, Archived: mode})
		require.Equal(t, 5, res.Total, "mode %q", mode)
		require.Equal(t, 5, res.TabCounts["all"], "mode %q", mode)
		require.Equal(t, 2, res.ArchivedCount, "mode %q", mode)
		flags := archivedByJID(res)
		require.True(t, flags[archivedChat], "mode %q", mode)
		require.True(t, flags[overrideChat], "override wins over live row, mode %q", mode)
		require.False(t, flags[unarchivedRow], "override wins over archived row, mode %q", mode)
	}

	// Exclude (plain inbox): archived rows leave data, total and
	// tab_counts together; archived_count still reports the folder.
	res := list(service.ChatListQuery{Limit: 100, Archived: "exclude"})
	require.ElementsMatch(t, []string{inboxChatA1, inboxChatA2, unarchivedRow}, jids(res))
	require.Equal(t, 3, res.Total)
	require.Equal(t, 3, res.TabCounts["all"])
	require.Equal(t, 3, res.TabCounts["pending"])
	require.Equal(t, 2, res.ArchivedCount)
	require.False(t, res.Pagination.HasMore)

	// Only (archived folder): exactly the archived set, paginated
	// with an honest total.
	res = list(service.ChatListQuery{Limit: 1, Archived: "only"})
	require.Len(t, res.Data, 1)
	require.Equal(t, 2, res.Total)
	require.Equal(t, 2, res.TabCounts["all"])
	require.Equal(t, 2, res.ArchivedCount)
	require.True(t, res.Pagination.HasMore)
	res = list(service.ChatListQuery{Limit: 1, Offset: 1, Archived: "only"})
	require.Len(t, res.Data, 1)
	require.Equal(t, 2, res.Total)
	require.False(t, res.Pagination.HasMore)

	// The mode composes with search/tab: the UI sends include for
	// search so an archived match surfaces (with its row marker),
	// while an explicit exclude under search still excludes.
	res = list(service.ChatListQuery{Limit: 100, Archived: "include", Search: "Archived One"})
	require.Equal(t, []string{archivedChat}, jids(res))
	require.Equal(t, 1, res.ArchivedCount, "archived_count follows the search scope")
	res = list(service.ChatListQuery{Limit: 100, Archived: "exclude", Search: "Archived One"})
	require.Empty(t, res.Data)
	require.Equal(t, 0, res.Total)
	require.Equal(t, 1, res.ArchivedCount)

	// Unknown modes are a validation error, never a silent include.
	_, err = env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 100, Archived: "sometimes"})
	require.Error(t, err)

	// Cross-tenant: tenant B's scope never sees tenant A's archived.
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(),
		service.ChatListQuery{Limit: 100, Archived: "only"})
	require.NoError(t, err)
	require.Empty(t, resB.Data)
	require.Equal(t, 0, resB.ArchivedCount)
}
