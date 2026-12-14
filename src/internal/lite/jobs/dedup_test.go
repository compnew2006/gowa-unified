package jobs_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR14 (dedup): SHA-256 sweep over GOWA's media directory, ported from
// Lite server/services/media-dedup.ts. Tests run against real temp dirs
// and a real temp Lite store — no mocks.

// openDedupStore opens a fresh Lite DB (migration 012 creates
// media_dedup) and creates one tenant per name given.
func openDedupStore(t *testing.T, names ...string) (*store.Store, []string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	ids := make([]string, 0, len(names))
	for _, name := range names {
		tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: name})
		require.NoError(t, err)
		ids = append(ids, tenant.ID)
	}
	return st, ids
}

// writeMediaFile writes content and backdates its mtime by age, so the
// sweep sees it as settled (files modified < 60s ago are skipped).
func writeMediaFile(t *testing.T, dir, name string, content []byte, age time.Duration) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, content, 0o644))
	mtime := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(path, mtime, mtime))
	return path
}

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Stat(a)
	require.NoError(t, err)
	fb, err := os.Stat(b)
	require.NoError(t, err)
	return os.SameFile(fa, fb)
}

// TestDedupLinksDuplicates: two files with identical bytes link to one
// inode; the freed bytes are counted; the content survives on both
// paths.
func TestDedupLinksDuplicates(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	dir := t.TempDir()
	content := []byte("the same bytes, twice")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)
	require.False(t, sameFile(t, a, b))

	job := jobs.NewDedupJob(st, ids[0], dir)
	result := job.Sweep(context.Background())

	require.Equal(t, 2, result.Hashed)
	require.Equal(t, 1, result.Linked)
	require.Equal(t, int64(len(content)), result.BytesFreed)
	require.True(t, sameFile(t, a, b), "duplicates must share one inode after the sweep")
	require.Equal(t, content, readFile(t, a))
	require.Equal(t, content, readFile(t, b))

	// A second sweep links nothing more (already linked is not
	// counted again).
	again := job.Sweep(context.Background())
	require.Equal(t, 0, again.Linked)
	require.Equal(t, int64(0), again.BytesFreed)
	require.True(t, sameFile(t, a, b))
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// TestDedupKeepsLastCopy: a file with no duplicate is never touched —
// same inode, same bytes — and nothing is counted as freed.
func TestDedupKeepsLastCopy(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	dir := t.TempDir()
	content := []byte("the only copy")
	only := writeMediaFile(t, dir, "only.bin", content, 2*time.Minute)
	before, err := os.Stat(only)
	require.NoError(t, err)

	job := jobs.NewDedupJob(st, ids[0], dir)
	result := job.Sweep(context.Background())

	require.Equal(t, 0, result.Linked)
	require.Equal(t, int64(0), result.BytesFreed)
	after, err := os.Stat(only)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "the last copy must keep its inode")
	require.Equal(t, content, readFile(t, only))
}

// TestDedupSkipsRecentFiles: a file modified < 60s ago is left alone
// (it may still be written) and counted as skipped, never hashed.
func TestDedupSkipsRecentFiles(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	dir := t.TempDir()
	content := []byte("still arriving")
	recent := writeMediaFile(t, dir, "recent.bin", content, 30*time.Second)
	settled := writeMediaFile(t, dir, "settled.bin", content, 2*time.Minute)
	require.False(t, sameFile(t, recent, settled))

	job := jobs.NewDedupJob(st, ids[0], dir)
	result := job.Sweep(context.Background())

	require.Equal(t, 1, result.SkippedRecent)
	require.Equal(t, 1, result.Hashed)
	require.Equal(t, 0, result.Linked, "a duplicate whose copy is still being written waits for the next sweep")
	require.False(t, sameFile(t, recent, settled))
}

