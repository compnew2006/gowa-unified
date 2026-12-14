package service_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
)

// P2 reliability: a not-ready device send is 409 DEVICE_NOT_READY
// (ErrDeviceNotReady, localized at the handler — same as the
// privacy routes, PR #121), never a 500, and the idempotency claim
// completes 'failed' so the same key may re-attempt once paired.

func TestSendTextDeviceNotReadyReturnedMayRetry(t *testing.T) {
	env := newSendEnv(t)
	env.sender.err = pkgError.ErrNotLoggedIn

	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-nr1")
	require.ErrorIs(t, err, service.ErrDeviceNotReady)

	env.sender.err = nil
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-nr1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	text, _, _ := env.sender.calls()
	require.Equal(t, 2, text)
}

// utils.MustLogin panics DeviceStateError for an unlinked slot: the
// panic is recovered as ErrDeviceNotReady, claim completed 'failed'.
func TestSendTextDeviceNotReadyPanicMayRetry(t *testing.T) {
	env := newSendEnv(t)
	env.sender.panicWith = pkgError.ErrNotConnected

	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-nr2")
	require.ErrorIs(t, err, service.ErrDeviceNotReady)

	env.sender.panicWith = nil
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-nr2")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
}

// Any other dispatch panic: outcome unconfirmed — 'unknown',
// terminal, never auto-resent, claim not stranded pending.
func TestSendTextPanicIsUnknownNotResent(t *testing.T) {
	env := newSendEnv(t)
	env.sender.panicWith = "boom"

	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-panic")
	require.NoError(t, err)
	require.Equal(t, "unknown", res.Status)

	env.sender.panicWith = nil
	res2, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-panic")
	require.NoError(t, err)
	require.Equal(t, "unknown", res2.Status)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text, "a panicked send must never auto-resend")
}

// Remote gateway 409 DEVICE_NOT_READY maps to ErrDeviceNotReady
// (localized, no raw upstream text) and may re-attempt.
func TestSendTextRemoteDeviceNotReadyMayRetry(t *testing.T) {
	env := newSendEnv(t)
	ctx := env.ctxA
	notReady := true
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_out",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/send/message", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		if notReady {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "DEVICE_NOT_READY", "message": "WhatsApp is not logged in",
			})
			return
		}
		writeGowaEnvelope(w, map[string]any{"message_id": "3EB0REMOTE", "status": "sent"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.ienv.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	dev := "966500000001@s.whatsapp.net"
	require.NoError(t, env.st.MapDevice(ctx, dev, env.tenantA.ID, "Remote 1"))

	_, err = env.svc.SendText(ctx, env.userA.ID, dev, inboxChatA1, conn.ID, "hello", "", "key-nr3")
	require.ErrorIs(t, err, service.ErrDeviceNotReady)

	notReady = false
	res, err := env.svc.SendText(ctx, env.userA.ID, dev, inboxChatA1, conn.ID, "hello", "", "key-nr3")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, "3EB0REMOTE", res.MessageID)
}
