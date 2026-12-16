package service_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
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
	svc.SetRatingPollSender(func(_ context.Context, _ int64, _, _, _, _ string, question string, options []string, _ string) (string, error) {
		pollCalls++
		require.Equal(t, service.RatingPollQuestion, question)
		require.Equal(t, service.RatingPollOptions, options)
		return "poll-1", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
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
	svc.SetRatingPollSender(func(context.Context, int64, string, string, string, string, string, []string, string) (string, error) {
		pollCalls++
		if pollErr != nil {
			return "", pollErr
		}
		return "poll-x", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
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

// Instinct #224: poll send + result-save failure must not duplicate.
// The rating poll carries a deterministic idempotency key per closed
// event, claimed in the idempotency store before dispatch
// (SendSystemPoll), so a retry after a save failure/reclaim replays
// the stored poll id instead of sending a second poll.
func TestPollRatingDeterministicIdempotencyKey(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 0)
	seedInbound(t, env, lifeChat1, time.Now().Add(-time.Hour))
	seedInbound(t, env, lifeChat2, time.Now().Add(-time.Hour))
	var keys []string
	svc.SetRatingPollSender(func(_ context.Context, _ int64, _, _, _, _ string, _ string, _ []string, key string) (string, error) {
		keys = append(keys, key)
		return "poll-" + key, nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		return "wamid.text", nil
	})
	event1 := closeChat(t, env, lifeChat1)
	event2 := closeChat(t, env, lifeChat2)
	require.Len(t, keys, 2)
	require.Equal(t, "close-rating-poll:"+strconv.FormatInt(event1, 10), keys[0])
	require.Equal(t, "close-rating-poll:"+strconv.FormatInt(event2, 10), keys[1])
	require.NotEqual(t, keys[0], keys[1])
}

// Instinct #232 full cycle: rating poll dispatch succeeds, the
// rating-row save then fails (row re-queued), retry must replay the
// idempotency result — gateway dispatch count stays 1, same poll id
// recorded. Bound: idempotency result TTL is 24h
// (store.IdempotencyResultTTL); the rating retry horizon is also
// 24h, so the guarantee covers the whole retry window, not beyond.
func TestPollRatingSendSaveFailRetryNoDuplicate(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 0)
	seedInbound(t, env, lifeChat1, time.Now().Add(-time.Hour))

	sender := &fakeSender{}
	tenants := service.NewTenantService(env.st)
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())
	now := time.Now().UTC()
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: lifeDevA, JID: lifeChat1, Name: "Alice",
		LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
	}))
	inbox := service.NewInboxService(env.st, tenants, env.devices, env.gateways, repo, nil, nil)
	sendSvc := service.NewSendService(env.st, tenants, env.devices, env.gateways, inbox,
		sender, &fakeMessenger{}, &fakeChatter{}, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	sabotage := true
	svc.SetRatingPollSender(func(ctx context.Context, userID int64, tenantID, connectionID, deviceID, chatJID, question string, options []string, key string) (string, error) {
		tctx := service.WithTenant(ctx, tenantID, false)
		res, err := sendSvc.SendSystemPoll(tctx, userID, deviceID, chatJID, connectionID, question, options, key)
		if err != nil {
			return "", err
		}
		if sabotage {
			sabotage = false
			// Simulate the result-save failure window: the claimed
			// row leaves 'sending' before MarkRatingPromptSent, so
			// the mark no-ops and the row is queued for retry.
			eventID, perr := strconv.ParseInt(key[len("close-rating-poll:"):], 10, 64)
			require.NoError(t, perr)
			outcome, ferr := env.st.FailRatingPrompt(ctx, tenantID, eventID,
				time.Now().Add(-2*time.Hour).UnixMilli())
			require.NoError(t, ferr)
			require.Equal(t, "retried", outcome)
		}
		return res.MessageID, nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		return "wamid.text", nil
	})

	eventID := closeChat(t, env, lifeChat1)
	require.Equal(t, 1, sender.pollCalls)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "queued", row.Status) // save failed, retry owed

	svc.ResumeQueuedRatings(context.Background(), env.tenantA.ID)
	require.Equal(t, 1, sender.pollCalls) // replay, no second poll
	row, err = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.NotNil(t, row.PromptMessageID)
	require.Equal(t, "3EB0POLL", *row.PromptMessageID)
}