// TestDedupDryRunLinksNothing: dry-run reports what would link and
// would free, but links nothing and frees nothing.
func TestDedupDryRunLinksNothing(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	dir := t.TempDir()
	content := []byte("dry run bytes")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)

	job := jobs.NewDedupJob(st, ids[0], dir, jobs.WithDedupDryRun(true))
	result := job.Sweep(context.Background())

	require.Equal(t, 0, result.Linked)
	require.Equal(t, int64(0), result.BytesFreed)
	require.Equal(t, 1, result.WouldLink)
	require.Equal(t, int64(len(content)), result.WouldFree)
	require.False(t, sameFile(t, a, b), "dry-run must not link anything")
}

// TestDedupPromotesCanonicalAfterPrune: when the canonical copy is
// deleted, the next sweep promotes the oldest surviving copy to
// canonical instead of leaving the group without one.
func TestDedupPromotesCanonicalAfterPrune(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	ctx := context.Background()
	dir := t.TempDir()
	content := []byte("pruned canonical")
	a := writeMediaFile(t, dir, "a.bin", content, 3*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)

	job := jobs.NewDedupJob(st, ids[0], dir)
	require.Equal(t, 1, job.Sweep(ctx).Linked)
	require.True(t, sameFile(t, a, b))

	// The prune script deletes the canonical path; the bytes survive
	// on the other link.
	require.NoError(t, os.Remove(a))
	require.Equal(t, content, readFile(t, b))

	result := job.Sweep(ctx)
	require.Equal(t, 0, result.Linked)
	require.Equal(t, content, readFile(t, b))

	rows, err := st.FindDedupFilesByHash(ctx, ids[0], sha256Hex(content))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, b, rows[0].Path)
	require.True(t, rows[0].IsCanonical, "the surviving copy must be promoted to canonical")
}

// TestDedupCrossTenant: identical bytes owned by two tenants are NEVER
// linked together. The mechanism is by construction: each job is bound
// to one tenant and one directory, and every index read/write carries
// that tenant — so a job can only ever link files inside its own dir
// under its own tenant_id. Two jobs over two dirs sharing one store
// prove it: each tenant's own duplicates link, nothing crosses.
func TestDedupCrossTenant(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant A", "Tenant B")
	ctx := context.Background()
	content := []byte("identical bytes, two owners")
	dirA := t.TempDir()
	dirB := t.TempDir()
	a1 := writeMediaFile(t, dirA, "a1.bin", content, 2*time.Minute)
	a2 := writeMediaFile(t, dirA, "a2.bin", content, 2*time.Minute)
	b1 := writeMediaFile(t, dirB, "b1.bin", content, 2*time.Minute)
	b2 := writeMediaFile(t, dirB, "b2.bin", content, 2*time.Minute)

	jobA := jobs.NewDedupJob(st, ids[0], dirA)
	jobB := jobs.NewDedupJob(st, ids[1], dirB)
	require.Equal(t, 1, jobA.Sweep(ctx).Linked)
	require.Equal(t, 1, jobB.Sweep(ctx).Linked)

	// Each tenant's own duplicates linked…
	require.True(t, sameFile(t, a1, a2))
	require.True(t, sameFile(t, b1, b2))
	// …but no file of A shares an inode with any file of B.
	for _, a := range []string{a1, a2} {
		for _, b := range []string{b1, b2} {
			require.False(t, sameFile(t, a, b), "cross-tenant files must never share an inode")
		}
	}
	require.Equal(t, content, readFile(t, a1))
	require.Equal(t, content, readFile(t, b1))

	// …and the shared index keeps the tenants apart: each tenant's
	// hash lookup returns only its own paths.
	hash := sha256Hex(content)
	rowsA, err := st.FindDedupFilesByHash(ctx, ids[0], hash)
	require.NoError(t, err)
	require.Len(t, rowsA, 2)
	for _, row := range rowsA {
		require.Equal(t, ids[0], row.TenantID)
		require.Contains(t, row.Path, dirA)
	}
	rowsB, err := st.FindDedupFilesByHash(ctx, ids[1], hash)
	require.NoError(t, err)
	require.Len(t, rowsB, 2)
	for _, row := range rowsB {
		require.Equal(t, ids[1], row.TenantID)
		require.Contains(t, row.Path, dirB)
	}
}

