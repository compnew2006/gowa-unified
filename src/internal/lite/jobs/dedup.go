package jobs

// Media dedup job (PR14, spec D9).
//
// Port of Lite server/services/media-dedup.ts (Gowa-Lite @ 0814ff8),
// reimplemented in Go against GOWA's media directory. Exact SHA-256
// only — no fuzzy/perceptual matching. A sweep hashes new/changed
// files, links duplicates to one canonical copy with a hardlink, and
// never deletes the last copy of any content. Files modified within
// the previous 60 seconds are skipped (still being written). The
// sweep runs every 15 minutes, first run 5 minutes after boot, and
// never blocks startup or request handling: a failed sweep logs
// loudly and retries next round.
//
// Tenancy (spec D15/R-T3, R-T4): a DedupJob is bound at construction
// to exactly one tenant and one directory. Every index read/write
// carries that tenant_id, and the sweep only links files inside its
// own directory — so two jobs over two directories can never link
// each other's files, by construction (see TestDedupCrossTenant).
// GOWA's media directory is one shared tree with no per-tenant
// split (no writer embeds a device or tenant in a media path — see
// the report), so the production wiring starts a dynamic job
// (NewDynamicDedupJob, S9) and every timer tick re-validates the
// sole-tenant precondition before sweeping: zero tenants at boot
// re-arms when the first tenant is created, and a second tenant
// created at runtime pauses the job instead of letting it index
// that tenant's files under the first tenant. Per-tenant media
// roots are deferred (see the report); the job already supports one
// job per (tenant, dir) when they exist.
//
// Quota: dedup frees disk bytes; it does NOT touch
// tenant_storage_usage, which counts bytes of media a tenant SENDS
// (service/send.go SendMedia), not bytes on disk. Lite has no such
// interaction either — none is invented here.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// DefaultDedupInterval is the sweep cadence (Lite-exact) and
// DefaultDedupStartupDelay is the first run after boot (Lite-exact).
const (
	DefaultDedupInterval     = 15 * time.Minute
	DefaultDedupStartupDelay = 5 * time.Minute
	dedupRecentWindow        = 60 * time.Second
	dedupTempRandomBytes     = 8
)

// DedupSweepResult is one sweep's counts (Lite's
// MediaDedupSweepResult, plus WouldLink/WouldFree so a dry-run's
// preview is observable). A dry-run reports zero Linked/BytesFreed
// — nothing actually happened — and the would-be counts in
// WouldLink/WouldFree.
type DedupSweepResult struct {
	Hashed        int
	Linked        int
	BytesFreed    int64
	SkippedRecent int
	Errors        int
	WouldLink     int
	WouldFree     int64
}

// DedupJob is one tenant's dedup sweeper over one directory.
type DedupJob struct {
	st *store.Store
	// tenantID is the bound tenant (NewDedupJob) or, for a dynamic
	// job, the sole tenant adopted on the last tick ("" until one
	// exists). Guarded by mu: ticks adopt, sweeps capture.
	tenantID     string
	dynamic      bool
	dir          string
	dryRun       bool
	interval     time.Duration
	startupDelay time.Duration

	mu         sync.Mutex
	running    bool // overlap guard: a concurrent sweep is a no-op
	// pausedReason is the current skip reason ("" = sweeping).
	// F-17: dedup stopping (e.g. a second tenant appears) must be
	// an announced state transition, not only a per-tick log line.
	pausedReason string
	timer      *time.Timer
	generation uint64 // invalidates a previous Start's reschedule chain
	// wg counts armed timer firings: Add(1) when a firing is armed,
	// Done when it finishes or when stopLocked disarms it before it
	// fires. Stop waits on it so shutdown never returns while a
	// tick is still mutating files (L-09; ingest/rating pattern).
	wg sync.WaitGroup
}

// DedupOption tunes a DedupJob. Only DryRun is normally set by
// tests; Interval/StartupDelay are timer knobs for tests too.
type DedupOption func(*DedupJob)

