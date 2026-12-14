package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Daily-reset store: schedule-change last_run_date adjustment (Lite
// updateDailyResetSettings) + the scheduled-run guard.

func TestDailyResetScheduleChangeAdjustment(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "DR Co"})
	require.NoError(t, err)
	dev := "1111111111@s.whatsapp.net"
	cairo, err := time.LoadLocation("Africa/Cairo")
	require.NoError(t, err)

	// Enable at 10:00 local with reset hour 2 (already past today):
	// last_run_date = today, so it starts cleanly tomorrow.
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, cairo)
	saved, err := st.UpdateDailyResetSettings(ctx, tenant.ID, "", dev, true, 2, "Africa/Cairo", now)
	require.NoError(t, err)
	require.Equal(t, "2026-12-14", saved.LastRunDate)

	// Same schedule again (no change): last_run_date untouched even
	// though the hour is still past.
	saved, err = st.UpdateDailyResetSettings(ctx, tenant.ID, "", dev, true, 2, "Africa/Cairo", now.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, "2026-12-14", saved.LastRunDate)

	// Move the hour later the same day (10:00 now, hour 15): the
	// upcoming hour may run today → last_run_date cleared.
	saved, err = st.UpdateDailyResetSettings(ctx, tenant.ID, "", dev, true, 15, "Africa/Cairo", now)
	require.NoError(t, err)
	require.Equal(t, "", saved.LastRunDate)

	// Scheduled run at 15:00 executes and stamps the day; a second
	// scheduled run the same day is guard-blocked (nil result).
	runAt := time.Date(2026, 12, 14, 15, 0, 0, 0, cairo)
	result, err := st.ResetAssignedChatsForDevice(ctx, tenant.ID, "", dev,
		nil, "System", "schedule", runAt, "2026-12-14")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 0, result.ResetCount)
	require.Equal(t, "2026-12-14", result.RunDate)

	again, err := st.ResetAssignedChatsForDevice(ctx, tenant.ID, "", dev,
		nil, "System", "schedule", runAt.Add(time.Hour), "2026-12-14")
	require.NoError(t, err)
	require.Nil(t, again)

	saved, err = st.GetDailyResetSettings(ctx, tenant.ID, "", dev)
	require.NoError(t, err)
	require.Equal(t, "2026-12-14", saved.LastRunDate)
	require.NotNil(t, saved.LastRunAt)

	// Disabled row: scheduled run is guard-blocked.
	_, err = st.UpdateDailyResetSettings(ctx, tenant.ID, "", dev, false, 15, "Africa/Cairo", now)
	require.NoError(t, err)
	blocked, err := st.ResetAssignedChatsForDevice(ctx, tenant.ID, "", dev,
		nil, "System", "schedule", runAt.Add(24*time.Hour), "2026-12-15")
	require.NoError(t, err)
	require.Nil(t, blocked)

	// Cross-tenant read is ErrNotFound; defaults are the Lite shape.
	_, err = st.GetDailyResetSettings(ctx, "tenant-other", "", dev)
	require.ErrorIs(t, err, store.ErrNotFound)
	defaults := store.DefaultDailyResetSettings("", dev)
	require.False(t, defaults.Enabled)
	require.Equal(t, 2, defaults.ResetHour)
	require.Equal(t, "", defaults.Timezone)
	require.Nil(t, defaults.LastRunAt)
	require.Nil(t, defaults.UpdatedAt)
}

func TestDailyResetManualRunCreatesDisabledRow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "DR Manual Co"})
	require.NoError(t, err)
	dev := "1111111111@s.whatsapp.net"

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	result, err := st.ResetAssignedChatsForDevice(ctx, tenant.ID, "", dev,
		nil, "", "manual", now, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 0, result.ResetCount)
	require.Equal(t, []string{}, result.ChatJIDs)

	saved, err := st.GetDailyResetSettings(ctx, tenant.ID, "", dev)
	require.NoError(t, err)
	require.False(t, saved.Enabled)
	require.Equal(t, 2, saved.ResetHour)
	require.Equal(t, "", saved.LastRunDate)
	require.NotNil(t, saved.LastRunAt)
}

func TestResolveLocalDateHourAndTimezoneValidation(t *testing.T) {
	// 2026-12-14T23:30Z is already 2026-12-15 02:30 in Riyadh (+3)
	// and 2026-12-14 18:30 in New York (-5).
	now := time.Date(2026, 12, 14, 23, 30, 0, 0, time.UTC)
	dateKey, hour := store.ResolveLocalDateHour(now, "Asia/Riyadh")
	require.Equal(t, "2026-12-15", dateKey)
	require.Equal(t, 2, hour)
	dateKey, hour = store.ResolveLocalDateHour(now, "America/New_York")
	require.Equal(t, "2026-12-14", dateKey)
	require.Equal(t, 18, hour)
	// Invalid timezone falls back to server-local, never panics.
	_, _ = store.ResolveLocalDateHour(now, "Mars/Olympus")

	require.True(t, store.ValidIANATimezone(""))
	require.True(t, store.ValidIANATimezone("Africa/Cairo"))
	require.True(t, store.ValidIANATimezone("UTC"))
	require.False(t, store.ValidIANATimezone("Mars/Olympus"))
	require.False(t, store.ValidIANATimezone("Local"))
}
