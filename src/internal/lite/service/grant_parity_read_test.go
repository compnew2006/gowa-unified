package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// Grant parity PR-A (owner chose full filtering): a restricted user
// sees only granted accounts in the chat list — rows, counters,
// search, tab counts, accounts, muted keys — and reading messages
// on an ungranted in-tenant device is 403 DEVICE_FORBIDDEN
// (ErrDeviceForbidden), while cross-tenant stays 404. Empty grant =
// unrestricted; a bare grant covers the device on any connection.

const (
	grantAcctB   = "1212121212@s.whatsapp.net" // second account, same tenant as inboxDevA
	grantChatB1  = "8888888888@s.whatsapp.net"
	grantChatB2  = "9999999999@s.whatsapp.net" // archived on acct B
	grantRemote  = "966500000001@s.whatsapp.net"
	grantRChat   = "7777777777@s.whatsapp.net"
	grantOtherID = "1313131313@s.whatsapp.net"
)

// grantEnv is newInboxEnv plus a second embedded account (acct B)
// in tenant A with its own chats, so acct-A-only vs acct-B rows are
// distinguishable inside one tenant.
func grantEnv(t *testing.T) *inboxEnv {
	t.Helper()
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	dev, err := env.fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a2"})
	require.NoError(t, err)
	env.fake.setLoggedIn(dev.ID, grantAcctB, "1212121212")
	require.NoError(t, env.st.MapDevice(ctx, grantAcctB, env.tenantA.ID, "Line B2"))
	require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: grantAcctB, JID: grantChatB1, Name: "BravoSecret",
		LastMessageTime: now.Add(-10 * time.Minute), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: grantAcctB, JID: grantChatB2, Name: "BravoArchived", Archived: true,
		LastMessageTime: now.Add(-20 * time.Minute), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
		ID: "gb1", ChatJID: grantChatB1, DeviceID: grantAcctB, Sender: grantChatB1,
		Content: "acct B secret", Timestamp: now.Add(-10 * time.Minute),
		CreatedAt: now, UpdatedAt: now,
	}))
	return env
}

// grantUser builds a session user for tenant A carrying exactly the
// given grant pairs (scoped keys, "::device" = bare).
func grantUser(env *inboxEnv, pairs ...string) *store.SessionUser {
	u := *env.userA
	u.CreatedAt = time.Now().UTC().Add(-24 * time.Hour)
	return &store.SessionUser{
		User: &u, TenantID: &env.tenantA.ID,
		Permissions:        []string{"chats:read", "chats:view_all"},
		AllowedDevicePairs: pairs,
	}
}

