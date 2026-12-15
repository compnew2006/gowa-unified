package service_test

import (
	"context"
	"testing"
	"time"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Execution-time guard: created schedules are held paused in the
// backend (presented active), released only at due after re-checking
// creator grant + tenant expiry; denial cancels, never fires.
func TestScheduleExecutionGuard(t *testing.T) {
	env := newScheduleTestEnv(t, "guard")
	agent := env.addAgent(t, "guard-agent")
	agentSU := env.agentUser(t, agent.ID)
	ctx := context.Background()
	due := time.Now().UTC().Add(2 * time.Hour)

	created, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-guard", "", futureInput("628123456789", "guarded"), nil)
	require.NoError(t, err)
	cur, err := env.backend.Get(env.ctx, "dev-guard", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "paused", cur.Status, "held by execution guard")
	list, err := env.svc.ListDeviceSchedules(env.ctx, agentSU, "dev-guard", "", domainSend.ScheduleFilter{Status: "active"})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	require.Equal(t, "active", list.Data[0].Status, "held reads active")
	list, err = env.svc.ListDeviceSchedules(env.ctx, agentSU, "dev-guard", "", domainSend.ScheduleFilter{Status: "paused"})
	require.NoError(t, err)
	require.Empty(t, list.Data, "held is not user-paused")

	// Guard pass before due: still held.
	env.svc.RunScheduleGuardOnce(ctx, time.Now().UTC())
	cur, _ = env.backend.Get(env.ctx, "dev-guard", created.ScheduleID)
	require.Equal(t, "paused", cur.Status)

	// Revoke grant, then due: guard cancels instead of releasing.
	require.NoError(t, env.st.SetUserDeviceAccess(ctx, env.tenant.ID, agent.ID,
		[]store.DeviceAccessPair{{DeviceID: "9999999999@s.whatsapp.net"}}))
	env.svc.RunScheduleGuardOnce(ctx, due.Add(time.Minute))
	cur, _ = env.backend.Get(env.ctx, "dev-guard", created.ScheduleID)
	require.Equal(t, "cancelled", cur.Status, "revoked at fire time: cancelled, not fired")
	_, err = env.st.GetScheduleOwnership(ctx, env.tenant.ID, "", created.ScheduleID, "dev-guard")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Granted creator at due: released (active) for the worker.
	require.NoError(t, env.st.SetUserDeviceAccess(ctx, env.tenant.ID, agent.ID, nil))
	created2, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-guard", "", futureInput("628123456789", "release me"), nil)
	require.NoError(t, err)
	env.svc.RunScheduleGuardOnce(ctx, due.Add(time.Minute))
	cur, _ = env.backend.Get(env.ctx, "dev-guard", created2.ScheduleID)
	require.Equal(t, "active", cur.Status, "granted at due: released")

	// User pause is never auto-released, even past due.
	created3, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-guard", "", futureInput("628123456789", "user paused"), nil)
	require.NoError(t, err)
	require.NoError(t, env.svc.ScheduleAction(env.ctx, agentSU, "dev-guard", "", created3.ScheduleID, "pause"))
	env.svc.RunScheduleGuardOnce(ctx, due.Add(2*time.Hour))
	cur, _ = env.backend.Get(env.ctx, "dev-guard", created3.ScheduleID)
	require.Equal(t, "paused", cur.Status, "user pause survives guard")
	list, err = env.svc.ListDeviceSchedules(env.ctx, agentSU, "dev-guard", "", domainSend.ScheduleFilter{Status: "paused"})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	require.Equal(t, created3.ScheduleID, list.Data[0].ID)

	// User resume re-arms through the guard (due already passed in
	// guard time, but backend next_run is future: stays held until
	// the guard releases at due).
	require.NoError(t, env.svc.ScheduleAction(env.ctx, agentSU, "dev-guard", "", created3.ScheduleID, "resume"))
	env.svc.RunScheduleGuardOnce(ctx, due.Add(2*time.Hour))
	cur, _ = env.backend.Get(env.ctx, "dev-guard", created3.ScheduleID)
	require.Equal(t, "active", cur.Status, "resumed + due + granted: released")
}

// Expired tenant at due: guard cancels.
func TestScheduleExecutionGuardTenantExpiry(t *testing.T) {
	env := newScheduleTestEnv(t, "gexp")
	user := env.adminUser()
	created, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-gexp", "", futureInput("628123456789", "expire me"), nil)
	require.NoError(t, err)
	past := time.Now().UTC().Add(-time.Hour)
	_, err = env.st.ExecForTest(context.Background(),
		"UPDATE tenants SET expires_at = ? WHERE id = ?", past.Unix(), env.tenant.ID)
	require.NoError(t, err)
	env.svc.RunScheduleGuardOnce(context.Background(), time.Now().UTC().Add(3*time.Hour))
	cur, err := env.backend.Get(env.ctx, "dev-gexp", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cur.Status)
}

// Reschedule partial failure (batch3): cancel-old failure leaves the
// old schedule PAUSED (cannot duplicate-fire) and the new one held,
// with an explicit error naming both ids.
func TestRescheduleCancelFailureNoDuplicateFire(t *testing.T) {
	env := newScheduleTestEnv(t, "gresched")
	user := env.adminUser()
	created, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-gresched", "", futureInput("628123456789", "v1"), nil)
	require.NoError(t, err)
	env.backend.setErrors(context.DeadlineExceeded, nil)
	_, err = env.svc.RescheduleDeviceSchedule(env.ctx, user, "dev-gresched", "", created.ScheduleID,
		time.Now().UTC().Add(3*time.Hour).Format(time.RFC3339), "v2")
	require.Error(t, err)
	require.Contains(t, err.Error(), created.ScheduleID)
	env.backend.setErrors(nil, nil)
	old, err := env.backend.Get(env.ctx, "dev-gresched", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "paused", old.Status, "old paused: cannot duplicate-fire")
	// Exactly one other schedule exists and it is held-paused too;
	// ownership points at it.
	list, err := env.backend.List(env.ctx, "dev-gresched", domainSend.ScheduleFilter{Limit: 100})
	require.NoError(t, err)
	require.Len(t, list.Data, 2)
	for _, item := range list.Data {
		require.Equal(t, "paused", item.Status)
		if item.ID != created.ScheduleID {
			owner, oerr := env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", item.ID, "dev-gresched")
			require.NoError(t, oerr)
			require.Equal(t, env.admin.ID, owner.CreatedByUserID)
		}
	}
}

// Legacy (pre-018) rows default user_paused=1/next_run_at=0: a legacy
// ACTIVE schedule must be adopted by the guard (held), not skipped
// forever; a legacy PAUSED schedule stays user-paused.
func TestScheduleGuardLegacyAdoption(t *testing.T) {
	env := newScheduleTestEnv(t, "glegacy")
	user := env.adminUser()
	ctx := context.Background()

	created, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-glegacy", "", futureInput("628123456789", "legacy active"), nil)
	require.NoError(t, err)
	// Simulate pre-018 provenance + backend active (never held).
	_, err = env.st.ExecForTest(ctx, "UPDATE schedule_ownership SET user_paused = 1, next_run_at = 0 WHERE schedule_id = ?", created.ScheduleID)
	require.NoError(t, err)
	require.NoError(t, env.backend.Resume(env.ctx, "dev-glegacy", created.ScheduleID))
	// Reset provenance after resume: ticker may have classified the
	// paused row (-1) before resume; legacy-active state at guard
	// time is user_paused=1/next=0 with backend active.
	_, err = env.st.ExecForTest(ctx, "UPDATE schedule_ownership SET user_paused = 1, next_run_at = 0 WHERE schedule_id = ?", created.ScheduleID)
	require.NoError(t, err)

	// The background guard ticker races this setup; poll guard
	// passes until adoption settles.
	deadline := time.Now().Add(10 * time.Second)
	for {
		env.svc.RunScheduleGuardOnce(ctx, time.Now().UTC())
		cur, gerr := env.backend.Get(env.ctx, "dev-glegacy", created.ScheduleID)
		rows, rerr := env.st.ListAllScheduleOwnership(ctx)
		if gerr == nil && cur.Status == "paused" && rerr == nil && len(rows) == 1 && !rows[0].UserPaused && rows[0].NextRunAt > time.Now().Unix() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("legacy active not adopted: backend=%+v gerr=%v rows=%+v rerr=%v", cur, gerr, rows, rerr)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Legacy paused: stays paused + user-paused, never released.
	created2, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-glegacy", "", futureInput("628123456789", "legacy paused"), nil)
	require.NoError(t, err)
	_, err = env.st.ExecForTest(ctx, "UPDATE schedule_ownership SET user_paused = 1, next_run_at = 0 WHERE schedule_id = ?", created2.ScheduleID)
	require.NoError(t, err)
	env.svc.RunScheduleGuardOnce(ctx, time.Now().UTC().Add(3*time.Hour))
	cur, err := env.backend.Get(env.ctx, "dev-glegacy", created2.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "paused", cur.Status, "legacy paused never auto-fires")
	rows, err := env.st.ListAllScheduleOwnership(ctx)
	require.NoError(t, err)
	for _, row := range rows {
		if row.ScheduleID == created2.ScheduleID {
			require.True(t, row.UserPaused, "legacy paused row stays user-paused")
			require.Equal(t, int64(-1), row.NextRunAt, "legacy paused row classified")
		}
	}
}

// Recurring cycle: release at slot, worker fires + advances next
// run, guard re-holds, then grant revoked before next slot cancels.
func TestScheduleGuardRecurringCycle(t *testing.T) {
	env := newScheduleTestEnv(t, "grecur")
	agent := env.addAgent(t, "grecur-agent")
	agentSU := env.agentUser(t, agent.ID)
	ctx := context.Background()
	due := time.Now().UTC().Add(2 * time.Hour)
	input := futureInput("628123456789", "daily")
	input.Recurrence = "daily"
	input.OccurrenceLimit = 10
	created, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-grecur", "", input, nil)
	require.NoError(t, err)

	// At slot: released.
	env.svc.RunScheduleGuardOnce(ctx, due.Add(-time.Second))
	cur, err := env.backend.Get(env.ctx, "dev-grecur", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "active", cur.Status, "recurring released at slot")

	// Simulate worker fire: next run advances a day, stays active.
	next := due.Add(24 * time.Hour)
	env.backend.mu.Lock()
	env.backend.byDev["dev-grecur"][created.ScheduleID].NextRunAt = &next
	env.backend.mu.Unlock()

	// Guard re-holds between occurrences.
	env.svc.RunScheduleGuardOnce(ctx, due.Add(time.Minute))
	cur, _ = env.backend.Get(env.ctx, "dev-grecur", created.ScheduleID)
	require.Equal(t, "paused", cur.Status, "re-held between occurrences")

	// Grant revoked before next slot: cancelled, not released.
	require.NoError(t, env.st.SetUserDeviceAccess(ctx, env.tenant.ID, agent.ID,
		[]store.DeviceAccessPair{{DeviceID: "9999999999@s.whatsapp.net"}}))
	env.svc.RunScheduleGuardOnce(ctx, next.Add(-time.Second))
	cur, _ = env.backend.Get(env.ctx, "dev-grecur", created.ScheduleID)
	require.Equal(t, "cancelled", cur.Status, "revoked between cycles: cancelled at next slot")
}

// Reschedule pause-old failure (Instinct #201 retest): abort and
// roll back the replacement, leaving the old schedule intact —
// never cancel-old on an unverified pause.
func TestReschedulePauseOldFailureAborts(t *testing.T) {
	env := newScheduleTestEnv(t, "gpauseold")
	user := env.adminUser()
	created, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-gpauseold", "", futureInput("628123456789", "v1"), nil)
	require.NoError(t, err)
	// Old is guard-held paused; make it active so pause matters,
	// then inject pause failure for the old id only.
	require.NoError(t, env.backend.Resume(env.ctx, "dev-gpauseold", created.ScheduleID))
	env.backend.mu.Lock()
	env.backend.pauseErrFor = map[string]error{created.ScheduleID: context.DeadlineExceeded}
	env.backend.mu.Unlock()

	_, err = env.svc.RescheduleDeviceSchedule(env.ctx, user, "dev-gpauseold", "", created.ScheduleID,
		time.Now().UTC().Add(3*time.Hour).Format(time.RFC3339), "v2")
	require.Error(t, err)
	require.Contains(t, err.Error(), created.ScheduleID)

	old, err := env.backend.Get(env.ctx, "dev-gpauseold", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "active", old.Status, "old intact after abort")
	list, err := env.backend.List(env.ctx, "dev-gpauseold", domainSend.ScheduleFilter{Limit: 100})
	require.NoError(t, err)
	for _, item := range list.Data {
		if item.ID != created.ScheduleID {
			require.Equal(t, "cancelled", item.Status, "replacement rolled back")
		}
	}
	owner, err := env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, "dev-gpauseold")
	require.NoError(t, err)
	require.Equal(t, env.admin.ID, owner.CreatedByUserID, "ownership back on old")
}

// Ownership rollback failure (Instinct #211 caveat): cancel-new
// succeeds but ownership restore fails — response must be honest
// RESCHEDULE_ROLLBACK_FAILED, not "old intact".
func TestRescheduleOwnershipRollbackFailureHonest(t *testing.T) {
	env := newScheduleTestEnv(t, "gownrb")
	user := env.adminUser()
	created, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-gownrb", "", futureInput("628123456789", "v1"), nil)
	require.NoError(t, err)
	require.NoError(t, env.backend.Resume(env.ctx, "dev-gownrb", created.ScheduleID))
	env.backend.mu.Lock()
	env.backend.pauseErrFor = map[string]error{created.ScheduleID: context.DeadlineExceeded}
	env.backend.mu.Unlock()
	// Fault injection: ownership UPDATE back to old id aborts.
	_, err = env.st.ExecForTest(context.Background(),
		"CREATE TRIGGER fail_own_rb BEFORE UPDATE ON schedule_ownership WHEN NEW.schedule_id = '"+created.ScheduleID+"' BEGIN SELECT RAISE(ABORT, 'injected'); END")
	require.NoError(t, err)
	_, err = env.svc.RescheduleDeviceSchedule(env.ctx, user, "dev-gownrb", "", created.ScheduleID,
		time.Now().UTC().Add(3*time.Hour).Format(time.RFC3339), "v2")
	require.Error(t, err)
	require.Contains(t, err.Error(), "ownership")
}