// TestDedupMissingDirSkipsCleanly: a missing media directory never
// crashes the sweep — it is counted as an error and the job carries on.
func TestDedupMissingDirSkipsCleanly(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	job := jobs.NewDedupJob(st, ids[0], filepath.Join(t.TempDir(), "no-such-dir"))
	result := job.Sweep(context.Background())
	require.GreaterOrEqual(t, result.Errors, 1)
	require.Equal(t, 0, result.Linked)
}

// TestDedupConcurrentSweepsDoNotRace: two sweeps racing each other
// link the duplicate exactly once between them (overlap guard) and
// leave both paths readable with the same bytes.
func TestDedupConcurrentSweepsDoNotRace(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	dir := t.TempDir()
	content := []byte("raced bytes")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)

	job := jobs.NewDedupJob(st, ids[0], dir)
	results := make([]jobs.DedupSweepResult, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = job.Sweep(context.Background())
		}(i)
	}
	wg.Wait()

	require.Equal(t, 1, results[0].Linked+results[1].Linked, "the duplicate must be linked exactly once across both sweeps")
	require.True(t, sameFile(t, a, b))
	require.Equal(t, content, readFile(t, a))
	require.Equal(t, content, readFile(t, b))
}

// TestDedupStartSkipsWhenNotSoleTenant: the production entry point
// (Start) re-validates the wiring precondition on every tick — the
// store must hold exactly one tenant, and it must be this job's
// tenant. With two tenants the job never sweeps: a second tenant
// created at runtime must never have its files indexed under the
// first tenant.
func TestDedupStartSkipsWhenNotSoleTenant(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant A", "Tenant B")
	dir := t.TempDir()
	content := []byte("must stay unlinked")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)

	job := jobs.NewDedupJob(st, ids[0], dir,
		jobs.WithDedupStartupDelay(5*time.Millisecond),
		jobs.WithDedupInterval(time.Hour))
	stop := job.Start(context.Background())
	defer stop()

	// The first tick fires ~5ms after Start. Wait well past it: if the
	// guard failed, the sweep would have linked the pair by now.
	time.Sleep(200 * time.Millisecond)
	require.False(t, sameFile(t, a, b), "with two tenants the timer must never sweep")

	// A direct Sweep proves the files WOULD link without the guard —
	// the test is not vacuous.
	require.Equal(t, 1, job.Sweep(context.Background()).Linked)
}

// TestDedupStartRunsFirstSweep: with a single tenant the timer fires
// the first sweep after the startup delay, and Stop disarms the timer
// (a duplicate arriving after Stop is never linked).
func TestDedupStartRunsFirstSweep(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	ctx := context.Background()
	dir := t.TempDir()
	content := []byte("timer bytes")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)

	job := jobs.NewDedupJob(st, ids[0], dir,
		jobs.WithDedupStartupDelay(5*time.Millisecond),
		jobs.WithDedupInterval(50*time.Millisecond))
	stop := job.Start(ctx)
	require.Eventually(t, func() bool { return sameFile(t, a, b) },
		2*time.Second, 10*time.Millisecond, "the first sweep must link the duplicate")
	stop()

	// A duplicate arriving after Stop must stay unlinked: the timer
	// is disarmed, not merely paused.
	c := writeMediaFile(t, dir, "c.bin", content, 2*time.Minute)
	time.Sleep(150 * time.Millisecond)
	require.False(t, sameFile(t, a, c), "no sweep may run after Stop")
}

