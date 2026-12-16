package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Grant parity PR-D (remaining surfaces): groups directory +
// per-device group operations, analytics, chat-state
// (archive/pin/block/clear/delete), lifecycle
// claim/assign/release/reopen actor grant (+ lifecycle read),
// read/favourite/mute, assignable-agents. Same semantics as
// PR-A/B/C: empty grant = unrestricted, scoped = exact
// (connection, device), bare = device on any connection, nil actor
// fails closed, tenancy first (cross-tenant 404 before in-tenant
// ungranted 403 DEVICE_FORBIDDEN), no supervisor bypass
// (grantUser carries chats:view_all).

const (
	grantGroupA = "111111111111-1111111111@g.us"
	grantGroupB = "222222222222-2222222222@g.us"
)

// grantGroupService builds a GroupService over grantEnv's two
// tenant-A accounts, each with one group, plus cached group
// messages (A: 2 unread candidates, B: 3).
func grantGroupService(t *testing.T, env *inboxEnv) *service.GroupService {
	t.Helper()
	groups := newFakeGroupUsecase()
	for _, seed := range []struct{ slot, storage, jid, name string }{
		{"main-a", inboxDevA, grantGroupA, "Alpha Group"},
		{"main-a2", grantAcctB, grantGroupB, "Bravo Group"},
	} {
		for _, key := range []string{seed.slot, seed.storage} {
			groups.seed(key, seed.jid, seed.name, "",
				[]string{"966500000001@s.whatsapp.net"}, nil)
		}
	}
	lister := newFakeGroupLister()
	lister.seed("main-a", testGroupInfo(grantGroupA, "Alpha Group", "", 1))
	lister.seed(inboxDevA, testGroupInfo(grantGroupA, "Alpha Group", "", 1))
	lister.seed("main-a2", testGroupInfo(grantGroupB, "Bravo Group", "", 1))
	lister.seed(grantAcctB, testGroupInfo(grantGroupB, "Bravo Group", "", 1))
	now := time.Now()
	_, err := env.st.UpsertCachedMessages(context.Background(), env.tenantA.ID, []store.CachedMessage{
		{ConnectionID: "", DeviceID: inboxDevA, ChatJID: grantGroupA, ID: "ga1", Content: "m", TimestampMs: now.Add(-time.Hour).UnixMilli()},
		{ConnectionID: "", DeviceID: inboxDevA, ChatJID: grantGroupA, ID: "ga2", Content: "m", TimestampMs: now.Add(-50 * time.Minute).UnixMilli()},
		{ConnectionID: "", DeviceID: grantAcctB, ChatJID: grantGroupB, ID: "gb1", Content: "m", TimestampMs: now.Add(-40 * time.Minute).UnixMilli()},
		{ConnectionID: "", DeviceID: grantAcctB, ChatJID: grantGroupB, ID: "gb2", Content: "m", TimestampMs: now.Add(-30 * time.Minute).UnixMilli()},
		{ConnectionID: "", DeviceID: grantAcctB, ChatJID: grantGroupB, ID: "gb3", Content: "m", TimestampMs: now.Add(-20 * time.Minute).UnixMilli()},
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)
	return service.NewGroupService(env.st, env.devices, groups, lister, groupTestDeviceCtx)
}

func TestGrantParityGroupDirectory(t *testing.T) {
	env := grantEnv(t)
	svc := grantGroupService(t, env)
	ctx := env.ctxA
	restricted := grantUser(env, "::"+inboxDevA)

	// Restricted: only acct A's group/account/unread survive.
	res, err := svc.ListUnifiedGroups(ctx, restricted, nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	require.Equal(t, grantGroupA, res.Items[0].JID)
	require.Equal(t, 1, res.GroupsCount)
	require.Equal(t, 2, res.TotalUnread)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, inboxDevA, res.Accounts[0].ID)

	// Selecting the ungranted account is DEVICE_FORBIDDEN;
	// selecting the granted one works.
	_, err = svc.ListUnifiedGroups(ctx, restricted, []string{grantAcctB})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	res, err = svc.ListUnifiedGroups(ctx, restricted, []string{inboxDevA})
	require.NoError(t, err)
	require.Len(t, res.Items, 1)

	// Empty grant = unrestricted: both groups, unread summed.
	res, err = svc.ListUnifiedGroups(ctx, grantUser(env), nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 2)
	require.Equal(t, 5, res.TotalUnread)
	require.Len(t, res.Accounts, 2)

	// Nil actor fails closed to an empty directory, never the
	// tenant's; selecting anything is DEVICE_FORBIDDEN.
	res, err = svc.ListUnifiedGroups(ctx, nil, nil)
	require.NoError(t, err)
	require.Empty(t, res.Items)
	require.Empty(t, res.Accounts)
	require.Equal(t, 0, res.TotalUnread)
	require.Empty(t, res.DeviceErrors)
	_, err = svc.ListUnifiedGroups(ctx, nil, []string{inboxDevA})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Unread badge is grant-scoped; nil is zero.
	total, err := svc.GroupsUnread(ctx, restricted)
	require.NoError(t, err)
	require.Equal(t, 2, total)
	total, err = svc.GroupsUnread(ctx, grantUser(env))
	require.NoError(t, err)
	require.Equal(t, 5, total)
	total, err = svc.GroupsUnread(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, 0, total)

	// Mark-read on the ungranted account: 403, unread untouched.
	_, err = svc.MarkGroupRead(ctx, restricted, grantAcctB, grantGroupB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	total, err = svc.GroupsUnread(ctx, grantUser(env))
	require.NoError(t, err)
	require.Equal(t, 5, total)
	// Granted account marks read; nil actor fails closed.
	_, err = svc.MarkGroupRead(ctx, restricted, inboxDevA, grantGroupA, "")
	require.NoError(t, err)
	total, err = svc.GroupsUnread(ctx, restricted)
	require.NoError(t, err)
	require.Equal(t, 0, total)
	_, err = svc.MarkGroupRead(ctx, nil, inboxDevA, grantGroupA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Cross-tenant stays 404, never 403.
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = svc.MarkGroupRead(env.ctxB, other, grantAcctB, grantGroupB, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGrantParityGroupPerDevice(t *testing.T) {
	env := grantEnv(t)
	svc := grantGroupService(t, env)
	ctx := env.ctxA
	restricted := grantUser(env, "::"+inboxDevA)
	participant := []string{"966500000009@s.whatsapp.net"}

	// Every per-device operation on the ungranted account is 403.
	_, err := svc.ListGroups(ctx, restricted, grantAcctB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.CreateGroup(ctx, restricted, grantAcctB, "", "Sneaky", nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.JoinGroupWithLink(ctx, restricted, grantAcctB, "", "https://chat.whatsapp.com/abc")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.GroupInfoFromLink(ctx, restricted, grantAcctB, "", "https://chat.whatsapp.com/abc")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.GroupInfo(ctx, restricted, grantAcctB, "", grantGroupB)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.LeaveGroup(ctx, restricted, grantAcctB, "", grantGroupB), service.ErrDeviceForbidden)
	_, err = svc.ListParticipants(ctx, restricted, grantAcctB, "", grantGroupB)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, _, err = svc.ExportParticipants(ctx, restricted, grantAcctB, "", grantGroupB)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ManageParticipants(ctx, restricted, grantAcctB, "", grantGroupB, "add", participant)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ListParticipantRequests(ctx, restricted, grantAcctB, "", grantGroupB)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.DecideParticipantRequests(ctx, restricted, grantAcctB, "", grantGroupB, "approve", participant)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.SetGroupName(ctx, restricted, grantAcctB, "", grantGroupB, "Hacked"), service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.SetGroupTopic(ctx, restricted, grantAcctB, "", grantGroupB, "Hacked"), service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.SetGroupLocked(ctx, restricted, grantAcctB, "", grantGroupB, true), service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.SetGroupAnnounce(ctx, restricted, grantAcctB, "", grantGroupB, true), service.ErrDeviceForbidden)
	_, err = svc.GetGroupInviteLink(ctx, restricted, grantAcctB, "", grantGroupB, true)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.SetGroupPhoto(ctx, restricted, grantAcctB, "", grantGroupB, nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Nothing mutated on acct B (empty grant reads it back).
	info, err := svc.GroupInfo(ctx, grantUser(env), grantAcctB, "", grantGroupB)
	require.NoError(t, err)
	require.Equal(t, "Bravo Group", info.GroupName.Name)
	groups, err := svc.ListGroups(ctx, grantUser(env), grantAcctB, "")
	require.NoError(t, err)
	require.Len(t, groups, 1, "refused create/leave changed nothing")

	// Granted account works; a scoped grant naming another
	// connection does not cover the embedded device; nil fails
	// closed.
	groups, err = svc.ListGroups(ctx, restricted, inboxDevA, "")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	require.NoError(t, svc.SetGroupName(ctx, restricted, inboxDevA, "", grantGroupA, "Alpha Renamed"))
	wrongConn := grantUser(env, "some-conn::"+inboxDevA)
	_, err = svc.ListGroups(ctx, wrongConn, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ListGroups(ctx, nil, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Cross-tenant stays 404, never 403 — even restricted, even
	// with invalid input (tenancy before grant before validation).
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = svc.ListGroups(env.ctxB, other, grantAcctB, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.SetGroupName(env.ctxB, other, grantAcctB, "", "", ""), store.ErrNotFound)
}

func TestGrantParityAnalyticsNilActor(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, adminA, tenantA, tenantB := analyticsTenants(t, st, "grant-d")
	seedAnalyticsMessages(t, st, tenantA, tenantB)
	svc := service.NewAnalyticsService(st)

	// Nil actor fails closed: zeros / empty, never tenant numbers.
	ov, err := svc.Overview(ctxA, nil, analyticsNow())
	require.NoError(t, err)
	require.Zero(t, ov.MessagesReceivedToday)
	require.Zero(t, ov.MessagesSentToday)
	require.Zero(t, ov.OpenChats)
	rows, err := svc.Agents(ctxA, nil, analyticsNow())
	require.NoError(t, err)
	require.Empty(t, rows)

	// Empty grant stays unrestricted.
	ov, err = svc.Overview(ctxA, analyticsSession(adminA, tenantA.ID), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, 5, ov.MessagesReceivedToday)
}

func TestGrantParityLifecycleActor(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	restricted := restrictedAgent(t, env, env.tenantA.ID, "grant-d-restricted", lifeDevOther)
	granted := restrictedAgent(t, env, env.tenantA.ID, "grant-d-granted", lifeDevA)
	opts := service.LifecycleActionOptions{}

	// Claim/assign/release/reopen/get on the ungranted account:
	// 403 for the actor even when the assign TARGET may use it.
	_, err := svc.ClaimChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	target := env.agentA1.User.ID
	_, err = svc.AssignChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", &target, opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.AssignChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", nil, opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "assign-null delegates to release")
	_, err = svc.ReleaseChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ReopenChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.GetLifecycle(env.ctxA, restricted, lifeDevA, lifeChat1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ClaimChat(env.ctxA, nil, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Nothing mutated: still pending/unassigned.
	state, err := svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "pending", state.Assignment.Status)
	require.Nil(t, state.Assignment.AssignedUserID)

	// Granted actor: claim → release → assign → close → reopen.
	res, err := svc.ClaimChat(env.ctxA, granted, lifeDevA, lifeChat1, "", opts)
	require.NoError(t, err)
	require.Equal(t, "open", res.Assignment.Status)
	// Restricted release of the now-open chat is still refused.
	_, err = svc.ReleaseChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	res, err = svc.ReleaseChat(env.ctxA, granted, lifeDevA, lifeChat1, "", opts)
	require.NoError(t, err)
	require.Equal(t, "pending", res.Assignment.Status)
	res, err = svc.AssignChat(env.ctxA, granted, lifeDevA, lifeChat1, "", &target, opts)
	require.NoError(t, err)
	require.Equal(t, target, *res.Assignment.AssignedUserID)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", opts)
	require.NoError(t, err)
	_, err = svc.ReopenChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	state, err = svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "closed", state.Assignment.Status, "refused reopen left it closed")
	res, err = svc.ReopenChat(env.ctxA, granted, lifeDevA, lifeChat1, "", opts)
	require.NoError(t, err)
	require.Equal(t, "pending", res.Assignment.Status)

	// Bulk inherits the per-item actor assert.
	bulk, err := svc.BulkLifecycle(env.ctxA, restricted,
		[]service.BulkLifecycleItem{{DeviceID: lifeDevA, ChatJID: lifeChat1}}, "assign", &target, "", "")
	require.NoError(t, err)
	require.Empty(t, bulk.Succeeded)
	require.Len(t, bulk.Failed, 1)
	require.Equal(t, "DEVICE_FORBIDDEN", bulk.Failed[0].Code)
	bulk, err = svc.BulkLifecycle(env.ctxA, restricted,
		[]service.BulkLifecycleItem{{DeviceID: lifeDevA, ChatJID: lifeChat1}}, "release", nil, "", "")
	require.NoError(t, err)
	require.Len(t, bulk.Failed, 1)
	require.Equal(t, "DEVICE_FORBIDDEN", bulk.Failed[0].Code)

	// Cross-tenant stays 404, never 403.
	restrictedB := restrictedAgent(t, env, env.tenantB.ID, "grant-d-restricted-b", lifeDevB)
	_, err = svc.AssignChat(env.ctxB, restrictedB, lifeDevA, lifeChat1, "", &target, opts)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ReleaseChat(env.ctxB, restrictedB, lifeDevA, lifeChat1, "", opts)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.GetLifecycle(env.ctxB, restrictedB, lifeDevA, lifeChat1, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGrantParityChatState(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	restricted := restrictedAgent(t, env, env.tenantA.ID, "grant-d-state", lifeDevOther)
	granted := restrictedAgent(t, env, env.tenantA.ID, "grant-d-state-ok", lifeDevA)

	_, err := svc.SetArchive(env.ctxA, restricted, lifeDevA, lifeChat1, "", true)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.SetPin(env.ctxA, restricted, lifeDevA, lifeChat1, "", true)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.SetBlock(env.ctxA, restricted, lifeDevA, lifeChat1, "", true)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, _, err = svc.ClearChat(env.ctxA, restricted, lifeDevA, lifeChat1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.DeleteChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.SetArchive(env.ctxA, nil, lifeDevA, lifeChat1, "", true)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Nothing written, no remote sync attempted.
	_, err = env.st.GetChatDeviceState(env.ctxA, env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, env.chats.archived)
	require.Empty(t, env.chats.pinned)

	// Granted actor works across the family.
	res, err := svc.SetArchive(env.ctxA, granted, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, res.Archived)
	res, err = svc.SetPin(env.ctxA, granted, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, res.IsPinned)
	res, err = svc.SetBlock(env.ctxA, granted, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, res.IsBlocked)
	_, _, err = svc.ClearChat(env.ctxA, granted, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	_, err = svc.DeleteChat(env.ctxA, granted, lifeDevA, lifeChat1, "", "")
	require.NoError(t, err)

	// Cross-tenant stays 404, never 403.
	restrictedB := restrictedAgent(t, env, env.tenantB.ID, "grant-d-state-b", lifeDevB)
	_, err = svc.SetArchive(env.ctxB, restrictedB, lifeDevA, lifeChat2, "", true)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.DeleteChat(env.ctxB, restrictedB, lifeDevA, lifeChat2, "", "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGrantParityReadFavouriteMute(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA
	restricted := grantUser(env, "::"+inboxDevA)

	_, err := env.svc.MarkChatRead(ctx, restricted, grantAcctB, grantChatB1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, env.svc.MarkChatUnread(ctx, restricted, grantAcctB, grantChatB1, ""), service.ErrDeviceForbidden)
	require.ErrorIs(t, env.svc.SetChatFavourite(ctx, restricted, grantAcctB, grantChatB1, "", true), service.ErrDeviceForbidden)
	_, err = env.svc.SetChatMute(ctx, restricted, grantAcctB, grantChatB1, "", "always")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	// Grant before validation: bad duration on ungranted is 403.
	_, err = env.svc.SetChatMute(ctx, restricted, grantAcctB, grantChatB1, "", "forever")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.MarkChatRead(ctx, nil, inboxDevA, inboxChatA1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Nothing written for the caller on acct B.
	prefs, err := env.st.ListChatPreferences(ctx, env.tenantA.ID, env.userA.ID, "", grantAcctB)
	require.NoError(t, err)
	require.Empty(t, prefs)
	reads, err := env.st.ListChatReadStates(ctx, env.tenantA.ID, env.userA.ID, "", grantAcctB)
	require.NoError(t, err)
	require.Empty(t, reads)

	// Granted account works.
	_, err = env.svc.MarkChatRead(ctx, restricted, inboxDevA, inboxChatA1, "")
	require.NoError(t, err)
	require.NoError(t, env.svc.MarkChatUnread(ctx, restricted, inboxDevA, inboxChatA1, ""))
	require.NoError(t, env.svc.SetChatFavourite(ctx, restricted, inboxDevA, inboxChatA1, "", true))
	mutedUntil, err := env.svc.SetChatMute(ctx, restricted, inboxDevA, inboxChatA1, "", "always")
	require.NoError(t, err)
	require.Equal(t, int64(-1), mutedUntil)

	// Cross-tenant stays 404, never 403.
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = env.svc.MarkChatRead(env.ctxB, other, grantAcctB, grantChatB1, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, env.svc.SetChatFavourite(env.ctxB, other, grantAcctB, grantChatB1, "", true), store.ErrNotFound)
}

func TestGrantParityAssignableAgents(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	restricted := restrictedAgent(t, env, env.tenantA.ID, "grant-d-assignable", lifeDevOther)
	granted := restrictedAgent(t, env, env.tenantA.ID, "grant-d-assignable-ok", lifeDevA)

	// Actor outside the grant: 403, nil fails closed,
	// cross-tenant 404.
	_, err := svc.ListAssignableAgents(env.ctxA, restricted, lifeDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ListAssignableAgents(env.ctxA, nil, lifeDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	restrictedB := restrictedAgent(t, env, env.tenantB.ID, "grant-d-assignable-b", lifeDevB)
	_, err = svc.ListAssignableAgents(env.ctxB, restrictedB, lifeDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Open counts scope to the caller's grant: agentA1 holds one
	// open chat on the granted device and two on an ungranted
	// device; the restricted (granted-device) caller sees 1, the
	// unrestricted admin sees 3.
	seedOpen := func(deviceID, chatJID string) {
		t.Helper()
		_, _, err := env.st.SaveAssignmentEventCAS(env.ctxA, env.tenantA.ID, store.AssignmentState{},
			&store.ChatAssignment{ConnectionID: "", DeviceID: deviceID, ChatJID: chatJID,
				Status: "open", AssignedUserID: &env.agentA1.User.ID},
			&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
		require.NoError(t, err)
	}
	seedOpen(lifeDevA, lifeChat1)
	seedOpen(lifeDevOther, "5555555555@s.whatsapp.net")
	seedOpen(lifeDevOther, "6666666666@s.whatsapp.net")

	agents, err := svc.ListAssignableAgents(env.ctxA, granted, lifeDevA, "")
	require.NoError(t, err)
	var count *int
	for _, a := range agents {
		if a.ID == env.agentA1.User.ID {
			count = &a.OpenChatCount
		}
	}
	require.NotNil(t, count, "agentA1 assignable on granted device")
	require.Equal(t, 1, *count, "counts scoped to caller grant")

	agents, err = svc.ListAssignableAgents(env.ctxA, env.adminA, lifeDevA, "")
	require.NoError(t, err)
	count = nil
	for _, a := range agents {
		if a.ID == env.agentA1.User.ID {
			count = &a.OpenChatCount
		}
	}
	require.NotNil(t, count)
	require.Equal(t, 3, *count, "empty grant counts tenant-wide")
}
