package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	fws "github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// PR6 (send/WS) hub tests: Lite WS protocol — ticket auth via
// /api/auth/ws-ticket, batch frames per Lite src/lib/events.ts:313,
// device-scoped subscriptions, tenant isolation. Mirrors Lite
// server/ws-bridge/client-hub.ts (ClientHub) + src/lib/ws.ts (WsClient).

type testUsers struct {
	mu    sync.Mutex
	users map[int64]*WsUser
	// revoke kills every live session of a user (L-11: logout /
	// deactivation / password change as the hub sees them).
	revoke func(userID int64)
}

func (u *testUsers) resolve(_ context.Context, id int64) (*WsUser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if w, ok := u.users[id]; ok {
		return w, nil
	}
	return nil, fmt.Errorf("no such user %d", id)
}

func testHub(t *testing.T) (*Hub, *testUsers, func(int64) string) {
	t.Helper()
	users := &testUsers{users: map[int64]*WsUser{
		1: {ID: 1, Username: "alice", DisplayName: "Alice", TenantID: strptr("tnt_a"), IsActive: true},
		2: {ID: 2, Username: "bob", DisplayName: "Bob", TenantID: strptr("tnt_b"), IsActive: true},
		3: {ID: 3, Username: "root", DisplayName: "Root", TenantID: nil, IsSuperAdmin: true, IsActive: true},
		4: {ID: 4, Username: "carol", DisplayName: "Carol", TenantID: strptr("tnt_a"), IsActive: true},
	}}
	// Single-use tickets bound to a session, like the real
	// AuthService.IssueWsTicket / ConsumeWsTicket (30s TTL, one
	// use): consuming returns the L-11 SessionCheck for that
	// session, and users.revoke kills a user's sessions.
	var mu sync.Mutex
	type testTicket struct{ userID, session int64 }
	live := map[int64]bool{} // session id -> live
	var sessionSeq int64
	newSession := func() int64 {
		sessionSeq++
		live[sessionSeq] = true
		return sessionSeq
	}
	tickets := map[string]testTicket{
		"good-a": {1, newSession()}, "good-b": {2, newSession()}, "good-root": {3, newSession()},
	}
	seq := 0
	issue := func(userID int64) string {
		mu.Lock()
		defer mu.Unlock()
		seq++
		ticket := fmt.Sprintf("ticket-%d-%d", userID, seq)
		tickets[ticket] = testTicket{userID, newSession()}
		return ticket
	}
	liveSessions := map[int64]int64{} // session id -> user id
	users.revoke = func(userID int64) {
		mu.Lock()
		defer mu.Unlock()
		for _, tk := range tickets {
			if tk.userID == userID {
				live[tk.session] = false
			}
		}
		// Sessions already consumed are tracked by the check
		// closures below via liveSessions.
		for session, owner := range liveSessions {
			if owner == userID {
				live[session] = false
			}
		}
	}
	hub := NewHub(
		func(ticket string) (int64, SessionCheck, bool) {
			mu.Lock()
			defer mu.Unlock()
			tk, ok := tickets[ticket]
			if !ok {
				return 0, nil, false
			}
			delete(tickets, ticket)
			liveSessions[tk.session] = tk.userID
			check := func() bool {
				mu.Lock()
				defer mu.Unlock()
				return live[tk.session]
			}
			return tk.userID, check, true
		},
		users.resolve,
		func(_ context.Context, _ *WsUser) (BridgeStatus, error) {
			return BridgeStatus{Message: "connected", Connections: []BridgeConnection{
				{ConnectionID: "", ConnectionName: "Embedded", Status: "connected", UpstreamDevices: []string{"111@s.whatsapp.net"}},
			}}, nil
		},
	)
	hub.FlushInterval = 20 * time.Millisecond
	hub.RevalidateInterval = 20 * time.Millisecond
	hub.BatchMax = 50
	hub.ClientQueueSize = 16
	hub.ViewerTTL = time.Minute
	hub.PresenceSweepInterval = time.Minute
	hub.PresenceChecker = func(_ context.Context, _ *WsUser, _, _, _ string) bool { return true }
	t.Cleanup(func() { hub.Stop() })
	return hub, users, issue
}

