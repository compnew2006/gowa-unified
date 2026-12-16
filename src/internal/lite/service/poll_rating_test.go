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

// Poll close-rating (owner idea 2026-12-16): opt-in poll mode,
// guardrails (cooldown, ≤24h last inbound), text fallback, vote
// mapping/change/removal, cross-tenant isolation.

func enablePollRating(t *testing.T, env *lifeEnv, cooldownDays int) {
	t.Helper()
	mode := service.RatingModePoll
	_, err := service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateCloseRatings(env.ctxA, lifeDevA, "", boolptr(true), nil, &mode, &cooldownDays)
	require.NoError(t, err)
}

func seedInbound(t *testing.T, env *lifeEnv, chatJID string, at time.Time) {
	t.Helper()
	_, err := env.st.UpsertCachedMessages(context.Background(), env.tenantA.ID,
		[]store.CachedMessage{{
			DeviceID: lifeDevA, ChatJID: chatJID, ID: "inbound-" + chatJID,
			SenderJID: chatJID, Content: "شكرًا",
			Timestamp: at.UTC().Format(time.RFC3339), TimestampMs: at.UnixMilli(),
		}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
}

func closeChat(t *testing.T, env *lifeEnv, chatJID string) int64 {
	t.Helper()
	_, err := env.svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, chatJID, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := env.svc.CloseChat(env.ctxA, env.adminA, lifeDevA, chatJID, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	return closed.Event.ID
}

func pollVoteEvt(chatJID, pollID, option string) service.IngestEvent {
	var selected []string
	if option != "" {
		selected = []string{option}
	}
	return service.IngestEvent{
		DeviceID: lifeDevA, Code: "MESSAGE_POLL_VOTE", ChatJID: chatJID,
		PollVote: &service.PollVoteChange{
			ChatJID: chatJID, MessageID: "vote-1", PollID: pollID,
			SelectedOptions: selected, Timestamp: time.Now(),
		},
	}
}

func TestPollCloseRatingVoteFlow(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 7)
	seedInbound(t, env, lifeChat1, time.Now().Add(-time.Hour))

	pollCalls, textCalls := 0, 0
	svc.SetRatingPollSender(func(_ context.Context, _ int64, _, _, _, _ string, question string, options []string) (string, error) {
		pollCalls++
		require.Equal(t, service.RatingPollQuestion, question)
		require.Equal(t, service.RatingPollOptions, options)
		return "poll-1", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string) (string, error) {
		textCalls++
		return "wamid.text", nil
	})

	eventID := closeChat(t, env, lifeChat1)
	require.Equal(t, 1, pollCalls)
	require.Equal(t, 0, textCalls)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.Equal(t, "poll-1", *row.PromptMessageID)

	// Vote 4 → recorded; change to 5 inside window → updated;
	// removal does not erase.
	svc.HandleCloseRatingIngest(context.Background(), env.tenantA.ID,
		pollVoteEvt(lifeChat1, "poll-1", service.RatingPollOptions[1]))
	row, _ = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, "rated", row.Status)
	require.Equal(t, 4, *row.Score)

	svc.HandleCloseRatingIngest(context.Background(), env.tenantA.ID,
		pollVoteEvt(lifeChat1, "poll-1", service.RatingPollOptions[0]))
	row, _ = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, 5, *row.Score)

	svc.HandleCloseRatingIngest(context.Background(), env.tenantA.ID,
		pollVoteEvt(lifeChat1, "poll-1", ""))
	row, _ = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, "rated", row.Status)
	require.Equal(t, 5, *row.Score)

	// Wrong poll id / cross-tenant vote records nothing new.
	svc.HandleCloseRatingIngest(context.Background(), env.tenantB.ID,
		pollVoteEvt(lifeChat1, "poll-1", service.RatingPollOptions[4]))
	row, _ = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, 5, *row.Score)
}

func TestPollCloseRatingGuardrailsAndFallback(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 7)

	pollCalls, textCalls := 0, 0
	pollErr := errors.New("gateway down")
	svc.SetRatingPollSender(func(context.Context, int64, string, string, string, string, string, []string) (string, error) {
		pollCalls++
		if pollErr != nil {
			return "", pollErr
		}
		return "poll-x", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string) (string, error) {
		textCalls++
		return "wamid.text", nil
	})

	// Stale last inbound (>24h): no poll, text prompt instead.
	seedInbound(t, env, lifeChat1, time.Now().Add(-48*time.Hour))
	eventID := closeChat(t, env, lifeChat1)
	require.Equal(t, 0, pollCalls)
	require.Equal(t, 1, textCalls)
	row, _ := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, "pending", row.Status)
	require.Equal(t, "wamid.text", *row.PromptMessageID)

	// Recent inbound but poll send fails: text fallback same claim.
	seedInbound(t, env, lifeChat2, time.Now().Add(-time.Hour))
	eventID = closeChat(t, env, lifeChat2)
	require.Equal(t, 1, pollCalls)
	require.Equal(t, 2, textCalls)
	row, _ = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, "pending", row.Status)
	require.Equal(t, "wamid.text", *row.PromptMessageID)

	// Cooldown: chat2 was just prompted; a new close within 7 days
	// sends nothing (poll or text) and expires the row.
	pollErr = nil
	_, err := svc.ReopenChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	eventID = closeChat(t, env, lifeChat2)
	require.Equal(t, 1, pollCalls)
	require.Equal(t, 2, textCalls)
	row, _ = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.Equal(t, "expired", row.Status)
}
