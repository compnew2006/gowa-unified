// Lifecycle policy additions: inbox-policy send-path enforcement,
// close-rating prompt send, rating capture on ingest, and the
// prompt retry ticker.
//
// Behaviour oracle: Gowa-Lite @ 0814ff8,
// server/services/chat-lifecycle-policy.ts
// (enforceInboxPolicyBeforeSend),
// server/services/chat-close-rating.ts (sendChatCloseRatingPrompt,
// resumeQueuedChatCloseRatings, captureChatCloseRating),
// server/services/chat-sync.ts (the capture call site),
// server.ts (the 60s rating retry timer).
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// PolicyError is a Lite-coded policy refusal (chat-lifecycle-policy.ts
// GowaError): the code + HTTP status travel to the client, so a
// blocked send reports CHAT_CLOSED / CLAIM_REQUIRED /
// CHAT_ASSIGNED_TO_OTHER instead of a generic 400.
type PolicyError struct {
	Code   string
	Msg    string
	Status int
}

func (e *PolicyError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return e.Code
}

// RatingPromptSender sends one rating prompt over the gateway and
// returns its message id. Injected from cmd/rest.go (SendService
// SendSystemText — the prompt is a system message to a closed chat,
// which the inbox policy would otherwise block, so it bypasses
// policy enforcement by construction). userID attributes the send
// (the closer, or the rated user on resume); 0 means "resolve from
// the rating row".
type RatingPromptSender func(ctx context.Context, userID int64, tenantID, connectionID, deviceID, chatJID, message, idempotencyKey string) (string, error)

// SetRatingPromptSender wires the prompt sender (nil = no prompt
// goes out; queued rows stay dormant, PR12 behaviour).
func (s *LifecycleService) SetRatingPromptSender(sender RatingPromptSender) {
	s.ratingPromptSender = sender
}

// RatingPollSender sends one single-choice rating poll and returns
// its message id (the poll id votes are matched by).
type RatingPollSender func(ctx context.Context, userID int64, tenantID, connectionID, deviceID, chatJID, question string, options []string, idempotencyKey string) (string, error)

// SetRatingPollSender wires the poll sender for poll rating mode.
func (s *LifecycleService) SetRatingPollSender(sender RatingPollSender) {
	s.ratingPollSender = sender
}

// Rating poll copy: neutral, no incentive, no positive-only
// wording (policy guardrails, HANDOFF §51). Options map 5..1.
const RatingPollQuestion = "قيّم خدمتنا — اختر تقييمك\nRate our service — choose your rating"

var RatingPollOptions = []string{
	"⭐⭐⭐⭐⭐ ممتاز (5)",
	"⭐⭐⭐⭐ جيد جدًا (4)",
	"⭐⭐⭐ جيد (3)",
	"⭐⭐ مقبول (2)",
	"⭐ ضعيف (1)",
}

// ratingScoreFromPollOption maps a selected poll option label to
// its score, 0 when it is not a rating option.
func ratingScoreFromPollOption(option string) int {
	for i, label := range RatingPollOptions {
		if strings.TrimSpace(option) == label {
			return 5 - i
		}
	}
	return 0
}