// WithDedupDryRun reports would-link/would-free counts but links
// nothing and frees nothing.
func WithDedupDryRun(dryRun bool) DedupOption {
	return func(j *DedupJob) { j.dryRun = dryRun }
}

// WithDedupInterval overrides the 15-minute sweep cadence.
func WithDedupInterval(d time.Duration) DedupOption {
	return func(j *DedupJob) { j.interval = d }
}

// WithDedupStartupDelay overrides the 5-minute first-run delay.
func WithDedupStartupDelay(d time.Duration) DedupOption {
	return func(j *DedupJob) { j.startupDelay = d }
}

// NewDedupJob builds the sweeper for one tenant over one directory.
// The directory is GOWA's media directory (config.PathMedia) in
// production; the caller resolves it (and the LITE_DEDUP_DIR /
// LITE_DEDUP_DRY_RUN env overrides) — the job takes explicit values
// so tests stay hermetic.
func NewDedupJob(st *store.Store, tenantID, dir string, opts ...DedupOption) *DedupJob {
	j := &DedupJob{
		st:           st,
		tenantID:     tenantID,
		dir:          dir,
		interval:     DefaultDedupInterval,
		startupDelay: DefaultDedupStartupDelay,
	}
	for _, opt := range opts {
		opt(j)
	}
	return j
}

// NewDynamicDedupJob builds a sweeper that is not bound to a tenant
// at construction (S9): every tick re-resolves the store's sole
// tenant and adopts it, so a job started at boot with zero tenants
// re-arms itself when the first tenant is created instead of staying
// disabled until restart. With two-plus tenants it skips, exactly
// like a bound job. If the sole tenant is later replaced, the next
// tick adopts the replacement (the same outcome a restart would
// produce).
func NewDynamicDedupJob(st *store.Store, dir string, opts ...DedupOption) *DedupJob {
	j := NewDedupJob(st, "", dir, opts...)
	j.dynamic = true
	return j
}

// Start arms the first sweep after the startup delay and then every
// interval, mirroring Lite's startMediaDedupProcessor (setTimeout
// first tick, setInterval ticks). It returns a stop function; Stop
// does the same. Calling Start again re-arms the timers (the old
// chain is invalidated first). Every tick re-validates the
// sole-tenant precondition and the directory before sweeping.
func (j *DedupJob) Start(ctx context.Context) func() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopLocked()
	j.generation++
	gen := j.generation
	j.wg.Add(1)
	j.timer = time.AfterFunc(j.startupDelay, func() { j.tickLoop(ctx, gen) })
	return j.Stop
}

// tickLoop runs one tick, then re-arms itself for the next interval
// — unless Stop (or a re-Start) invalidated this chain in the
// meantime. One self-rescheduling timer, no goroutine to leak.
func (j *DedupJob) tickLoop(ctx context.Context, gen uint64) {
	defer j.wg.Done()
	runJobTick("media-dedup", func() { j.tick(ctx) })
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.generation == gen && j.timer != nil {
		j.wg.Add(1)
		j.timer = time.AfterFunc(j.interval, func() { j.tickLoop(ctx, gen) })
	}
}

// Stop disarms the timers and waits for a tick already running to
// finish, so shutdown never returns while a sweep is still
// mutating files (L-09 — same drain contract as EventIngest.Stop
// and the rating ticker's stop). Safe to call repeatedly and
// before Start. Not safe to call from inside a tick (it would wait
// for itself) or concurrently with Start. A direct Sweep call is
// the caller's own goroutine and is not waited on.
func (j *DedupJob) Stop() {
	j.mu.Lock()
	j.stopLocked()
	j.mu.Unlock() // tickLoop/Sweep need mu; never wait holding it
	j.wg.Wait()
}