func TestListChatsGrantFiltering(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA

	// Baseline (empty grant = unrestricted): both accounts, all rows.
	all, err := env.svc.ListChats(ctx, grantUser(env), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 4, all.Total, "2 acct-A chats + 2 acct-B chats")
	require.Len(t, all.Accounts, 2)
	require.Equal(t, 4, all.TabCounts["all"])
	require.Equal(t, 4, all.TabCounts["pending"])

	// Restricted to acct A only (bare grant): acct B vanishes from
	// rows, total, tab counts, accounts and total_unread.
	restricted := grantUser(env, "::"+inboxDevA)
	// Muted keys on both accounts: only the granted one survives.
	require.NoError(t, env.st.SetChatMute(ctx, env.tenantA.ID, env.userA.ID, "", inboxDevA, inboxChatA1, -1))
	require.NoError(t, env.st.SetChatMute(ctx, env.tenantA.ID, env.userA.ID, "", grantAcctB, grantChatB1, -1))
	// An open assignment to the caller on acct B must not inflate
	// the me/open tab counts either.
	_, _, err = env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
		&store.ChatAssignment{ConnectionID: "", DeviceID: grantAcctB, ChatJID: grantChatB1,
			Status: "open", AssignedUserID: &env.userA.ID},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)

	res, err := env.svc.ListChats(ctx, restricted, service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 2, res.Total)
	require.Equal(t, 2, res.Pagination.Total)
	require.Len(t, res.Data, 2)
	for _, c := range res.Data {
		require.Equal(t, inboxDevA, c.DeviceID)
		require.NotContains(t, c.Name, "Bravo")
	}
	require.Equal(t, map[string]int{"all": 2, "pending": 2, "me": 0, "open": 0, "closed": 0}, res.TabCounts)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, inboxDevA, res.Accounts[0].ID)
	require.Less(t, res.TotalUnread, all.TotalUnread, "acct-B unread excluded")
	require.Equal(t, []string{"::" + inboxDevA + "::" + inboxChatA1}, res.MutedKeys)

	// Search cannot surface the ungranted account, by name or number.
	for _, q := range []string{"BravoSecret", "8888888888"} {
		res, err = env.svc.ListChats(ctx, restricted, service.ChatListQuery{Limit: 100, Search: q})
		require.NoError(t, err)
		require.Empty(t, res.Data, "search %q", q)
		require.Equal(t, 0, res.Total, "search %q", q)
		require.Equal(t, 0, res.TabCounts["all"], "search %q", q)
	}

	// Archived scope + archived_count are grant-scoped too.
	res, err = env.svc.ListChats(ctx, restricted, service.ChatListQuery{Limit: 100, Archived: "only"})
	require.NoError(t, err)
	require.Empty(t, res.Data)
	require.Equal(t, 0, res.ArchivedCount)
	res, err = env.svc.ListChats(ctx, grantUser(env), service.ChatListQuery{Limit: 100, Archived: "only"})
	require.NoError(t, err)
	require.Equal(t, 1, res.ArchivedCount, "unrestricted still counts acct-B archived")

	// Restricted to acct B instead: only its rows (scoped grant form
	// for the embedded connection is the bare pair; a scoped pair
	// naming another connection must not match the embedded device).
	res, err = env.svc.ListChats(ctx, grantUser(env, "::"+grantAcctB), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 2, res.Total)
	for _, c := range res.Data {
		require.Equal(t, grantAcctB, c.DeviceID)
	}
	res, err = env.svc.ListChats(ctx, grantUser(env, "some-conn::"+inboxDevA), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 0, res.Total, "scoped grant for another connection does not cover embedded")
	require.Empty(t, res.Accounts)
}

func TestListMessagesGrantForbidden(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA

	// Ungranted in-tenant device: 403 DEVICE_FORBIDDEN, even though
	// the caller is a supervisor (no bypass over explicit grant).
	restricted := grantUser(env, "::"+inboxDevA)
	_, err := env.svc.ListMessagesForUser(ctx, restricted, grantAcctB, grantChatB1, "", 50, 0, "", false)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Granted device: reads normally.
	res, err := env.svc.ListMessagesForUser(ctx, restricted, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	require.NotEmpty(t, res.Data)

	// Empty grant = unrestricted.
	res, err = env.svc.ListMessagesForUser(ctx, grantUser(env), grantAcctB, grantChatB1, "", 50, 0, "", false)
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, "acct B secret", res.Data[0].Content)

	// Nil actor fails closed (assertDeviceGrant semantics).
	_, err = env.svc.ListMessagesForUser(ctx, nil, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Cross-tenant stays 404, never 403 — tenancy resolves first,
	// even for a restricted caller.
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		Permissions:        []string{"chats:read", "chats:view_all"},
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = env.svc.ListMessagesForUser(env.ctxB, other, grantAcctB, grantChatB1, "", 50, 0, "", false)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// Bare grant on a remote device: list + messages pass on whichever
// connection it resolves to; a scoped grant for another connection
// does not.
func TestGrantBareRemotePasses(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": grantRemote, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/chats", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"jid": grantRChat, "name": "Remote Chat",
					"last_message_time": "2026-12-11T10:00:00Z", "ephemeral_expiration": 0,
					"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T10:00:00Z", "archived": false},
			},
			"pagination": map[string]any{"limit": 100, "offset": 0, "total": 1},
		})
	})
	mux.HandleFunc("/chat/"+grantRChat+"/messages", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"id": "rm1", "chat_jid": grantRChat, "sender_jid": grantRChat,
					"content": "remote hello", "timestamp": "2026-12-11T10:00:00Z", "is_from_me": false,
					"media_type": "", "filename": "", "url": "", "file_length": 0,
					"created_at": "2026-12-11T10:00:00Z", "updated_at": "2026-12-11T10:00:00Z"},
			},
			"pagination": map[string]any{"limit": 50, "offset": 0, "total": 1},
			"chat_info": map[string]any{"jid": grantRChat, "name": "Remote Chat",
				"last_message_time": "2026-12-11T10:00:00Z", "ephemeral_expiration": 0,
				"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T10:00:00Z", "archived": false},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, grantRemote, env.tenantA.ID, "Remote 1"))
	_, err = env.devices.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)

	// Bare grant naming only the remote device: list shows just the
	// remote chat (embedded accounts filtered out), messages pass.
	bare := grantUser(env, "::"+grantRemote)
	res, err := env.svc.ListChats(ctx, bare, service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 1, res.Total)
	require.Equal(t, grantRChat, res.Data[0].JID)
	require.Equal(t, conn.ID, res.Data[0].ConnectionID)
	msgs, err := env.svc.ListMessagesForUser(ctx, bare, grantRemote, grantRChat, conn.ID, 50, 0, "", false)
	require.NoError(t, err)
	require.Len(t, msgs.Data, 1)
	require.Equal(t, "remote hello", msgs.Data[0].Content)

	// Scoped grant for a different connection: remote chat filtered
	// from the list, messages 403.
	wrongConn := grantUser(env, "some-other-conn::"+grantRemote)
	res, err = env.svc.ListChats(ctx, wrongConn, service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 0, res.Total)
	_, err = env.svc.ListMessagesForUser(ctx, wrongConn, grantRemote, grantRChat, conn.ID, 50, 0, "", false)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Scoped grant for the exact connection passes.
	exact := grantUser(env, conn.ID+"::"+grantRemote)
	msgs, err = env.svc.ListMessagesForUser(ctx, exact, grantRemote, grantRChat, conn.ID, 50, 0, "", false)
	require.NoError(t, err)
	require.Len(t, msgs.Data, 1)
}

