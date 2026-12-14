package service_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// S5 (scenario B): message rows dropped reactions / is_revoked /
// sender_display_name and chat-list rows dropped is_pinned /
// is_blocked, though the Lite UI renders all of them
// (src/api/contracts/chats.ts MessageInfo / UnifiedChat). Assertions
// go through JSON so they pin the wire shape, not just Go fields.

func jsonMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func TestListChatsPinBlockFields(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	nowMs := time.Now().UnixMilli()

	_, err := env.st.SetChatPinState(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, true, nowMs)
	require.NoError(t, err)
	_, err = env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, true, nowMs)
	require.NoError(t, err)

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	byJID := map[string]map[string]any{}
	for _, c := range res.Data {
		byJID[c.JID] = jsonMap(t, c)
	}
	require.Equal(t, true, byJID[inboxChatA1]["is_pinned"])
	require.Equal(t, float64(nowMs), byJID[inboxChatA1]["pinned_at_ms"])
	require.Equal(t, true, byJID[inboxChatA1]["is_blocked"])
	// Fields are always present (UI reads Boolean(chat.is_pinned) and
	// the pin/unpin menu state), false when no state row exists.
	require.Equal(t, false, byJID[inboxChatA2]["is_pinned"])
	require.Equal(t, false, byJID[inboxChatA2]["is_blocked"])
}