// Instinct #237 residual: poll dispatched, save failed, mode
// switched poll->text before retry — text must not duplicate.
func TestRatingModeSwitchNoDuplicate(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 0)
	seedInbound(t, env, lifeChat1, time.Now().Add(-time.Hour))
	pollCalls, textCalls := 0, 0
	svc.SetRatingPollSender(func(ctx context.Context, _ int64, tenantID, _, _, _ string, _ string, _ []string, key string) (string, error) {
		pollCalls++
		// Simulate the real dispatch claim completing 'sent'.
		_, _, err := env.st.ClaimIdempotencyKey(ctx, tenantID, key, store.IdempotencyMeta{
			DeviceID: lifeDevA, ChatJID: lifeChat1, Kind: "poll"})
		require.NoError(t, err)
		require.NoError(t, env.st.CompleteIdempotencyKey(ctx, tenantID, key, "sent",
			&store.IdempotencyResult{MessageID: "poll-9", Status: "sent"}))
		// Save-failure window: row leaves 'sending' before mark.
		eventID, perr := strconv.ParseInt(key[len("close-rating-poll:"):], 10, 64)
		require.NoError(t, perr)
		_, ferr := env.st.FailRatingPrompt(ctx, tenantID, eventID, time.Now().Add(-2*time.Hour).UnixMilli())
		require.NoError(t, ferr)
		return "poll-9", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		textCalls++
		return "wamid.text", nil
	})
	eventID := closeChat(t, env, lifeChat1)
	require.Equal(t, 1, pollCalls)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "queued", row.Status)

	// Switch mode to text, then retry: no text duplicate.
	mode := service.RatingModeText
	cooldown := 0
	_, err = service.NewSettingsService(env.st, env.gateways, env.devices).
		UpdateCloseRatings(env.ctxA, lifeDevA, "", boolptr(true), nil, &mode, &cooldown)
	require.NoError(t, err)
	svc.ResumeQueuedRatings(context.Background(), env.tenantA.ID)
	require.Equal(t, 0, textCalls)
	require.Equal(t, 1, pollCalls)
	row, err = env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.NotNil(t, row.PromptMessageID)
	require.Equal(t, "poll-9", *row.PromptMessageID)
}

// Instinct #241: reservation covers 24h-crossing (idempotency
// result expired) and concurrent attempts.
func TestRatingReservation24hCrossing(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 0)
	seedInbound(t, env, lifeChat1, time.Now().Add(-time.Hour))
	pollCalls, textCalls := 0, 0
	sabotage := true
	svc.SetRatingPollSender(func(ctx context.Context, _ int64, tenantID, _, _, _ string, _ string, _ []string, key string) (string, error) {
		pollCalls++
		if sabotage {
			sabotage = false
			eventID, perr := strconv.ParseInt(key[len("close-rating-poll:"):], 10, 64)
			require.NoError(t, perr)
			_, ferr := env.st.FailRatingPrompt(ctx, tenantID, eventID, time.Now().Add(-2*time.Hour).UnixMilli())
			require.NoError(t, ferr)
		}
		return "poll-24", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		textCalls++
		return "wamid.text", nil
	})
	eventID := closeChat(t, env, lifeChat1)
	require.Equal(t, 1, pollCalls)
	// Simulate >24h: no idempotency record survives (fake sender
	// never created one), mode unchanged, retry must still not
	// duplicate — reservation is retained without expiry.
	svc.ResumeQueuedRatings(context.Background(), env.tenantA.ID)
	require.Equal(t, 1, pollCalls)
	require.Equal(t, 0, textCalls)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.NotNil(t, row.PromptMessageID)
	require.Equal(t, "poll-24", *row.PromptMessageID)
}

// Instinct #245 residual: crash after dispatch, before reservation
// finalize (expired inflight + sent idempotency) — no duplicate.
func TestRatingReservationCrashBeforeSave(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enablePollRating(t, env, 0)
	seedInbound(t, env, lifeChat1, time.Now().Add(-time.Hour))
	pollCalls, textCalls := 0, 0
	sabotage := true
	svc.SetRatingPollSender(func(ctx context.Context, _ int64, tenantID, _, _, _ string, _ string, _ []string, key string) (string, error) {
		outcome, replay, err := env.st.ClaimIdempotencyKey(ctx, tenantID, key, store.IdempotencyMeta{
			DeviceID: lifeDevA, ChatJID: lifeChat1, Kind: "poll"})
		require.NoError(t, err)
		if outcome == store.ClaimReplay {
			return replay.MessageID, nil // real SendSystemPoll replay
		}
		pollCalls++
		require.NoError(t, env.st.CompleteIdempotencyKey(ctx, tenantID, key, "sent",
			&store.IdempotencyResult{MessageID: "poll-crash", Status: "sent"}))
		if sabotage {
			sabotage = false
			eventID, perr := strconv.ParseInt(key[len("close-rating-poll:"):], 10, 64)
			require.NoError(t, perr)
			// Crash window: row re-queued, reservation left
			// inflight and then expired.
			_, ferr := env.st.FailRatingPrompt(ctx, tenantID, eventID, time.Now().Add(-2*time.Hour).UnixMilli())
			require.NoError(t, ferr)
			require.NoError(t, env.st.SetSetting(ctx, tenantID,
				"rating_prompt_reservation:"+strconv.FormatInt(eventID, 10),
				"inflight:"+strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)))
		}
		return "poll-crash", nil
	})
	svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		textCalls++
		return "wamid.text", nil
	})
	eventID := closeChat(t, env, lifeChat1)
	require.Equal(t, 1, pollCalls)
	svc.ResumeQueuedRatings(context.Background(), env.tenantA.ID)
	require.Equal(t, 1, pollCalls)
	require.Equal(t, 0, textCalls)
	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, eventID)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.NotNil(t, row.PromptMessageID)
	require.Equal(t, "poll-crash", *row.PromptMessageID)
}