func strptr(s string) *string { return &s }

func testApp(t *testing.T, hub *Hub) (string, func()) {
	t.Helper()
	app := fiber.New()
	app.Get("/ws", hub.Handler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = app.Listener(ln) }()
	t.Cleanup(func() { _ = app.Shutdown() })
	// Wait until the listener accepts, so the first dial cannot race it.
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), 100*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 5*time.Second, 10*time.Millisecond)
	return "ws://" + ln.Addr().String() + "/ws", func() {}
}

func dialWS(t *testing.T, url, ticket string) *fws.Conn {
	t.Helper()
	dialer := fws.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, resp, err := dialer.Dial(url+"?ticket="+ticket, nil)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readFrame(t *testing.T, conn *fws.Conn) WsEvent {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	var frame WsEvent
	require.NoError(t, json.Unmarshal(data, &frame))
	return frame
}

func readRaw(t *testing.T, conn *fws.Conn) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	return raw
}

func TestWsTicketAuth(t *testing.T) {
	hub, _, _ := testHub(t)
	app := fiber.New()
	app.Get("/ws", hub.Handler())

	// Bad ticket, no upgrade: 401 before any upgrade attempt.
	resp, err := app.Test(newRequest(t, "GET", "/ws?ticket=nope"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)

	// Missing ticket: not a Lite client — falls through (L-01); this
	// isolated app has no host handler behind it, so 404. The
	// fall-through itself is pinned by
	// TestHubHandlerFallsThroughWithoutTicket.
	resp, err = app.Test(newRequest(t, "GET", "/ws"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusNotFound, resp.StatusCode)

	// Valid ticket but no WS upgrade: 426 Upgrade Required.
	resp, err = app.Test(newRequest(t, "GET", "/ws?ticket=good-a"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUpgradeRequired, resp.StatusCode)
}

func newRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	require.NoError(t, err)
	return req
}

func TestWsConnectReceivesBridgeStatus(t *testing.T) {
	hub, _, _ := testHub(t)
	url, _ := testApp(t, hub)

	conn := dialWS(t, url, "good-a")
	frame := readFrame(t, conn)
	require.Equal(t, "BRIDGE_STATUS", frame.Code)
	require.Equal(t, "connected", frame.Message)
	require.Equal(t, 1, hub.ClientCount())
}

func TestWsBroadcastSingleAndBatch(t *testing.T) {
	hub, _, _ := testHub(t)
	// Deterministic batch window (merge-CI failure 50469062930 on
	// 79c7ce4d): with the 20ms test flush interval, a scheduler
	// delay between the two burst broadcasts let the first flush
	// alone as MESSAGE_RECEIVED instead of coalescing into
	// WS_BATCH. A 500ms window (set before any connection's pump
	// starts) makes coalescing independent of CI load; the
	// single-event read simply waits one window.
	hub.FlushInterval = 500 * time.Millisecond
	url, _ := testApp(t, hub)

	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)
	connB := dialWS(t, url, "good-b")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connB).Code)

	// A single event arrives unwrapped (today's wire format).
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", Message: "", DeviceID: "111@s.whatsapp.net",
		Result: map[string]any{"id": "m1"}})
	frame := readFrame(t, connA)
	require.Equal(t, "MESSAGE_RECEIVED", frame.Code)
	require.Equal(t, "111@s.whatsapp.net", frame.DeviceID)

	// Tenant B's client never sees tenant A's event.
	_ = connB.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err := connB.ReadMessage()
	require.Error(t, err, "tenant B must not receive tenant A's event")

	// A burst becomes one WS_BATCH frame, in arrival order.
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", Result: map[string]any{"id": "m2"}})
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", Result: map[string]any{"id": "m3"}})
	raw := readRaw(t, connA)
	require.Equal(t, "WS_BATCH", raw["code"])
	result, ok := raw["result"].(map[string]any)
	require.True(t, ok)
	events, ok := result["events"].([]any)
	require.True(t, ok)
	require.Len(t, events, 2)
}

