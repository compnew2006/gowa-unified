// Lifecycle policy (carry-overs): inbox-policy send-path enforcement
// (Lite enforceInboxPolicyBeforeSend), close-rating prompt send
// (Lite sendChatCloseRatingPrompt) gated on the settings KV, and
// rating capture wired into ingest (Lite captureChatCloseRating).
package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func policyErr(t *testing.T, err error) *service.PolicyError {
	t.Helper()
	var pErr *service.PolicyError
	require.ErrorAs(t, err, &pErr)
	return pErr
}

func enableCloseRating(t *testing.T, env *lifeEnv) {
	t.Helper()
	_, err := service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateCloseRatings(env.ctxA, lifeDevA, "", boolptr(true), nil, nil, nil)
	require.NoError(t, err)
}

// TestLifecycleCloseChatRatingGated: Lite queues a rating ONLY when
// the close-rating setting is enabled (queueChatCloseRating). With
// the setting off (the default) a close queues nothing; with it on,
// the row is queued; with a prompt sender wired, the prompt goes out
// and the row becomes pending with its prompt message id.
func TestLifecycleCloseChatRatingGated(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Default: disabled → no queue.
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.False(t, closed.RatingQueued)

	// Enabled, no sender → queued, dormant (PR12 behaviour).
	enableCloseRating(t, env)
	_, err = svc.ReopenChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)

	// Enabled + sender → the prompt is sent on close and the row is
	// pending with the gateway message id.
	var sent []string
	svc.SetRatingPromptSender(func(_ context.Context, _ int64, _, _, _, chatJID, message, _ string) (string, error) {
		sent = append(sent, chatJID+":"+message)
		return "wamid.prompt1", nil
	})
	_, err = svc.ReopenChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	require.Len(t, sent, 1)
	require.Contains(t, sent[0], lifeChat1)
	require.Contains(t, sent[0], "1 إلى 5")

	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.NotNil(t, row.PromptMessageID)
	require.Equal(t, "wamid.prompt1", *row.PromptMessageID)
}

// TestLifecycleCloseChatRatingSendFailureRetries: a failed prompt
// send re-queues the row with backoff (Lite failRatingPrompt:
// 1m, 5m, 15m, 1h, then hourly until 24h) instead of dropping it.
func TestLifecycleCloseChatRatingSendFailureRetries(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enableCloseRating(t, env)
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		return "", errors.New("gateway down")
	})
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "queued", row.Status, "a failed prompt must re-queue, not vanish")
	require.Equal(t, 1, row.RetryCount)
	require.Greater(t, row.NextRetryAtMs, time.Now().UnixMilli())
}

