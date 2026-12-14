package service_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	_, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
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

// Instinct defect on PR #80: the exclusion filter ran AFTER the
// 1000-row per-device fetch cap, so 1001 newer groups filled the
// whole fetched window and the older DMs never entered the list —
// page 1 (size 1) came back empty and total/tab_counts counted the
// phantom window. The cap must apply to DMs, not raw rows: paging
// walks past every excluded row until the DMs are collected or the
// source is exhausted, and total/tab_counts count DMs only.
func TestListChatsGroupsBeyondFetchCapDoNotHideDMs(t *testing.T) {
	env := newInboxEnv(t)
	now := time.Now().UTC()
	// 1001 groups + a newsletter + status, all newer than the two
	// seeded DMs (inboxChatA1/A2) on A's embedded device.
	for i := 0; i < 1001; i++ {
		ts := now.Add(time.Duration(i+1) * time.Minute)
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: fmt.Sprintf("120363%09d@g.us", i),
			Name:            fmt.Sprintf("Group %d", i),
			LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}
	for _, jid := range []string{"120363000000000888@newsletter", "status@broadcast"} {
		ts := now.Add(2000 * time.Minute)
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: "Excluded",
			LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}

	// Page 1, size 1: the newest DM, not an empty page.
	res, err := env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 1, Offset: 0})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, inboxChatA1, res.Data[0].JID)
	require.Equal(t, 2, res.Total)
	require.Equal(t, 2, res.Pagination.Total)
	require.True(t, res.Pagination.HasMore)
	require.Equal(t,
		map[string]int{"all": 2, "pending": 2, "me": 0, "open": 0, "closed": 0},
		res.TabCounts)

	// Pagination walks exactly the 2 DMs, then ends — no phantom page.
	var walked []string
	for offset := 0; ; offset++ {
		page, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 1, Offset: offset})
		require.NoError(t, err)
		require.Equal(t, 2, page.Total, "offset %d", offset)
		require.Equal(t, 2, page.TabCounts["all"], "offset %d", offset)
		require.Equal(t, 2, page.TabCounts["pending"], "offset %d", offset)
		if len(page.Data) == 0 {
			require.Equal(t, 2, offset, "first empty page is right after the last DM")
			require.False(t, page.Pagination.HasMore)
			break
		}
		require.Len(t, page.Data, 1)
		walked = append(walked, page.Data[0].JID)
		require.Less(t, offset, 5, "pagination must terminate")
	}
	require.Equal(t, []string{inboxChatA1, inboxChatA2}, walked)

	// The pending tab (where groups used to pile up) pages the same.
	res, err = env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 1, Offset: 1, Tab: "pending"})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, inboxChatA2, res.Data[0].JID)
	require.Equal(t, 2, res.Total)
	require.False(t, res.Pagination.HasMore)
}

// Same cap defect on the remote-gateway path: fetchRemoteChats
// stopped after 1000 raw rows, so a gateway whose newest 1001 chats
// are groups hid its older DMs and inflated the total.
func TestListChatsRemoteGroupsBeyondFetchCapDoNotHideDMs(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	const remoteDev = "966500000002@s.whatsapp.net"
	// Gateway universe, newest first: 1001 groups, then 2 DMs.
	type row struct{ jid, name, ts string }
	rows := make([]row, 0, 1003)
	for i := 0; i < 1001; i++ {
		rows = append(rows, row{fmt.Sprintf("120363%09d@g.us", i),
			fmt.Sprintf("Group %d", i), "2026-12-11T10:00:00Z"})
	}
	rows = append(rows,
		row{"10000000009@s.whatsapp.net", "Remote DM 1", "2026-12-11T09:00:00Z"},
		row{"10000000010@s.whatsapp.net", "Remote DM 2", "2026-12-11T08:00:00Z"})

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
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if limit <= 0 {
			limit = 100
		}
		page := []map[string]any{}
		for i := offset; i < len(rows) && i < offset+limit; i++ {
			page = append(page, map[string]any{
				"jid": rows[i].jid, "name": rows[i].name,
				"last_message_time": rows[i].ts, "archived": false,
			})
		}
		// Deliberately bogus total: a gateway has no DM-filtered
		// count (its total includes groups and may not reflect
		// search/has_media), so ListChats must exhaust the cursor
		// (short/empty page) and count DMs itself — never stop at,
		// or report, a guessed total.
		writeGowaEnvelope(w, map[string]any{
			"data":       page,
			"pagination": map[string]any{"limit": limit, "offset": offset, "total": 3},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, remoteDev, env.tenantA.ID, "Remote 2"))

	// Universe: 2 embedded DMs + 2 remote DMs; groups count nowhere.
	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 4, res.Total)
	require.Equal(t,
		map[string]int{"all": 4, "pending": 4, "me": 0, "open": 0, "closed": 0},
		res.TabCounts)
	var jids []string
	for _, c := range res.Data {
		jids = append(jids, c.JID)
	}
	require.ElementsMatch(t, []string{
		inboxChatA1, inboxChatA2,
		"10000000009@s.whatsapp.net", "10000000010@s.whatsapp.net",
	}, jids)

	// Size-1 pagination walks all 4 DMs and stops; no phantom page
	// from the gateway's raw total (1003).
	seen := map[string]bool{}
	for offset := 0; ; offset++ {
		page, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 1, Offset: offset})
		require.NoError(t, err)
		require.Equal(t, 4, page.Total, "offset %d", offset)
		if len(page.Data) == 0 {
			require.Equal(t, 4, offset)
			require.False(t, page.Pagination.HasMore)
			break
		}
		require.False(t, seen[page.Data[0].JID], "duplicate DM at offset %d", offset)
		seen[page.Data[0].JID] = true
		require.Less(t, offset, 8, "pagination must terminate")
	}
	require.Len(t, seen, 4)
}