func TestWsReconnectWithFreshTicket(t *testing.T) {
	hub, _, issue := testHub(t)
	url, _ := testApp(t, hub)

	// First connection: subscribes, receives the status frame.
	conn := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, conn).Code)
	require.Equal(t, 1, hub.ClientCount())
	_ = conn.Close()

	// The old ticket is single-use: reconnecting with it fails.
	dialer := fws.Dialer{HandshakeTimeout: 5 * time.Second}
	_, resp, err := dialer.Dial(url+"?ticket=good-a", nil)
	require.Error(t, err)
	if resp != nil {
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}

	// A fresh ticket reconnects (catch-up: the client refetches the
	// live lists over REST per Lite src/lib/ws-catchup.ts) and live
	// events flow again.
	conn2 := dialWS(t, url, issue(1))
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, conn2).Code)
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", Result: map[string]any{"id": "m9"}})
	require.Equal(t, "MESSAGE_RECEIVED", readFrame(t, conn2).Code)
}

func TestWsSuperAdminGetsNoTenantEvents(t *testing.T) {
	hub, _, _ := testHub(t)
	url, _ := testApp(t, hub)

	conn := dialWS(t, url, "good-root")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, conn).Code)

	// Tenant events never reach the platform super-admin's socket: it
	// owns no tenant's devices.
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", Result: map[string]any{"id": "m1"}})
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err := conn.ReadMessage()
	require.Error(t, err, "super-admin must not receive tenant events")
}

func TestWsPresenceNilCheckerDenies(t *testing.T) {
	hub, _, _ := testHub(t)
	// I1: a nil PresenceChecker must fail CLOSED (the field comment
	// says "nil denies all") — a hub without a wired checker accepts
	// no presence frame at all.
	hub.PresenceChecker = nil
	url, _ := testApp(t, hub)

	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)

	err := connA.WriteMessage(fws.TextMessage, []byte(
		`{"code":"CHAT_VIEWING","device_id":"111@s.whatsapp.net","chat_jid":"333@s.whatsapp.net"}`))
	require.NoError(t, err)
	// No CHAT_VIEWERS frame: the frame was dropped, the client was
	// never registered as a viewer.
	_ = connA.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err = connA.ReadMessage()
	require.Error(t, err, "nil PresenceChecker must deny the presence frame")
}

func TestWsPresenceViewers(t *testing.T) {
	hub, _, _ := testHub(t)
	url, _ := testApp(t, hub)

	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)
	connB := dialWS(t, url, "good-b")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connB).Code)

	view := func(conn *fws.Conn) {
		t.Helper()
		err := conn.WriteMessage(fws.TextMessage, []byte(
			`{"code":"CHAT_VIEWING","device_id":"111@s.whatsapp.net","chat_jid":"333@s.whatsapp.net"}`))
		require.NoError(t, err)
	}

	// Alice views: she gets the viewer list with herself in it.
	view(connA)
	raw := readRaw(t, connA)
	require.Equal(t, "CHAT_VIEWERS", raw["code"])
	require.Equal(t, "111@s.whatsapp.net", raw["device_id"])
	require.Len(t, viewersOf(t, raw), 1)

	// Bob views: both viewers get the updated list (Alice + Bob).
	view(connB)
	require.Len(t, viewersOf(t, readRaw(t, connA)), 2)
	require.Len(t, viewersOf(t, readRaw(t, connB)), 2)

	// Alice leaves: Bob gets the updated list (Bob only); Alice gets
	// nothing — Lite broadcasts to the chat's remaining viewers only.
	err := connA.WriteMessage(fws.TextMessage, []byte(
		`{"code":"CHAT_LEAVING","device_id":"111@s.whatsapp.net","chat_jid":"333@s.whatsapp.net"}`))
	require.NoError(t, err)
	require.Len(t, viewersOf(t, readRaw(t, connB)), 1)
	_ = connA.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err = connA.ReadMessage()
	require.Error(t, err, "the leaver must not receive the viewer list")
}

