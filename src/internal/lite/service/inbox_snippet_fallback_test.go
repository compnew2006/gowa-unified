package service_test

import (
	"context"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Chats-list audit P0-2 (2026-12-13): snippet + unread came only
// from cached_messages, so an embedded chat whose history lives
// only in the GOWA store (first link/import) showed no preview and
// 0 unread, and total_unread was absent entirely (dead nav badge).
// The seeded inbox chats are exactly that shape: GOWA messages, an
// empty cache. Pins: fallback snippet/type/unread, total_unread as
// the pre-pagination sum, the last-read boundary, and cross-tenant
// isolation of the fallback.
func TestListChatsSnippetUnreadFallback(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	// Account older than the seeded history, so the no-read-row
	// boundary (user creation, mirroring GetUnreadCounts) admits it.
	env.userA.CreatedAt = time.Now().UTC().Add(-24 * time.Hour)

	list := func(q service.ChatListQuery) *service.UnifiedChatsResult {
		res, err := env.svc.ListChats(env.ctxA, env.sessionA(), q)
		require.NoError(t, err)
		return res
	}
	byJID := func(res *service.UnifiedChatsResult) map[string]service.UnifiedChat {
		out := map[string]service.UnifiedChat{}
		for _, c := range res.Data {
			out[c.JID] = c
		}
		return out
	}

	res := list(service.ChatListQuery{Limit: 100})
	got := byJID(res)
	// A1: newest GOWA message is the video; 3 incoming of 4 total.
	require.Equal(t, "a video for you", got[inboxChatA1].LastMessageText)
	require.Equal(t, "video", got[inboxChatA1].LastMessageType)
	require.Equal(t, 3, got[inboxChatA1].UnreadCount)
	require.Equal(t, "goodbye", got[inboxChatA2].LastMessageText)
	require.Equal(t, 1, got[inboxChatA2].UnreadCount)
	require.Equal(t, 4, res.TotalUnread)

	// total_unread is the collected-set sum, not the page's: a
	// 1-row page still reports all 4 (nav badge semantics).
	page := list(service.ChatListQuery{Limit: 1})
	require.Len(t, page.Data, 1)
	require.Equal(t, 4, page.TotalUnread)

	// Last-read boundary: read A1 45m ago → only the -30m video is
	// unread; the snippet fallback is unaffected by read state.
	require.NoError(t, env.st.MarkChatRead(ctx, env.tenantA.ID, env.userA.ID,
		"", inboxDevA, inboxChatA1, 0, time.Now().UTC().Add(-45*time.Minute)))
	res = list(service.ChatListQuery{Limit: 100})
	got = byJID(res)
	require.Equal(t, 1, got[inboxChatA1].UnreadCount)
	require.Equal(t, "a video for you", got[inboxChatA1].LastMessageText)
	require.Equal(t, 2, res.TotalUnread)

	// Cross-tenant: B sees only its own chat's fallback, and B's
	// account is younger than Carol's message, so it is history,
	// not unread.
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, resB.Data, 1)
	require.Equal(t, inboxChatB1, resB.Data[0].JID)
	require.Equal(t, "tenant B secret", resB.Data[0].LastMessageText)
	require.Equal(t, 0, resB.Data[0].UnreadCount)
	require.Equal(t, 0, resB.TotalUnread)
}

// The fallback text passes the same snippetVisible gate as the
// cache path: a plain agent reads only their open chat's text;
// pending / assigned-to-other / closed keep type + unread with the
// text redacted, and a supervisor reads all of it.
func TestListChatsSnippetFallbackPrivacy(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		chatClosed  = "6666666666@s.whatsapp.net"
		chatPending = "7777777777@s.whatsapp.net"
	)
	for jid, name := range map[string]string{chatClosed: "Closed", chatPending: "Pending"} {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: name,
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
		}))
		require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
			ID: "fb-" + jid[:4], ChatJID: jid, DeviceID: inboxDevA, Sender: jid,
			Content: "fallback secret " + name, MediaType: "image",
			Timestamp: now.Add(-time.Minute), CreatedAt: now, UpdatedAt: now,
		}))
	}

	mkAgent := func(username string) *store.User {
		u, err := env.st.CreateUser(ctx, &store.User{
			TenantID: &env.tenantA.ID, Username: username, DisplayName: username,
			Role: "agent", PasswordHash: "x", IsActive: true,
		})
		require.NoError(t, err)
		return u
	}
	agent1, agent2 := mkAgent("fb-agent-1"), mkAgent("fb-agent-2")
	// Session copies with an older account age so the unread
	// boundary admits the seeded history (DB row untouched).
	session := func(u *store.User) *store.SessionUser {
		cp := *u
		cp.CreatedAt = now.Add(-24 * time.Hour)
		return &store.SessionUser{User: &cp, TenantID: &env.tenantA.ID, Permissions: []string{"chats:read"}}
	}
	assign := func(chatJID, status string, assignee *int64) {
		_, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
			&store.ChatAssignment{DeviceID: inboxDevA, ChatJID: chatJID, Status: status, AssignedUserID: assignee},
			&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
		require.NoError(t, err)
	}
	assign(inboxChatA1, "open", &agent1.ID)
	assign(inboxChatA2, "open", &agent2.ID)
	assign(chatClosed, "closed", &agent1.ID)
	// chatPending: no row.

	res, err := env.svc.ListChats(env.ctxA, session(agent1), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	got := map[string]service.UnifiedChat{}
	for _, c := range res.Data {
		got[c.JID] = c
	}
	require.Equal(t, "a video for you", got[inboxChatA1].LastMessageText, "own open chat")
	for _, jid := range []string{inboxChatA2, chatClosed, chatPending} {
		require.Empty(t, got[jid].LastMessageText, "redacted %s", jid)
		require.Positive(t, got[jid].UnreadCount, "unread stays %s", jid)
	}
	require.Equal(t, "image", got[chatClosed].LastMessageType, "type stays when redacted")
	require.Equal(t, "image", got[chatPending].LastMessageType, "type stays when redacted")

	env.userA.CreatedAt = now.Add(-24 * time.Hour)
	res, err = env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		require.NotEmpty(t, c.LastMessageText, "supervisor sees %s", c.JID)
	}
}

// A cached preview wins outright: no fallback snippet, and unread
// stays the cache count even when the GOWA store holds more
// incoming history than the cache knows.
func TestListChatsCachedPreviewBeatsFallback(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	env.userA.CreatedAt = now.Add(-24 * time.Hour)

	_, err := env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{
		{DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "c1", SenderJID: inboxChatA1,
			Content: "cached wins", TimestampMs: now.UnixMilli()},
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		if c.JID == inboxChatA1 {
			require.Equal(t, "cached wins", c.LastMessageText)
			require.Equal(t, 1, c.UnreadCount, "cache count, not the 3-message GOWA history")
		}
	}
}