// sendQueuedRatingPrompt sends the prompt for one queued rating
// (Lite sendChatCloseRatingPrompt): claim the row (queued →
// sending), re-check the setting + the block, send, mark sent — or
// re-queue with backoff on failure. Best-effort: it never fails its
// caller (CloseChat / the resume tick); failures are logged and the
// row carries the retry state.
func (s *LifecycleService) sendQueuedRatingPrompt(ctx context.Context, tenantID string, closedEventID, userID int64) {
	if s.ratingPromptSender == nil {
		// No sender wired: the row stays queued (dormant, PR12
		// behaviour) until a sender exists.
		return
	}
	nowMs := time.Now().UnixMilli()
	row, err := s.st.ClaimQueuedRating(ctx, tenantID, closedEventID, nowMs)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("[close-rating] claim queued rating %d failed: %v", closedEventID, err)
		}
		return
	}
	// failClaimed re-queues the claimed row with backoff (or marks
	// it failed after 24h of retries). Every post-claim exit that
	// does not send must go through it (or expire/mark-sent): a
	// bare return leaves the row 'sending' until its claim lease
	// lapses and the resume tick reclaims it (L-16).
	failClaimed := func() {
		outcome, failErr := s.st.FailRatingPrompt(ctx, tenantID, closedEventID, time.Now().UnixMilli())
		if failErr != nil {
			log.Printf("[close-rating] fail rating %d failed: %v", closedEventID, failErr)
		} else if outcome == "failed" {
			log.Printf("[close-rating] rating prompt for closed event %d needs intervention — gateway send failed over 24h of retries; the row stays 'failed' for manual follow-up", closedEventID)
		}
	}
	// F-9 full stop: an expired tenant's queued rating prompt
	// never sends — expire it like a disabled setting (a renewal
	// later must not resurrect a stale prompt). Fail closed on a
	// lookup error too: re-queue with backoff, never send blind.
	if err := checkTenantNotExpired(ctx, s.st, tenantID); err != nil {
		var expErr *TenantExpiredError
		if errors.As(err, &expErr) {
			if err := s.st.ExpireCloseRatings(ctx, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID); err != nil {
				log.Printf("[close-rating] expire rating %d (tenant expired) failed: %v", closedEventID, err)
			}
		} else {
			log.Printf("[close-rating] tenant expiry check for %d failed: %v", closedEventID, err)
			failClaimed()
		}
		return
	}
	enabled, err := isCloseRatingEnabled(ctx, s.st, tenantID, row.ConnectionID, row.DeviceID)
	if err != nil {
		log.Printf("[close-rating] read setting for %d failed: %v", closedEventID, err)
		failClaimed()
		return
	}
	blocked, err := s.st.IsChatBlocked(ctx, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID)
	if err != nil {
		log.Printf("[close-rating] block check for %d failed: %v", closedEventID, err)
		failClaimed()
		return
	}
	if !enabled || blocked {
		// The setting was switched off (or the chat blocked) after
		// the queue: expire, never send (Lite: the prompt is
		// dropped, the row expires).
		if err := s.st.ExpireCloseRatings(ctx, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID); err != nil {
			log.Printf("[close-rating] expire rating %d failed: %v", closedEventID, err)
		}
		return
	}
	prompt, _, err := closeRatingPrompt(ctx, s.st, tenantID, row.ConnectionID, row.DeviceID)
	if err != nil {
		log.Printf("[close-rating] read prompt for %d failed: %v", closedEventID, err)
		failClaimed()
		return
	}
	if s.ratingPromptSender == nil {
		failClaimed()
		return
	}
	senderUserID := userID
	if senderUserID == 0 && row.RatedUserID != nil {
		senderUserID = *row.RatedUserID
	}
	if senderUserID == 0 && row.ClosedByUserID != nil {
		senderUserID = *row.ClosedByUserID
	}
	// Mode-switch guard (Instinct #237 residual): if either mode's
	// prompt for this closed event already dispatched (sent /
	// unknown / in-flight pending), never send the other mode on
	// top — mark pending with the prior message id instead. A
	// definitively failed claim dispatched nothing and may proceed.
	for _, priorKey := range []string{
		fmt.Sprintf("close-rating-poll:%d", closedEventID),
		fmt.Sprintf("close-rating-text:%d", closedEventID),
	} {
		status, result, found, lerr := s.st.LookupIdempotency(ctx, tenantID, priorKey)
		if lerr != nil {
			log.Printf("[close-rating] prior prompt lookup for %d failed: %v", closedEventID, lerr)
			failClaimed()
			return
		}
		if found && status != "failed" {
			// Only block when this attempt is not the same mode's
			// own replay path: same-mode retry replays via its
			// deterministic key below without dispatching. Detect
			// by checking the other mode's key only.
			mode, _ := closeRatingMode(ctx, s.st, tenantID, row.ConnectionID, row.DeviceID)
			sameMode := (mode == RatingModePoll && priorKey == fmt.Sprintf("close-rating-poll:%d", closedEventID)) ||
				(mode != RatingModePoll && priorKey == fmt.Sprintf("close-rating-text:%d", closedEventID))
			if sameMode {
				continue
			}
			msgID := ""
			if result != nil {
				msgID = result.MessageID
			}
			sentAt := time.Now()
			log.Printf("[close-rating] prompt for closed event %d already sent via other mode (%s); not duplicating", closedEventID, priorKey)
			if err := s.st.MarkRatingPromptSent(ctx, tenantID, closedEventID, msgID, sentAt.UnixMilli(), sentAt.Add(RatingWindow).UnixMilli()); err != nil {
				log.Printf("[close-rating] mark rating %d sent (mode-switch guard) failed: %v", closedEventID, err)
			}
			return
		}
	}
	// Atomic single-operation reservation covering BOTH modes
	// (Instinct #241): one claim per closed event, retained
	// without expiry once sent, so mode switch AND 24h-crossing
	// retries can never duplicate. Claimed only at dispatch time.
	reservationKey := fmt.Sprintf("rating_prompt_reservation:%d", closedEventID)
	reservationHeld := false
	reservationValue := ""
	claimReservation := func() bool {
		if reservationHeld {
			return true
		}
		for attempt := 0; attempt < 3; attempt++ {
			value := fmt.Sprintf("inflight:%d", time.Now().Add(10*time.Minute).UnixMilli())
			ok, err := s.st.ClaimSetting(ctx, tenantID, reservationKey, value)
			if err != nil {
				log.Printf("[close-rating] reservation claim for %d failed: %v", closedEventID, err)
				return false
			}
			if ok {
				reservationHeld, reservationValue = true, value
				return true
			}
			existing, exists, err := s.st.GetSetting(ctx, tenantID, reservationKey)
			if err != nil || !exists {
				continue
			}
			if strings.HasPrefix(existing, "sent:") {
				// Already dispatched (any mode, any age): mark
				// pending with prior id, dispatch nothing.
				sentAt := time.Now()
				if err := s.st.MarkRatingPromptSent(ctx, tenantID, closedEventID,
					strings.TrimPrefix(existing, "sent:"), sentAt.UnixMilli(),
					sentAt.Add(RatingWindow).UnixMilli()); err != nil {
					log.Printf("[close-rating] mark rating %d sent (reservation) failed: %v", closedEventID, err)
				}
				return false
			}
			if strings.HasPrefix(existing, "inflight:") {
				expiry, perr := strconv.ParseInt(strings.TrimPrefix(existing, "inflight:"), 10, 64)
				if perr == nil && expiry > time.Now().UnixMilli() {
					return false // another attempt dispatching
				}
				// Expired inflight: prior attempt crashed; the
				// two-key guard above proved nothing dispatched
				// (sent/unknown would have blocked), take over.
				if _, err := s.st.DeleteSettingCAS(ctx, tenantID, reservationKey, existing); err != nil {
					return false
				}
				continue
			}
			return false
		}
		return false
	}
	finalizeReservation := func(msgID string) {
		if !reservationHeld {
			return
		}
		if _, err := s.st.ReplaceSettingCAS(ctx, tenantID, reservationKey,
			reservationValue, "sent:"+msgID); err != nil {
			log.Printf("[close-rating] reservation finalize for %d failed: %v", closedEventID, err)
		}
		reservationHeld = false
	}
	releaseReservation := func() {
		if !reservationHeld {
			return
		}
		_, _ = s.st.DeleteSettingCAS(ctx, tenantID, reservationKey, reservationValue)
		reservationHeld = false
	}
	// Poll mode (explicit per-device opt-in; default text):
	// guardrails first — cooldown since the last prompt to this
	// chat, and the customer's last inbound within 24h (mirroring
	// the official customer-service window). Cooldown expiry drops
	// the prompt entirely; stale contact falls back to the text
	// prompt below; a poll send failure also falls back to text in
	// the same claim, so the rating request is never lost silently.
	if mode, modeErr := closeRatingMode(ctx, s.st, tenantID, row.ConnectionID, row.DeviceID); modeErr != nil {
		log.Printf("[close-rating] read mode for %d failed: %v", closedEventID, modeErr)
		failClaimed()
		return
	} else if mode == RatingModePoll && s.ratingPollSender != nil {
		cooldownDays, cdErr := closeRatingCooldownDays(ctx, s.st, tenantID, row.ConnectionID, row.DeviceID)
		if cdErr != nil {
			log.Printf("[close-rating] read cooldown for %d failed: %v", closedEventID, cdErr)
			failClaimed()
			return
		}
		if cooldownDays > 0 {
			lastSent, lsErr := s.st.LastRatingPromptSentMs(ctx, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID, closedEventID)
			if lsErr != nil {
				log.Printf("[close-rating] cooldown check for %d failed: %v", closedEventID, lsErr)
				failClaimed()
				return
			}
			if lastSent > 0 && time.Now().UnixMilli()-lastSent < int64(cooldownDays)*24*60*60*1000 {
				log.Printf("[close-rating] poll for closed event %d skipped: cooldown (%d days)", closedEventID, cooldownDays)
				if err := s.st.ExpireCloseRatings(ctx, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID); err != nil {
					log.Printf("[close-rating] expire rating %d (cooldown) failed: %v", closedEventID, err)
				}
				return
			}
		}
		lastInbound, liErr := s.st.LastInboundMessageMs(ctx, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID)
		if liErr != nil {
			log.Printf("[close-rating] last-inbound check for %d failed: %v", closedEventID, liErr)
			failClaimed()
			return
		}
		if lastInbound > 0 && time.Now().UnixMilli()-lastInbound <= 24*60*60*1000 {
			if !claimReservation() {
				failClaimed()
				return
			}
			sentAt := time.Now()
			pollID, pollErr := s.ratingPollSender(ctx, senderUserID, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID, RatingPollQuestion, RatingPollOptions, fmt.Sprintf("close-rating-poll:%d", closedEventID))
			if errors.Is(pollErr, ErrSendOutcomeUnknown) {
				// May already be out: never resend, never text on
				// top. Pending with no poll id; window expires.
				finalizeReservation("")
				log.Printf("[close-rating] poll for closed event %d outcome unknown; not resending", closedEventID)
				if err := s.st.MarkRatingPromptSent(ctx, tenantID, closedEventID, "", sentAt.UnixMilli(), sentAt.Add(RatingWindow).UnixMilli()); err != nil {
					log.Printf("[close-rating] mark rating %d sent (poll unknown) failed: %v", closedEventID, err)
				}
				return
			}
			if pollErr == nil && pollID != "" {
				finalizeReservation(pollID)
				if err := s.st.MarkRatingPromptSent(ctx, tenantID, closedEventID, pollID, sentAt.UnixMilli(), sentAt.Add(RatingWindow).UnixMilli()); err != nil {
					log.Printf("[close-rating] mark rating %d poll sent failed: %v", closedEventID, err)
				}
				return
			}
			log.Printf("[close-rating] poll send for closed event %d failed (%v); falling back to text prompt", closedEventID, pollErr)
		} else {
			log.Printf("[close-rating] poll for closed event %d skipped: last inbound older than 24h; text prompt instead", closedEventID)
		}
	}
	if !claimReservation() {
		failClaimed()
		return
	}
	sentAt := time.Now()
	messageID, err := s.ratingPromptSender(ctx, senderUserID, tenantID, row.ConnectionID, row.DeviceID, row.ChatJID, prompt, fmt.Sprintf("close-rating-text:%d", closedEventID))
	if errors.Is(err, ErrSendOutcomeUnknown) {
		// Unconfirmed outcome: the prompt may already have gone
		// out, so it must never be re-queued for an automatic
		// resend (that would double-prompt the customer). Mark it
		// pending with no message id — rating capture matches on
		// chat + window, not the prompt id — and let the window
		// expire if no reply comes.
		finalizeReservation("")
		log.Printf("[close-rating] prompt for closed event %d outcome unknown; not resending", closedEventID)
		if err := s.st.MarkRatingPromptSent(ctx, tenantID, closedEventID, "", sentAt.UnixMilli(), sentAt.Add(RatingWindow).UnixMilli()); err != nil {
			log.Printf("[close-rating] mark rating %d sent (unknown outcome) failed: %v", closedEventID, err)
		}
		return
	}
	if err != nil {
		releaseReservation()
		failClaimed()
		return
	}
	if messageID == "" {
		// A sender that reports no message id is a failed send
		// (Lite: "Missing gateway message ID").
		releaseReservation()
		failClaimed()
		return
	}
	finalizeReservation(messageID)
	if err := s.st.MarkRatingPromptSent(ctx, tenantID, closedEventID, messageID, sentAt.UnixMilli(), sentAt.Add(RatingWindow).UnixMilli()); err != nil {
		log.Printf("[close-rating] mark rating %d sent failed: %v", closedEventID, err)
	}
}

