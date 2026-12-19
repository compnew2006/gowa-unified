package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Blast engine worker. One short tick claims at most one recipient
// per due campaign (pacing is per campaign: next_send_at advances
// by interval + 0–15s jitter after every send ATTEMPT; skips do not
// wait, they loop within the tick up to a bound). The daily caps —
// reserved atomically before each attempt and never refunded — are
// the hard bound across campaigns sharing a device or tenant.
//
// Before every send the engine re-checks, in order: campaign still
// running and due (the claim query), tenant not expired, plan
// still Blast-enabled, recipient not opted out, chat not blocked.
// Expiry or a disabled plan PAUSES the campaign with an audited
// reason (resumable after renewal/re-enable) and sends nothing.

func blastRandomJitter() int {
	return rand.IntN(blastMaxJitterSeconds + 1)
}

// StartEngine starts the worker goroutine exactly once (lazy
// wiring from RegisterSendRoutes; there is no Lite start hook in
// cmd/rest.go and D30 forbids adding one there). The loop runs for
// the process lifetime like the schedule guard.
func (s *BlastService) StartEngine() {
	if s == nil || s.st == nil || s.sender == nil {
		return
	}
	s.startOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(blastEngineTick)
			defer ticker.Stop()
			for range ticker.C {
				runBackgroundTick("blast-engine", func() {
					s.RunBlastTick(context.Background(), s.now())
				})
			}
		}()
	})
}

// RunBlastTick is one engine pass. Exported for tests; production
// runs it every blastEngineTick.
func (s *BlastService) RunBlastTick(ctx context.Context, now time.Time) {
	// Crash recovery first: a recipient claimed by a dead worker
	// returns to pending. The stable idempotency key
	// (blast:<recipient_id>) makes the retry replay a send that
	// actually went out instead of doubling it.
	if _, err := s.st.ReclaimStaleBlastSending(ctx, now.Add(-blastSendingLease)); err != nil {
		log.Printf("lite blast: reclaim stale sending failed: %v", err)
		return
	}
	due, err := s.st.ListDueBlastCampaigns(ctx, now, 50)
	if err != nil {
		log.Printf("lite blast: list due campaigns failed: %v", err)
		return
	}
	for _, campaign := range due {
		s.runBlastCampaign(ctx, campaign, now)
	}
}

