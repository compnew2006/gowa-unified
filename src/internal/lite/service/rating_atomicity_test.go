package service_test

import (
	"context"
	"sync"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Instinct batches 1-4 item 7 (#147): rating enqueue ran after the
// close transition committed (enqueue failure = closed chat, lost
// rating) and reopen expired ratings before its transition (failed
// transition = rating ended, chat still closed). Both must be
// atomic with the transition. Fault injection: rename the ratings
// table so the rating write fails inside the operation.
func TestRatingLifecycleAtomicity(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := env.ctxA
	enableCloseRating(t, env)

	_, err := svc.ClaimChat(ctx, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	rename := func(from, to string) {
		_, err := env.st.ExecForTest(ctx, "ALTER TABLE "+from+" RENAME TO "+to)
		require.NoError(t, err)
	}

	// Close with rating enqueue failing: whole close rolls back.
	rename("chat_close_ratings", "chat_close_ratings_bak")
	_, err = svc.CloseChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.Error(t, err)
	rename("chat_close_ratings_bak", "chat_close_ratings")
	a, err := env.st.GetChatAssignment(ctx, env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.NoError(t, err)
	require.Equal(t, "open", a.Status, "failed rating enqueue must not leave the chat closed")

	// Normal close queues the rating.
	closed, err := svc.CloseChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "queued", row.Status)

	// Reopen with rating expiry failing: transition rolls back,
	// chat stays closed and rating stays live.
	rename("chat_close_ratings", "chat_close_ratings_bak")
	_, err = svc.ReopenChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.Error(t, err)
	rename("chat_close_ratings_bak", "chat_close_ratings")
	a, err = env.st.GetChatAssignment(ctx, env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.NoError(t, err)
	require.Equal(t, "closed", a.Status, "failed rating expiry must not reopen")
	row, err = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "queued", row.Status, "rating must not end when reopen fails")

	// Normal reopen expires the rating.
	_, err = svc.ReopenChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	row, err = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "expired", row.Status)
}

// Concurrency (Instinct #206 caveat): 20 concurrent closes queue
// exactly one rating; prompt send failure re-queues with backoff
// and the resume tick delivers (outbox retry, not best-effort loss).
func TestRatingConcurrentCloseAndPromptRetry(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := env.ctxA
	enableCloseRating(t, env)
	_, err := svc.ClaimChat(ctx, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	attempts := 0
	svc.SetRatingPromptSender(func(_ context.Context, _ int64, _, _, _, _, _, _ string) (string, error) {
		attempts++
		if attempts == 1 {
			return "", context.DeadlineExceeded
		}
		return "prompt-1", nil
	})

	const closers = 20
	start := make(chan struct{})
	results := make([]*service.CloseResult, closers)
	errs := make([]error, closers)
	var wg sync.WaitGroup
	for i := range closers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = svc.CloseChat(ctx, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
		}()
	}
	close(start)
	wg.Wait()
	queued, transitions := 0, 0
	var eventID int64
	for i := range closers {
		require.NoError(t, errs[i])
		if results[i].RatingQueued {
			queued++
		}
		if results[i].Event != nil {
			transitions++
			eventID = results[i].Event.ID
		}
	}
	require.Equal(t, 1, transitions)
	require.Equal(t, 1, queued, "exactly one rating queued")
	require.Equal(t, 1, attempts, "one prompt attempt, failed")

	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "queued", row.Status, "failed prompt re-queued")
	require.Equal(t, 1, row.RetryCount)

	// Make retry due; resume tick delivers.
	_, err = env.st.ExecForTest(ctx, "UPDATE chat_close_ratings SET next_retry_at = 0 WHERE closed_event_id = ?", eventID)
	require.NoError(t, err)
	svc.ResumeQueuedRatings(ctx, env.tenantA.ID)
	require.Equal(t, 2, attempts)
	row, err = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status, "prompt sent on retry")
}
