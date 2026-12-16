package service_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// S2/S4 regression tests (scenario reports B + C): reaction, forward
// and revoke must enforce the same inbox policy as text/media, and
// the business-hours away reply must send as a system message instead
// of dying in EnforceSendPolicy with user id 0. The real
// LifecycleService enforcer is wired, like cmd/rest.go does.

// wireRealPolicy builds a LifecycleService on the send env and wires
// its EnforceSendPolicy into the SendService.
func wireRealPolicy(t *testing.T, env *sendEnv) *service.LifecycleService {
	t.Helper()
	lifecycle := service.NewLifecycleService(env.st, env.devices, newFakeChatUsecase(),
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	env.svc.SetPolicyEnforcer(lifecycle.EnforceSendPolicy)
	env.svc.SetPolicyChecker(lifecycle.CheckSendPolicy)
	return lifecycle
}

func requirePolicyError(t *testing.T, err error, code string, status int) {
	t.Helper()
	require.Error(t, err)
	var pErr *service.PolicyError
	require.ErrorAs(t, err, &pErr)
	require.Equal(t, code, pErr.Code)
	require.Equal(t, status, pErr.Status)
}

func TestReactionForwardRevokeEnforceInboxPolicy(t *testing.T) {
	env := newSendEnv(t)
	lifecycle := wireRealPolicy(t, env)
	agent1 := lifeAgent(t, env.st, env.tenantA.ID, "s2-agent-1")
	agent2 := lifeAgent(t, env.st, env.tenantA.ID, "s2-agent-2")
	const targetChat = "6666666666@s.whatsapp.net"

	// Agent 1 owns chat A1.
	_, err := lifecycle.ClaimChat(env.ctxA, agent1, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	// Assigned-other: reaction, forward (from the owned chat) and
	// revoke are all refused before the gateway is called.
	_, err = env.svc.ReactToMessage(env.ctxA, agent2.User.ID, inboxDevA, inboxChatA1, "", "m1", "😡")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	require.Equal(t, 0, env.messenger.reactCalls, "gateway must not be called for a policy-blocked reaction")

	_, err = env.svc.ForwardMessage(env.ctxA, agent2.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, targetChat, "", "", "", "", "key-s2-fw-other")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	_, _, fwd := env.sender.calls()
	require.Equal(t, 0, fwd, "gateway must not be called for a policy-blocked forward")

	_, err = env.svc.RevokeMessage(env.ctxA, agent2, inboxDevA, inboxChatA1, "", "m1")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	require.Equal(t, 0, env.messenger.revokeCalls, "gateway must not be called for a policy-blocked revoke")

	// Forward INTO another agent's chat is refused too (source A2 is
	// pending; target A1 belongs to agent 1).
	_, err = env.svc.ForwardMessage(env.ctxA, agent2.User.ID, inboxDevA, inboxChatA2, "", "m4",
		inboxDevA, inboxChatA1, "", "", "", "", "key-s2-fw-into-other")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	_, _, fwd = env.sender.calls()
	require.Equal(t, 0, fwd)

	// The assignee and a supervisor (admin) may react and forward.
	_, err = env.svc.ReactToMessage(env.ctxA, agent1.User.ID, inboxDevA, inboxChatA1, "", "m1", "❤️")
	require.NoError(t, err)
	_, err = env.svc.ReactToMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1", "👍")
	require.NoError(t, err)
	require.Equal(t, 2, env.messenger.reactCalls)

	_, err = env.svc.ForwardMessage(env.ctxA, agent1.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, targetChat, "", "", "", "", "key-s2-fw-own")
	require.NoError(t, err)
	_, err = env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, targetChat, "", "", "", "", "key-s2-fw-supervisor")
	require.NoError(t, err)
	_, _, fwd = env.sender.calls()
	require.Equal(t, 2, fwd)

	// Groups stay exempt from the policy (as for text/media).
	require.NoError(t, lifecycle.EnforceSendPolicy(env.ctxA, agent2.User.ID, inboxDevA, "123@g.us", ""))

	// Closed chat (default closed policy: block): reaction and
	// forward are refused for the former assignee and — as with
	// text — for a supervisor too. Gateway untouched.
	adminSU := mustSessionUser(t, env.st, env.userA)
	_, err = lifecycle.CloseChat(env.ctxA, adminSU, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	_, err = env.svc.ReactToMessage(env.ctxA, agent1.User.ID, inboxDevA, inboxChatA1, "", "m1", "😡")
	requirePolicyError(t, err, "CHAT_CLOSED", 409)
	_, err = env.svc.ReactToMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1", "😡")
	requirePolicyError(t, err, "CHAT_CLOSED", 409)
	require.Equal(t, 2, env.messenger.reactCalls, "gateway must not be called on a closed chat")

	_, err = env.svc.ForwardMessage(env.ctxA, agent1.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, targetChat, "", "", "", "", "key-s2-fw-closed")
	requirePolicyError(t, err, "CHAT_CLOSED", 409)
	_, _, fwd = env.sender.calls()
	require.Equal(t, 2, fwd, "gateway must not be called on a closed chat")
}

// TestSendPolicyEnforcerNilFailsClosed: a SendService without a wired
// policy enforcer must refuse user sends instead of silently skipping
// the inbox policy. System sends (rating prompt, away reply) still go
// out — they bypass the policy by construction.
func TestSendPolicyEnforcerNilFailsClosed(t *testing.T) {
	env := newSendEnv(t)
	env.svc.SetPolicyEnforcer(nil)

	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hi", "", "key-s2-nil-text")
	require.Error(t, err)
	_, err = env.svc.ReactToMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1", "❤️")
	require.Error(t, err)
	_, err = env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "", "", "", "key-s2-nil-fw")
	require.Error(t, err)
	text, _, fwd := env.sender.calls()
	require.Equal(t, 0, text, "gateway must not be called when no policy enforcer is wired")
	require.Equal(t, 0, fwd)
	require.Equal(t, 0, env.messenger.reactCalls)

	// System send still works with no enforcer wired.
	_, err = env.svc.SendSystemText(env.ctxA, 0, inboxDevA, inboxChatA1, "", "system", "key-s2-nil-system")
	require.NoError(t, err)
	text, _, _ = env.sender.calls()
	require.Equal(t, 1, text)
}

// TestAwayReplySendsThroughSendService (S4): the production adapter
// (SendServiceAwayReplySender) with the real policy enforcer wired
// must deliver the away reply — it is a system send with no user, so
// it must not run EnforceSendPolicy as user 0. Pending row clears,
// the cooldown log records the send, and a replay with the same
// idempotency key does not send twice.
func TestAwayReplySendsThroughSendService(t *testing.T) {
	env := newSendEnv(t)
	wireRealPolicy(t, env)
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevLog)
	nowMs := bhMondayMs
	bh := service.NewBusinessHoursService(env.st, env.devices,
		service.SendServiceAwayReplySender{Send: env.svc}, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(nowMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }),
	)
	defer bh.Stop()

	_, err := bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	pending, err := bh.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)

	outcome, err := bh.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplySent, outcome)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text, "the away reply must reach the gateway")
	require.Equal(t, inboxChatA1, env.sender.lastText.Phone)
	require.NotContains(t, env.sender.lastText.Message, "{open_time}")

	// S4 cache blocker: the away reply (system send, user 0) must be
	// cached as a from-me row — the read-state FK used to roll the
	// cache transaction back and lose it while logging success.
	cached, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, "3EB0SEND1")
	require.NoError(t, err, "away reply must stay cached")
	require.True(t, cached.IsFromMe)
	require.Equal(t, env.sender.lastText.Message, cached.Content)
	require.NotContains(t, logBuf.String(), "FOREIGN KEY")
	require.NotContains(t, logBuf.String(), "cache sent message")

	// Pending cleared, cooldown log written.
	_, err = env.st.GetPendingAwayReply(context.Background(), pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	log, err := env.st.GetAwayReplyLog(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1)
	require.NoError(t, err)
	require.Equal(t, bhMondayMs, log.LastSentAt)

	// Idempotency preserved: replaying the same key sends nothing new.
	adapter := service.SendServiceAwayReplySender{Send: env.svc}
	_, err = adapter.SendAwayReply(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1,
		env.sender.lastText.Message, fmt.Sprintf("away-reply-%d", pending.ID))
	require.NoError(t, err)
	text, _, _ = env.sender.calls()
	require.Equal(t, 1, text, "a replayed away-reply key must not send twice")
}

