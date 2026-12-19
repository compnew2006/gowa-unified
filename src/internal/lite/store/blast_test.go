package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Restricted-Blast store tests: migration 021 defaults, role
// seeding, atomic cap reservation under concurrency, claim/reclaim.

func TestBlastMigrationDefaultsClosedAndNoTenantKeys(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// A plan created without blast fields is closed (cap 0 =
	// forbidden, never unlimited).
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "default-closed"})
	require.NoError(t, err)
	got, err := st.GetPlan(ctx, plan.ID)
	require.NoError(t, err)
	require.False(t, got.BlastEnabled)
	require.Zero(t, got.BlastDailyCapPerDevice)
	require.Zero(t, got.BlastDailyCapTenant)
	require.Zero(t, got.BlastMaxRecipientsPerCampaign)

	// Blast keys: NO tenant role holds them (super-admin only).
	for slug, want := range map[string]bool{"admin": false, "manager": false, "agent": false} {
		role, err := st.GetRoleBySlug(ctx, slug)
		require.NoError(t, err)
		perms, err := st.GetRolePermissions(ctx, role.ID)
		require.NoError(t, err)
		for _, key := range []string{"blast:read", "blast:write", "blast:manage"} {
			require.Equal(t, want, contains(perms, key), "%s %s", slug, key)
		}
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestBlastReserveDailyCapConcurrentNeverExceeds(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Cap Co"})
	require.NoError(t, err)

	// 50 goroutines race for a device cap of 10 / tenant cap of 12:
	// exactly 10 reservations may succeed.
	const workers = 50
	results := make(chan bool, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := st.ReserveBlastDailyCap(ctx, tenant.ID, "dev-1", "2026-12-19", 10, 12)
			require.NoError(t, err)
			results <- ok
		}()
	}
	wg.Wait()
	close(results)
	reserved := 0
	for ok := range results {
		if ok {
			reserved++
		}
	}
	require.Equal(t, 10, reserved)
	rows, total, err := st.BlastUsageForDate(ctx, tenant.ID, "2026-12-19")
	require.NoError(t, err)
	require.Equal(t, 10, total)
	require.Len(t, rows, 1)
	require.Equal(t, 10, rows[0].ReservedCount)

	// Tenant cap binds across devices: 2 more on another device
	// (tenant cap 12), then nothing.
	for i := 0; i < 2; i++ {
		ok, err := st.ReserveBlastDailyCap(ctx, tenant.ID, "dev-2", "2026-12-19", 10, 12)
		require.NoError(t, err)
		require.True(t, ok)
	}
	ok, err := st.ReserveBlastDailyCap(ctx, tenant.ID, "dev-2", "2026-12-19", 10, 12)
	require.NoError(t, err)
	require.False(t, ok)
	// A new usage date opens a fresh cap.
	ok, err = st.ReserveBlastDailyCap(ctx, tenant.ID, "dev-1", "2026-12-20", 10, 12)
	require.NoError(t, err)
	require.True(t, ok)
}

func TestBlastClaimAndReclaimStale(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Claim Co"})
	require.NoError(t, err)
	admin, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "claim-super", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	next := now
	campaign := &store.BlastCampaign{
		TenantID: tenant.ID, DeviceID: "dev-1", Name: "C", Template: "Hi",
		Status: "running", IntervalSeconds: 60, NextSendAt: &next,
		CreatedBy: admin.ID, IdempotencyKey: "k1", TotalCount: 1,
	}
	recipient := &store.BlastRecipient{
		Phone: "966500000001", JID: "966500000001@s.whatsapp.net",
		VariablesJSON: "{}", OptInSource: "form", OptInAt: now, Status: "pending",
	}
	require.NoError(t, st.CreateBlastCampaign(ctx, admin.ID, campaign,
		[]*store.BlastRecipient{recipient}, nil, nil))

	claimed, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "test-worker", now)
	require.NoError(t, err)
	require.Equal(t, "sending", claimed.Status)
	require.Equal(t, 1, claimed.Attempts)
	// No second claim while sending.
	_, err = st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "test-worker", now)
	require.ErrorIs(t, err, store.ErrNotFound)
	// Fresh claims are not reclaimed; stale ones are.
	n, err := st.ReclaimStaleBlastSending(ctx, now.Add(-time.Minute))
	require.NoError(t, err)
	require.Zero(t, n)
	n, err = st.ReclaimStaleBlastSending(ctx, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	reclaimed, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "test-worker", now)
	require.NoError(t, err)
	require.Equal(t, claimed.ID, reclaimed.ID) // same recipient, same idempotency key
	require.Equal(t, 2, reclaimed.Attempts)
}