func (j *DedupJob) stopLocked() {
	j.generation++
	if j.timer != nil {
		if j.timer.Stop() {
			j.wg.Done() // disarmed before firing: balance its Add
		}
		j.timer = nil
	}
}

// tick is one timer firing: dir check, sole-tenant check, sweep.
// It never throws — a failure is logged and the next tick retries.
func (j *DedupJob) tick(ctx context.Context) {
	if dedupTestHook != nil {
		dedupTestHook("tick")
	}
	if _, err := os.Stat(j.dir); err != nil {
		j.setPaused("media dir missing")
		log.Printf("[media-dedup] dir missing, skipping")
		return
	}
	if !j.soleTenant(ctx) {
		return
	}
	j.setPaused("")
	j.Sweep(ctx)
}

// setPaused records the skip state and logs transitions loudly
// (F-17): PAUSED when dedup stops sweeping, RESUMED when it starts
// again. Steady-state ticks keep their existing per-tick log.
func (j *DedupJob) setPaused(reason string) {
	j.mu.Lock()
	prev := j.pausedReason
	j.pausedReason = reason
	j.mu.Unlock()
	switch {
	case reason != "" && prev == "":
		log.Printf("[media-dedup] PAUSED: %s — media dedup is not sweeping", reason)
	case reason == "" && prev != "":
		log.Printf("[media-dedup] RESUMED (was paused: %s)", prev)
	}
}

// PausedReason reports why dedup is not sweeping ("" = active).
func (j *DedupJob) PausedReason() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.pausedReason
}

// soleTenant is the wiring precondition, re-checked on every tick:
// the store must hold exactly one tenant and it must be this job's
// tenant. Otherwise the sweep is skipped (logged): a second tenant
// created at runtime must never have its files indexed under the
// first tenant. A dynamic job (S9) adopts the sole tenant instead of
// requiring a pre-bound one, so zero tenants at boot no longer
// disables dedup until restart.
func (j *DedupJob) soleTenant(ctx context.Context) bool {
	tenants, err := j.st.ListTenants(ctx)
	if err != nil {
		j.setPaused("tenant check failed")
		log.Printf("[media-dedup] tenant check failed: %v", err)
		return false
	}
	if len(tenants) != 1 {
		j.setPaused(fmt.Sprintf("dedup runs only with exactly one tenant (found %d)", len(tenants)))
		log.Printf("[media-dedup] skipping sweep: dedup runs only with exactly one tenant (found %d)", len(tenants))
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.dynamic {
		if j.tenantID != tenants[0].ID {
			log.Printf("[media-dedup] adopting sole tenant %s", tenants[0].ID)
			j.tenantID = tenants[0].ID
		}
		return true
	}
	if tenants[0].ID != j.tenantID {
		// Already under j.mu: set the state directly (setPaused
		// would deadlock re-locking).
		if j.pausedReason == "" {
			log.Printf("[media-dedup] PAUSED: sole tenant is not this job's tenant — media dedup is not sweeping")
		}
		j.pausedReason = "sole tenant is not this job's tenant"
		log.Printf("[media-dedup] skipping sweep: dedup runs only with exactly one tenant (found %d)", len(tenants))
		return false
	}
	return true
}

// Sweep runs one sweep for the job's tenant over the job's dir. It
// never returns an error: per-file failures are counted, logged, and
// the sweep continues. While a sweep is running, a concurrent call
// is a no-op (overlap guard, Lite's sweepRunning).
func (j *DedupJob) Sweep(ctx context.Context) DedupSweepResult {
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		return DedupSweepResult{}
	}
	j.running = true
	tenantID := j.tenantID
	j.mu.Unlock()
	defer func() {
		j.mu.Lock()
		j.running = false
		j.mu.Unlock()
	}()
	if tenantID == "" {
		// Dynamic job before its first adopting tick: nothing to
		// index under yet — never sweep under an empty tenant.
		return DedupSweepResult{}
	}
	return j.sweep(ctx, tenantID)
}