// Mixed 1001+ gate (Instinct weekly additions): groups, newsletters
// and status interleaved with DMs at the SAME last-message time,
// across embedded + remote. Pagination needs a unique tie-break
// after the timestamp or equal-time rows can repeat/skip between
// pages; the walk must return every DM exactly once, in a
// deterministic (time desc, connection, device, JID) order, with
// exact total/tab_counts and no phantom page.
func TestListChatsMixedExcludedSameTimestampPagination(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	ts := time.Now().UTC().Truncate(time.Second)
	seed := func(jid, name string) {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: name,
			LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}
	// 501 groups + 500 newsletters + status = 1002 excluded, same
	// timestamp as the DMs. DM JIDs sort after them in the repo's
	// (time desc, jid asc) order, so the DMs sit past the cap.
	for i := 0; i < 501; i++ {
		seed(fmt.Sprintf("120363%09d@g.us", i), fmt.Sprintf("Group %d", i))
	}
	for i := 0; i < 500; i++ {
		seed(fmt.Sprintf("120364%09d@newsletter", i), fmt.Sprintf("News %d", i))
	}
	seed("status@broadcast", "Status")
	embeddedDMs := []string{
		"99900000001@s.whatsapp.net",
		"99900000002@s.whatsapp.net",
		"99900000003@s.whatsapp.net",
	}
	for _, jid := range embeddedDMs {
		seed(jid, "DM "+jid)
	}

	// Remote gateway: groups + 2 DMs at the same timestamp, DMs
	// returned in reverse JID order — the merged tie-break, not
	// source order, must decide their page order.
	const remoteDev = "966500000002@s.whatsapp.net"
	remoteDMs := []string{"88800000001@s.whatsapp.net", "88800000002@s.whatsapp.net"}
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
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if limit <= 0 {
			limit = 100
		}
		type row struct{ jid, name string }
		rows := []row{}
		for i := 0; i < 10; i++ {
			rows = append(rows, row{fmt.Sprintf("120365%09d@g.us", i), "Remote Group"})
		}
		rows = append(rows,
			row{remoteDMs[1], "Remote DM 2"}, row{remoteDMs[0], "Remote DM 1"})
		page := []map[string]any{}
		for i := offset; i < len(rows) && i < offset+limit; i++ {
			page = append(page, map[string]any{
				"jid": rows[i].jid, "name": rows[i].name,
				"last_message_time": ts.Format(time.RFC3339), "archived": false,
			})
		}
		writeGowaEnvelope(w, map[string]any{
			"data":       page,
			"pagination": map[string]any{"limit": limit, "offset": offset, "total": len(rows)},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, remoteDev, env.tenantA.ID, "Remote 2"))

	// Expected walk: same-timestamp embedded DMs (JID asc), then
	// same-timestamp remote DMs (JID asc, tie-break over source
	// order), then the two older seeded DMs. Total 7, all pending.
	want := append(append(append([]string{}, embeddedDMs...), remoteDMs...),
		inboxChatA1, inboxChatA2)
	var walked []string
	for offset := 0; ; offset++ {
		page, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 1, Offset: offset})
		require.NoError(t, err)
		require.Equal(t, len(want), page.Total, "offset %d", offset)
		require.Equal(t,
			map[string]int{"all": len(want), "pending": len(want), "me": 0, "open": 0, "closed": 0},
			page.TabCounts, "offset %d", offset)
		if len(page.Data) == 0 {
			require.Equal(t, len(want), offset, "first empty page right after last DM")
			require.False(t, page.Pagination.HasMore)
			break
		}
		require.Equal(t, offset < len(want)-1, page.Pagination.HasMore, "offset %d", offset)
		walked = append(walked, page.Data[0].JID)
		require.Less(t, offset, 12, "pagination must terminate")
	}
	require.Equal(t, want, walked, "each DM exactly once, deterministic tie-break order")
}