// viewersOf extracts the viewers array from a CHAT_VIEWERS frame.
func viewersOf(t *testing.T, raw map[string]any) []any {
	t.Helper()
	result, ok := raw["result"].(map[string]any)
	require.True(t, ok, "frame: %v", raw)
	viewers, ok := result["viewers"].([]any)
	require.True(t, ok, "frame: %v", raw)
	return viewers
}

func TestWsReactionBypassesBatchQueue(t *testing.T) {
	hub, _, _ := testHub(t)
	url, _ := testApp(t, hub)

	conn := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, conn).Code)

	// A reaction is latency-sensitive: it is sent immediately, never
	// queued behind the 100ms batch window (Lite client-hub.ts).
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_REACTION", Result: map[string]any{"emoji": "❤️"}})
	frame := readFrame(t, conn)
	require.Equal(t, "MESSAGE_REACTION", frame.Code)
}

// L-01: /ws is shared with the host (GOWA) hub, registered after the
// Lite hub. A request with NO ticket is not a Lite client — it must
// fall through (c.Next) to the host handler instead of being answered
// 401 by Lite, which shadowed the host hub entirely.
func TestHubHandlerFallsThroughWithoutTicket(t *testing.T) {
	hub, _, _ := testHub(t)
	app := fiber.New()
	app.Get("/ws", hub.Handler())
	hostHits := 0
	app.Get("/ws", func(c fiber.Ctx) error {
		hostHits++
		return c.SendStatus(fiber.StatusUpgradeRequired)
	})

	// No ticket param, no upgrade: host handler answers (its 426 guard).
	resp, err := app.Test(newRequest(t, "GET", "/ws"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUpgradeRequired, resp.StatusCode)
	require.Equal(t, 1, hostHits)

	// Other params but still no ticket param: also the host's. Only
	// complete absence of the ticket param falls through — a present
	// but empty ticket is Lite's 401 (pinned in
	// TestHubHandlerStillRejectsInvalidTicket).
	resp, err = app.Test(newRequest(t, "GET", "/ws?foo=bar"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUpgradeRequired, resp.StatusCode)
	require.Equal(t, 2, hostHits)

	// No ticket WITH an upgrade request: also the host's, not Lite's.
	req := newRequest(t, "GET", "/ws")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, err = app.Test(req)
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUpgradeRequired, resp.StatusCode)
	require.Equal(t, 3, hostHits)
	require.Equal(t, 0, hub.ClientCount())
}

// L-01 guard rail: a PRESENT but invalid ticket is a Lite client with
// a bad ticket — 401 from Lite, never fall-through to the host hub
// (falling through would let a garbage ticket reach the host socket).
// Empty counts as present: ?ticket= and bare ?ticket are bad Lite
// tickets, not "no ticket" — only complete absence falls through.
func TestHubHandlerStillRejectsInvalidTicket(t *testing.T) {
	hub, _, _ := testHub(t)
	app := fiber.New()
	app.Get("/ws", hub.Handler())
	hostHits := 0
	app.Get("/ws", func(c fiber.Ctx) error {
		hostHits++
		return c.SendStatus(fiber.StatusUpgradeRequired)
	})

	resp, err := app.Test(newRequest(t, "GET", "/ws?ticket=garbage"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, 0, hostHits, "invalid ticket must not fall through to the host handler")

	// Present but empty (?ticket=): Lite's 401, host untouched.
	resp, err = app.Test(newRequest(t, "GET", "/ws?ticket="))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, 0, hostHits, "empty ticket must not fall through to the host handler")

	// Present with no '=' at all (?ticket): same.
	resp, err = app.Test(newRequest(t, "GET", "/ws?ticket"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, 0, hostHits, "bare ticket param must not fall through to the host handler")

	// Duplicate params: presence is what matters, value is the first
	// (c.Query, unchanged) — an empty first ticket stays a 401 even
	// with a valid one behind it.
	resp, err = app.Test(newRequest(t, "GET", "/ws?ticket=&ticket=good-a"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, 0, hostHits)

	// Same with an upgrade request: still Lite's 401, host untouched.
	req := newRequest(t, "GET", "/ws?ticket=garbage")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, err = app.Test(req)
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, 0, hostHits)

	// Valid ticket still Lite's: consumed, then 426 (no upgrade
	// here), host untouched. (good-a survived the duplicate case
	// above because the empty first value never consumed it.)
	resp, err = app.Test(newRequest(t, "GET", "/ws?ticket=good-a"))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUpgradeRequired, resp.StatusCode)
	require.Equal(t, 0, hostHits)
}

// L-11: revoking the session behind an open socket (logout,
// deactivation, password/role/device change — all delete the
// session rows) closes the socket within one RevalidateInterval;
// no further events reach it, and other tenants' sockets are
// unaffected. On the old code the revoked socket received events
// indefinitely.
func TestWsRevokedSessionClosesConn(t *testing.T) {
	hub, users, _ := testHub(t)
	url, _ := testApp(t, hub)

	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)
	connB := dialWS(t, url, "good-b")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connB).Code)
	require.Equal(t, 2, hub.ClientCount())

	users.revoke(1)

	// Closed within the bound (20ms interval in tests; 30s in prod).
	require.Eventually(t, func() bool { return hub.ClientCount() == 1 },
		5*time.Second, 10*time.Millisecond, "revoked socket must be closed")

	// No further events reach the revoked socket.
	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", Result: map[string]any{"id": "after-revoke"}})
	_ = connA.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err := connA.ReadMessage()
	require.Error(t, err, "revoked socket must not receive events")

	// The other tenant's socket is unaffected and still receives.
	hub.Broadcast("tnt_b", WsEvent{Code: "MESSAGE_RECEIVED", Result: map[string]any{"id": "for-b"}})
	require.Equal(t, "MESSAGE_RECEIVED", readFrame(t, connB).Code)
	require.Equal(t, 1, hub.ClientCount())
}