func (s *BlastService) runBlastCampaign(ctx context.Context, campaign *store.BlastCampaign, now time.Time) {
	// Tenant expiry full stop: pause, never send, audited reason.
	if err := checkTenantNotExpired(ctx, s.st, campaign.TenantID); err != nil {
		var expErr *TenantExpiredError
		if errors.As(err, &expErr) {
			s.pauseBlastCampaignSystem(ctx, campaign, "tenant_expired", now)
		} else {
			log.Printf("lite blast: tenant expiry check for campaign %s failed: %v", campaign.ID, err)
		}
		return
	}
	_, plan, err := s.tenantPlan(ctx, campaign.TenantID)
	if err != nil {
		log.Printf("lite blast: plan lookup for campaign %s failed: %v", campaign.ID, err)
		return
	}
	if !blastPlanEnabled(plan) {
		s.pauseBlastCampaignSystem(ctx, campaign, "blast_not_enabled", now)
		return
	}

	for skips := 0; ; skips++ {
		recipient, err := s.st.ClaimNextBlastRecipient(ctx, campaign.TenantID, campaign.ID, now)
		if errors.Is(err, store.ErrNotFound) {
			// Nothing pending: complete if nothing is in flight.
			if _, err := s.st.CompleteBlastCampaignIfDone(ctx, campaign); err != nil {
				log.Printf("lite blast: complete campaign %s failed: %v", campaign.ID, err)
			}
			return
		}
		if err != nil {
			log.Printf("lite blast: claim recipient for campaign %s failed: %v", campaign.ID, err)
			return
		}

		// Re-check opt-out / blocked immediately before sending: an
		// opt-out recorded after creation must stop this send.
		if optedOut, err := s.st.IsBlastOptedOut(ctx, campaign.TenantID, recipient.Phone); err != nil {
			log.Printf("lite blast: opt-out check failed: %v", err)
			_ = s.st.UnclaimBlastRecipient(ctx, campaign.TenantID, recipient.ID)
			return
		} else if optedOut {
			s.skipBlastRecipient(ctx, campaign, recipient, "skipped_optout", "opted_out", now)
			if skips >= blastMaxSkipsPerTick {
				return
			}
			continue
		}
		if blocked, err := s.st.IsChatBlocked(ctx, campaign.TenantID,
			campaign.ConnectionID, campaign.DeviceID, recipient.JID); err != nil {
			log.Printf("lite blast: blocked check failed: %v", err)
			_ = s.st.UnclaimBlastRecipient(ctx, campaign.TenantID, recipient.ID)
			return
		} else if blocked {
			s.skipBlastRecipient(ctx, campaign, recipient, "skipped_blocked", "blocked", now)
			if skips >= blastMaxSkipsPerTick {
				return
			}
			continue
		}

		// Reserve the daily cap atomically (device + tenant, current
		// plan caps). The attempt consumes the reservation even if
		// the send then fails.
		usageDate := s.blastUsageDate(ctx, campaign.TenantID, now)
		reserved, err := s.st.ReserveBlastDailyCap(ctx, campaign.TenantID, campaign.DeviceID,
			usageDate, plan.BlastDailyCapPerDevice, plan.BlastDailyCapTenant)
		if err != nil {
			log.Printf("lite blast: cap reservation failed: %v", err)
			_ = s.st.UnclaimBlastRecipient(ctx, campaign.TenantID, recipient.ID)
			return
		}
		if !reserved {
			// Daily ceiling reached: recipient stays pending, the
			// campaign waits for the next usage day. A manual
			// pause/resume can re-arm it sooner if caps are raised.
			_ = s.st.UnclaimBlastRecipient(ctx, campaign.TenantID, recipient.ID)
			next := s.blastNextUsageDayStart(ctx, campaign.TenantID, now).
				Add(time.Duration(s.jitter()) * time.Second)
			if err := s.st.SetBlastCampaignNextSend(ctx, campaign.TenantID, campaign.ID, next); err != nil {
				log.Printf("lite blast: defer campaign %s to next day failed: %v", campaign.ID, err)
			}
			_ = s.st.InsertBlastAudit(ctx, store.BlastAuditEntry{
				TenantID: campaign.TenantID, Action: "campaign_daily_cap_reached",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"usage_date": usageDate},
			})
			return
		}

		s.sendBlastRecipient(ctx, campaign, recipient, now)

		// Pace: next attempt after interval + jitter, only while
		// still running (a pause/cancel during the send wins).
		next := now.Add(time.Duration(campaign.IntervalSeconds+s.jitter()) * time.Second)
		if err := s.st.SetBlastCampaignNextSend(ctx, campaign.TenantID, campaign.ID, next); err != nil {
			log.Printf("lite blast: pace campaign %s failed: %v", campaign.ID, err)
		}
		if _, err := s.st.CompleteBlastCampaignIfDone(ctx, campaign); err != nil {
			log.Printf("lite blast: complete campaign %s failed: %v", campaign.ID, err)
		}
		return
	}
}

func (s *BlastService) skipBlastRecipient(ctx context.Context, campaign *store.BlastCampaign,
	recipient *store.BlastRecipient, status, reason string, now time.Time) {
	audit := &store.BlastAuditEntry{
		ActorUserID: 0, Action: "recipient_skipped", DeviceID: campaign.DeviceID,
		CreatedAt: now,
		Detail:    map[string]any{"phone": recipient.Phone, "reason": reason, "phase": "send"},
	}
	if err := s.st.FinishBlastRecipient(ctx, recipient, status, "", reason, now, audit); err != nil {
		log.Printf("lite blast: skip recipient %s failed: %v", recipient.ID, err)
	}
}