// Chats-list audit P0-3 (2026-12-13): Meta's official PSA chat
// (0@s.whatsapp.net, whatsmeow types.PSAJID), broadcast lists
// (any @broadcast, types.BroadcastServer — status@broadcast was
// already excluded) and bot chats (any @bot, types.BotServer —
// Meta AI/Muse, types.NewMetaAIJID/MuseJID) entered #/chats as
// pending customers, inflating total/tab_counts on embedded and
// remote devices alike. They are system chats, not customers:
// excluded at read time like groups, so existing rows heal with
// no cleanup. A normal DM whose number merely starts with 0 is
// unaffected (exact PSA match, not a prefix).
func TestListChatsExcludesSystemChatsPSABroadcastBot(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		psa         = "0@s.whatsapp.net"
		broadcast   = "1700000000@broadcast"
		bot         = "867051314767696@bot"
		nearMissDM  = "0123456789@s.whatsapp.net"
		remotePSA   = "0@s.whatsapp.net"
		remoteBcast = "1700000001@broadcast"
		remoteBot   = "1807055946647697@bot"
		remoteDM    = "10000000009@s.whatsapp.net"
		remoteDev   = "966500000002@s.whatsapp.net"
	)
	seed := func(deviceID, jid, name string) {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: deviceID, JID: jid, Name: name,
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
		}))
	}
	seed(inboxDevA, psa, "Meta Official")
	seed(inboxDevA, broadcast, "Broadcast List")
	seed(inboxDevA, bot, "Meta AI")
	seed(inboxDevA, nearMissDM, "Zero Prefix Customer")
	// Same system rows on B's device for the cross-tenant check.
	seed(inboxDevB, psa, "Meta Official")
	seed(inboxDevB, broadcast, "Broadcast List")
	seed(inboxDevB, bot, "Meta AI")
	// Even a (legacy/direct-DB) assignment row on the PSA chat must
	// not pull it into the inbox or the me/open counts.
	_, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
		&store.ChatAssignment{
			ConnectionID: "", DeviceID: inboxDevA, ChatJID: psa,
			Status: "open", AssignedUserID: &env.userA.ID,
		},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)

	// Remote gateway reporting the same system chats + one DM.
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
				{"jid": remotePSA, "name": "Meta Official", "last_message_time": "2026-12-11T10:00:00Z", "archived": false},
				{"jid": remoteBcast, "name": "Broadcast List", "last_message_time": "2026-12-11T10:00:00Z", "archived": false},
				{"jid": remoteBot, "name": "Muse", "last_message_time": "2026-12-11T10:00:00Z", "archived": false},
				{"jid": remoteDM, "name": "Remote DM", "last_message_time": "2026-12-11T09:00:00Z", "archived": false},
			},
			"pagination": map[string]any{"limit": 100, "offset": 0, "total": 4},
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
	// A universe: embedded DMs A1+A2+near-miss, remote DM. System
	// chats nowhere, in any tab, counted nowhere.
	for _, tab := range []string{"", "all", "pending", "me", "open", "closed"} {
		res, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 100, Tab: tab})
		require.NoError(t, err)
		for _, excluded := range []string{psa, broadcast, bot, remoteBcast, remoteBot} {
			require.NotContains(t, jidsOf(res), excluded, "tab=%q", tab)
		}
		require.Equal(t,
			map[string]int{"all": 4, "pending": 4, "me": 0, "open": 0, "closed": 0},
			res.TabCounts, "tab=%q counts exclude system chats everywhere", tab)
	}
	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.ElementsMatch(t,
		[]string{inboxChatA1, inboxChatA2, nearMissDM, remoteDM}, jidsOf(res),
		"normal DMs embedded+remote still listed")
	require.Equal(t, 4, res.Total)
	require.Equal(t, 4, res.Pagination.Total)
	// Search must not resurrect a system chat either.
	res, err = env.svc.ListChats(env.ctxA, env.sessionA(),
		service.ChatListQuery{Limit: 100, Search: "Meta"})
	require.NoError(t, err)
	require.Empty(t, res.Data)
	require.Equal(t, 0, res.TabCounts["all"])

	// Cross-tenant: B sees only its DM; its system chats are
	// excluded too and A's never leak into B's counts.
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, []string{inboxChatB1}, jidsOf(resB))
	require.Equal(t, 1, resB.Total)
	require.Equal(t,
		map[string]int{"all": 1, "pending": 1, "me": 0, "open": 0, "closed": 0},
		resB.TabCounts)
}
