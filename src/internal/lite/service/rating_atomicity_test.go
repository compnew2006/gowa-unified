package service_test

import (
	"context"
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