// TestRatingPromptCachesMessage (S4 cache blocker, rating half): the
// close-rating prompt wired exactly like cmd/rest.go (LifecycleService
// -> SendService.SendSystemText) must leave a cached from-me row, with
// no FK/cache-failure log. The rated/closed-by users are nulled
// before the resume tick (what their deletion does via ON DELETE
// SET NULL), so the prompt reaches SendSystemText as user 0 — the
// exact FK-rollback case.
func TestRatingPromptCachesMessage(t *testing.T) {
	env := newSendEnv(t)
	lifecycle := wireRealPolicy(t, env)
	_, err := service.NewSettingsService(env.st, nil, env.devices).
		UpdateCloseRatings(env.ctxA, inboxDevA, "", boolptr(true), nil, nil, nil)
	require.NoError(t, err)

	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevLog)

	agent := lifeAgent(t, env.st, env.tenantA.ID, "s4-rating-agent")
	_, err = lifecycle.ClaimChat(env.ctxA, agent, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := lifecycle.CloseChat(env.ctxA, mustSessionUser(t, env.st, env.userA), inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)

	// No sender was wired at close, so the prompt is queued. Null the
	// rated/closed-by users (their deletion does this via SET NULL),
	// then resume: senderUserID resolves to 0, the system sender.
	_, err = env.st.ExecForTest(context.Background(),
		"UPDATE chat_close_ratings SET rated_user_id = NULL, closed_by_user_id = NULL WHERE tenant_id = ? AND closed_event_id = ?",
		env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	lifecycle.SetRatingPromptSender(func(ctx context.Context, userID int64, tenantID, connectionID, deviceID, chatJID, message, idempotencyKey string) (string, error) {
		res, err := env.svc.SendSystemText(service.WithTenant(ctx, tenantID, false), userID, deviceID, chatJID, connectionID, message, "")
		if err != nil {
			return "", err
		}
		return res.MessageID, nil
	})
	lifecycle.ResumeQueuedRatings(env.ctxA, env.tenantA.ID)

	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.NotNil(t, row.PromptMessageID)

	cached, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, *row.PromptMessageID)
	require.NoError(t, err, "rating prompt must stay cached")
	require.True(t, cached.IsFromMe)
	require.Contains(t, cached.Content, "1 إلى 5")
	require.NotContains(t, logBuf.String(), "FOREIGN KEY")
	require.NotContains(t, logBuf.String(), "cache sent message")
}