// L-11 fail-closed: a ticket consumer that returns no SessionCheck
// must not open an unrevocable socket.
func TestWsNilSessionCheckRejected(t *testing.T) {
	_, users, _ := testHub(t)
	hub := NewHub(
		func(string) (int64, SessionCheck, bool) { return 1, nil, true },
		users.resolve,
		func(_ context.Context, _ *WsUser) (BridgeStatus, error) {
			return BridgeStatus{Message: "connected"}, nil
		},
	)
	t.Cleanup(func() { hub.Stop() })
	url, _ := testApp(t, hub)

	dialer := fws.Dialer{HandshakeTimeout: 5 * time.Second}
	_, resp, err := dialer.Dial(url+"?ticket=whatever", nil)
	require.Error(t, err)
	if resp != nil {
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
	require.Equal(t, 0, hub.ClientCount())
}

// L-31: a content-bearing broadcast is filtered per recipient —
// the replacement frame goes only to the user the filter names,
// everyone else in the tenant gets the original, and other tenants
// get nothing. On the pre-fix hub both tenant clients received the
// full content.
func TestWsBroadcastContentFilterPerRecipient(t *testing.T) {
	hub, _, issue := testHub(t)
	hub.ContentFilter = func(tenantID string, event WsEvent, recipients []*WsUser) (map[int64]WsEvent, map[int64]bool) {
		require.Equal(t, "tnt_a", tenantID)
		require.Len(t, recipients, 2, "one filter call for the whole recipient set")
		return map[int64]WsEvent{4: RedactContentEvent(event, "assigned_other")}, nil
	}
	url, _ := testApp(t, hub)
	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)
	connC := dialWS(t, url, issue(4))
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connC).Code)
	connB := dialWS(t, url, "good-b")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connB).Code)

	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_RECEIVED", DeviceID: "111@s.whatsapp.net",
		Result: map[string]any{"id": "m1", "chat_jid": "333@s.whatsapp.net", "content": "secret text"}})

	full := readRaw(t, connA)
	require.Equal(t, "secret text", full["result"].(map[string]any)["content"])
	redacted := readRaw(t, connC)
	result := redacted["result"].(map[string]any)
	require.Equal(t, "", result["content"])
	require.Equal(t, true, result["content_redacted"])
	require.Equal(t, "assigned_other", result["redaction_reason"])
	require.Equal(t, "m1", result["id"], "metadata survives for list/unread refresh")

	// Cross-tenant: nothing at all.
	_ = connB.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err := connB.ReadMessage()
	require.Error(t, err, "tenant B must not receive tenant A's event")
}