func TestListMessagesPayloadFieldsEmbedded(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Embedded reaction storage (chatstorage reactions table).
	require.NoError(t, env.repo.StoreReaction(&domainChatStorage.Reaction{
		MessageID: "m1", ChatJID: inboxChatA1, DeviceID: inboxDevA,
		ReactorJID: inboxDevA, Emoji: "👍", IsFromMe: true, Timestamp: now,
	}))
	// Cached row carries what the embedded message row cannot:
	// sender display name, revoked flag, edited flag.
	_, err := env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{
		{
			DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "m1",
			SenderJID: inboxChatA1, SenderDisplayName: "Alice A.",
			Content: "hello world", Timestamp: now.Format(time.RFC3339),
			TimestampMs: now.UnixMilli(),
			ReactionsJSON: `[{"emoji":"❤️","sender_jid":"` + inboxChatA1 +
				`","sender_display_name":"Alice A.","is_from_me":false,"timestamp":"` +
				now.Format(time.RFC3339) + `"}]`,
		},
		{
			DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "m2",
			SenderJID: inboxDevA, Content: "hello back",
			Timestamp: now.Format(time.RFC3339), TimestampMs: now.UnixMilli(),
			IsFromMe: true, IsRevoked: true,
			RevokedAt: now.Format(time.RFC3339), RevokedBy: inboxDevA,
			IsEdited: true, EditedAt: now.Format(time.RFC3339),
		},
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	res, err := env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	byID := map[string]map[string]any{}
	for _, m := range res.Data {
		byID[m.ID] = jsonMap(t, m)
	}

	m1 := byID["m1"]
	require.Equal(t, "Alice A.", m1["sender_display_name"])
	reactions, ok := m1["reactions"].([]any)
	require.True(t, ok, "reactions must be an array, got %v", m1["reactions"])
	require.NotEmpty(t, reactions)
	emojis := map[string]bool{}
	for _, r := range reactions {
		emojis[r.(map[string]any)["emoji"].(string)] = true
	}
	require.True(t, emojis["👍"], "embedded reaction present: %v", reactions)

	m2 := byID["m2"]
	require.Equal(t, true, m2["is_revoked"])
	require.Equal(t, now.Format(time.RFC3339), m2["revoked_at"])
	require.Equal(t, inboxDevA, m2["revoked_by"])
	require.Equal(t, true, m2["is_edited"])

	// A message with nothing stored still carries an empty reactions
	// array (Lite snapshot normalizes omitted reactions to []).
	m3 := byID["m3"]
	require.Equal(t, []any{}, m3["reactions"])
}

// Redaction: a caller without content access gets the empty redacted
// page — the new fields must not leak reaction/sender content.
func TestListMessagesPayloadFieldsRedacted(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	agent, err := env.st.CreateUser(ctx, &store.User{
		TenantID: &env.tenantA.ID, Username: "s5-agent", DisplayName: "s5-agent",
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	other, err := env.st.CreateUser(ctx, &store.User{
		TenantID: &env.tenantA.ID, Username: "s5-other", DisplayName: "s5-other",
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	_, _, err = env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
		&store.ChatAssignment{
			ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1,
			Status: "open", AssignedUserID: &other.ID,
		},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "m1",
		SenderJID: inboxChatA1, SenderDisplayName: "Secret Name",
		Content: "hello world", Timestamp: now.Format(time.RFC3339),
		TimestampMs:   now.UnixMilli(),
		ReactionsJSON: `[{"emoji":"🔥","sender_jid":"` + inboxChatA1 + `","is_from_me":false,"timestamp":"` + now.Format(time.RFC3339) + `"}]`,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	session := &store.SessionUser{User: agent, TenantID: &env.tenantA.ID, Permissions: []string{"chats:read"}}
	res, err := env.svc.ListMessagesForUser(env.ctxA, session, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	require.True(t, res.ContentRedacted)
	require.Empty(t, res.Data)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "Secret Name")
	require.NotContains(t, string(raw), "🔥")
}

func TestRemotePayloadFields(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA
	now := time.Now().UTC()

	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/chats", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"jid": "7777777777@s.whatsapp.net", "name": "Remote Chat",
					"last_message_time": "2026-12-11T10:00:00Z", "ephemeral_expiration": 0,
					"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T10:00:00Z", "archived": false},
			},
			"pagination": map[string]any{"limit": 100, "offset": 0, "total": 1},
		})
	})
	mux.HandleFunc("/chat/7777777777@s.whatsapp.net/messages", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"id": "rm1", "chat_jid": "7777777777@s.whatsapp.net", "sender_jid": "7777777777@s.whatsapp.net",
					"sender_display_name": "Remote Sender",
					"content":             "remote hello", "timestamp": "2026-12-11T10:00:00Z", "is_from_me": false,
					"media_type": "", "filename": "", "url": "", "file_length": 0,
					"reactions": []map[string]any{
						{"emoji": "🎉", "sender_jid": "966500000001@s.whatsapp.net",
							"sender_display_name": "Me", "is_from_me": true, "timestamp": "2026-12-11T10:01:00Z"},
					},
					"created_at": "2026-12-11T10:00:00Z", "updated_at": "2026-12-11T10:00:00Z"},
				{"id": "rm2", "chat_jid": "7777777777@s.whatsapp.net", "sender_jid": "966500000001@s.whatsapp.net",
					"content": "revoked one", "timestamp": "2026-12-11T10:02:00Z", "is_from_me": true,
					"media_type": "", "filename": "", "url": "", "file_length": 0,
					"created_at": "2026-12-11T10:02:00Z", "updated_at": "2026-12-11T10:02:00Z"},
			},
			"pagination": map[string]any{"limit": 50, "offset": 0, "total": 2},
			"chat_info": map[string]any{"jid": "7777777777@s.whatsapp.net", "name": "Remote Chat",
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
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))
	_, err = env.devices.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)

	// Local pin/block state for the remote chat + cached revoked flag
	// (the gateway MessageInfo carries no revoked field; the webhook
	// revoke lands in cached_messages).
	nowMs := now.UnixMilli()
	_, err = env.st.SetChatPinState(ctx, env.tenantA.ID, conn.ID,
		"966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net", true, nowMs)
	require.NoError(t, err)
	_, err = env.st.SetChatBlockedState(ctx, env.tenantA.ID, conn.ID,
		"966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net", true, nowMs)
	require.NoError(t, err)
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{{
		ConnectionID: conn.ID, DeviceID: "966500000001@s.whatsapp.net",
		ChatJID: "7777777777@s.whatsapp.net", ID: "rm2",
		SenderJID: "966500000001@s.whatsapp.net", Content: "revoked one",
		Timestamp: now.Format(time.RFC3339), TimestampMs: nowMs,
		IsFromMe: true, IsRevoked: true, RevokedAt: now.Format(time.RFC3339),
		RevokedBy: "966500000001@s.whatsapp.net",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	res, err := env.svc.ListChats(ctx, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	var remote map[string]any
	for _, c := range res.Data {
		if c.JID == "7777777777@s.whatsapp.net" {
			remote = jsonMap(t, c)
		}
	}
	require.NotNil(t, remote)
	require.Equal(t, true, remote["is_pinned"])
	require.Equal(t, float64(nowMs), remote["pinned_at_ms"])
	require.Equal(t, true, remote["is_blocked"])

	msgs, err := env.svc.ListMessages(ctx, env.userA.ID,
		"966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net", conn.ID, 50, 0, "", false)
	require.NoError(t, err)
	byID := map[string]map[string]any{}
	for _, m := range msgs.Data {
		byID[m.ID] = jsonMap(t, m)
	}
	rm1 := byID["rm1"]
	require.Equal(t, "Remote Sender", rm1["sender_display_name"])
	reactions, ok := rm1["reactions"].([]any)
	require.True(t, ok && len(reactions) == 1, "gateway reactions mapped: %v", rm1["reactions"])
	require.Equal(t, "🎉", reactions[0].(map[string]any)["emoji"])
	require.Equal(t, true, reactions[0].(map[string]any)["is_from_me"])

	rm2 := byID["rm2"]
	require.Equal(t, true, rm2["is_revoked"], "revoked flag from cache overlay")
	require.Equal(t, []any{}, rm2["reactions"])
}

// S6 (scenario B): a bare-JID device grant (legacy Lite shape,
// connection_id = ”) could inbox/claim but was absent from
// assignable-agents and assign/bulk-assign to them failed FORBIDDEN,
// because the assign checks demanded an exact (connection, device)
// pair while the resolved remote device carries its gateway
// connection id. A bare grant names the device on whichever
// connection it resolves to in the tenant.
func TestBareDeviceGrantAssignableAndAssign(t *testing.T) {
	env := newLifeEnv(t)
	ctx := env.ctxA
	const remoteJID = "966500000001@s.whatsapp.net"
	const chatJID = "7777777777@s.whatsapp.net"
	const chat2JID = "8888888888@s.whatsapp.net"

	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": remoteJID, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, remoteJID, env.tenantA.ID, "Remote 1"))
	_, err = env.devices.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)

	bare := lifeAgent(t, env.st, env.tenantA.ID, "bare-agent")
	require.NoError(t, env.st.SetUserDeviceAccess(ctx, env.tenantA.ID, bare.User.ID,
		[]store.DeviceAccessPair{{ConnectionID: "", DeviceID: remoteJID}}))
	// A bare grant for a DIFFERENT device must not leak onto this one.
	otherDev := lifeAgent(t, env.st, env.tenantA.ID, "other-dev-agent")
	require.NoError(t, env.st.SetUserDeviceAccess(ctx, env.tenantA.ID, otherDev.User.ID,
		[]store.DeviceAccessPair{{ConnectionID: "", DeviceID: "966500000099@s.whatsapp.net"}}))
	// A scoped grant naming another connection must not match either.
	wrongConn := lifeAgent(t, env.st, env.tenantA.ID, "wrong-conn-agent")
	require.NoError(t, env.st.SetUserDeviceAccess(ctx, env.tenantA.ID, wrongConn.User.ID,
		[]store.DeviceAccessPair{{ConnectionID: "some-other-conn", DeviceID: remoteJID}}))

	agents, err := env.svc.ListAssignableAgents(ctx, env.adminA, remoteJID, conn.ID)
	require.NoError(t, err)
	ids := map[int64]bool{}
	for _, a := range agents {
		ids[a.ID] = true
	}
	require.True(t, ids[bare.User.ID], "bare-grant agent is assignable")
	require.False(t, ids[otherDev.User.ID], "bare grant for another device stays out")
	require.False(t, ids[wrongConn.User.ID], "scoped grant for another connection stays out")

	// Single assign to the bare-grant agent.
	res, err := env.svc.AssignChat(ctx, env.adminA, remoteJID, chatJID, conn.ID, &bare.User.ID, service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.NotNil(t, res.Assignment.AssignedUserID)
	require.Equal(t, bare.User.ID, *res.Assignment.AssignedUserID)

	// Bulk assign to the bare-grant agent.
	bulk, err := env.svc.BulkLifecycle(ctx, env.adminA, []service.BulkLifecycleItem{
		{DeviceID: remoteJID, ChatJID: chat2JID, ConnectionID: conn.ID},
	}, "assign", &bare.User.ID, "", "")
	require.NoError(t, err)
	require.Len(t, bulk.Succeeded, 1)
	require.Empty(t, bulk.Failed)

	// Assign to the other-device / wrong-connection agents still fails.
	_, err = env.svc.AssignChat(ctx, env.adminA, remoteJID, chatJID, conn.ID, &otherDev.User.ID, service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrForbidden)
	_, err = env.svc.AssignChat(ctx, env.adminA, remoteJID, chatJID, conn.ID, &wrongConn.User.ID, service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrForbidden)
}