// TestForwardIntoPendingChatAllowed pins the owner decision
// 2026-12-13 («مسموح»): forwarding INTO a still-pending (unassigned)
// chat is allowed. Under the default auto_claim policy the forward
// succeeds and auto-claims the target for the sender; under
// allow_without_claim it succeeds leaving the target pending. A
// tenant that explicitly configured require_claim still blocks —
// that is the tenant's own inbox policy, unchanged by the decision.
func TestForwardIntoPendingChatAllowed(t *testing.T) {
	env := newSendEnv(t)
	lifecycle := wireRealPolicy(t, env)
	agent := lifeAgent(t, env.st, env.tenantA.ID, "fw-pending-agent")
	_, err := lifecycle.ClaimChat(env.ctxA, agent, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	setPolicy := func(unassigned string) {
		require.NoError(t, env.st.SetSetting(env.ctxA, env.tenantA.ID, "inbox_policy",
			`{"unassigned_reply_policy":"`+unassigned+`","closed_reply_policy":"block"}`))
	}

	// Default policy (auto_claim): forward into pending target works
	// and the target becomes open, assigned to the sender.
	const pendingAuto = "7777777777@s.whatsapp.net"
	_, err = env.svc.ForwardMessage(env.ctxA, agent.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, pendingAuto, "", "", "", "", "key-fw-pending-auto")
	require.NoError(t, err, "forward into pending chat must be allowed (owner decision 2026-12-13)")
	a, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, pendingAuto)
	require.NoError(t, err)
	require.Equal(t, "open", a.Status)
	require.NotNil(t, a.AssignedUserID)
	require.Equal(t, agent.User.ID, *a.AssignedUserID)

	// allow_without_claim: forward works, target stays pending.
	setPolicy("allow_without_claim")
	const pendingAllow = "8888888888@s.whatsapp.net"
	_, err = env.svc.ForwardMessage(env.ctxA, agent.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, pendingAllow, "", "", "", "", "key-fw-pending-allow")
	require.NoError(t, err)

	// Tenant-configured require_claim still blocks (own policy).
	setPolicy("require_claim")
	const pendingRequire = "9999999999@s.whatsapp.net"
	_, err = env.svc.ForwardMessage(env.ctxA, agent.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, pendingRequire, "", "", "", "", "key-fw-pending-require")
	requirePolicyError(t, err, "CLAIM_REQUIRED", 409)

	_, _, fwd := env.sender.calls()
	require.Equal(t, 2, fwd, "only the two allowed forwards reach the gateway")
}