type indexedFile struct {
	path      string
	sha256    string
	sizeBytes int64
}

func (j *DedupJob) sweep(ctx context.Context, tenantID string) DedupSweepResult {
	nowMs := time.Now().UnixMilli()
	result := DedupSweepResult{}
	indexed := []indexedFile{}

	// Walk: every regular file under the dir, lexical order (WalkDir
	// already walks in lexical order). Symlinks are not regular
	// files and are skipped, like Lite's entry.isFile() filter.
	// Dedup's own temp names are skipped too: a retained
	// .dedup-preserve-* (mutated bytes kept for manual recovery) or
	// .dedup-link-* (crash orphan) must never enter the index —
	// indexing one could make it canonical for its hash and link
	// real files to a temp name, or dedup the preserved bytes away.
	var files []string
	err := filepath.WalkDir(j.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if isDedupTempName(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		result.Errors++
		log.Printf("[media-dedup] sweep failed: cannot read %s: %v", j.dir, err)
		return result
	}

	// Pass 1 — index: hash new/changed files; skip re-hashing when
	// the indexed row's mtime and size still match the file on disk.
	for _, filePath := range files {
		stat, err := os.Stat(filePath)
		if err != nil {
			result.Errors++
			log.Printf("[media-dedup] %s: %v", filePath, err)
			continue
		}
		if nowMs-stat.ModTime().UnixMilli() < dedupRecentWindow.Milliseconds() {
			result.SkippedRecent++
			continue
		}
		existing, err := j.st.FindDedupFileByPath(ctx, tenantID, filePath)
		if err != nil && err != store.ErrNotFound {
			result.Errors++
			log.Printf("[media-dedup] %s: %v", filePath, err)
			continue
		}
		if existing != nil && existing.MtimeMs == stat.ModTime().UnixMilli() && existing.SizeBytes == stat.Size() {
			indexed = append(indexed, indexedFile{path: filePath, sha256: existing.SHA256, sizeBytes: existing.SizeBytes})
			continue
		}
		sha256sum, err := hashFile(filePath)
		if err != nil {
			result.Errors++
			log.Printf("[media-dedup] %s: %v", filePath, err)
			continue
		}
		result.Hashed++
		siblings, err := j.st.FindDedupFilesByHash(ctx, tenantID, sha256sum)
		if err != nil {
			result.Errors++
			log.Printf("[media-dedup] %s: %v", filePath, err)
			continue
		}
		wasCanonical := existing != nil && existing.SHA256 == sha256sum && existing.IsCanonical
		hasCanonical := false
		for _, row := range siblings {
			if row.Path != filePath && row.IsCanonical {
				hasCanonical = true
				break
			}
		}
		if err := j.st.UpsertDedupFile(ctx, tenantID, store.DedupFile{
			Path: filePath, SHA256: sha256sum, SizeBytes: stat.Size(),
			MtimeMs: stat.ModTime().UnixMilli(), IsCanonical: wasCanonical || !hasCanonical,
		}); err != nil {
			result.Errors++
			log.Printf("[media-dedup] %s: %v", filePath, err)
			continue
		}
		indexed = append(indexed, indexedFile{path: filePath, sha256: sha256sum, sizeBytes: stat.Size()})
	}

	// Pass 2 — prune: drop every row whose file no longer exists,
	// whether or not its hash appeared in this walk. When the pruned
	// row was canonical, promote the oldest surviving copy.
	allRows, err := j.st.FindAllDedupFiles(ctx, tenantID)
	if err != nil {
		result.Errors++
		log.Printf("[media-dedup] prune: cannot list indexed files: %v", err)
		allRows = nil
	}
	rowsByHash := map[string][]*store.DedupFile{}
	for _, row := range allRows {
		rowsByHash[row.SHA256] = append(rowsByHash[row.SHA256], row)
	}
	for sha256sum, rows := range rowsByHash {
		prunedCanonical := false
		var survivors []*store.DedupFile
		for _, row := range rows {
			// A temp name indexed by an older sweep (before the walk
			// exclusion) is pruned from the index like a missing
			// file — the file itself is left untouched for manual
			// recovery, and a pruned canonical promotes a survivor.
			if _, err := os.Stat(row.Path); err == nil && !isDedupTempName(filepath.Base(row.Path)) {
				survivors = append(survivors, row)
				continue
			}
			if err := j.st.DeleteDedupFileByPath(ctx, tenantID, row.Path); err != nil {
				result.Errors++
				log.Printf("[media-dedup] prune %s: %v", sha256sum, err)
				continue
			}
			if row.IsCanonical {
				prunedCanonical = true
			}
		}
		if prunedCanonical && len(survivors) > 0 {
			oldest := oldestFirst(survivors)
			if !oldest.IsCanonical {
				if err := j.st.SetDedupCanonical(ctx, tenantID, oldest.Path, true); err != nil {
					result.Errors++
					log.Printf("[media-dedup] prune %s: %v", sha256sum, err)
				}
			}
		}
	}

	// Pass 3 — link: within each group of files indexed this sweep,
	// link every copy to the canonical one. A group whose canonical
	// was not indexed this sweep (still being written) waits for the
	// next sweep.
	groups := map[string][]indexedFile{}
	for _, file := range indexed {
		groups[file.sha256] = append(groups[file.sha256], file)
	}
	for sha256sum, group := range groups {
		canonical, err := j.ensureCanonicalForHash(ctx, tenantID, sha256sum)
		if err != nil {
			result.Errors++
			log.Printf("[media-dedup] link group %s: %v", sha256sum, err)
			continue
		}
		if canonical == nil || len(group) < 2 {
			continue
		}
		inGroup := false
		for _, file := range group {
			if file.path == canonical.Path {
				inGroup = true
				break
			}
		}
		if !inGroup {
			continue
		}
		canonicalStat, err := os.Stat(canonical.Path)
		if err != nil {
			result.Errors++
			log.Printf("[media-dedup] link group %s: %v", sha256sum, err)
			continue
		}
		for _, file := range group {
			if file.path == canonical.Path {
				continue
			}
			dupStat, err := os.Stat(file.path)
			if err != nil {
				result.Errors++
				log.Printf("[media-dedup] %s: %v", file.path, err)
				continue
			}
			if os.SameFile(dupStat, canonicalStat) {
				continue // already linked: do not count it again
			}
			if j.dryRun {
				result.WouldLink++
				result.WouldFree += file.sizeBytes
				continue
			}
			linked, reason := linkDuplicateToCanonical(file.path, canonical.Path)
			if linked {
				result.Linked++
				result.BytesFreed += file.sizeBytes
			} else {
				result.Errors++
				log.Printf("[media-dedup] could not link %s -> %s: %s", file.path, canonical.Path, reason)
			}
		}
	}

	if j.dryRun {
		log.Printf("[media-dedup] dry-run: would link %d, would free %d bytes (hashed=%d skippedRecent=%d errors=%d)",
			result.WouldLink, result.WouldFree, result.Hashed, result.SkippedRecent, result.Errors)
	} else {
		log.Printf("[media-dedup] hashed=%d linked=%d freed=%d skippedRecent=%d errors=%d",
			result.Hashed, result.Linked, result.BytesFreed, result.SkippedRecent, result.Errors)
	}
	return result
}

// ensureCanonicalForHash repairs the one-canonical-per-hash
// invariant: it returns the canonical row, or nil when the hash has
// no rows left. Runs for every indexed group, including singletons:
// when a file's content changes under the same path, its row moves
// to the new hash and the old hash's surviving copy is left
// non-canonical — without this the invariant breaks until another
// copy of the old hash arrives.
func (j *DedupJob) ensureCanonicalForHash(ctx context.Context, tenantID, sha256sum string) (*store.DedupFile, error) {
	rows, err := j.st.FindDedupFilesByHash(ctx, tenantID, sha256sum)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	var canonical *store.DedupFile
	for _, row := range rows {
		if row.IsCanonical {
			canonical = row
			break
		}
	}
	if canonical == nil {
		canonical = oldestFirst(rows)
		if err := j.st.SetDedupCanonical(ctx, tenantID, canonical.Path, true); err != nil {
			return nil, err
		}
		canonical.IsCanonical = true
	}
	for _, row := range rows {
		if row.Path != canonical.Path && row.IsCanonical {
			if err := j.st.SetDedupCanonical(ctx, tenantID, row.Path, false); err != nil {
				return nil, err
			}
		}
	}
	return canonical, nil
}

// oldestFirst returns the row seen first (then the lexically first
// path on ties — first_seen_at has one-second resolution, so ties
// are common within a sweep).
func oldestFirst(rows []*store.DedupFile) *store.DedupFile {
	sorted := append([]*store.DedupFile(nil), rows...)
	sort.Slice(sorted, func(i, k int) bool {
		if !sorted[i].FirstSeenAt.Equal(sorted[k].FirstSeenAt) {
			return sorted[i].FirstSeenAt.Before(sorted[k].FirstSeenAt)
		}
		return sorted[i].Path < sorted[k].Path
	})
	return sorted[0]
}

// hashFile streams a file through SHA-256 (Lite's hashFile).
func hashFile(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// isDedupTempName reports whether a base name is one of dedup's own
// temp link names (.dedup-preserve-* / .dedup-link-*). Such files
// are never indexed or linked by a sweep (see the walk in sweep).
func isDedupTempName(name string) bool {
	return strings.HasPrefix(name, ".dedup-preserve-") ||
		strings.HasPrefix(name, ".dedup-link-")
}

// linkDuplicateToCanonical replaces the duplicate with a hardlink to
// the canonical copy (Lite's function, same name). Crash-safe order
// (L-09): the canonical's bytes are verified (size + SHA-256) first,
// then the hardlink is created under a temp name in the duplicate's
// directory, both sides are re-verified (see below), and only then
// is it renamed over the duplicate — an atomic same-directory
// replace. The duplicate path therefore
// exists at every instant and always holds either its original bytes
// or the verified canonical bytes; a crash before the rename leaves
// the duplicate untouched plus harmless extra link names (never a
// missing path with the bytes orphaned under a backup name, as the
// old rename-away-then-link order did). Every failure before the
// rename — link EXDEV across filesystems, canonical deleted
// concurrently, hash mismatch — leaves the duplicate untouched; the
// temp links are removed. It never deletes the last copy of any
// content: the duplicate's inode is unlinked only by the rename-over,
// after a verified hardlink to the canonical inode already exists,
// and that temp link keeps the canonical bytes alive even if the
// canonical path is deleted concurrently.
//
// Concurrent-write guard (L-09 item 2): identity (SameFile) alone
// does not prove the duplicate still holds the verified bytes — a
// writer mutating it in place keeps the inode, and a deleted file's
// inode number can be reused by a new file at the same path. So a
// preserve hardlink first pins the verified duplicate inode under a
// temp name (its number cannot be reused while pinned, and its
// bytes survive the rename-over), and the duplicate is re-verified
// — inode + size + mtime (nanosecond precision) + SHA-256, stat
// before and after the hash — immediately before the rename. Any
// change aborts with the new content intact. The guard is symmetric
// on the canonical side: the temp link (the canonical inode) gets
// the same bracketed re-verification as the LAST check before the
// rename — a stat-only check there would let a same-size in-place
// canonical mutation with mtime restored install unverified bytes
// on the duplicate. (The duplicate check runs first because the
// duplicate side also has the post-rename check below; the
// canonical side does not, so its hash sits closest to the rename.)
// After the rename the preserved inode is re-verified the same
// way: an in-place mutation that landed between the final check
// and the rename is detected there and the mutated file is renamed
// back to its path instead of being lost. Residual races,
// unavoidable with pathname operations (POSIX has no
// compare-and-swap rename): a writer that replaces the duplicate
// path (unlink+create) or opens it for writing after the final
// pre-rename check — i.e. writes the canonical inode once the link
// is installed — mutates the canonical in place after the final
// temp-hash→rename gap, or writes through a pre-opened fd after
// the post-rename check, can still lose or corrupt bytes; likewise
// on the restore path, a third party replacing the duplicate path
// in the stat→rename gap after the SameFile check would have its
// file overwritten by the restore rename. Those windows are the
// final stat/hash→rename gaps; the sweep's 60-second recent-file
// skip keeps actively-written media out of dedup in practice.
func linkDuplicateToCanonical(duplicatePath, canonicalPath string) (linked bool, reason string) {
	canonicalStat, err := os.Stat(canonicalPath)
	if err != nil {
		return false, fmt.Sprintf("canonical not found: %v", err)
	}
	duplicateStat, err := os.Stat(duplicatePath)
	if err != nil {
		return false, fmt.Sprintf("duplicate not found: %v", err)
	}
	if os.SameFile(canonicalStat, duplicateStat) {
		return true, ""
	}
	if canonicalStat.Size() != duplicateStat.Size() {
		return false, "size mismatch"
	}
	expectedHash, err := hashFile(duplicatePath)
	if err != nil {
		return false, fmt.Sprintf("cannot hash duplicate: %v", err)
	}
	// Verify the canonical's content BEFORE unlinking anything: size
	// alone does not prove the bytes match.
	canonicalHash, err := hashFile(canonicalPath)
	if err != nil {
		return false, fmt.Sprintf("cannot hash canonical: %v", err)
	}
	if canonicalHash != expectedHash {
		return false, "hash mismatch"
	}
	// Temp-link cleanup is best-effort (a retained temp is skipped
	// by later sweeps), but a failed Remove is logged, not silent:
	// it is the only signal that temp names are accumulating.
	removeTemp := func(path string) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("[media-dedup] could not remove temp link %s: %v", path, err)
		}
	}
	// Pin the verified duplicate inode under a preserve name before
	// anything can replace it (see the guard note above).
	preservePath := filepath.Join(filepath.Dir(duplicatePath),
		fmt.Sprintf(".dedup-preserve-%d-%s", os.Getpid(), randomHex(dedupTempRandomBytes)))
	if err := dedupLink(duplicatePath, preservePath); err != nil {
		return false, fmt.Sprintf("preserve link failed: %v", err)
	}
	tempPath := filepath.Join(filepath.Dir(duplicatePath),
		fmt.Sprintf(".dedup-link-%d-%s", os.Getpid(), randomHex(dedupTempRandomBytes)))
	if err := dedupLink(canonicalPath, tempPath); err != nil {
		removeTemp(preservePath)
		return false, fmt.Sprintf("link failed: %v", err)
	}
	cleanupTemps := func() {
		removeTemp(tempPath)
		removeTemp(preservePath)
	}
	if dedupTestHook != nil {
		dedupTestHook("link-before-final-guard")
	}
	// Final guards, immediately before the rename. The duplicate
	// must still be exactly the verified file — same inode, size,
	// mtime and bytes; a writer that replaced or mutated it
	// meanwhile keeps its new content and dedup retries next sweep.
	if !duplicateUnchanged(duplicatePath, duplicateStat, expectedHash) {
		cleanupTemps()
		return false, "duplicate changed before replace"
	}
	// Symmetric canonical guard, last before the rename: the temp
	// link IS the canonical inode, so the same bracketed
	// inode+size+mtime+SHA-256 check on tempPath proves the bytes
	// about to be installed are still the verified ones. This is
	// the old post-link re-hash moved to the final position (no
	// extra hash): a stat-only check here missed a same-size
	// in-place canonical mutation with mtime restored landing
	// after the post-link hash. Never copy bytes over the link:
	// writing through tempPath would corrupt the canonical.
	if !duplicateUnchanged(tempPath, canonicalStat, expectedHash) {
		cleanupTemps()
		log.Printf("[media-dedup] canonical changed before replace for %s -> %s: removed the temp link; duplicate untouched.",
			duplicatePath, canonicalPath)
		return false, "canonical changed before replace"
	}
	if err := dedupRename(tempPath, duplicatePath); err != nil {
		cleanupTemps()
		return false, fmt.Sprintf("cannot replace duplicate: %v", err)
	}
	// The rename-over is done; the preserved inode is the only name
	// left for the duplicate's original bytes. If it changed under
	// us (in-place mutation between the final check and the
	// rename), those new bytes must go back to the duplicate path —
	// never be dropped with the preserve link.
	if duplicateUnchanged(preservePath, duplicateStat, expectedHash) {
		if err := os.Remove(preservePath); err != nil {
			log.Printf("[media-dedup] linked %s -> %s but could not remove preserve link %s: %v",
				duplicatePath, canonicalPath, preservePath, err)
		}
		return true, ""
	}
	// Restore only over our own installed link: if a third party
	// already replaced the duplicate path, overwriting it would
	// lose their file instead. The mutated bytes stay preserved
	// under preservePath for manual recovery either way. Residual:
	// a third-party replacement landing in the stat→rename gap
	// below (after the SameFile check) would still be overwritten
	// by the restore rename — no compare-and-swap rename exists
	// to close it (see the guard note above).
	if stat, err := os.Stat(duplicatePath); err == nil && os.SameFile(stat, canonicalStat) {
		if err := dedupRename(preservePath, duplicatePath); err != nil {
			log.Printf("[media-dedup] duplicate %s changed during dedup and restore failed: %v; new content preserved at %s",
				duplicatePath, err, preservePath)
			return false, "duplicate changed during replace; restore failed, content preserved at " + preservePath
		}
		return false, "duplicate changed during replace; new content restored"
	}
	log.Printf("[media-dedup] duplicate %s changed during dedup and its path was replaced meanwhile; new content preserved at %s",
		duplicatePath, preservePath)
	return false, "duplicate changed during replace; content preserved at " + preservePath
}

