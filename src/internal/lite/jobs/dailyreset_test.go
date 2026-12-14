package jobs_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Daily-reset job fake-clock: due only at/after the local reset
// hour, once per local day, timezone respected, disabled skipped,
// broadcast tenant-scoped only when chats moved.

func TestDailyResetJobTick(t *testing.T) {
	st, ids := openDedupStore(t, "DR Job Co")
	ctx := context.Background()
	tenantID := ids[0]
	dev := "1111111111@s.whatsapp.net"
	riyadh, err := time.LoadLocation("Asia/Riyadh")
	require.NoError(t, err)

	// One agent + one open assigned 1:1 chat.
	user, err := st.CreateUser(ctx, &store.User{
		TenantID: &tenantID, Username: "dr-agent", DisplayName: "DR Agent",
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	seed := func(chatJID string) {
		_, err := st.ExecForTest(ctx, `
INSERT INTO chat_assignments (tenant_id, connection_id, device_id, chat_jid, status, assigned_user_id, updated_at)
VALUES (?, '', ?, ?, 'open', ?, 1700000000)`, tenantID, dev, chatJID, user.ID)
		require.NoError(t, err)
	}
	seed("3333333333@s.whatsapp.net")

	var broadcasts []string
	job := jobs.NewDailyResetJob(st, func(tid string, result *store.DailyResetResult) {
		require.Equal(t, "schedule", result.Trigger)
		broadcasts = append(broadcasts, tid)
	})

	// Disabled (no row): tick does nothing.
	now := time.Date(2026, 12, 14, 3, 0, 0, 0, riyadh)
	require.Empty(t, job.Tick(ctx, now))

	// Enable for 02:00 Asia/Riyadh, configured the day before so
	// the schedule adjustment does not consume today.
	_, err = st.UpdateDailyResetSettings(ctx, tenantID, "", dev, true, 2, "Asia/Riyadh",
		time.Date(2026, 12, 13, 1, 0, 0, 0, riyadh))
	require.NoError(t, err)

	// Before the local hour (01:30 Riyadh = 22:30Z previous day):
	// not due, even though UTC is already past midnight.
	require.Empty(t, job.Tick(ctx, time.Date(2026, 12, 14, 1, 30, 0, 0, riyadh)))
	a, err := st.GetChatAssignment(ctx, tenantID, "", dev, "3333333333@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, "open", a.Status)

	// At/after 02:00 Riyadh: due — chat pending, event written,
	// broadcast to the owning tenant.
	executed := job.Tick(ctx, now)
	require.Len(t, executed, 1)
	require.Equal(t, 1, executed[0].ResetCount)
	require.Equal(t, "2026-12-14", executed[0].RunDate)
	require.Equal(t, []string{tenantID}, broadcasts)
	a, err = st.GetChatAssignment(ctx, tenantID, "", dev, "3333333333@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, "pending", a.Status)
	require.Nil(t, a.AssignedUserID)
	events, err := st.ListLifecycleEvents(ctx, tenantID, "", dev, "3333333333@s.whatsapp.net", 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "released", events[0].EventType)
	require.Equal(t, "System", events[0].ActorName)
	require.Equal(t, "إعادة تعيين يومية تلقائية حسب الجدول", events[0].Note)

	// Once per local day: later ticks the same day do nothing,
	// even with a newly assigned chat.
	seed("4444444444@s.whatsapp.net")
	require.Empty(t, job.Tick(ctx, now.Add(2*time.Hour)))
	require.Len(t, broadcasts, 1)

	// Next local day at the hour: runs again.
	executed = job.Tick(ctx, time.Date(2026, 12, 15, 2, 5, 0, 0, riyadh))
	require.Len(t, executed, 1)
	require.Equal(t, 1, executed[0].ResetCount)
	require.Equal(t, "2026-12-15", executed[0].RunDate)
	require.Len(t, broadcasts, 2)

	// Disabled again: skipped entirely.
	_, err = st.UpdateDailyResetSettings(ctx, tenantID, "", dev, false, 2, "Asia/Riyadh", now)
	require.NoError(t, err)
	seed("5555555555@s.whatsapp.net")
	require.Empty(t, job.Tick(ctx, time.Date(2026, 12, 16, 3, 0, 0, 0, riyadh)))
	a, err = st.GetChatAssignment(ctx, tenantID, "", dev, "5555555555@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, "open", a.Status)
}

func TestDailyResetJobStartStop(t *testing.T) {
	st, _ := openDedupStore(t, "DR Start Co")
	job := jobs.NewDailyResetJob(st, nil,
		jobs.WithDailyResetStartupDelay(10*time.Millisecond),
		jobs.WithDailyResetInterval(10*time.Millisecond))
	stop := job.Start(context.Background())
	time.Sleep(50 * time.Millisecond)
	stop()
	stop() // idempotent
}

// F-9 full stop: an expired tenant's daily reset does not run —
// chats stay assigned, nothing broadcasts.
func TestDailyResetJobSkipsExpiredTenant(t *testing.T) {
	st, ids := openDedupStore(t, "DR Expired Co")
	ctx := context.Background()
	tenantID := ids[0]
	dev := "1111111111@s.whatsapp.net"
	riyadh, err := time.LoadLocation("Asia/Riyadh")
	require.NoError(t, err)

	user, err := st.CreateUser(ctx, &store.User{
		TenantID: &tenantID, Username: "dr-exp-agent", DisplayName: "DR Agent",
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx, `
INSERT INTO chat_assignments (tenant_id, connection_id, device_id, chat_jid, status, assigned_user_id, updated_at)
VALUES (?, '', ?, '3333333333@s.whatsapp.net', 'open', ?, 1700000000)`, tenantID, dev, user.ID)
	require.NoError(t, err)
	_, err = st.UpdateDailyResetSettings(ctx, tenantID, "", dev, true, 2, "Asia/Riyadh",
		time.Date(2026, 12, 13, 1, 0, 0, 0, riyadh))
	require.NoError(t, err)

	// Expire the tenant before the tick.
	tenant, err := st.GetTenant(ctx, tenantID)
	require.NoError(t, err)
	past := time.Date(2026, 12, 13, 12, 0, 0, 0, riyadh)
	tenant.ExpiresAt = &past
	require.NoError(t, st.UpdateTenant(ctx, tenant))

	var broadcasts []string
	job := jobs.NewDailyResetJob(st, func(tid string, result *store.DailyResetResult) {
		broadcasts = append(broadcasts, tid)
	})
	require.Empty(t, job.Tick(ctx, time.Date(2026, 12, 14, 3, 0, 0, 0, riyadh)))
	require.Empty(t, broadcasts)
	a, err := st.GetChatAssignment(ctx, tenantID, "", dev, "3333333333@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, "open", a.Status, "expired tenant: no reset")
}