// ResumeQueuedRatings sends every queued prompt that is due for one
// tenant (Lite resumeQueuedChatCloseRatings). It first reclaims
// abandoned 'sending' claims whose lease lapsed (L-16), so a crash
// mid-send re-queues with backoff instead of sticking forever; the
// reclaimed rows become due after their backoff, not this tick.
func (s *LifecycleService) ResumeQueuedRatings(ctx context.Context, tenantID string) {
	nowMs := time.Now().UnixMilli()
	if err := s.st.ReclaimStaleSendingRatings(ctx, tenantID, nowMs); err != nil {
		log.Printf("[close-rating] reclaim stale sending ratings failed: %v", err)
	}
	ids, err := s.st.ListQueuedRatingEvents(ctx, tenantID, nowMs)
	if err != nil {
		log.Printf("[close-rating] list queued ratings failed: %v", err)
		return
	}
	for _, id := range ids {
		s.sendQueuedRatingPrompt(ctx, tenantID, id, 0)
	}
}

// StartRatingRetry re-arms the prompt retry loop (Lite server.ts
// ratingRetryTimer, 60s): an immediate resume (rows queued before
// boot drain at startup) plus a tick every minute. It also starts
// the daily-reset scheduler job (jobs.DailyResetJob, Lite
// startDailyChatResetProcessor) so both share this existing
// lite-owned start/stop lifecycle — the boot wiring already drives
// it, no GOWA-owned change. It returns a stop function that stops
// both; safe to call repeatedly.
func (s *LifecycleService) StartRatingRetry(ctx context.Context) func() {
	stopDailyReset := s.startDailyResetJob(ctx)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBackgroundTick("close-rating", func() { s.resumeAllTenants(ctx) })
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				runBackgroundTick("close-rating", func() { s.resumeAllTenants(ctx) })
			case <-stop:
				return
			}
		}
	}()
	// Once: a second stop call must not panic on close(stop) (L-17
	// shutdown runs one cleanup path, but the stop stays safe alone).
	var once sync.Once
	return func() {
		once.Do(func() { close(stop) })
		<-done
		stopDailyReset()
	}
}

