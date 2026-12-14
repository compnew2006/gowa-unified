package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// Fix round 1, I1: the wired PresenceChecker mirrors Lite's two
// presence checks (server/ws-bridge/client-hub.ts:240-246) —
// tenant-scoped device access (ResolveDevice) plus chat readability
// (embedded chat existence; the live gateway call for remote devices,
// per the R15 rule that the remote call itself is the verification).
// Cross-tenant frames, unknown chats, and the super-admin are denied.

func TestPresenceChecker(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	check := service.NewPresenceChecker(env.devices, env.svc)

	// Tenant admins connect with SupervisorView set by the resolver
	// (hasSupervisorView); model that here (S9 presence content gate).
	userA := &ws.WsUser{ID: env.userA.ID, Username: "inbox-admin-a", DisplayName: "Acme Admin",
		TenantID: &env.tenantA.ID, IsActive: true, SupervisorView: true}
	userB := &ws.WsUser{ID: env.userB.ID, Username: "inbox-admin-b", DisplayName: "Beta Admin",
		TenantID: &env.tenantB.ID, IsActive: true, SupervisorView: true}
	superAdmin := &ws.WsUser{ID: 999, Username: "root", DisplayName: "Root",
		TenantID: nil, IsSuperAdmin: true, IsActive: true}

	// Own device + existing chat: allowed.
	require.True(t, check(ctx, userA, "", inboxDevA, inboxChatA1))
	// Cross-tenant: tenant B's user on tenant A's device is denied.
	require.False(t, check(ctx, userB, "", inboxDevA, inboxChatA1))
	// Own device, unknown chat: denied (fail-closed).
	require.False(t, check(ctx, userA, "", inboxDevA, "0000000000@s.whatsapp.net"))
	// Unknown device: denied.
	require.False(t, check(ctx, userA, "", "9999999999@s.whatsapp.net", inboxChatA1))
	// The platform super-admin owns no tenant's devices: denied.
	require.False(t, check(ctx, superAdmin, "", inboxDevA, inboxChatA1))
	// No user at all: denied.
	require.False(t, check(ctx, nil, "", inboxDevA, inboxChatA1))

	// Grant parity: a supervisor restricted to another account is
	// denied on this device (no supervisor bypass); granted this
	// device (bare pair) passes; empty grant above already passed.
	restricted := *userA
	restricted.AllowedDevicePairs = []string{"::1212121212@s.whatsapp.net"}
	require.False(t, check(ctx, &restricted, "", inboxDevA, inboxChatA1))
	granted := *userA
	granted.AllowedDevicePairs = []string{"::" + inboxDevA}
	require.True(t, check(ctx, &granted, "", inboxDevA, inboxChatA1))
}

func TestPresenceCheckerRemote(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA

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
	mux.HandleFunc("/chat/7777777777@s.whatsapp.net/messages", func(w http.ResponseWriter, r *http.Request) {
		// Explicit-connection resolve verifies membership and passes
		// the gateway's own device id (S3 — same as the
		// connection-less resolution, not the caller's storage JID).
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data":       []map[string]any{},
			"pagination": map[string]any{"limit": 1, "offset": 0, "total": 0},
		})
	})
	mux.HandleFunc("/chat/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"chat not found"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Username: "", Password: "", Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))

	check := service.NewPresenceChecker(env.devices, env.svc)
	userA := &ws.WsUser{ID: env.userA.ID, Username: "inbox-admin-a", DisplayName: "Acme Admin",
		TenantID: &env.tenantA.ID, IsActive: true, SupervisorView: true}
	userB := &ws.WsUser{ID: env.userB.ID, Username: "inbox-admin-b", DisplayName: "Beta Admin",
		TenantID: &env.tenantB.ID, IsActive: true, SupervisorView: true}

	// Remote device + chat the gateway knows: allowed.
	require.True(t, check(context.Background(), userA, conn.ID, "966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net"))
	// Remote device + chat the gateway 404s: denied.
	require.False(t, check(context.Background(), userA, conn.ID, "966500000001@s.whatsapp.net", "8888888888@s.whatsapp.net"))
	// Cross-tenant on the remote device: denied before any gateway call.
	require.False(t, check(context.Background(), userB, conn.ID, "966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net"))
}

// S9: presence is gated like chat content — a plain agent may only
// announce/view presence on a lifecycle chat assigned open to them;
// assigned-other, pending and closed deny (the viewer-names leak).
// Supervisors keep the existence-only rule.
func TestPresenceCheckerAgentContentGate(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	check := service.NewPresenceChecker(env.devices, env.svc)

	mkAgent := func(username string) *ws.WsUser {
		u, err := env.st.CreateUser(ctx, &store.User{
			TenantID: &env.tenantA.ID, Username: username, DisplayName: username,
			Role: "agent", PasswordHash: "x", IsActive: true,
		})
		require.NoError(t, err)
		return &ws.WsUser{ID: u.ID, Username: username, DisplayName: username,
			TenantID: &env.tenantA.ID, IsActive: true}
	}
	agent1 := mkAgent("presence-agent-1")
	agent2 := mkAgent("presence-agent-2")

	assign := func(chatJID, status string, assignee *int64) {
		// F-4: seed through the CAS on whatever state the chat is in
		// (the closed re-seed below transitions the open row).
		expected := store.AssignmentState{}
		if cur, err := env.st.GetChatAssignment(ctx, env.tenantA.ID, "", inboxDevA, chatJID); err == nil {
			expected = store.StateOf(cur, true)
		}
		_, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, expected,
			&store.ChatAssignment{
				ConnectionID: "", DeviceID: inboxDevA, ChatJID: chatJID,
				Status: status, AssignedUserID: assignee,
			},
			&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
		require.NoError(t, err)
	}
	assign(inboxChatA1, "open", &agent1.ID)

	// Assignee: allowed. Assigned-other: denied (S9 leak).
	require.True(t, check(ctx, agent1, "", inboxDevA, inboxChatA1))
	require.False(t, check(ctx, agent2, "", inboxDevA, inboxChatA1))
	// Pending (no assignment row): denied for a plain agent.
	require.False(t, check(ctx, agent1, "", inboxDevA, inboxChatA2))
	// Supervisor on the assigned-other/pending chats: allowed.
	supervisor := &ws.WsUser{ID: agent2.ID, Username: "presence-agent-2",
		TenantID: &env.tenantA.ID, IsActive: true, SupervisorView: true}
	require.True(t, check(ctx, supervisor, "", inboxDevA, inboxChatA1))
	require.True(t, check(ctx, supervisor, "", inboxDevA, inboxChatA2))

	// Closed: even the former assignee is denied.
	assign(inboxChatA1, "closed", nil)
	require.False(t, check(ctx, agent1, "", inboxDevA, inboxChatA1))
}
