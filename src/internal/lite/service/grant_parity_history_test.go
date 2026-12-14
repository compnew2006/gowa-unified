package service_test

// Grant parity for the chat-history request.
//
// Oracle: Gowa-Lite (tmp/Gowa-Lite @ 3226c39)
//   server/routes/inbox-messages.ts:107-112 — POST
//   /api/unified/chats/:deviceId/:jid/history sits behind
//   requireDeviceParamAccess, i.e. the same per-user device
//   allow-list as every other inbox route (403 DEVICE_FORBIDDEN,
//   «غير مصرح لك بالوصول إلى حساب واتساب هذا»).
//
// The gap this closes [مؤكد]: PR-B (grant parity send) asserted the
// grant inside the inbox-policy enforcer, which the send family runs
// (text/media/reaction/revoke/edit/forward). The history route runs
// NO inbox policy — Lite runs none on it either — so RequestHistory
// resolved the device with tenancy only and called the gateway for an
// ungranted in-tenant account.
//
// The grant is asserted directly instead: tenancy first (404), then
// the grant (403) — the same order as RevokeMessage/EditMessage.

import (
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func TestRequestHistoryGrantForbidden(t *testing.T) {
	env := sendGrantEnv(t)
	restricted := grantAgent(t, env.st, env.tenantA.ID, "history-restricted",
		store.DeviceAccessPair{ConnectionID: "", DeviceID: inboxDevA})
	uid := restricted.User.ID

	// Ungranted in-tenant account: refused, and the history gateway
	// is never called.
	_, err := env.svc.RequestHistory(env.ctxA, uid, grantAcctB, grantChatB1, "", 10)
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "history on an ungranted account")
	require.Equal(t, 0, env.chatter.calls, "the history gateway must not be called")

	// Granted account: works.
	resp, err := env.svc.RequestHistory(env.ctxA, uid, inboxDevA, inboxChatA1, "", 10)
	require.NoError(t, err)
	require.Equal(t, "ok", resp.Status)
	require.Equal(t, 1, env.chatter.calls)

	// Empty grant = unrestricted (Lite hasDeviceAccess).
	unrestricted := grantAgent(t, env.st, env.tenantA.ID, "history-unrestricted")
	resp, err = env.svc.RequestHistory(env.ctxA, unrestricted.User.ID, grantAcctB, grantChatB1, "", 10)
	require.NoError(t, err)
	require.Equal(t, "ok", resp.Status)
	require.Equal(t, 2, env.chatter.calls)

	// Cross-tenant stays 404, never 403 — tenancy resolves before the
	// grant, so the split never probes another tenant's devices.
	_, err = env.svc.RequestHistory(env.ctxB, env.userB.ID, inboxDevA, inboxChatA1, "", 10)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.NotErrorIs(t, err, service.ErrDeviceForbidden)
}