func (s *LifecycleService) resumeAllTenants(ctx context.Context) {
	tenants, err := s.st.ListTenants(ctx)
	if err != nil {
		log.Printf("[close-rating] list tenants for resume failed: %v", err)
		return
	}
	for _, tenant := range tenants {
		s.ResumeQueuedRatings(WithTenant(ctx, tenant.ID, false), tenant.ID)
	}
}

// EnforceInboxPolicyBeforeSend enforces the inbox policy on a send
// (Lite enforceInboxPolicyBeforeSend, called from
// sendTextMessage/sendMediaMessage before the gateway call). Groups
// are exempt from the inbox policy (Lite returns the default
// assignment) but NOT from the device grant. It returns nil when
// the send may proceed, or a *PolicyError when it must not — and,
// as a side effect, auto-claims / reopens the chat when the policy
// says so (broadcasting the lifecycle event, like Lite).
//
// Grant parity PR-B: this is the single gate every user send runs
// (text/media/reaction/revoke/edit/forward, via EnforceSendPolicy),
// so the device grant is asserted here — tenancy resolves first
// (cross-tenant → 404), then assertDeviceGrant (in-tenant but
// ungranted → 403 DEVICE_FORBIDDEN, nil actor fails closed, no
// supervisor bypass). A restricted send is refused outright; it is
// no longer merely left unclaimed. The check runs before any
// idempotency claim in SendService, so a refused send leaves no
// idempotency row behind.
func (s *LifecycleService) EnforceInboxPolicyBeforeSend(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string) error {
	return s.inboxPolicyBeforeSend(ctx, user, deviceID, chatJID, connectionID, false)
}