// TestLifecycleEnforceInboxPolicy: the send-path policy (Lite
// enforceInboxPolicyBeforeSend) — groups skip enforcement;
// pending + require_claim blocks; pending + auto_claim auto-claims
// for a user with chats:assign; closed + block blocks;
// closed + reopen_and_claim reopens for a user with chats:close;
// an open chat owned by someone else blocks a non-supervisor.
func TestLifecycleEnforceInboxPolicy(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := env.ctxA

	// Groups are exempt (Lite returns the default assignment).
	require.NoError(t, svc.EnforceInboxPolicyBeforeSend(ctx, env.agentA1, lifeDevA, "123456@g.us", ""))

	// Pending + require_claim → 409 CLAIM_REQUIRED.
	_, err := service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateInboxPolicy(ctx, strptr("require_claim"), nil)
	require.NoError(t, err)
	err = svc.EnforceInboxPolicyBeforeSend(ctx, env.agentA1, lifeDevA, lifeChat1, "")
	require.Equal(t, "CLAIM_REQUIRED", policyErr(t, err).Code)
	require.Equal(t, 409, policyErr(t, err).Status)

	// Pending + auto_claim → auto-claimed open, assigned to the actor.
	_, err = service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateInboxPolicy(ctx, strptr("auto_claim"), nil)
	require.NoError(t, err)
	require.NoError(t, svc.EnforceInboxPolicyBeforeSend(ctx, env.agentA1, lifeDevA, lifeChat1, ""))
	a, err := env.st.GetChatAssignment(context.Background(), env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.NoError(t, err)
	require.Equal(t, "open", a.Status)
	require.Equal(t, env.agentA1.User.ID, *a.AssignedUserID)

	// Open, owned by agent 1: agent 2 (non-supervisor) is blocked.
	err = svc.EnforceInboxPolicyBeforeSend(ctx, env.agentA2, lifeDevA, lifeChat1, "")
	require.Equal(t, "CHAT_ASSIGNED_TO_OTHER", policyErr(t, err).Code)
	require.Equal(t, 403, policyErr(t, err).Status)

	// Closed + block (default) → 409 CHAT_CLOSED.
	_, err = svc.CloseChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	err = svc.EnforceInboxPolicyBeforeSend(ctx, env.agentA1, lifeDevA, lifeChat1, "")
	require.Equal(t, "CHAT_CLOSED", policyErr(t, err).Code)
	require.Equal(t, 409, policyErr(t, err).Status)

	// Closed + reopen_and_claim → reopened and claimed by the sender.
	_, err = service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateInboxPolicy(ctx, nil, strptr("reopen_and_claim"))
	require.NoError(t, err)
	require.NoError(t, svc.EnforceInboxPolicyBeforeSend(ctx, env.agentA1, lifeDevA, lifeChat1, ""))
	a, err = env.st.GetChatAssignment(context.Background(), env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.NoError(t, err)
	require.Equal(t, "open", a.Status)
	require.Equal(t, env.agentA1.User.ID, *a.AssignedUserID)

	// Closed + reopen_and_claim without chats:close → 403 FORBIDDEN.
	_, err = svc.CloseChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	noClose := *env.agentA1
	noClose.Permissions = []string{"chats:read", "chats:assign"}
	err = svc.EnforceInboxPolicyBeforeSend(ctx, &noClose, lifeDevA, lifeChat1, "")
	require.Equal(t, "FORBIDDEN", policyErr(t, err).Code)
	require.Equal(t, 403, policyErr(t, err).Status)
}

// TestLifecycleCloseRatingIngest: a customer's "5" reply to a sent
// prompt records the rating (Lite captureChatCloseRating via
// chat-sync.ts); anything else does not.
func TestLifecycleCloseRatingIngest(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enableCloseRating(t, env)
	// Wire a prompt sender so the close itself sends the prompt
	// (queued → sending → pending), like production.
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		return "wamid.prompt1", nil
	})
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	_ = closed

	evt := func(id, text string, fromMe bool, media string) service.IngestEvent {
		return service.IngestEvent{
			Code: "MESSAGE_RECEIVED", DeviceID: lifeDevA, ChatJID: lifeChat1,
			Message: &store.CachedMessage{
				ID: id, Content: text, IsFromMe: fromMe,
				MediaType: media, TimestampMs: time.Now().UnixMilli(),
				SenderJID: lifeChat1,
			},
		}
	}
	svc.HandleCloseRatingIngest(env.ctxA, env.tenantA.ID, evt("wamid.in1", "5", false, ""))
	mine, err := svc.GetMyRatings(env.ctxA, env.agentA1)
	require.NoError(t, err)
	require.Equal(t, 1, mine.Count)

	// "6" is not a rating; a from-me "5" is not; a media "5" is not.
	_, err = svc.ReopenChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	svc.HandleCloseRatingIngest(env.ctxA, env.tenantA.ID, evt("wamid.in2", "6", false, ""))
	svc.HandleCloseRatingIngest(env.ctxA, env.tenantA.ID, evt("wamid.in3", "5", true, ""))
	svc.HandleCloseRatingIngest(env.ctxA, env.tenantA.ID, evt("wamid.in4", "5", false, "image"))
	mine, err = svc.GetMyRatings(env.ctxA, env.agentA1)
	require.NoError(t, err)
	require.Equal(t, 1, mine.Count, "no non-rating message may record")

	// Arabic-Indic digit "٥" counts as 5 (Lite normalizeArabicDigits).
	// The second close rated the closer (adminA — the reopen cleared
	// the assignee), so adminA gains the rating, agentA1 stays at 1.
	svc.HandleCloseRatingIngest(env.ctxA, env.tenantA.ID, evt("wamid.in5", "٥", false, ""))
	adminMine, err := svc.GetMyRatings(env.ctxA, env.adminA)
	require.NoError(t, err)
	require.Equal(t, 1, adminMine.Count)
	mine, err = svc.GetMyRatings(env.ctxA, env.agentA1)
	require.NoError(t, err)
	require.Equal(t, 1, mine.Count)
}