// TestDedupSweepSkipsTempNames (L-09b blocker 2): retained dedup
// temp files (.dedup-preserve-* kept for manual recovery,
// .dedup-link-* crash orphans) must never enter the sweep index —
// indexing one could make it canonical for its hash or dedup the
// preserved bytes away. A temp row indexed by an older sweep is
// pruned from the index (file untouched) and canonical promotion
// still lets the real duplicates link.
func TestDedupSweepSkipsTempNames(t *testing.T) {
	ctx := context.Background()
	st, ids := openDedupStore(t, "Tenant")
	dir := t.TempDir()
	content := []byte("the same bytes, twice")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)
	preserve := writeMediaFile(t, dir, ".dedup-preserve-123-abcdef", content, 2*time.Minute)
	linkTmp := writeMediaFile(t, dir, ".dedup-link-123-abcdef", content, 2*time.Minute)

	// Legacy index row for the preserve file, canonical for the
	// hash, as a pre-fix sweep would have written it.
	pStat, err := os.Stat(preserve)
	require.NoError(t, err)
	require.NoError(t, st.UpsertDedupFile(ctx, ids[0], store.DedupFile{
		Path: preserve, SHA256: sha256Hex(content), SizeBytes: pStat.Size(),
		MtimeMs: pStat.ModTime().UnixMilli(), IsCanonical: true,
	}))

	job := jobs.NewDedupJob(st, ids[0], dir)
	result := job.Sweep(ctx)

	require.Equal(t, 2, result.Hashed, "only the real files are hashed")
	require.Equal(t, 1, result.Linked, "real duplicates still link")
	require.True(t, sameFile(t, a, b))
	for _, temp := range []string{preserve, linkTmp} {
		_, err := st.FindDedupFileByPath(ctx, ids[0], temp)
		require.True(t, errors.Is(err, store.ErrNotFound),
			"temp file %s must not be in the index, got err=%v", temp, err)
		require.Equal(t, content, readFile(t, temp), "temp file bytes untouched")
		require.False(t, sameFile(t, temp, a), "temp file must not be linked to the canonical")
	}
	rows, err := st.FindDedupFilesByHash(ctx, ids[0], sha256Hex(content))
	require.NoError(t, err)
	require.Len(t, rows, 2, "index holds only the real files")
}

// S9: a dynamic job started with zero tenants (fresh install) re-arms
// when the first tenant is created after boot — no restart needed —
// and pauses again when a second tenant appears.
func TestDedupDynamicReArmsWhenTenantCreated(t *testing.T) {
	st, _ := openDedupStore(t) // zero tenants at "boot"
	ctx := context.Background()
	dir := t.TempDir()
	content := []byte("dynamic bytes")
	a := writeMediaFile(t, dir, "a.bin", content, 2*time.Minute)
	b := writeMediaFile(t, dir, "b.bin", content, 2*time.Minute)

	job := jobs.NewDynamicDedupJob(st, dir,
		jobs.WithDedupStartupDelay(5*time.Millisecond),
		jobs.WithDedupInterval(20*time.Millisecond))
	stop := job.Start(ctx)
	defer stop()

	// Zero tenants: ticks skip, nothing links.
	time.Sleep(120 * time.Millisecond)
	require.False(t, sameFile(t, a, b), "no tenant yet: must not sweep")

	// First tenant created after boot: the job adopts it and sweeps.
	_, err := st.CreateTenant(ctx, &store.Tenant{Name: "First"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return sameFile(t, a, b) },
		2*time.Second, 10*time.Millisecond, "dynamic job must re-arm after tenant creation")

	// Second tenant: pauses again (new duplicate stays unlinked).
	_, err = st.CreateTenant(ctx, &store.Tenant{Name: "Second"})
	require.NoError(t, err)
	c := writeMediaFile(t, dir, "c.bin", content, 2*time.Minute)
	time.Sleep(150 * time.Millisecond)
	require.False(t, sameFile(t, a, c), "two tenants: dynamic job must pause")
}

// F-17: dedup pausing (second tenant) is an announced state, and
// PausedReason reports it instead of silence.
func TestDedupPausedReasonAnnounced(t *testing.T) {
	st, _ := openDedupStore(t, "one", "two")
	job := jobs.NewDynamicDedupJob(st, t.TempDir(),
		jobs.WithDedupInterval(10*time.Millisecond),
		jobs.WithDedupStartupDelay(time.Millisecond))
	stop := job.Start(context.Background())
	defer stop()
	require.Eventually(t, func() bool {
		return job.PausedReason() != ""
	}, 2*time.Second, 5*time.Millisecond)
	require.Contains(t, job.PausedReason(), "exactly one tenant")
}
