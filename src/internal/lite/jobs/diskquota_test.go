package jobs_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/mediastore"
	"github.com/stretchr/testify/require"
)

// PR23 (spec D22/R-S2): periodic reconciliation prunes inventory rows for
// files no longer on disk (so deleting a file lowers computed usage) and
// logs over-quota tenants. It never deletes media itself.
func TestDiskQuotaReconcilePrunesMissingFilesOnly(t *testing.T) {
	st, ids := openDedupStore(t, "Reconcile Co")
	ctx := context.Background()
	tenantID := ids[0]
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.jpg")
	gone := filepath.Join(dir, "gone.jpg")
	require.NoError(t, os.WriteFile(keep, make([]byte, 40), 0o600))
	require.NoError(t, os.WriteFile(gone, make([]byte, 60), 0o600))
	require.NoError(t, st.RecordTenantMedia(ctx, tenantID, keep, 40))
	require.NoError(t, st.RecordTenantMedia(ctx, tenantID, gone, 60))

	used, err := st.TenantDiskUsage(ctx, tenantID)
	require.NoError(t, err)
	require.Equal(t, int64(100), used)

	// Deleting the file (any delete path: prune script, manual rm, …)
	// lowers usage at the next reconciliation — no decrement wiring.
	require.NoError(t, os.Remove(gone))
	job := jobs.NewDiskQuotaJob(st)
	pruned := job.Reconcile(ctx)
	require.Equal(t, 1, pruned)

	used, err = st.TenantDiskUsage(ctx, tenantID)
	require.NoError(t, err)
	require.Equal(t, int64(40), used)

	// The surviving file is untouched: reconciliation never auto-deletes.
	_, err = os.Stat(keep)
	require.NoError(t, err)

	// Idempotent: a second pass prunes nothing.
	require.Zero(t, job.Reconcile(ctx))
}

func TestDiskQuotaReconcileReportsOverQuotaWithoutDeleting(t *testing.T) {
	st, ids := openDedupStore(t, "Over Co")
	ctx := context.Background()
	tenantID := ids[0]
	// Give the tenant a 10-byte disk quota while it holds 50 recorded bytes.
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "tiny", DiskQuotaBytes: 10})
	require.NoError(t, err)
	tenant, err := st.GetTenant(ctx, tenantID)
	require.NoError(t, err)
	tenant.PlanID = plan.ID
	require.NoError(t, st.UpdateTenant(ctx, tenant))

	dir := t.TempDir()
	path := filepath.Join(dir, "big.mp4")
	require.NoError(t, os.WriteFile(path, make([]byte, 50), 0o600))
	require.NoError(t, st.RecordTenantMedia(ctx, tenantID, path, 50))

	job := jobs.NewDiskQuotaJob(st)
	require.Zero(t, job.Reconcile(ctx), "over-quota alone prunes nothing")

	// Still counted, still on disk: enforcement is skip-new-downloads +
	// log, never automatic deletion of existing media (R-S3).
	used, err := st.TenantDiskUsage(ctx, tenantID)
	require.NoError(t, err)
	require.Equal(t, int64(50), used)
	_, err = os.Stat(path)
	require.NoError(t, err)
}

// Instinct #218 blocker: with S3 media storage, bucket files are
// not on local disk — reconcile must never prune their inventory
// records.
func TestDiskQuotaReconcileNeverPrunesWithRemoteStorage(t *testing.T) {
	st, ids := openDedupStore(t, "S3 Co")
	ctx := context.Background()
	tenantID := ids[0]
	bucketPath := filepath.Join(t.TempDir(), "in-bucket.jpg") // never created locally
	require.NoError(t, st.RecordTenantMedia(ctx, tenantID, bucketPath, 60))

	mediastore.Remote = &mediastore.S3{}
	defer func() { mediastore.Remote = nil }()

	job := jobs.NewDiskQuotaJob(st)
	require.Zero(t, job.Reconcile(ctx))
	used, err := st.TenantDiskUsage(ctx, tenantID)
	require.NoError(t, err)
	require.Equal(t, int64(60), used, "bucket inventory record must survive reconcile")
}