// TestSendPolicyEnforcerBlocksClosedChat: SendText runs the policy
// enforcer after resolving the target and before the gateway call —
// a policy error means no gateway call at all.
func TestSendPolicyEnforcerBlocksClosedChat(t *testing.T) {
	env := newSendEnv(t)
	blocked := errors.New("policy: chat closed")
	env.svc.SetPolicyEnforcer(func(context.Context, int64, string, string, string) error {
		return blocked
	})
	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hi", "", "key-pol-1")
	require.ErrorIs(t, err, blocked)
	text, _, _ := env.sender.calls()
	require.Equal(t, 0, text, "the gateway must never be called for a policy-blocked send")

	// A permissive enforcer lets the send through; a nil one fails
	// closed instead of skipping the policy (S2, pinned in
	// send_policy_test.go).
	env.svc.SetPolicyEnforcer(func(context.Context, int64, string, string, string) error { return nil })
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hi", "", "key-pol-2")
	require.NoError(t, err)
	text, _, _ = env.sender.calls()
	require.Equal(t, 1, text)
}

// TestLifecycleCloseRatingStuckSendingReclaimed (L-16): a rating row
// claimed into 'sending' whose send never completes (crash/restart
// between claim and mark/fail, or a post-claim read error) must not
// stay 'sending' forever — the resume tick reclaims it once its
// claim lease lapses and re-queues it with the normal retry backoff.
// A fresh claim (lease still running, send plausibly in flight) is
// left alone, and reclaim is tenant-scoped.
func TestLifecycleCloseRatingStuckSendingReclaimed(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := context.Background()
	staleClaimMs := time.Now().Add(-20 * time.Minute).UnixMilli()

	// Tenant A: close queues a rating (no sender wired); claiming it
	// 20m ago with no mark/fail after simulates a crash mid-send.
	enableCloseRating(t, env)
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closedA, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closedA.RatingQueued)
	_, err = env.st.ClaimQueuedRating(ctx, env.tenantA.ID, closedA.Event.ID, staleClaimMs)
	require.NoError(t, err)

	// Tenant B: same stuck row, to prove reclaim stays tenant-scoped.
	_, err = service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateCloseRatings(env.ctxB, lifeDevB, "", boolptr(true), nil, nil, nil)
	require.NoError(t, err)
	_, err = svc.ClaimChat(env.ctxB, env.adminB, lifeDevB, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closedB, err := svc.CloseChat(env.ctxB, env.adminB, lifeDevB, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closedB.RatingQueued)
	_, err = env.st.ClaimQueuedRating(ctx, env.tenantB.ID, closedB.Event.ID, staleClaimMs)
	require.NoError(t, err)

	sends := 0
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		sends++
		return "wamid.prompt", nil
	})

	// A's resume tick reclaims A's stuck row: back to queued with
	// backoff (not resent in the same tick), B's row untouched.
	svc.ResumeQueuedRatings(env.ctxA, env.tenantA.ID)
	rowA, err := env.st.GetCloseRatingByEvent(ctx, env.tenantA.ID, closedA.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "queued", rowA.Status, "stuck 'sending' row must be reclaimed, not left forever")
	require.Equal(t, 1, rowA.RetryCount)
	require.Greater(t, rowA.NextRetryAtMs, time.Now().UnixMilli())
	rowB, err := env.st.GetCloseRatingByEvent(ctx, env.tenantB.ID, closedB.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "sending", rowB.Status, "tenant A's resume must not touch tenant B's row")
	require.Equal(t, 0, rowB.RetryCount)
	require.Equal(t, 0, sends)

	// B's own tick reclaims B's row.
	svc.ResumeQueuedRatings(env.ctxB, env.tenantB.ID)
	rowB, err = env.st.GetCloseRatingByEvent(ctx, env.tenantB.ID, closedB.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "queued", rowB.Status)
	require.Equal(t, 1, rowB.RetryCount)

	// A fresh claim is not reclaimed: the send may still be in
	// flight, so the row stays 'sending' under its lease.
	svc.SetRatingPromptSender(nil)
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat3, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closedFresh, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat3, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closedFresh.RatingQueued)
	claimed, err := env.st.ClaimQueuedRating(ctx, env.tenantA.ID, closedFresh.Event.ID, time.Now().UnixMilli())
	require.NoError(t, err)
	require.Equal(t, "sending", claimed.Status)
	require.Greater(t, claimed.NextRetryAtMs, time.Now().UnixMilli(),
		"claim must stamp a lease so a later tick can tell fresh from stuck")
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		sends++
		return "wamid.prompt", nil
	})
	svc.ResumeQueuedRatings(env.ctxA, env.tenantA.ID)
	rowFresh, err := env.st.GetCloseRatingByEvent(ctx, env.tenantA.ID, closedFresh.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "sending", rowFresh.Status, "fresh 'sending' row must be left alone")
	require.Equal(t, 0, rowFresh.RetryCount)
	require.Equal(t, 0, sends)
}