// L-31 fail-closed: a hub with no ContentFilter wired redacts
// content-bearing frames for every recipient (like the nil
// PresenceChecker), while metadata-only frames pass through.
func TestWsBroadcastNilContentFilterRedacts(t *testing.T) {
	hub, _, _ := testHub(t)
	require.Nil(t, hub.ContentFilter)
	url, _ := testApp(t, hub)
	conn := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, conn).Code)

	hub.Broadcast("tnt_a", WsEvent{Code: "MESSAGE_EDITED", DeviceID: "111@s.whatsapp.net",
		Result: map[string]any{"id": "m1", "chat_jid": "333@s.whatsapp.net", "content": "secret text"}})
	result := readRaw(t, conn)["result"].(map[string]any)
	require.Equal(t, "", result["content"])
	require.Equal(t, true, result["content_redacted"])

	hub.Broadcast("tnt_a", WsEvent{Code: "CHAT_UPDATED", Message: "deleted",
		Result: map[string]any{"chat_jid": "333@s.whatsapp.net"}})
	frame := readRaw(t, conn)
	require.Equal(t, "CHAT_UPDATED", frame["code"])
	_, redacted := frame["result"].(map[string]any)["content_redacted"]
	require.False(t, redacted, "metadata-only frames are not redacted")
}

// Grant parity: a recipient the ContentFilter drops receives
// nothing at all (not a redacted frame), while other tenant
// recipients still get the frame; with no filter wired, a
// grant-restricted recipient is dropped fail-closed.
func TestWsBroadcastGrantDropNotDelivered(t *testing.T) {
	hub, users, issue := testHub(t)
	users.users[4].AllowedDevicePairs = []string{"::999@s.whatsapp.net"}
	hub.ContentFilter = func(_ string, _ WsEvent, recipients []*WsUser) (map[int64]WsEvent, map[int64]bool) {
		drops := map[int64]bool{}
		for _, u := range recipients {
			if len(u.AllowedDevicePairs) > 0 {
				drops[u.ID] = true
			}
		}
		return nil, drops
	}
	url, _ := testApp(t, hub)
	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)
	connC := dialWS(t, url, issue(4))
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connC).Code)

	hub.Broadcast("tnt_a", WsEvent{Code: "CHAT_UPDATED", Message: "deleted",
		DeviceID: "111@s.whatsapp.net", Result: map[string]any{"chat_jid": "333@s.whatsapp.net"}})
	frame := readFrame(t, connA)
	require.Equal(t, "CHAT_UPDATED", frame.Code)
	_ = connC.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, _, err := connC.ReadMessage()
	require.Error(t, err, "dropped recipient must receive nothing")
}

func TestWsBroadcastNilFilterDropsRestricted(t *testing.T) {
	hub, users, issue := testHub(t)
	users.users[4].AllowedDevicePairs = []string{"::111@s.whatsapp.net"}
	require.Nil(t, hub.ContentFilter)
	url, _ := testApp(t, hub)
	connA := dialWS(t, url, "good-a")
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connA).Code)
	connC := dialWS(t, url, issue(4))
	require.Equal(t, "BRIDGE_STATUS", readFrame(t, connC).Code)

	hub.Broadcast("tnt_a", WsEvent{Code: "CHAT_UPDATED", Message: "deleted",
		DeviceID: "111@s.whatsapp.net", Result: map[string]any{"chat_jid": "333@s.whatsapp.net"}})
	require.Equal(t, "CHAT_UPDATED", readFrame(t, connA).Code,
		"unrestricted recipient still receives metadata frames")
	_ = connC.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, _, err := connC.ReadMessage()
	require.Error(t, err, "nil filter cannot authorize a restricted recipient")
}
