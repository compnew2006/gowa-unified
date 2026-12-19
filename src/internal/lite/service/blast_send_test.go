package service_test

import (
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// SendBlastText is the one send path allowed to start a new chat
// on an embedded device (an opted-in Blast recipient may have no
// prior conversation). These tests pin the boundary: Blast to a
// chat-less recipient succeeds through the fake GOWA sender, the
// user/system paths keep the R15 existing-chat check, and an
// expired tenant is still refused on the Blast path.

const blastNewChatJID = "966500000099@s.whatsapp.net" // no seeded chat on inboxDevA

func TestSendBlastTextEmbeddedNoExistingChatSucceeds(t *testing.T) {
	env := newSendEnv(t)

	res, err := env.svc.SendBlastText(env.ctxA, inboxDevA, blastNewChatJID, "",
		"Hi Ali", "blast:recipient-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.NotEmpty(t, res.MessageID)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text)
	require.Equal(t, blastNewChatJID, env.sender.lastText.Phone)

	// Same stable key replays without a second gateway call
	// (idempotency unchanged on the Blast path).
	res2, err := env.svc.SendBlastText(env.ctxA, inboxDevA, blastNewChatJID, "",
		"Hi Ali", "blast:recipient-1")
	require.NoError(t, err)
	require.Equal(t, res.MessageID, res2.MessageID)
	text, _, _ = env.sender.calls()
	require.Equal(t, 1, text)
}

func TestSendTextAndSystemTextNoExistingChatStillFail(t *testing.T) {
	env := newSendEnv(t)

	// R15 is not weakened: user and system sends to a chat that
	// does not exist on the embedded device still 404 before any
	// gateway call.
	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, blastNewChatJID, "",
		"hi", "", "r15-user")
	require.ErrorIs(t, err, store.ErrNotFound)

	_, err = env.svc.SendSystemText(env.ctxA, 0, inboxDevA, blastNewChatJID, "",
		"away reply", "r15-system")
	require.ErrorIs(t, err, store.ErrNotFound)

	text, _, _ := env.sender.calls()
	require.Equal(t, 0, text, "nothing reached the gateway")
}

func TestSendBlastTextExpiredTenantStillRefused(t *testing.T) {
	env := newSendEnv(t)
	expireTenantF9(t, env.st, env.tenantA.ID)

	// The allowNewChat escape skips only the chat-existence check:
	// the expired-tenant full stop still refuses, even to a
	// chat-less recipient.
	_, err := env.svc.SendBlastText(env.ctxA, inboxDevA, blastNewChatJID, "",
		"Hi Ali", "blast:recipient-expired")
	require.ErrorIs(t, err, service.ErrTenantExpired)

	text, _, _ := env.sender.calls()
	require.Equal(t, 0, text, "nothing reached the gateway")
}
