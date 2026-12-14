package service_test

import (
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Self-claim paths must honour the per-user account restriction
// (device allow-list) the same way AssignChat's target check does:
// a restricted agent may only claim chats on accounts granted to
// them. An empty allow-list is unrestricted. Grant parity PR-D:
// ClaimChat and ReopenChat both refuse a restricted actor outright
// (ErrDeviceForbidden, chat state untouched). Grant parity PR-B: the send path now
// refuses a restricted send outright (ErrDeviceForbidden) instead
// of sending unclaimed.

const lifeDevOther = "9999999999@s.whatsapp.net"

// restrictedAgent creates an agent whose allow-list names only
// grantedDevice, and returns a fresh session user carrying it.
func restrictedAgent(t *testing.T, env *lifeEnv, tenantID, username, grantedDevice string) *store.SessionUser {
	t.Helper()
	agent := lifeAgent(t, env.st, tenantID, username)
	require.NoError(t, env.st.SetUserDeviceAccess(env.ctxA, tenantID, agent.User.ID,
		[]store.DeviceAccessPair{{ConnectionID: "", DeviceID: grantedDevice}}))
	return lifeSessionUser(t, env.st, agent.User)
}

func TestClaimChatRespectsAccountGrant(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Restricted to another account: claiming on lifeDevA is refused
	// and the chat stays unclaimed.
	restricted := restrictedAgent(t, env, env.tenantA.ID, "claim-restricted", lifeDevOther)
	_, err := svc.ClaimChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	state, err := svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "pending", state.Assignment.Status)
	require.Nil(t, state.Assignment.AssignedUserID)

	// Granted the account: the same claim succeeds.
	granted := restrictedAgent(t, env, env.tenantA.ID, "claim-granted", lifeDevA)
	res, err := svc.ClaimChat(env.ctxA, granted, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.Equal(t, "open", res.Assignment.Status)
	require.Equal(t, granted.User.ID, *res.Assignment.AssignedUserID)

	// Unrestricted (empty allow-list) still claims as before.
	res, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.Equal(t, "open", res.Assignment.Status)
	require.Equal(t, env.agentA1.User.ID, *res.Assignment.AssignedUserID)
}

func TestReopenAssignToSelfRespectsAccountGrant(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	restricted := restrictedAgent(t, env, env.tenantA.ID, "reopen-restricted", lifeDevOther)

	// Closed chat reopened by a restricted agent (assign-to-self or
	// not): grant parity PR-D refuses outright, chat stays closed.
	_, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.ReopenChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{AssignToSelf: true})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	state, err := svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "closed", state.Assignment.Status)

	// A granted agent reopening with assign-to-self still claims it.
	granted := restrictedAgent(t, env, env.tenantA.ID, "reopen-granted", lifeDevA)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	res, err := svc.ReopenChat(env.ctxA, granted, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{AssignToSelf: true})
	require.NoError(t, err)
	require.Equal(t, "open", res.Assignment.Status)
	require.Equal(t, granted.User.ID, *res.Assignment.AssignedUserID)
}

func TestSendPolicyClaimRespectsAccountGrant(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	restricted := restrictedAgent(t, env, env.tenantA.ID, "policy-restricted", lifeDevOther)

	// Pending + auto_claim (default policy): grant parity PR-B —
	// a restricted sender is refused outright (403
	// DEVICE_FORBIDDEN); the chat stays pending and unclaimed.
	err := svc.EnforceInboxPolicyBeforeSend(env.ctxA, restricted, lifeDevA, lifeChat1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	state, err := svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "pending", state.Assignment.Status)
	require.Nil(t, state.Assignment.AssignedUserID)

	// A granted sender is auto-claimed as before.
	granted := restrictedAgent(t, env, env.tenantA.ID, "policy-granted", lifeDevA)
	require.NoError(t, svc.EnforceInboxPolicyBeforeSend(env.ctxA, granted, lifeDevA, lifeChat1, ""))
	state, err = svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "open", state.Assignment.Status)
	require.Equal(t, granted.User.ID, *state.Assignment.AssignedUserID)

	// Closed + reopen_and_claim: a restricted sender is refused
	// before any reopen — the chat stays closed.
	require.NoError(t, env.st.SetSetting(env.ctxA, env.tenantA.ID, "inbox_policy",
		`{"unassigned_reply_policy":"auto_claim","closed_reply_policy":"reopen_and_claim"}`))
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	err = svc.EnforceInboxPolicyBeforeSend(env.ctxA, restricted, lifeDevA, lifeChat2, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	state, err = svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat2, "")
	require.NoError(t, err)
	require.Equal(t, "closed", state.Assignment.Status)
	require.Nil(t, state.Assignment.AssignedUserID)

	// A granted sender on a closed chat reopens and claims it.
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.NoError(t, svc.EnforceInboxPolicyBeforeSend(env.ctxA, granted, lifeDevA, lifeChat2, ""))
	state, err = svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat2, "")
	require.NoError(t, err)
	require.Equal(t, "open", state.Assignment.Status)
	require.Equal(t, granted.User.ID, *state.Assignment.AssignedUserID)
}

func TestClaimCrossTenantNotFound(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Tenant B's restricted agent (granted only tenant B's account)
	// cannot claim — or auto-claim — a chat on tenant A's account:
	// the device does not resolve in their tenant (404).
	restrictedB := restrictedAgent(t, env, env.tenantB.ID, "claim-restricted-b", lifeDevB)
	_, err := svc.ClaimChat(env.ctxB, restrictedB, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, store.ErrNotFound)
	err = svc.EnforceInboxPolicyBeforeSend(env.ctxB, restrictedB, lifeDevA, lifeChat1, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ReopenChat(env.ctxB, restrictedB, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{AssignToSelf: true})
	require.ErrorIs(t, err, store.ErrNotFound)
}
