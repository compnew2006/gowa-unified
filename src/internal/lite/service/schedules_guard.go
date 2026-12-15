package service

import (
	"context"
	"errors"
	"log"
	"time"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Execution-time schedule guard (Instinct batches 1-3): the durable
// worker is GOWA's and offers no Lite fire-time hook (D30), and the
// 15s revocation sweep cannot guarantee a schedule due inside its
// window does not fire after grant revocation / tenant expiry.
// So Lite-owned schedules are HELD paused in the backend from
// creation and released (resumed) only by this guard, which
// re-checks creator grant + tenant expiry at the release moment —
// the fire moment for once schedules (released at/after due, the
// worker then fires immediately) and within scheduleReleaseWindow
// before due for recurring ones (resuming a recurring schedule
// after its slot would skip the occurrence). Denied = cancelled
// in the backend, ownership dropped, SCHEDULE_UPDATED broadcast.
// Unprovable (transient lookup/backend error) = stays held,
// retried next tick: fail-closed, never released on doubt.
//
// Residual race, documented honestly: a revocation landing between
// the release check and the worker claiming the job (<= release
// window for recurring, ~worker tick for once) can still fire.
// Closing that needs a fire-time hook in GOWA's worker = D30
// exception for the owner, not done here.
//
// User pause is distinct (schedule_ownership.user_paused): a
// user-paused schedule is never auto-released and reads "paused";
// a guard-held schedule reads "active". Pre-guard rows default
// user_paused=1/next_run_at=0 (unknown provenance): the guard
// classifies them against the backend once — legacy active is
// adopted and held, legacy paused stays user-paused (classified
// with next_run_at=-1) and never auto-fires.

const (
	scheduleGuardInterval  = time.Second
	scheduleReleaseWindow  = 2 * time.Second
	scheduleGuardSweepTick = 15 // guard ticks per revocation sweep
)

// startScheduleGuard runs the release guard + revocation sweep for
// the process lifetime (constructor-started, same rationale as the
// old sweep: rest.go offers no Lite start hook for schedules).
func (s *ScheduleService) startScheduleGuard() {
	if s.st == nil || s.devices == nil || s.scheduler == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(scheduleGuardInterval)
		defer ticker.Stop()
		tick := 0
		for {
			tick++
			runBackgroundTick("schedules-execution-guard", func() {
				s.RunScheduleGuardOnce(context.Background(), time.Now().UTC())
				if tick%scheduleGuardSweepTick == 0 {
					if n, err := s.CancelSchedulesOutsideCreatorGrant(context.Background()); err == nil && n > 0 {
						log.Printf("[schedules] sweep cancelled %d schedule(s) outside creator grant or tenant expiry (F-9)", n)
					}
				}
			})
			<-ticker.C
		}
	}()
}

// RunScheduleGuardOnce is one guard pass over every ownership row.
// Exported for tests; production runs it every second.
func (s *ScheduleService) RunScheduleGuardOnce(ctx context.Context, now time.Time) {
	rows, err := s.st.ListAllScheduleOwnership(ctx)
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.UserPaused && row.NextRunAt != 0 {
			continue
		}
		if row.UserPaused {
			// Legacy unknown (pre-018 default user_paused=1,
			// next_run_at=0): classify against the backend once.
			// Classified paused rows (next_run_at=-1) are skipped
			// above — no per-second backend Get (Instinct #210
			// caveat); a user resume through Lite clears
			// user_paused. Legacy ACTIVE
			// must be adopted by the guard, not skipped forever
			// (Instinct #201 retest); legacy paused stays
			// user-paused (next_run_at=-1 marks classified).
			if !s.classifyLegacyRow(ctx, row, now) {
				continue
			}
			row.UserPaused = false
			row.NextRunAt = 0
		}
		// Cheap due index: known next run far in the future and
		// already held — nothing to do. Unknown (0) always checks
		// (legacy adoption / recurring re-hold after a release).
		if row.NextRunAt > now.Add(scheduleReleaseWindow).Unix() {
			continue
		}
		s.guardRow(ctx, row, now)
	}
}

// classifyLegacyRow inspects a user_paused=1/next_run_at=0 row.
// Returns true when the row is now guard-owned (backend active or
// running: user_paused cleared, caller proceeds to guardRow).
// Backend paused = genuine user/legacy pause: marked classified
// (next_run_at=-1) and skipped. Terminal rows are dropped.
// Unresolvable rows stay unclassified and retry next pass.
func (s *ScheduleService) classifyLegacyRow(ctx context.Context, row store.ScheduleOwnershipRow, now time.Time) bool {
	tctx := WithTenant(ctx, row.TenantID, false)
	t, err := s.resolveTarget(tctx, row.DeviceID, row.ConnectionID)
	if err != nil {
		return false
	}
	cur, err := t.backend.Get(ctx, t.backendDeviceID, row.ScheduleID)
	if err != nil || cur == nil {
		if scheduleDefinitivelyNotFound(err) {
			_ = s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID)
		}
		return false
	}
	switch cur.Status {
	case "completed", "failed", "cancelled":
		_ = s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID)
		return false
	case "paused":
		_ = s.st.SetScheduleGuard(ctx, row.TenantID, row.ConnectionID, row.ScheduleID, true, -1)
		return false
	case "active", "running":
		_ = s.st.SetScheduleGuard(ctx, row.TenantID, row.ConnectionID, row.ScheduleID, false, 0)
		return true
	}
	return false
}