// duplicateUnchanged reports whether the file at path is still
// exactly the verified duplicate: same inode as baseline, same
// size, same mtime, and bytes still hashing to expectedHash. The
// stat brackets the hash so a mutation during hashing is caught by
// the second stat even if the torn read happened to match. The
// hash is the decisive check — it catches same-size in-place
// mutation even when mtime was restored or the filesystem's
// timestamp granularity hides the write.
func duplicateUnchanged(path string, baseline os.FileInfo, expectedHash string) bool {
	matches := func() bool {
		stat, err := os.Stat(path)
		return err == nil &&
			os.SameFile(stat, baseline) &&
			stat.Size() == baseline.Size() &&
			stat.ModTime().Equal(baseline.ModTime())
	}
	if !matches() {
		return false
	}
	hash, err := hashFile(path)
	if err != nil || hash != expectedHash {
		return false
	}
	return matches()
}

// dedupTestHook, when set by tests, runs at named points inside
// the job (backupTestHook precedent): "tick" at a timer firing,
// "link-before-final-guard" after both temp links exist and before
// the final pre-rename re-verification. Nil in production.
var dedupTestHook func(stage string)

// dedupLink and dedupRename are seams for fault-injection tests
// (L-09): tests replace them to fail a step of
// linkDuplicateToCanonical deterministically. Production always
// uses os.Link/os.Rename.
var (
	dedupLink   = os.Link
	dedupRename = os.Rename
)

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing is fatal in practice; fall back to a
		// time-based suffix rather than failing the link — the name
		// only needs to be unique within the directory.
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
