package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR23 (spec D22/R-S1–R-S5): real per-tenant disk quota. plans.disk_quota_bytes
// caps inbound downloaded media recorded in tenant_media_inventory;
// storage_quota_bytes (outbound) is untouched. 0 = unlimited.

func mustDiskTenant(t *testing.T, st *store.Store, name, deviceID string, diskQuota int64) *store.Tenant {
	t.Helper()
	ctx := context.Background()
	plan, err := service.NewPlanService(st).CreatePlan(ctx, &store.Plan{
		Name: "disk-" + name, DiskQuotaBytes: diskQuota, DurationDays: 365,
	})
	require.NoError(t, err)
	require.Equal(t, diskQuota, plan.DiskQuotaBytes)
	tenant, _, err := service.NewTenantService(st).CreateTenantWithAdmin(
		ctx, name, plan.ID, nil, "admin-"+name, "pw", name)
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, deviceID, tenant.ID, ""))
	return tenant
}

func TestDiskQuotaGuardSkipsOverQuotaAndIsolatesTenants(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	a := mustDiskTenant(t, st, "a-co", "628111@s.whatsapp.net", 100)
	b := mustDiskTenant(t, st, "b-co", "628222@s.whatsapp.net", 100)

	// Tenant A already holds 90 recorded bytes; a 50-byte download would
	// exceed its 100-byte disk quota and must be skipped.
	require.NoError(t, tenants.RecordMediaDownload(ctx, "628111@s.whatsapp.net", "/media/a.jpg", 90))
	used, err := st.TenantDiskUsage(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, int64(90), used)

	err = tenants.GuardMediaDownload(ctx, "628111@s.whatsapp.net", 50)
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, "disk", qErr.Resource)
	require.Equal(t, int64(100), qErr.Limit)

	// Exactly at the limit is allowed; one byte over is not.
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628111@s.whatsapp.net", 10))
	require.Error(t, tenants.GuardMediaDownload(ctx, "628111@s.whatsapp.net", 11))

	// Cross-tenant isolation: B is unaffected by A's usage, and A's
	// inventory is invisible in B's usage.
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628222@s.whatsapp.net", 50))
	usedB, err := st.TenantDiskUsage(ctx, b.ID)
	require.NoError(t, err)
	require.Zero(t, usedB)
}

func TestDiskQuotaZeroUnlimitedAndGrandfatheredFilesUncounted(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	tenant := mustDiskTenant(t, st, "zero-co", "628333@s.whatsapp.net", 0)

	// A pre-existing (grandfathered) file on disk with no inventory row
	// is never counted (R-S5: inventory starts empty, no backfill scan).
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "old.jpg"), make([]byte, 1<<20), 0o600))
	used, err := st.TenantDiskUsage(ctx, tenant.ID)
	require.NoError(t, err)
	require.Zero(t, used)

	// 0 = unlimited even after recording far more than any real quota.
	require.NoError(t, tenants.RecordMediaDownload(ctx, "628333@s.whatsapp.net", "/media/big.mp4", 1<<40))
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628333@s.whatsapp.net", 1<<40))
	require.NoError(t, tenants.CheckDiskQuota(ctx, tenant.ID, 1<<40))
}

func TestDiskQuotaUnknownDeviceAllowedAndUnrecorded(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	// A device with no tenant mapping (standalone GOWA use) is never
	// blocked and never recorded: tenant_id is NOT NULL, so unattributed
	// media cannot enter any tenant's inventory.
	require.NoError(t, tenants.GuardMediaDownload(ctx, "629999@s.whatsapp.net", 1<<30))
	require.NoError(t, tenants.RecordMediaDownload(ctx, "629999@s.whatsapp.net", "/media/x.jpg", 10))
	require.NoError(t, tenants.GuardMediaDownload(ctx, "", 1<<30))
}

func TestDiskQuotaPlanUpdateRoundTrips(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	plans := service.NewPlanService(st)
	plan, err := plans.CreatePlan(ctx, &store.Plan{Name: "roundtrip", StorageQuotaBytes: 7})
	require.NoError(t, err)
	require.Zero(t, plan.DiskQuotaBytes, "new plans default to unlimited disk")

	updated, err := plans.UpdatePlan(ctx, plan.ID, &store.Plan{
		Name: "roundtrip", StorageQuotaBytes: 7, DiskQuotaBytes: 12345,
	})
	require.NoError(t, err)
	require.Equal(t, int64(12345), updated.DiskQuotaBytes)
	require.Equal(t, int64(7), updated.StorageQuotaBytes, "storage quota meaning unchanged")

	got, err := plans.GetPlan(ctx, plan.ID)
	require.NoError(t, err)
	require.Equal(t, int64(12345), got.DiskQuotaBytes)

	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "neg", DiskQuotaBytes: -1})
	require.Error(t, err)
}

// F-17: media-guard fail-open on a store error is counted, not
// just logged.
func TestMediaGuardFailOpenCounted(t *testing.T) {
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	require.Equal(t, int64(0), tenants.MediaGuardFailOpenCount())
	require.NoError(t, st.Close())
	// Closed store: tenant lookup errors, guard fails open + counts.
	require.NoError(t, tenants.GuardMediaDownload(context.Background(), "628111@s.whatsapp.net", 10))
	require.Equal(t, int64(1), tenants.MediaGuardFailOpenCount())
}