func (s *ScheduleService) guardRow(ctx context.Context, row store.ScheduleOwnershipRow, now time.Time) {
	tctx := WithTenant(ctx, row.TenantID, false)
	t, err := s.resolveTarget(tctx, row.DeviceID, row.ConnectionID)
	if err != nil {
		return // unresolvable now; held state unknown, retry
	}
	cur, err := t.backend.Get(ctx, t.backendDeviceID, row.ScheduleID)
	if err != nil || cur == nil {
		if scheduleDefinitivelyNotFound(err) {
			_ = s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID)
		}
		return
	}
	switch cur.Status {
	case "completed", "failed", "cancelled":
		_ = s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID)
		return
	case "running":
		// Released and firing; re-check next tick for re-hold.
		_ = s.st.SetScheduleGuard(ctx, row.TenantID, row.ConnectionID, row.ScheduleID, false, 0)
		return
	}
	next := scheduleNextRun(cur)
	if cur.Status == "active" {
		if next.After(now.Add(scheduleReleaseWindow)) {
			// Not due soon: (re-)hold. Covers legacy adoption and
			// recurring schedules after an occurrence fired.
			if err := t.backend.Pause(ctx, t.backendDeviceID, row.ScheduleID); err == nil {
				_ = s.st.SetScheduleGuard(ctx, row.TenantID, row.ConnectionID, row.ScheduleID, false, next.Unix())
			}
		}
		// Due/overdue active: released by the guard, or legacy due
		// now. Re-check the decision: a definitive denial cancels
		// best-effort before the worker claims it (narrows the
		// residual release race; the worker may still win).
		if s.guardDecision(ctx, row, t) == guardDeny {
			if err := t.backend.Cancel(ctx, t.backendDeviceID, row.ScheduleID); err == nil {
				_ = s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID)
				s.broadcastSchedule(t, row.DeviceID, "cancel", row.ChatJID)
				log.Printf("[schedules] execution guard cancelled due-active %s (creator grant revoked or tenant expired)", row.ScheduleID)
			}
		}
		return
	}
	if cur.Status != "paused" {
		return
	}
	// Guard-held. Release only at the fire moment.
	due := !next.After(now)
	if cur.Recurrence != "once" && next.After(now) && !next.After(now.Add(scheduleReleaseWindow)) {
		due = true // recurring: release just before the slot
	}
	if !due {
		if row.NextRunAt != next.Unix() {
			_ = s.st.SetScheduleGuard(ctx, row.TenantID, row.ConnectionID, row.ScheduleID, false, next.Unix())
		}
		return
	}
	switch s.guardDecision(ctx, row, t) {
	case guardDeny:
		if err := t.backend.Cancel(ctx, t.backendDeviceID, row.ScheduleID); err == nil {
			_ = s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID)
			s.broadcastSchedule(t, row.DeviceID, "cancel", row.ChatJID)
			log.Printf("[schedules] execution guard cancelled %s (creator grant revoked or tenant expired)", row.ScheduleID)
		}
		// Cancel failed: stays held-paused, retried next tick.
	case guardAllow:
		if err := t.backend.Resume(ctx, t.backendDeviceID, row.ScheduleID); err == nil {
			_ = s.st.SetScheduleGuard(ctx, row.TenantID, row.ConnectionID, row.ScheduleID, false, 0)
		}
	case guardRetry:
		// Unprovable right now: stay held.
	}
}

type guardVerdict int

const (
	guardRetry guardVerdict = iota
	guardAllow
	guardDeny
)

// guardDecision re-checks, at release time, tenant expiry and the
// creator's CURRENT device grant. Definitive denial (expired,
// creator deleted/inactive/other-tenant, grant does not cover the
// resolved pair, grant unreadable) denies; transient lookup errors
// retry with the schedule still held.
func (s *ScheduleService) guardDecision(ctx context.Context, row store.ScheduleOwnershipRow, t *scheduleTarget) guardVerdict {
	if err := checkTenantNotExpired(ctx, s.st, row.TenantID); err != nil {
		var expErr *TenantExpiredError
		if errors.As(err, &expErr) {
			return guardDeny
		}
		return guardRetry
	}
	creator, err := s.st.GetUserByID(ctx, row.CreatedByUserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return guardDeny
		}
		return guardRetry
	}
	if !creator.IsActive {
		return guardDeny
	}
	if creator.TenantID != nil && *creator.TenantID != row.TenantID {
		return guardDeny
	}
	su, err := s.st.SessionUserForUser(ctx, creator)
	if err != nil {
		return guardDeny // F-5: unreadable grant is not empty grant
	}
	if !deviceGrantAllows(su, t.target.ConnectionID, t.target.StorageID) {
		return guardDeny
	}
	return guardAllow
}

func scheduleNextRun(cur *domainSend.Schedule) time.Time {
	if cur.NextRunAt != nil {
		return *cur.NextRunAt
	}
	return cur.ScheduledAt
}

// holdCreatedSchedule pauses a just-created schedule into the guard
// and stamps its due index. Failure is the caller's rollback signal:
// an unheld schedule must never be left armed.
func (s *ScheduleService) holdCreatedSchedule(ctx context.Context, t *scheduleTarget, ownerTenant, scheduleID string, resp domainSend.GenericResponse, fallbackAt string) error {
	if err := t.backend.Pause(ctx, t.backendDeviceID, scheduleID); err != nil {
		return err
	}
	var unix int64
	for _, cand := range []string{resp.NextRunAt, resp.ScheduledAt, fallbackAt} {
		if at, err := time.Parse(time.RFC3339, cand); err == nil {
			unix = at.Unix()
			break
		}
	}
	return s.st.SetScheduleGuard(ctx, ownerTenant, t.connectionID, scheduleID, false, unix)
}