// sendBlastRecipient performs the single send attempt for a claimed
// recipient through SendService.SendBlastText (no inbox policy, no
// assignment, userID 0; may start a new chat — the plan/cap/
// opt-in/opt-out/blocked gates above have all passed for this
// recipient). Outcome mapping:
//   - sent: recipient sent + message_id.
//   - outcome unknown: recipient failed with outcome_unknown and is
//     NEVER resent (the message may already have gone out; the
//     idempotency key is terminal 'unknown' in SendService too).
//   - any other error: recipient failed + error. No automatic
//     retry: the attempt already consumed the daily cap, and a
//     blind retry loop is exactly what the caps exist to prevent.
func (s *BlastService) sendBlastRecipient(ctx context.Context, campaign *store.BlastCampaign,
	recipient *store.BlastRecipient, now time.Time) {
	vars := map[string]string{}
	if err := json.Unmarshal([]byte(recipient.VariablesJSON), &vars); err != nil {
		vars = map[string]string{}
	}
	message := renderBlastTemplate(campaign.Template, vars)
	sendCtx := WithTenant(ctx, campaign.TenantID, false)
	res, err := s.sender.SendBlastText(sendCtx, campaign.DeviceID, recipient.JID,
		campaign.ConnectionID, message, "blast:"+recipient.ID)
	switch {
	case err == nil && res.Status == "sent":
		if ferr := s.st.FinishBlastRecipient(ctx, recipient, "sent", res.MessageID, "", now, nil); ferr != nil {
			log.Printf("lite blast: finish recipient %s as sent failed: %v", recipient.ID, ferr)
		}
	case err == nil && res.Status == "unknown" || errors.Is(err, ErrSendOutcomeUnknown):
		if ferr := s.st.FinishBlastRecipient(ctx, recipient, "failed", "",
			"outcome_unknown: send outcome unconfirmed, not resent", now, nil); ferr != nil {
			log.Printf("lite blast: finish recipient %s as unknown failed: %v", recipient.ID, ferr)
		}
	case errors.Is(err, ErrSendInProgress):
		// The original claim is still in flight (lease reclaim raced
		// a live send): back to pending, the idempotency key keeps
		// the eventual retry a replay. The cap reservation for this
		// attempt is already consumed (documented, conservative).
		_ = s.st.UnclaimBlastRecipient(ctx, campaign.TenantID, recipient.ID)
	default:
		if ferr := s.st.FinishBlastRecipient(ctx, recipient, "failed", "", err.Error(), now, nil); ferr != nil {
			log.Printf("lite blast: finish recipient %s as failed failed: %v", recipient.ID, ferr)
		}
	}
}

// pauseBlastCampaignSystem pauses a running campaign for a system
// reason (tenant expired / plan disabled) with an audit row.
func (s *BlastService) pauseBlastCampaignSystem(ctx context.Context, campaign *store.BlastCampaign, reason string, now time.Time) {
	moved, err := s.st.TransitionBlastCampaign(ctx, campaign.TenantID, campaign.ID,
		[]string{"running"}, "paused", nil, false,
		store.BlastAuditEntry{ActorUserID: 0, Action: "campaign_paused",
			DeviceID: campaign.DeviceID, CreatedAt: now,
			Detail: map[string]any{"reason": reason}})
	if err != nil {
		log.Printf("lite blast: system-pause campaign %s failed: %v", campaign.ID, err)
	} else if moved {
		log.Printf("lite blast: campaign %s paused (%s)", campaign.ID, reason)
	}
}

// Blast returns the SendService's BlastService, constructing it
// and starting the engine exactly once. This is the Lite-internal
// wiring seam: RegisterSendRoutes mounts the Blast routes from
// here, so cmd/rest.go (GOWA-owned, D30) needs no change.
func (s *SendService) Blast() *BlastService {
	s.blastOnce.Do(func() {
		s.blastSvc = NewBlastService(s.st, s.devices, s)
		s.blastSvc.StartEngine()
	})
	return s.blastSvc
}