// Instinct #238: destination rejection must not reopen/reassign
// the source chat (access check split from state change).
func TestForwardDestinationRejectLeavesSourceUnchanged(t *testing.T) {
	env := newSendEnv(t)
	lifecycle := wireRealPolicy(t, env)
	agent1 := lifeAgent(t, env.st, env.tenantA.ID, "fw-agent-1")
	agent2 := lifeAgent(t, env.st, env.tenantA.ID, "fw-agent-2")
	_, err := lifecycle.ClaimChat(env.ctxA, agent1, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	// Source A2 pending; destination A1 owned by agent1.
	_, err = env.svc.ForwardMessage(env.ctxA, agent2.User.ID, inboxDevA, inboxChatA2, "", "m4",
		inboxDevA, inboxChatA1, "", "", "", "", "key-fw-src-unchanged")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	assignment, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA2)
	if err == nil && assignment != nil {
		require.NotEqual(t, "open", assignment.Status)
		require.Nil(t, assignment.AssignedUserID)
	}
	_, _, fwd := env.sender.calls()
	require.Equal(t, 0, fwd)
}

// Instinct #248 note: forward both-ends policy is atomic — when
// one end rejects, the other end's transition (reopen/auto-claim)
// must not land, in either direction.
func TestForwardPairPolicyAtomic(t *testing.T) {
	env := newSendEnv(t)
	lifecycle := wireRealPolicy(t, env)
	agent1 := lifeAgent(t, env.st, env.tenantA.ID, "fw-pair-1")
	agent2 := lifeAgent(t, env.st, env.tenantA.ID, "fw-pair-2")
	require.NoError(t, env.st.SetSetting(env.ctxA, env.tenantA.ID, "inbox_policy",
		`{"unassigned_reply_policy":"auto_claim","closed_reply_policy":"reopen_and_claim"}`))
	adminSU := mustSessionUser(t, env.st, env.userA)

	// Destination closed (would reopen), source assigned to
	// another agent: forward rejected, destination stays closed.
	_, err := lifecycle.ClaimChat(env.ctxA, agent1, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = lifecycle.CloseChat(env.ctxA, adminSU, inboxDevA, inboxChatA2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = env.svc.ForwardMessage(env.ctxA, agent2.User.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "", "", "", "key-fw-pair-dst")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	a, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA2)
	require.NoError(t, err)
	require.Equal(t, "closed", a.Status, "destination must not reopen on rejected forward")

	// Source closed (would reopen), destination assigned to
	// another agent: forward rejected, source stays closed.
	// inboxChatA2 is still closed from above; use it as source.
	_, err = env.svc.ForwardMessage(env.ctxA, agent2.User.ID, inboxDevA, inboxChatA2, "", "m1",
		inboxDevA, inboxChatA1, "", "", "", "", "key-fw-pair-src")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	a, err = env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA2)
	require.NoError(t, err)
	require.Equal(t, "closed", a.Status, "source must not reopen on rejected forward")
	_, _, fwd := env.sender.calls()
	require.Equal(t, 0, fwd)
}

// Direct pair-enforce proof (no pre-check in between): planning
// both ends before any write means a rejection on either end
// leaves the other end's transition unapplied.
func TestEnforceSendPolicyPairDirect(t *testing.T) {
	env := newSendEnv(t)
	lifecycle := wireRealPolicy(t, env)
	agent1 := lifeAgent(t, env.st, env.tenantA.ID, "fw-pair-direct-1")
	agent2 := lifeAgent(t, env.st, env.tenantA.ID, "fw-pair-direct-2")
	require.NoError(t, env.st.SetSetting(env.ctxA, env.tenantA.ID, "inbox_policy",
		`{"unassigned_reply_policy":"auto_claim","closed_reply_policy":"reopen_and_claim"}`))
	adminSU := mustSessionUser(t, env.st, env.userA)
	_, err := lifecycle.ClaimChat(env.ctxA, agent1, inboxDevA, inboxChatA1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = lifecycle.CloseChat(env.ctxA, adminSU, inboxDevA, inboxChatA2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	err = lifecycle.EnforceSendPolicyPair(env.ctxA, agent2.User.ID,
		inboxDevA, inboxChatA1, "", inboxDevA, inboxChatA2, "")
	requirePolicyError(t, err, "CHAT_ASSIGNED_TO_OTHER", 403)
	a, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA2)
	require.NoError(t, err)
	require.Equal(t, "closed", a.Status)
}