// CheckInboxPolicyBeforeSend is the access-check half only: same
// rejections, NO reopen/auto-claim state change (forward source
// must not change before destination acceptance, Instinct #238).
func (s *LifecycleService) CheckInboxPolicyBeforeSend(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string) error {
	return s.inboxPolicyBeforeSend(ctx, user, deviceID, chatJID, connectionID, true)
}

func (s *LifecycleService) inboxPolicyBeforeSend(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, checkOnly bool) error {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		item, err := s.planInboxPolicy(ctx, tenantID, user, deviceID, chatJID, connectionID)
		if err != nil {
			return err
		}
		if checkOnly || item == nil {
			return nil
		}
		saved, event, err := s.saveAssignmentCAS(ctx, tenantID, item.Expected, item.Assignment, item.Event)
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return ErrAlreadyClaimed
			}
			continue
		}
		if err != nil {
			return err
		}
		s.broadcastLifecycle(tenantID, saved, event)
		return nil
	}
}

// EnforceSendPolicyPair enforces the inbox policy on BOTH ends of
// a forward atomically (Instinct #248 note): both transitions are
// planned first (either rejection writes nothing), then applied in
// one store transaction — a source failure can no longer leave the
// destination reopened/auto-claimed, or vice versa. Same chat on
// both ends enforces once.
func (s *LifecycleService) EnforceSendPolicyPair(ctx context.Context, userID int64, srcDeviceID, srcChatJID, srcConnectionID, dstDeviceID, dstChatJID, dstConnectionID string) error {
	u, err := s.st.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	su, err := s.st.SessionUserForUser(ctx, u)
	if err != nil {
		return err
	}
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return err
	}
	same := srcDeviceID == dstDeviceID && srcChatJID == dstChatJID && srcConnectionID == dstConnectionID
	for attempt := 0; ; attempt++ {
		var items []store.AssignmentEventCAS
		ends := [][3]string{{srcDeviceID, srcChatJID, srcConnectionID}, {dstDeviceID, dstChatJID, dstConnectionID}}
		if same {
			ends = ends[:1]
		}
		for _, end := range ends {
			item, err := s.planInboxPolicy(ctx, tenantID, su, end[0], end[1], end[2])
			if err != nil {
				return err
			}
			if item != nil {
				items = append(items, *item)
			}
		}
		if len(items) == 0 {
			return nil
		}
		saved, events, err := s.st.SaveAssignmentEventsCAS(ctx, tenantID, items)
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return ErrAlreadyClaimed
			}
			continue
		}
		if errors.Is(err, store.ErrChatDeleted) {
			return ErrChatDeleted
		}
		if err != nil {
			return err
		}
		for i := range saved {
			s.broadcastLifecycle(tenantID, saved[i], events[i])
		}
		return nil
	}
}

