package service_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// S1 (scenario round 1): inbox lifecycle tabs/filters. ListChats was
// still PR5 behaviour — tab=me|open|closed always empty, tab=pending
// unfiltered, assigned_to broken, tab_counts wrong. These tests seed
// every assignment state on the embedded device plus a remote gateway
// and pin the Lite UI semantics (Gowa-Lite unified-chats-tabs.ts /
// unified-chats-query.ts, adapted where this product already diverges:
// tab=all lists every chat on the caller's scoped devices for agents
// too, with snippet redaction — Lite 403s it for non-supervisors):
//
//	pending  no assignment row, status pending, or open-but-unassigned
//	me       open + assigned to the caller
//	open     open + assigned (supervisor: anyone; agent: own only)
//	closed   closed (supervisor: anyone; agent: closed_by = caller)
//	all / "" everything on the scoped devices
//
// assigned_to / assignedTo intersects: <user id> | me | unassigned | all.
// tab_counts mirror the same predicates over the merged
// embedded+remote universe (all = true total).
func TestListChatsTabsAndAssignedFilter(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		chatPendingNoRow  = "10000000001@s.whatsapp.net"
		chatPendingRow    = "10000000002@s.whatsapp.net"
		chatOpenUnassign  = "10000000003@s.whatsapp.net"
		chatClosedByAgent = "10000000004@s.whatsapp.net"
		chatClosedByOther = "10000000005@s.whatsapp.net"
		chatGroup         = "120363000000000001@g.us"
		remoteOpenMine    = "10000000006@s.whatsapp.net"
		remotePending     = "10000000007@s.whatsapp.net"
		remoteDevice      = "966500000001@s.whatsapp.net"
	)
	for jid, name := range map[string]string{
		chatPendingNoRow: "PendingNoRow", chatPendingRow: "PendingRow",
		chatOpenUnassign: "OpenUnassigned", chatClosedByAgent: "ClosedByAgent",
		chatClosedByOther: "ClosedByOther", chatGroup: "Group",
	} {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: name,
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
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
	agent1 := mkAgent("tabs-agent-1")
	agent2 := mkAgent("tabs-agent-2")
	viewer := mkAgent("tabs-viewer")
	session := func(u *store.User, perms ...string) *store.SessionUser {
		return &store.SessionUser{User: u, TenantID: &env.tenantA.ID, Permissions: perms}
	}
	agent1Sess := session(agent1, "chats:read")
	agent2Sess := session(agent2, "chats:read")
	viewerSess := session(viewer, "chats:read", "chats:view_all") // supervisor, no admin role
	adminSess := env.sessionA()                                   // tenant admin (supervisor)

	assign := func(connID, deviceID, chatJID, status string, assignee, closedBy *int64) {
		_, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
			&store.ChatAssignment{
				ConnectionID: connID, DeviceID: deviceID, ChatJID: chatJID,
				Status: status, AssignedUserID: assignee, ClosedByID: closedBy,
			},
			&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
		require.NoError(t, err)
	}
	// Embedded device (connection ""): A1 = agent1's open, A2 = agent2's.
	assign("", inboxDevA, inboxChatA1, "open", &agent1.ID, nil)
	assign("", inboxDevA, inboxChatA2, "open", &agent2.ID, nil)
	assign("", inboxDevA, chatPendingRow, "pending", nil, nil)
	assign("", inboxDevA, chatOpenUnassign, "open", nil, nil)
	assign("", inboxDevA, chatClosedByAgent, "closed", nil, &agent1.ID)
	assign("", inboxDevA, chatClosedByOther, "closed", nil, &agent2.ID)
	// chatPendingNoRow + chatGroup: no assignment row.

	// Remote gateway with two chats; one is agent1's open chat there.
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": remoteDevice, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/chats", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"jid": remoteOpenMine, "name": "RemoteMine",
					"last_message_time": "2026-12-11T10:00:00Z", "ephemeral_expiration": 0,
					"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T10:00:00Z", "archived": false},
				{"jid": remotePending, "name": "RemotePending",
					"last_message_time": "2026-12-11T09:00:00Z", "ephemeral_expiration": 0,
					"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T09:00:00Z", "archived": false},
			},
			"pagination": map[string]any{"limit": 100, "offset": 0, "total": 2},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, remoteDevice, env.tenantA.ID, "Remote 1"))
	assign(conn.ID, remoteDevice, remoteOpenMine, "open", &agent1.ID, nil)
	// remotePending: no assignment row.

	// Universe: 8 embedded (A1, A2 + 6 seeded) + 2 remote = 10 rows,
	// minus the seeded group, which never enters the inbox
	// (isExcludedFromUnifiedChats) = 9.
	// pending = PendingNoRow, PendingRow, OpenUnassigned,
	// RemotePending (4). open-assigned = A1, A2, RemoteMine (3).
	pendingSet := []string{chatPendingNoRow, chatPendingRow, chatOpenUnassign, remotePending}

	jids := func(res *service.UnifiedChatsResult) []string {
		out := make([]string, 0, len(res.Data))
		for _, c := range res.Data {
			out = append(out, c.JID)
		}
		sort.Strings(out)
		return out
	}
	sorted := func(in ...string) []string {
		out := append([]string(nil), in...)
		sort.Strings(out)
		return out
	}
	list := func(user *store.SessionUser, q service.ChatListQuery) *service.UnifiedChatsResult {
		if q.Limit == 0 {
			q.Limit = 100
		}
		res, err := env.svc.ListChats(env.ctxA, user, q)
		require.NoError(t, err)
		return res
	}

	// --- Agent1: me/open are own-only, closed is own-closed-only. ---
	res := list(agent1Sess, service.ChatListQuery{Tab: "all"})
	require.Len(t, res.Data, 9, "tab=all lists the whole scoped universe")
	require.Equal(t, 9, res.Total)
	require.Equal(t, map[string]int{"all": 9, "pending": 4, "me": 2, "open": 2, "closed": 1},
		res.TabCounts, "agent1 counts")

	// P0-1: lifecycle summary rides the list rows (embedded +
	// remote); no-row chats omit it (UI pending default).
	for _, c := range res.Data {
		switch c.JID {
		case inboxChatA1, remoteOpenMine:
			require.NotNil(t, c.Lifecycle, c.JID)
			require.Equal(t, "open", c.Lifecycle.Status, c.JID)
			require.NotNil(t, c.Lifecycle.AssignedUserID, c.JID)
			require.Equal(t, agent1.ID, *c.Lifecycle.AssignedUserID, c.JID)
		case chatClosedByAgent:
			require.NotNil(t, c.Lifecycle, c.JID)
			require.Equal(t, "closed", c.Lifecycle.Status, c.JID)
		case chatPendingNoRow, remotePending:
			require.Nil(t, c.Lifecycle, c.JID)
		}
	}

	res = list(agent1Sess, service.ChatListQuery{})
	require.Len(t, res.Data, 9, "no tab = all")
	require.Equal(t, 4, res.TabCounts["pending"], "counts correct on the default list too")

	res = list(agent1Sess, service.ChatListQuery{Tab: "pending"})
	require.Equal(t, sorted(pendingSet...), jids(res), "pending excludes claimed/closed/group")
	require.Equal(t, 4, res.Total)
	require.Equal(t, 4, res.Pagination.Total)

	res = list(agent1Sess, service.ChatListQuery{Tab: "me"})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "me = own open, embedded+remote")
	require.Equal(t, 2, res.Total)

	res = list(agent1Sess, service.ChatListQuery{Tab: "open"})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "agent open tab = own open only")

	res = list(agent1Sess, service.ChatListQuery{Tab: "closed"})
	require.Equal(t, []string{chatClosedByAgent}, jids(res), "agent closed tab = chats they closed")

	// --- Agent2 mirror. ---
	res = list(agent2Sess, service.ChatListQuery{Tab: "me"})
	require.Equal(t, []string{inboxChatA2}, jids(res))
	res = list(agent2Sess, service.ChatListQuery{Tab: "closed"})
	require.Equal(t, []string{chatClosedByOther}, jids(res))
	require.Equal(t, map[string]int{"all": 9, "pending": 4, "me": 1, "open": 1, "closed": 1},
		res.TabCounts, "agent2 counts")

	// --- Supervisors (admin role and chats:view_all): open/closed = all. ---
	for name, sess := range map[string]*store.SessionUser{"admin": adminSess, "view_all": viewerSess} {
		res = list(sess, service.ChatListQuery{Tab: "open"})
		require.Equal(t, sorted(inboxChatA1, inboxChatA2, remoteOpenMine), jids(res), name+" open")
		res = list(sess, service.ChatListQuery{Tab: "closed"})
		require.Equal(t, sorted(chatClosedByAgent, chatClosedByOther), jids(res), name+" closed")
		res = list(sess, service.ChatListQuery{Tab: "me"})
		require.Empty(t, res.Data, name+" me: supervisor claimed nothing")
		require.Equal(t, map[string]int{"all": 9, "pending": 4, "me": 0, "open": 3, "closed": 2},
			res.TabCounts, name+" counts")
		res = list(sess, service.ChatListQuery{Tab: "pending"})
		require.Equal(t, sorted(pendingSet...), jids(res), name+" pending")
	}

	// --- assigned_to filter (intersects the tab). ---
	res = list(adminSess, service.ChatListQuery{AssignedTo: fmt.Sprint(agent1.ID)})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "assigned_to=<agent1>")
	require.Equal(t, 2, res.Total)
	res = list(adminSess, service.ChatListQuery{AssignedTo: fmt.Sprint(agent2.ID)})
	require.Equal(t, []string{inboxChatA2}, jids(res), "assigned_to=<agent2>")
	res = list(adminSess, service.ChatListQuery{AssignedTo: "unassigned"})
	require.Equal(t, sorted(pendingSet...), jids(res), "assigned_to=unassigned = pending set, no closed")
	res = list(adminSess, service.ChatListQuery{AssignedTo: "all"})
	require.Len(t, res.Data, 9, "assigned_to=all = no filter")
	res = list(agent1Sess, service.ChatListQuery{AssignedTo: "me"})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "assigned_to=me")
	// UI shapes: tab=me sends assignedTo=me; supervisor open tab sends
	// assignedTo=all|me.
	res = list(agent1Sess, service.ChatListQuery{Tab: "me", AssignedTo: "me"})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "tab=me + assignedTo=me (UI)")
	res = list(adminSess, service.ChatListQuery{Tab: "open", AssignedTo: "all"})
	require.Equal(t, sorted(inboxChatA1, inboxChatA2, remoteOpenMine), jids(res), "tab=open + assignedTo=all (UI)")
	res = list(adminSess, service.ChatListQuery{Tab: "open", AssignedTo: fmt.Sprint(agent2.ID)})
	require.Equal(t, []string{inboxChatA2}, jids(res), "tab=open + assigned_to=<agent2>")
	res = list(adminSess, service.ChatListQuery{Tab: "pending", AssignedTo: fmt.Sprint(agent1.ID)})
	require.Empty(t, res.Data, "tab and assigned_to intersect")
	require.Equal(t, 0, res.Total)

	// --- S1 review blocker: a non-supervisor naming another user in
	// assigned_to must not enumerate that user's open chats — with
	// tab=all/"" it bypassed the open tab's own-only rule. Empty
	// result (total 0), tab_counts still the caller's universe. ---
	for _, tab := range []string{"", "all", "open", "me"} {
		res = list(agent1Sess, service.ChatListQuery{Tab: tab, AssignedTo: fmt.Sprint(agent2.ID)})
		require.Empty(t, res.Data, "agent1 tab=%q assigned_to=<agent2> must be empty", tab)
		require.Equal(t, 0, res.Total, "agent1 tab=%q assigned_to=<agent2> total", tab)
		require.Equal(t, map[string]int{"all": 9, "pending": 4, "me": 2, "open": 2, "closed": 1},
			res.TabCounts, "counts unchanged by the blocked filter, tab=%q", tab)
	}
	res = list(agent2Sess, service.ChatListQuery{AssignedTo: fmt.Sprint(agent1.ID)})
	require.Empty(t, res.Data, "agent2 assigned_to=<agent1> must be empty")
	require.Equal(t, 0, res.Total)
	// Supervisor (view_all, not just admin) + another user's id works.
	res = list(viewerSess, service.ChatListQuery{AssignedTo: fmt.Sprint(agent1.ID)})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "supervisor assigned_to=<agent1>")
	res = list(viewerSess, service.ChatListQuery{Tab: "open", AssignedTo: fmt.Sprint(agent2.ID)})
	require.Equal(t, []string{inboxChatA2}, jids(res), "supervisor tab=open assigned_to=<agent2>")
	// Agent naming themself — by "me" and by own numeric id — works.
	res = list(agent1Sess, service.ChatListQuery{AssignedTo: "me"})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "agent assigned_to=me")
	res = list(agent1Sess, service.ChatListQuery{AssignedTo: fmt.Sprint(agent1.ID)})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "agent assigned_to=<own id>")
	res = list(agent1Sess, service.ChatListQuery{Tab: "open", AssignedTo: fmt.Sprint(agent1.ID)})
	require.Equal(t, sorted(inboxChatA1, remoteOpenMine), jids(res), "agent tab=open assigned_to=<own id>")

	// --- Pagination inside a tab: total is the tab's, not the page's. ---
	res = list(agent1Sess, service.ChatListQuery{Tab: "pending", Limit: 2, Offset: 3})
	require.Len(t, res.Data, 1)
	require.Equal(t, 4, res.Total)
	require.False(t, res.Pagination.HasMore)
	res = list(agent1Sess, service.ChatListQuery{Tab: "pending", Limit: 2, Offset: 0})
	require.Equal(t, 4, res.Total)
	require.Len(t, res.Data, 2)
	require.True(t, res.Pagination.HasMore)

	// --- Invalid tab / assigned_to are validation errors (Lite 400). ---
	var valErr *service.ValidationError
	_, err = env.svc.ListChats(env.ctxA, agent1Sess, service.ChatListQuery{Tab: "bogus"})
	require.ErrorAs(t, err, &valErr)
	_, err = env.svc.ListChats(env.ctxA, agent1Sess, service.ChatListQuery{AssignedTo: "bogus"})
	require.ErrorAs(t, err, &valErr)
	_, err = env.svc.ListChats(env.ctxA, agent1Sess, service.ChatListQuery{AssignedTo: "-3"})
	require.ErrorAs(t, err, &valErr)

	// --- Cross-tenant: B sees only its own chat in every tab/count,
	// and A's assignees filter to nothing there. ---
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100, Tab: "all"})
	require.NoError(t, err)
	require.Equal(t, []string{inboxChatB1}, jids(resB))
	require.Equal(t, map[string]int{"all": 1, "pending": 1, "me": 0, "open": 0, "closed": 0}, resB.TabCounts)
	for _, tab := range []string{"me", "open", "closed"} {
		resB, err = env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100, Tab: tab})
		require.NoError(t, err)
		require.Empty(t, resB.Data, "tenant B tab=%s must not carry A's chats", tab)
	}
	resB, err = env.svc.ListChats(env.ctxB, env.sessionB(),
		service.ChatListQuery{Limit: 100, AssignedTo: fmt.Sprint(agent1.ID)})
	require.NoError(t, err)
	require.Empty(t, resB.Data, "tenant B assigned_to=<A's agent> leaks nothing")

	// B's own assignment shows in B's me tab and never in A's counts.
	_, _, err = env.st.SaveAssignmentEventCAS(ctx, env.tenantB.ID, store.AssignmentState{},
		&store.ChatAssignment{
			ConnectionID: "", DeviceID: inboxDevB, ChatJID: inboxChatB1,
			Status: "open", AssignedUserID: &env.userB.ID,
		},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)
	resB, err = env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100, Tab: "me"})
	require.NoError(t, err)
	require.Equal(t, []string{inboxChatB1}, jids(resB))
	res = list(adminSess, service.ChatListQuery{Tab: "all"})
	require.Equal(t, 9, res.TabCounts["all"], "A counts unchanged by B's assignment")
	require.Equal(t, 3, res.TabCounts["open"])
}
