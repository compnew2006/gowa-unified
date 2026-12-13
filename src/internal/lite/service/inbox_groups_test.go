package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// Owner defect (2026-12-13): WhatsApp groups appeared in #/chats as
// pending chats, inflating الكل/الانتظار. ListChats never applied
// Lite's isExcludedFromUnifiedChats (group/newsletter/status), and a
// group can never hold an assignment row, so it read as pending
// forever. Groups belong in #/groups only. The filter is at read
// time, so pre-existing chat-storage rows heal with no cleanup.
func TestListChatsExcludesGroupsNewslettersStatus(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		groupA      = "120363000000000777@g.us"
		newsletterA = "120363000000000888@newsletter"
		statusA     = "status@broadcast"
		groupB      = "120363000000000999@g.us"
		remoteGroup = "120363000000001000@g.us"
		remoteDM    = "10000000009@s.whatsapp.net"
		remoteDev   = "966500000002@s.whatsapp.net"
	)
	seed := func(deviceID, jid, name string) {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: deviceID, JID: jid, Name: name,
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
		}))
	}
	// Pre-existing rows on A's embedded device (the owner's DB state),
	// plus a group on B's device for the cross-tenant check.
	seed(inboxDevA, groupA, "Family Group")
	seed(inboxDevA, newsletterA, "News")
	seed(inboxDevA, statusA, "Status")
	seed(inboxDevB, groupB, "B Group")
	// Even a (legacy/direct-DB) assignment row on the group must not
	// pull it into the inbox, in any tab.
	_, _, err := env.st.SaveAssignmentEvent(ctx, env.tenantA.ID,
		&store.ChatAssignment{
			ConnectionID: "", DeviceID: inboxDevA, ChatJID: groupA,
			Status: "open", AssignedUserID: &env.userA.ID,
		},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)

	// Remote gateway reporting a group + a DM, total 2.
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-2", "phone_number": "966500000002", "state": "logged_in",
				"jid": remoteDev, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/chats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("search") != "" { // no remote hit for the search below
			writeGowaEnvelope(w, map[string]any{
				"data":       []map[string]any{},
				"pagination": map[string]any{"limit": 100, "offset": 0, "total": 0},
			})
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"jid": remoteGroup, "name": "Remote Group", "last_message_time": "2026-12-11T10:00:00Z", "archived": false},
				{"jid": remoteDM, "name": "Remote DM", "last_message_time": "2026-12-11T09:00:00Z", "archived": false},
			},
			"pagination": map[string]any{"limit": 100, "offset": 0, "total": 2},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, err = env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, remoteDev, env.tenantA.ID, "Remote 2"))

	jidsOf := func(res *service.UnifiedChatsResult) []string {
		out := []string{}
		for _, c := range res.Data {
			out = append(out, c.JID)
		}
		return out
	}
	// A universe: embedded DMs A1+A2, remote DM. Nothing else, any tab.
	for _, tab := range []string{"", "all", "pending", "me", "open", "closed"} {
		res, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 100, Tab: tab})
		require.NoError(t, err)
		require.NotContains(t, jidsOf(res), groupA, "tab=%q", tab)
		require.NotContains(t, jidsOf(res), newsletterA, "tab=%q", tab)
		require.NotContains(t, jidsOf(res), statusA, "tab=%q", tab)
		require.NotContains(t, jidsOf(res), remoteGroup, "tab=%q", tab)
		require.Equal(t,
			map[string]int{"all": 3, "pending": 3, "me": 0, "open": 0, "closed": 0},
			res.TabCounts, "tab=%q counts exclude groups everywhere", tab)
	}
	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{inboxChatA1, inboxChatA2, remoteDM}, jidsOf(res),
		"DMs embedded+remote still listed")
	require.Equal(t, 3, res.Total)
	require.Equal(t, 3, res.Pagination.Total)
	// Search must not resurrect the group either.
	res, err = env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 100, Search: "Family"})
	require.NoError(t, err)
	require.Empty(t, res.Data)
	require.Equal(t, 0, res.TabCounts["all"])

	// Cross-tenant: B sees only its DM; its group is excluded too and
	// A's group never leaks into B's counts.
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, []string{inboxChatB1}, jidsOf(resB))
	require.Equal(t,
		map[string]int{"all": 1, "pending": 1, "me": 0, "open": 0, "closed": 0},
		resB.TabCounts)
}

// A group message on ingest is cached (the #/groups unread counts
// and message view read cached_messages) but creates no assignment
// row and never enters the chats list or tab_counts.
func TestIngestGroupMessageCachedButNotInInbox(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	hub := &fakeBroadcaster{onBroadcast: func(string, ws.WsEvent) {}}
	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st), hub)

	const group = "120363000000001111@g.us"
	require.NoError(t, ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: group,
		Message: inboundMsg(inboxDevA, group, "gm1", "group hello", false),
	}))

	// Cached for the groups screen…
	refs, err := env.st.ListCachedGroupChatRefs(ctx, env.tenantA.ID, nil)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Equal(t, group, refs[0].ChatJID)
	// …with no assignment/lifecycle row…
	assignment, err := env.st.GetChatAssignment(ctx, env.tenantA.ID, "", inboxDevA, group)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Nil(t, assignment)
	// …and absent from the inbox list + counts (only the 2 seeded DMs).
	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.Data, 2)
	require.Equal(t,
		map[string]int{"all": 2, "pending": 2, "me": 0, "open": 0, "closed": 0},
		res.TabCounts)
}
