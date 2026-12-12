package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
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

	userA := &ws.WsUser{ID: env.userA.ID, Username: "inbox-admin-a", DisplayName: "Acme Admin",
		TenantID: &env.tenantA.ID, IsActive: true}
	userB := &ws.WsUser{ID: env.userB.ID, Username: "inbox-admin-b", DisplayName: "Beta Admin",
		TenantID: &env.tenantB.ID, IsActive: true}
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
		TenantID: &env.tenantA.ID, IsActive: true}
	userB := &ws.WsUser{ID: env.userB.ID, Username: "inbox-admin-b", DisplayName: "Beta Admin",
		TenantID: &env.tenantB.ID, IsActive: true}

	// Remote device + chat the gateway knows: allowed.
	require.True(t, check(context.Background(), userA, conn.ID, "966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net"))
	// Remote device + chat the gateway 404s: denied.
	require.False(t, check(context.Background(), userA, conn.ID, "966500000001@s.whatsapp.net", "8888888888@s.whatsapp.net"))
	// Cross-tenant on the remote device: denied before any gateway call.
	require.False(t, check(context.Background(), userB, conn.ID, "966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net"))
}
