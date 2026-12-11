package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR14 (dedup): the media_dedup index is tenant-scoped (spec D15/R-T3).
// Every repo method below takes the tenant explicitly; a row is visible
// only under its own tenant, never under another's.

// TestDedupRepoTenantIsolation: the same path and the same hash under
// two tenants are two independent rows — no read, delete, or canonical
// flip in one tenant may touch the other's row.
func TestDedupRepoTenantIsolation(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)
	tenantB, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant B"})
	require.NoError(t, err)

	row := store.DedupFile{
		Path: "/media/shared.bin", SHA256: "aabbcc", SizeBytes: 10,
		MtimeMs: 1_700_000_000_000, IsCanonical: true,
	}
	require.NoError(t, st.UpsertDedupFile(ctx, tenantA.ID, row))
	require.NoError(t, st.UpsertDedupFile(ctx, tenantB.ID, row))

	// Same path, same hash — each tenant sees only its own row.
	byHashA, err := st.FindDedupFilesByHash(ctx, tenantA.ID, "aabbcc")
	require.NoError(t, err)
	require.Len(t, byHashA, 1)
	require.Equal(t, tenantA.ID, byHashA[0].TenantID)
	byHashB, err := st.FindDedupFilesByHash(ctx, tenantB.ID, "aabbcc")
	require.NoError(t, err)
	require.Len(t, byHashB, 1)
	require.Equal(t, tenantB.ID, byHashB[0].TenantID)

	// Canonical flip under A leaves B canonical.
	require.NoError(t, st.SetDedupCanonical(ctx, tenantA.ID, "/media/shared.bin", false))
	gotA, err := st.FindDedupFileByPath(ctx, tenantA.ID, "/media/shared.bin")
	require.NoError(t, err)
	require.False(t, gotA.IsCanonical)
	gotB, err := st.FindDedupFileByPath(ctx, tenantB.ID, "/media/shared.bin")
	require.NoError(t, err)
	require.True(t, gotB.IsCanonical)

	// Delete under A leaves B's row (and B's listing) untouched.
	require.NoError(t, st.DeleteDedupFileByPath(ctx, tenantA.ID, "/media/shared.bin"))
	_, err = st.FindDedupFileByPath(ctx, tenantA.ID, "/media/shared.bin")
	require.ErrorIs(t, err, store.ErrNotFound)
	gotB, err = st.FindDedupFileByPath(ctx, tenantB.ID, "/media/shared.bin")
	require.NoError(t, err)
	require.Equal(t, "/media/shared.bin", gotB.Path)
	allB, err := st.FindAllDedupFiles(ctx, tenantB.ID)
	require.NoError(t, err)
	require.Len(t, allB, 1)
	allA, err := st.FindAllDedupFiles(ctx, tenantA.ID)
	require.NoError(t, err)
	require.Empty(t, allA)

	// A missing path under an existing tenant is ErrNotFound, never a
	// leak of another tenant's row (spec D16/R-T4).
	_, err = st.FindDedupFileByPath(ctx, tenantA.ID, "/media/never.bin")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// TestDedupRepoUpsertKeepsFirstSeen: a re-upsert refreshes hash/size/
// mtime/canonical/updated_at but keeps the original first_seen_at
// (Lite media-dedup-repo.ts: ON CONFLICT keeps first_seen_at).
func TestDedupRepoUpsertKeepsFirstSeen(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant"})
	require.NoError(t, err)

	first := store.DedupFile{
		Path: "/media/a.bin", SHA256: "111111", SizeBytes: 4,
		MtimeMs: 1_700_000_000_000, IsCanonical: true,
	}
	require.NoError(t, st.UpsertDedupFile(ctx, tenant.ID, first))
	got, err := st.FindDedupFileByPath(ctx, tenant.ID, "/media/a.bin")
	require.NoError(t, err)
	firstSeen := got.FirstSeenAt
	require.False(t, firstSeen.IsZero())

	// Re-upsert under a new hash after the clock moved on: first seen
	// must not move, everything else must.
	time.Sleep(1100 * time.Millisecond)
	second := store.DedupFile{
		Path: "/media/a.bin", SHA256: "222222", SizeBytes: 5,
		MtimeMs: 1_700_000_001_000, IsCanonical: false,
	}
	require.NoError(t, st.UpsertDedupFile(ctx, tenant.ID, second))
	got, err = st.FindDedupFileByPath(ctx, tenant.ID, "/media/a.bin")
	require.NoError(t, err)
	require.True(t, got.FirstSeenAt.Equal(firstSeen), "first_seen_at must survive a re-upsert")
	require.Equal(t, "222222", got.SHA256)
	require.Equal(t, int64(5), got.SizeBytes)
	require.False(t, got.IsCanonical)
	require.True(t, got.UpdatedAt.After(firstSeen) || got.UpdatedAt.Equal(firstSeen))
}