// planInboxPolicy decides the inbox-policy transition for one send
// WITHOUT writing: nil item = send may proceed with no state
// change; a PolicyError = refused. The caller applies the item
// (single CAS, or both forward ends in one transaction).
func (s *LifecycleService) planInboxPolicy(ctx context.Context, tenantID string, user *store.SessionUser, deviceID, chatJID, connectionID string) (*store.AssignmentEventCAS, error) {
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	lowerJID := strings.ToLower(chatJID)
	if strings.HasSuffix(lowerJID, "@g.us") || strings.HasSuffix(lowerJID, "@newsletter") || lowerJID == "status@broadcast" {
		return nil, nil
	}
	policy, err := readInboxPolicy(ctx, s.st, tenantID)
	if err != nil {
		return nil, err
	}
	supervisor := hasSupervisorView(user)
	canAssign := HasPermission(user, "chats:assign")
	canClose := HasPermission(user, "chats:close")
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	actorID := int64(0)
	actorName := ""
	if user != nil && user.User != nil {
		actorID = user.User.ID
		actorName = user.User.DisplayName
	}
	existing, exists, err := s.readAssignmentState(ctx, tenantID, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	activityMs := existing.LastActivityMs
	if activityMs < nowMs {
		activityMs = nowMs
	}
	switch existing.Status {
	case "closed":
		if policy.ClosedReplyPolicy == "block" {
			return nil, &PolicyError{Code: "CHAT_CLOSED", Status: 409,
				Msg: "هذه المحادثة مغلقة حاليًا؛ يرجى إعادة فتحها قبل إرسال الرد"}
		}
		if !canClose && !supervisor {
			return nil, &PolicyError{Code: "FORBIDDEN", Status: 403,
				Msg: "ليس لديك صلاحية إعادة فتح المحادثات المغلقة"}
		}
		status := "pending"
		var assignedID *int64
		var assignedAt, claimedAt *time.Time
		var targetID *int64
		targetName := ""
		if canAssign {
			status = "open"
			assignedID = &actorID
			assignedAt, claimedAt = &now, &now
			targetID = &actorID
			targetName = actorName
		}
		return &store.AssignmentEventCAS{
			Expected: store.StateOf(existing, exists),
			Assignment: &store.ChatAssignment{
				ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
				Status: status, AssignedUserID: assignedID,
				AssignedAt: assignedAt, ClaimedAt: claimedAt,
				CachedTitle: existing.CachedTitle, LastActivityMs: activityMs, UpdatedAt: now,
			},
			Event: lifecycleEvent(now, "reopened", user, targetID, targetName, ""),
		}, nil
	case "open":
		if existing.AssignedUserID != nil && *existing.AssignedUserID != actorID && !supervisor {
			ownerName := "وكيل آخر"
			if existing.AssignedUserName != nil && *existing.AssignedUserName != "" {
				ownerName = *existing.AssignedUserName
			}
			return nil, &PolicyError{Code: "CHAT_ASSIGNED_TO_OTHER", Status: 403,
				Msg: fmt.Sprintf("هذه المحادثة مسندة حاليًا إلى %s", ownerName)}
		}
		return nil, nil
	default: // pending
		if policy.UnassignedReplyPolicy == "require_claim" {
			return nil, &PolicyError{Code: "CLAIM_REQUIRED", Status: 409,
				Msg: "سياسة العمل تتطلب استلام المحادثة أولًا قبل الرد عليها"}
		}
		if policy.UnassignedReplyPolicy == "auto_claim" && canAssign {
			return &store.AssignmentEventCAS{
				Expected: store.StateOf(existing, exists),
				Assignment: &store.ChatAssignment{
					ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
					Status: "open", AssignedUserID: &actorID, AssignedAt: &now, ClaimedAt: &now,
					CachedTitle: existing.CachedTitle, LastActivityMs: activityMs, UpdatedAt: now,
				},
				Event: lifecycleEvent(now, "auto_claimed", user, &actorID, actorName, ""),
			}, nil
		}
		return nil, nil
	}
}

// EnforceSendPolicy is the SendService hook: load the sender's
// session user and enforce the inbox policy for their send.
func (s *LifecycleService) EnforceSendPolicy(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error {
	u, err := s.st.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	su, err := s.st.SessionUserForUser(ctx, u)
	if err != nil {
		return err
	}
	return s.EnforceInboxPolicyBeforeSend(ctx, su, deviceID, chatJID, connectionID)
}

// CheckSendPolicy is EnforceSendPolicy without state changes.
func (s *LifecycleService) CheckSendPolicy(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error {
	u, err := s.st.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	su, err := s.st.SessionUserForUser(ctx, u)
	if err != nil {
		return err
	}
	return s.CheckInboxPolicyBeforeSend(ctx, su, deviceID, chatJID, connectionID)
}

// arabicDigitReplacer converts Arabic-Indic digits to ASCII (Lite
// normalizeArabicDigits, shared/whatsapp-identity.ts).
var arabicDigitReplacer = strings.NewReplacer(
	"٠", "0", "١", "1", "٢", "2", "٣", "3", "٤", "4",
	"٥", "5", "٦", "6", "٧", "7", "٨", "8", "٩", "9",
	"۰", "0", "۱", "1", "۲", "2", "۳", "3", "۴", "4",
	"۵", "5", "۶", "6", "۷", "7", "۸", "8", "۹", "9",
)

var ratingScoreRe = regexp.MustCompile(`^([1-5])(?:\s*/\s*5)?$`)

// ratingScoreFromText parses a "1"–"5" (or "n / 5") rating reply,
// or 0 when the text is not a rating (Lite captureChatCloseRating).
func ratingScoreFromText(text string) int {
	m := ratingScoreRe.FindStringSubmatch(arabicDigitReplacer.Replace(strings.TrimSpace(text)))
	if m == nil {
		return 0
	}
	return int(m[1][0] - '0')
}

// HandleCloseRatingIngest is the EventIngest hook (Lite
// captureChatCloseRating via chat-sync.ts): a customer's 1–5 reply
// to a sent prompt records the rating. Fail-silent by contract —
// ingestion never blocks on ratings. Only MESSAGE_RECEIVED, only
// 1:1 chats, never from-me, never media, never blocked, only when a
// pending rating exists for the chat.
func (s *LifecycleService) HandleCloseRatingIngest(ctx context.Context, tenantID string, evt IngestEvent) {
	if evt.Code == "MESSAGE_POLL_VOTE" && evt.PollVote != nil {
		s.handlePollRatingVote(ctx, tenantID, evt)
		return
	}
	if evt.Code != "MESSAGE_RECEIVED" || evt.Message == nil {
		return
	}
	// F-9 full stop: no rating capture for an expired tenant.
	if err := checkTenantNotExpired(ctx, s.st, tenantID); err != nil {
		return
	}
	msg := evt.Message
	if msg.IsFromMe || strings.TrimSpace(msg.MediaType) != "" {
		return
	}
	if !isIndividualChat(evt.ChatJID) {
		return
	}
	score := ratingScoreFromText(msg.Content)
	if score == 0 {
		return
	}
	nowMs := messageTimestampMs(msg)
	blocked, err := s.st.IsChatBlocked(ctx, tenantID, evt.ConnectionID, evt.DeviceID, evt.ChatJID)
	if err != nil {
		log.Printf("[close-rating] ingest block check failed: %v", err)
		return
	}
	if blocked {
		return
	}
	pending, err := s.st.HasPendingCloseRating(ctx, tenantID, evt.ConnectionID, evt.DeviceID, evt.ChatJID, nowMs)
	if err != nil {
		log.Printf("[close-rating] ingest pending check failed: %v", err)
		return
	}
	if !pending {
		return
	}
	tctx := WithTenant(ctx, tenantID, false)
	outcome, err := s.RecordRating(tctx, evt.DeviceID, evt.ChatJID, evt.ConnectionID, score, msg.ID, time.UnixMilli(nowMs))
	if err != nil {
		log.Printf("[close-rating] ingest record failed: %v", err)
		return
	}
	if outcome == "recorded" {
		log.Printf("[close-rating] recorded %d/5 for %s", score, evt.ChatJID)
	}
}

// handlePollRatingVote records a rating poll vote: matched by poll
// message id + chat inside the 48h window, same close_ratings flow
// as text replies. Vote change inside the window updates the score
// (last vote wins); removal (no selected option) does not erase a
// recorded rating. Blocked chats and expired tenants never record.
func (s *LifecycleService) handlePollRatingVote(ctx context.Context, tenantID string, evt IngestEvent) {
	if err := checkTenantNotExpired(ctx, s.st, tenantID); err != nil {
		return
	}
	vote := evt.PollVote
	if vote.IsFromMe || !isIndividualChat(evt.ChatJID) || vote.PollID == "" {
		return
	}
	if len(vote.SelectedOptions) == 0 {
		return // removal: documented, never erases a rating
	}
	score := ratingScoreFromPollOption(vote.SelectedOptions[0])
	if score == 0 {
		return
	}
	blocked, err := s.st.IsChatBlocked(ctx, tenantID, evt.ConnectionID, evt.DeviceID, evt.ChatJID)
	if err != nil {
		log.Printf("[close-rating] poll vote block check failed: %v", err)
		return
	}
	if blocked {
		return
	}
	now := vote.Timestamp
	if now.IsZero() {
		now = time.Now()
	}
	outcome, err := s.st.RecordCloseRatingByPoll(ctx, tenantID, evt.ConnectionID, evt.DeviceID, evt.ChatJID, vote.PollID, score, vote.MessageID, now)
	if err != nil {
		log.Printf("[close-rating] poll vote record failed: %v", err)
		return
	}
	if outcome == "recorded" || outcome == "updated" {
		log.Printf("[close-rating] poll vote %s %d/5 for %s", outcome, score, evt.ChatJID)
		_, _ = s.st.RecordChatActionEvent(ctx, tenantID, &store.LifecycleEvent{
			ConnectionID: evt.ConnectionID, DeviceID: evt.DeviceID, ChatJID: evt.ChatJID,
			EventType: "rating_submitted", Note: fmt.Sprintf("%d", score),
			CreatedAt: now.UTC(), CreatedAtMs: now.UTC().UnixMilli(),
		})
	}
}