// WS: an event from an ungranted device is dropped for the
// restricted recipient (not merely redacted), while granted and
// unrestricted recipients keep the existing content-redaction rule.
func TestWsGrantFilterDropsUngranted(t *testing.T) {
	env := newLifeEnv(t)
	filter := service.NewWsContentFilter(env.st)

	mkUser := func(id int64, supervisor bool, pairs ...string) *ws.WsUser {
		return &ws.WsUser{ID: id, TenantID: &env.tenantA.ID, IsActive: true,
			SupervisorView: supervisor, AllowedDevicePairs: pairs}
	}
	restricted := mkUser(901, false, "::"+lifeDevOther) // granted another account
	granted := mkUser(902, false, "::"+lifeDevA)
	unrestricted := mkUser(903, true) // supervisor, empty grant
	bareRemote := mkUser(904, false, "::"+lifeDevA)
	recipients := []*ws.WsUser{restricted, granted, unrestricted, bareRemote}

	// Content event on lifeDevA, chat pending: restricted dropped;
	// granted agent redacted (snippet rule preserved); supervisor full.
	frame := messageFrame("MESSAGE_RECEIVED", lifeChat1)
	replacements, drops := filter(env.tenantA.ID, frame, recipients)
	require.True(t, drops[restricted.ID], "ungranted device event not delivered")
	require.False(t, drops[granted.ID])
	requireRedacted(t, replacements[granted.ID], "pending")
	_, supFiltered := replacements[unrestricted.ID]
	require.False(t, supFiltered)
	require.False(t, drops[unrestricted.ID])

	// Non-content event (metadata) from the ungranted device is
	// dropped too — full filtering, not content-only.
	meta := ws.WsEvent{Code: "CHAT_UPDATED", Message: "deleted", DeviceID: lifeDevA,
		Result: map[string]any{"chat_jid": lifeChat1}}
	_, drops = filter(env.tenantA.ID, meta, recipients)
	require.True(t, drops[restricted.ID])
	require.False(t, drops[granted.ID])
	require.False(t, drops[unrestricted.ID])

	// Bare grant covers the device on a remote connection as well.
	remoteFrame := messageFrame("MESSAGE_RECEIVED", lifeChat1)
	remoteFrame.ConnectionID = "conn-remote"
	_, drops = filter(env.tenantA.ID, remoteFrame, recipients)
	require.False(t, drops[bareRemote.ID], "bare grant passes on any connection")
	require.True(t, drops[restricted.ID])

	// Scoped grant for another connection does not cover this event.
	scopedWrong := mkUser(905, false, "other-conn::"+lifeDevA)
	_, drops = filter(env.tenantA.ID, frame, []*ws.WsUser{scopedWrong})
	require.True(t, drops[scopedWrong.ID])
}
