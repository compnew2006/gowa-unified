# Task 14 report — PR14: dedup job

- **Branch:** `feat/lite-pr14-dedup` (worktree `~/workspace/gowa-unified-pr14`)
- **Base:** `main @ 960634b`
- **Commit:** `b00203a` — "PR14: dedup job (Lite parity)", 14 files, +1277/−10
- **Status:** DONE, not pushed, no PR created (coordinator handles push/PR/merge after review)
- **Lite oracle:** Gowa-Lite @ `0814ff8`

## 1. What was built

### Job — `src/internal/lite/jobs/dedup.go`

`DedupJob`: SHA-256 sweep over GOWA's media directory, ported from Lite's
`server/services/media-dedup.ts` (reimplemented in Go — no Lite backend
code copied). Exact signatures:

```go
const DefaultDedupInterval = 15 * time.Minute
const DefaultDedupStartupDelay = 5 * time.Minute

type DedupSweepResult struct {
    Hashed        int
    Linked        int
    BytesFreed    int64
    SkippedRecent int
    Errors        int
    WouldLink     int   // dry-run only
    WouldFree     int64 // dry-run only
}

type DedupJob struct { /* st *store.Store, tenantID, dir string, dryRun bool, interval, startupDelay time.Duration */ }
type DedupOption func(*DedupJob)

func NewDedupJob(st *store.Store, tenantID, dir string, opts ...DedupOption) *DedupJob
func WithDedupDryRun(dryRun bool) DedupOption
func WithDedupInterval(d time.Duration) DedupOption
func WithDedupStartupDelay(d time.Duration) DedupOption
func (j *DedupJob) Start(ctx context.Context) func() // arms first sweep after the startup delay, then every interval; returns stop
func (j *DedupJob) Stop()                            // disarms the timers; safe to call repeatedly and before Start
func (j *DedupJob) Sweep(ctx context.Context) DedupSweepResult // one sweep; never returns an error
```

Sweep shape (Lite's three passes, same order): (1) index — hash
new/changed files, skip re-hashing when the row's mtime+size still match,
skip files modified < 60s; (2) prune — drop rows whose file is gone,
promote the oldest surviving copy when the canonical was pruned; (3) link —
within each hash group indexed this sweep, link every copy to the canonical
(the group waits for the next sweep when its canonical was not indexed this
round, e.g. still being written). `ensureCanonicalForHash` repairs the
one-canonical-per-hash invariant for every group, including singletons.
The overlap guard is a mutex-guarded `running` bool: a concurrent `Sweep`
is a no-op returning an empty result. `Start` uses one self-rescheduling
`time.AfterFunc` plus a generation counter (a re-`Start` or `Stop` in
mid-tick invalidates the old chain) — no goroutine to leak on `Stop`.

`linkDuplicateToCanonical` (unexported, same name as Lite's) verifies
size + SHA-256 of both copies before touching anything, re-hashes the
duplicate immediately before unlinking, renames the duplicate to a
same-directory backup (`.dedup-bak-<pid>-<16 hex>`) before linking, and
re-hashes the linked path afterwards — on any failure the backup is
restored. A failed link leaves the file untouched.

### Store — `src/internal/lite/store/dedup.go`

Tenant-scoped repo over `media_dedup` (Lite's
`server/db/media-dedup-repo.ts` + `tenant_id`):

```go
type DedupFile struct {
    TenantID    string
    Path        string
    SHA256      string
    SizeBytes   int64
    MtimeMs     int64
    IsCanonical bool
    FirstSeenAt time.Time // set on insert, kept on upsert
    UpdatedAt   time.Time
}

func (s *Store) UpsertDedupFile(ctx context.Context, tenantID string, f DedupFile) error
func (s *Store) FindDedupFileByPath(ctx context.Context, tenantID, path string) (*DedupFile, error) // ErrNotFound, incl. another tenant's row
func (s *Store) FindDedupFilesByHash(ctx context.Context, tenantID, sha256 string) ([]*DedupFile, error)
func (s *Store) FindAllDedupFiles(ctx context.Context, tenantID string) ([]*DedupFile, error)
func (s *Store) DeleteDedupFileByPath(ctx context.Context, tenantID, path string) error
func (s *Store) SetDedupCanonical(ctx context.Context, tenantID, path string, canonical bool) error
```

### Wiring — `src/cmd/rest.go` only (see §6)

## 2. Migration 012 contents

`src/internal/lite/store/migrations.go`, version 12, name `012_dedup`.
One table, Lite's `media_dedup` shape (`server/db/schema.ts:663-672`)
plus `tenant_id`:

```sql
CREATE TABLE IF NOT EXISTS media_dedup (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  size_bytes INTEGER NOT NULL,
  mtime_ms INTEGER NOT NULL,
  is_canonical INTEGER NOT NULL DEFAULT 0,
  first_seen_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, path)
);
CREATE INDEX IF NOT EXISTS idx_media_dedup_tenant_sha256
  ON media_dedup(tenant_id, sha256);
```

Deliberate deviation from Lite's DDL: the PRIMARY KEY is
`(tenant_id, path)`, not `path` alone — Lite is single-tenant, so its
path PK is enough there; here two tenants' rows must coexist for the same
path, and every lookup is tenant-scoped (spec D16/R-T4). The sha256 index
carries `tenant_id` for the same reason. Timestamps are INTEGER unix
seconds (Go convention); `mtime_ms` keeps Lite's millisecond value
(the sweep compares it to the file's mtime in ms). `first_seen_at` is set
on insert and kept on upsert (Lite's `ON CONFLICT` rule). The inventory
comment block atop `migrations.go` now records "Created by migration 012"
for `media_dedup`; no earlier PR's tables were touched.

## 3. Verified media-directory path + how it resolves

**The sweep covers `statics/media`** — `config.PathMedia`
(`src/config/settings.go:53`; `PathQrCode = "statics/qrcode"` and
`PathSendItems = "statics/senditems"` at :51–52 are NOT swept).
The path is relative to the **process working directory**: `cmd/root.go:823`
creates it with the other runtime dirs at boot, and the repo AGENTS.md
states "Runtime paths are relative to the process directory" (direct runs
use `src/statics`; Docker mounts the root-level directories into `/app`).
Under the lite run dir the same relative resolution applies — the smoke
run (§7) ran with cwd = its temp run dir and `LITE_DEDUP_DIR` pointing at
a temp media dir, never at real media.

Verified from the code that writes media into `statics/media` (no guessing):

| Writer | Path shape | Citation |
| --- | --- | --- |
| Incoming media download | flat `<unix>-<uuid>-<displayname>` directly in `statics/media` | `src/pkg/utils/whatsapp.go:1088` `ExtractMedia`, `:1271` `MediaPath` format; called with `config.PathMedia` from `src/infrastructure/whatsapp/event_message.go:480,498,517,536,554,573,637,644,651` |
| Message re-download | `statics/media/<phone>/<date>/` | `src/usecase/message.go:793-794` |
| Newsletters | `statics/media/<newsletterDir>/<date>/` | `src/usecase/newsletter.go:303` |

Writers that do **not** land in `statics/media` — outside the sweep's tree
(corrected in fix round 1/5; the original report wrongly placed scheduled
sends in `statics/media` and missed the incoming-image writer entirely):

| Writer | Path shape | Citation |
| --- | --- | --- |
| Scheduled sends | `storages/scheduled/<jobID>/` (transient — deleted after dispatch) | `src/usecase/schedule.go:193` `filepath.Join(s.mediaRoot, "scheduled", jobID)`; `mediaRoot` is `config.PathStorages` (`"storages"`, `src/config/settings.go:54`), passed at the only production construction site `src/cmd/root.go:860`. Cleanup: `cleanupAssets` (`schedule.go:665-667`, `os.RemoveAll`), called at `:288, :310, :495, :581, :606, :645`; orphan dirs GC'd by `garbageCollectAssets` (`:404`); create-failure cleanup at `:87`. The `src/internal/lite/jobs/scheduler.go:23` comment cited originally only repeats this construction — it is not a writer. |
| Incoming images (live event path) | flat `<unix>-<uuid>-<displayname>` directly in `storages/` — **durable, no cleanup** | `src/infrastructure/whatsapp/event_message_handler.go:142` `handleImageMessage`, `:150` `extract(ctx, client, config.PathStorages, img)`; called from `handleMessage` (`:55`), invoked by the live event handler on every `*events.Message` (`src/infrastructure/whatsapp/event_handler.go:60`). Gated only by `shouldIgnoreImageDownload` (`:125-137`): `WhatsappAutoDownloadMedia` (default `true`, `src/config/settings.go:62`) + optional status-media ignore. Same `ExtractMedia` flat-name format as the `statics/media` path (`src/pkg/utils/whatsapp.go:1271`). No code anywhere removes these files (the `os.Remove` sites in `usecase/` clean `senditems` forwards and `os.MkdirTemp` working dirs only). An incoming image can therefore exist as two identical copies in two trees — `statics/media/…` via the webhook-payload path in `event_message.go`, `storages/…` via `handleImageMessage` — and this job never touches the `storages/` copy. |
| Chatwoot REST staging (sent documents) | `storages/<unix>-<uuid>-<name>` (transient) | `src/infrastructure/whatsapp/chatwoot_rest_send.go:137` `StoreMediaBytes(config.PathStorages, …)`; removed after send via `removeStagedRESTDocument` (`:149, :161, :169, :183`) |
| History-sync dumps | `storages/history-<startup>-<device>-<id>-<syncType>.json` (not media) | `src/infrastructure/whatsapp/history_sync.go:30` |

No other writer into `statics/media` was found: a grep for `config.PathMedia`
across `src/` (fix round 1/5) returns only the three writers above plus
read-only uses (`ui/mcp/message.go:152-156` reads, `ui/rest/app.go:48`
advertises the path, `cmd/rest.go:539-546` resolves the dedup dir) — the
§3 table above is now exhaustive for writes into the swept tree.

The sweep therefore walks the **whole `statics/media` tree recursively**
(Lite walks recursively too, `media-dedup.ts` readdir `recursive: true`).
Out of scope, deliberately: `statics/senditems` (transient working files
for sends/forwards) and `statics/qrcode` — same rationale as Lite's
design-doc non-goal excluding "the gateway's `statics/` dir (short-lived
cache, pruned daily)". `storages/scheduled/<jobID>/` is excluded on the
same transient rationale (deleted after dispatch, §3 table above) — the
exclusion stands; only the path and citation were wrong in the original
report. The durable `storages/` flat images from `handleImageMessage`
are a different matter: they are real duplicates the sweep cannot reach,
and covering them is a deferred design decision, not a same-rationale
exclusion — see §10. Sweeping `storages/` wholesale is NOT the fix: it
also holds `storages/whatsapp.db` (`src/config/settings.go:57`),
`storages/gowa-lite.db` (`src/internal/lite/store/store.go:35`) and the
history-sync JSONs.
and is overridable via `LITE_DEDUP_DIR` (mirrors Lite's `MEDIA_DEDUP_DIR`,
`media-dedup.ts:435`).

## 4. Lite citations for every behaviour decision

Lite checkout: `~/workspace/Gowa-Lite @ 0814ff8`. All paths relative to it.
Design doc: `docs/superpowers/specs/2026-12-07-media-dedup-design.md`.

| Behaviour | Decision | Lite citation |
| --- | --- | --- |
| Exact SHA-256 only, no fuzzy/perceptual matching | ported | design doc "Goals/Non-goals"; `server/services/media-dedup.ts:21` `hashFile` (streaming), `:31` `hashFileSync` |
| Hardlink duplicates to one canonical copy | ported | `media-dedup.ts:39` `linkDuplicateToCanonical` |
| Never delete the last copy | ported | design doc "Anti-goals"; live code verifies size + SHA-256 of both copies before unlinking (`:63` hash duplicate, `:72` hash canonical, `:82` re-hash duplicate) |
| Never break a message's media link; failed link leaves the file untouched | ported | `media-dedup.ts:88-110` backup-rename-then-link + restore; see deviation (1) below |
| Skip files modified < 60s | ported | `media-dedup.ts:168` `RECENT_MS = 60_000`; `:239` skip check |
| Sweep every 15 min, first run 5 min after boot | ported | `media-dedup.ts:426-427` `INTERVAL_MS = 15*60_000`, `STARTUP_DELAY_MS = 5*60_000`; `:456` `setTimeout`, `:459` `setInterval` |
| Overlap guard | ported | `media-dedup.ts:183-199` `sweepRunning`, set synchronously before the first await (P-6); see deviation (3) |
| Index path-keyed with SHA-256 index; unchanged files not re-hashed | ported | `server/db/schema.ts:663-672` (`path TEXT PRIMARY KEY`, `media_dedup_sha256_idx`); `media-dedup.ts:248-258` mtime+size reuse check |
| `first_seen_at` kept on upsert | ported | `server/db/media-dedup-repo.ts:43-52` (`ON CONFLICT(path) DO UPDATE` deliberately omits `first_seen_at`) |
| Re-check canonical existence/size before linking; promote another copy if canonical was pruned | ported | `media-dedup.ts:301` prune promotes oldest survivor; `:318-325` `ensureCanonicalForHash` (+ `:205` `compareOldestFirst`) |
| Log hashed/linked/bytes-freed each sweep | ported | `media-dedup.ts:407-408` live log line; dry-run variant `:402-403` |
| Never block startup or request handling; failed sweep logs and retries next round | ported | `server.ts:381` starts the processor next to the other jobs; `media-dedup.ts:440-455` `safeTick` try/catch; sweep never throws by design |
| Missing dir skips cleanly, never crashes boot | ported | `media-dedup.ts:442` `existsSync` → log `[media-dedup] dir missing, skipping`; design doc "Constraints" |
| Dry-run flag | ported | `media-dedup.ts:436` `MEDIA_DEDUP_DRY_RUN === 'true'`; `:402-403` would-link/would-free log; design doc left the env name to the builder — live code settled it |
| Processor wiring (start returns stop; stop on shutdown) | ported | `server.ts:46` import, `:381` `startMediaDedupProcessor()`, `:395` stop in shutdown; `media-dedup.ts:462-465` stop clears both timers |
| Repo surface (upsert / by-path / by-hash / all / delete / set-canonical) | ported | `server/db/media-dedup-repo.ts:43,61,69,76,82,86` |

### Live code vs design doc — deviations found, live code followed

1. **Link safety (P-7):** the design doc's "replace the new file with a
   hardlink" reads as unlink-then-link; the live code supersedes it with
   rename-to-backup-then-link (`media-dedup.ts:94` backup name
   `.dedup-bak-<pid>-<random>`, `:97` `renameSync`, `:102` `linkSync`,
   restore on any failure). Ported the live code — it is the anti-goal
   ("never delete a file that is the last copy") implemented.
2. **Canonical verification is stronger than the doc:** the doc says
   re-check existence + size; the live code additionally verifies SHA-256
   of both copies before unlinking (`:63-82`) and re-hashes after linking
   (`:117`). Ported the live code.
3. **Overlap guard is a live-code addition:** the design doc does not name
   it; the live code has module-level `sweepRunning` (`:183-199`). Ported
   as a mutex-guarded bool on the job.
4. **Index shape:** the doc describes the index as "hash → canonical
   path"; the live table is path-keyed with a sha256 index
   (`schema.ts:663-672`). Ported the live table (+ `tenant_id`, §2).
5. **Builder leftovers settled by live code:** service name
   `startMediaDedupProcessor`, env vars `MEDIA_DEDUP_DIR` /
   `MEDIA_DEDUP_DRY_RUN` (`.env.example:112,117`), 15-min / 5-min
   timings, `[media-dedup] hashed=…` log format — all ported as-is
   (env names adapted to the `LITE_` prefix: `LITE_DEDUP_DIR`,
   `LITE_DEDUP_DRY_RUN`).

## 5. Tenant-mapping ruling for files

**A file's tenant cannot be decided from disk — so the job never guesses.**

Verified exhaustively: no writer embeds a device or tenant in a media
path (§3 — flat `<unix>-<uuid>-<name>`, `<phone>/<date>`,
`storages/scheduled/<jobID>`, newsletter `<dir>/<date>`); Lite is single-tenant and
its dedup has no tenant concept at all (no `tenant_id` in `media_dedup`,
`schema.ts:663-672`); and the inbox cache cannot attribute a file either —
`cached_messages.url` is a *remote gateway* media URL
(Lite `server/services/inbox-media.ts:129` `downloaded?.file_url`;
Go `src/internal/lite/service/inbox.go:584,598` `URL: m.URL` from the
gateway's message list), not a local disk path, and no store row maps a
local media path to a device. The `tenant_devices` /
`connection_devices` mappings (`src/internal/lite/store/tenancy.go:707`
`GetDeviceTenant`) map device → tenant, but no file carries a device id
to look up.

**Ruling:** a `DedupJob` is bound at construction to exactly one
`(tenantID, dir)` pair. Every index read/write carries that `tenant_id`
(§1 repo methods; PK `(tenant_id, path)`), and the sweep only walks and
links inside its own `dir`. Two jobs over two directories can therefore
never link each other's files — disjoint dirs + disjoint index scopes,
true by construction, not by test fixture luck. `TestDedupCrossTenant`
proves exactly this mechanism: two jobs, two dirs, one shared store,
identical bytes — each tenant's own duplicates link, no file of A ever
shares an inode with any file of B, and each tenant's hash lookup returns
only its own paths.

**Production consequence:** GOWA's media directory is one shared tree
with no per-tenant split, so the wiring (§6) starts the job only while
the store holds exactly one tenant — checked at boot AND re-checked on
every timer tick (`soleTenant` in `jobs/dedup.go`). A second tenant
created at runtime pauses the job (logged) instead of letting it index
that tenant's files under the first tenant. The constructor already
supports one job per `(tenant, dir)` for when per-tenant media roots
exist (deferred, §8).

## 6. Dry-run + quota rulings, wiring hook

**Dry-run:** `LITE_DEDUP_DRY_RUN=true` (Lite: `MEDIA_DEDUP_DRY_RUN ===
'true'`, `media-dedup.ts:436`). Dry-run still runs the index + prune
passes — only the link pass counts would-link/would-free instead of
linking (Lite's exact behaviour, `:379-403`). It reports zero
`Linked`/`BytesFreed` and the would-be counts in `WouldLink`/`WouldFree`
(`DedupSweepResult`), plus the `[media-dedup] dry-run: would link …`
log line. `TestDedupDryRunLinksNothing` proves it links nothing.

**Quota:** dedup frees *disk* bytes; it does **not** touch
`tenant_storage_usage`. That counter counts bytes of media a tenant
*SENDS* (`src/internal/lite/service/send.go:261` `AddStorageUsage` in
`SendMedia`, after a successful send; enforced at send time by
`CheckStorageQuota`), not bytes on disk. Lite has no
`tenant_storage_usage` at all (it is new in this repo, PR2 migration
001) and no such interaction — none is invented here. Freed bytes are
log-only (`freed=` in the sweep line).

**Wiring hook (exact location):** `src/cmd/rest.go`, `registerLiteAPI`
— after `ingest.Start()` (line ~449), `liteDedupStop =
startLiteDedupJob(st)` (line 465). New helper `startLiteDedupJob`
(lines 530-560): resolves the dir (`LITE_DEDUP_DIR` or
`config.PathMedia`), dry-run (`LITE_DEDUP_DRY_RUN == "true"`), lists
tenants, and starts the job only for exactly one tenant — otherwise logs
a warning and returns nil (non-fatal: dedup never blocks startup, like
the Lite-store failure above it). Package var `liteDedupStop func()`
(line 342), called on shutdown next to `liteBusinessHoursStop` (lines
311-313). No routes were added — Lite has no dedup API either (the job
is log-visible only).

## 7. Ponytail trim pass

Trimmed (before commit):

- `DedupSweepResult.Skipped` — never set by any path (the tick skips
  *before* calling `Sweep`) and no test asserted it. Removed.
- `sort.Strings(files)` in the sweep — `filepath.WalkDir` already walks
  in lexical order; the sort was dead weight. Removed.
- Stat-before-remove guard in the link re-hash failure branch —
  `os.Remove`'s error was already ignored; the check added nothing.
  Simplified to a bare `_ = os.Remove(duplicatePath)`.

Kept, with reason:

- `randomHex` (crypto/rand backup suffix) — uniqueness is load-bearing:
  overwriting a leftover backup would destroy bytes; a time-based
  suffix could collide. Kept.
- `soleTenant` as a named guard with its own logging — the highest-risk
  item in the PR; inlining it would hide the precondition. Kept.
- `linkDuplicateToCanonical` + `ensureCanonicalForHash` as separate
  functions — direct Lite ports with distinct responsibilities. Kept.
- `scanDedupFile` + `scanDedupFiles` — matches the codebase's own
  pattern (`store/canned.go` duplicates its field list between
  `scanCannedResponse` and `ListCannedResponses`). Kept.
- `WithDedup*` options — used by tests + wiring; follow PR13's
  `WithBusinessHoursNow`/`WithBusinessHoursRand` precedent. Kept.

Reuse-first ladder: SHA-256 via stdlib `crypto/sha256` + `io.Copy`
streaming; hardlink/rename via stdlib `os.Link`/`os.Rename`;
`log.Printf("[media-dedup] …")` follows PR13's `log.Printf`
convention; tests use real temp dirs + a real temp Lite store via the
existing `openTestDB`/`OpenLiteDB` pattern. No new dependencies
(`go.mod`/`go.sum` untouched), no new env surface beyond the two
`LITE_DEDUP_*` vars, no abstraction added for later.

## 8. Gates run + results

- **RED (TDD, step 3):** `go test ./internal/lite/jobs/
  ./internal/lite/store/` failed to build — `undefined:
  store.DedupFile`, `UpsertDedupFile` / `FindDedupFilesByHash` /
  `SetDedupCanonical` / `FindDedupFileByPath` /
  `DeleteDedupFileByPath`, `undefined: jobs.NewDedupJob`,
  `undefined: jobs.WithDedupDryRun`. Failure = feature missing, not
  typos. No production code existed at that point.
- **GREEN:** `go test -count=1 -v -run TestDedup` → **12/12 pass**
  (10 jobs: links-duplicates, keeps-last-copy, skips-recent, dry-run,
  promotes-canonical-after-prune, cross-tenant, missing-dir,
  concurrent-sweeps, start-skips-when-not-sole-tenant,
  start-runs-first-sweep; 2 store: repo-tenant-isolation,
  repo-upsert-keeps-first-seen).
- **`go build ./...`** — OK. **`go vet`** (`jobs`, `store`, `cmd`) —
  OK. **`gofmt -l`** clean on all touched files.
- **Full suite** (`go test -count=1 ./...` from `src/`, run twice):
  every package `ok` **except** `usecase`, which fails only on the
  pre-existing sandbox-only `TestStickerGIFConversionFailureCleansUp`
  (ffmpeg group/world-writable — out of scope per the brief;
  GitHub-runner CI is the arbiter). No load flakes appeared in either
  full run (no `TestMcpDocumentUpload` / `TestScheduleInboxRoutes` /
  `TestLifecycleHTTPBulk` failures, so no standalone re-runs were needed).
- **Version-pin bumps (not flakes):** 8 pre-existing store tests asserted
  schema version 11; the schema is now 12. Bumped `11 → 12` in
  `auth/canned/gateway/inbox/lifecycle/send/businesshours/tenancy_test.go`
  (same bump PR13 did for 10→11, PR12 for 9→10).
- **Rebuild check:** `bash scripts/rebuild-lite-ui.sh --check` → OK
  ("vendored dist/ matches a fresh build of Lite@0814ff8").
- **Smoke boot (live, twice, both fail=0):** script `/tmp/pr14-smoke.sh`,
  binary `/tmp/gowa-pr14-smoke/gowa`, run dir
  `/tmp/gowa-pr14-smoke-run`, port 3136, log
  `/tmp/gowa-pr14-smoke-run/smoke.log`. Boot 1 (zero tenants):
  "media dedup disabled … (found 0)", `GET /health` 200 (`OK` body),
  `GET /` 200 Lite HTML, `GET /api` (no session) 401, setup 201, plan
  201, one tenant 201. Boot 2 (same DB, `LITE_DEDUP_DIR` = temp media
  dir with a duplicate pair + one unique file, old mtimes):
  `media dedup enabled for tenant tnt_… over
  /tmp/gowa-pr14-smoke-run/media (dry-run=false)`, `/health` 200,
  `/api` 401, first sweep after the 5-minute delay:
  `[media-dedup] hashed=3 linked=1 freed=21 skippedRecent=0 errors=0`,
  duplicate pair linked to one inode, unique file untouched, no `gowa`
  process left. Run 2 rebuilt the binary from the final post-trim code
  and repeated fail=0. No real media directory was ever pointed at; no
  pairing.

## 9. Diff surface vs upstream (surgical injection)

Commit `PR14: dedup job (Lite parity)` — 14 files.

New files (+1182 lines):

| File | Lines |
| --- | --- |
| `src/internal/lite/jobs/dedup.go` | 587 |
| `src/internal/lite/jobs/dedup_test.go` | 335 |
| `src/internal/lite/store/dedup.go` | 153 |
| `src/internal/lite/store/dedup_test.go` | 107 |

Modified tracked files (`git diff --numstat`, +95/−10):

| File | +/− | What |
| --- | --- | --- |
| `src/cmd/rest.go` | +49/−0 | Wiring only: `liteDedupStop` var, shutdown call, `liteDedupStop = startLiteDedupJob(st)`, new `startLiteDedupJob` helper |
| `src/internal/lite/store/migrations.go` | +35/−1 | Migration 012 + inventory comment |
| `src/internal/lite/store/tenancy_test.go` | +4/−2 | Schema version 11→12 + migration-list comment |
| `src/internal/lite/store/{auth,businesshours,canned,gateway,inbox,lifecycle,send}_test.go` | +1/−1 each | Schema version 11→12 |

Only **one** GOWA-owned file modified outside `src/internal/lite/*`:
`src/cmd/rest.go` — and only additively (one var, one call, one
shutdown line, one new helper function). No existing GOWA behaviour
changed; no `go.mod`/`go.sum` change; no UI change; `git merge
upstream/main` stays possible.

## 10. Deferred (with reason + owning PR, if any)

- **Per-tenant media roots:** the shared `statics/media` tree means the
  job only runs while exactly one tenant exists (§5). The constructor
  already supports one job per `(tenant, dir)`; the wiring fan-out waits
  on per-tenant media directories. No owning PR yet — it needs an owner
  decision on the media layout, not a code change in this PR.
- **`storages/` media coverage gap (fix round 1/5, deferred design
  decision):** durable incoming images downloaded to `storages/` flat
  files by `handleImageMessage` (§3) sit outside the sweep's
  `statics/media` tree, so an incoming image can exist as two identical
  copies in two trees and this job collapses only the `statics/media`
  one. Sweeping `storages/` wholesale is NOT the fix — it holds
  `whatsapp.db`, `gowa-lite.db`, history-sync JSONs and the UI cache —
  so covering it needs a design/owner decision on the media layout,
  alongside the per-tenant media roots above. No owning PR yet;
  candidate: the per-tenant media-roots work or a follow-up
  dedup-scope PR. The sweep tree itself (`statics/media`) is the
  defensible reading of the plan's "GOWA's media directory", so no code
  change is demanded in this PR.
- **Pre-migration backup hook for 012:** none — PR15 owns
  backup-before-migration, and 012 creates a brand-new table (no data
  to lose), same as PR13's 011.
- **Dedup HTTP API / admin visibility:** no route added — Lite has none
  either (the job is log-visible only). A status endpoint, if the owner
  wants one, is a future PR.
- **No dedup of `statics/senditems` / `statics/qrcode`:** transient
  working files / QR codes, out of scope by the same rationale as
  Lite's design-doc non-goal (§3).

## Appendix — Fix round 1/5 (report-only fix for review finding I-1)

- **Scope:** fix I-1 only. No code touched, no build/test gates required.
  Minor M-1 left untouched per the brief (recorded in the review for
  final whole-branch triage).

### Verification outcome — both reviewer claims CONFIRMED against the code

**Claim 1(a) — scheduled sends do NOT write under
`statics/media/scheduled/<jobID>/`. CONFIRMED.**
`src/usecase/schedule.go:193` is `dir := filepath.Join(s.mediaRoot,
"scheduled", jobID)` inside `persistAssets`, and `mediaRoot` is the
4th constructor argument (`schedule.go:67-68`). A grep for
`NewScheduleService` (production code) finds exactly one construction
site for the GOWA usecase: `src/cmd/root.go:860`, which passes
`config.PathStorages` (`"storages"`, `src/config/settings.go:54`).
(The other hits are the unrelated Lite `NewScheduleService` in
`src/internal/lite/service/schedules.go:122` and a comment in
`src/internal/lite/jobs/scheduler.go:13-14` that itself records the
`PathStorages` construction.) Scheduled assets therefore live at
`storages/scheduled/<jobID>/`. They are transient: `cleanupAssets`
(`schedule.go:665-667`, `os.RemoveAll`) is called at exactly the
reviewer's lines `:288, :310, :495, :581, :606, :645`; orphan dirs are
GC'd by `garbageCollectAssets` (`:404`); create-failure cleanup at
`:87`. The sweep never sees them.

**Claim 1(b) — incoming images are also downloaded to `storages/`,
missed by the original §3. CONFIRMED.**
`src/infrastructure/whatsapp/event_message_handler.go:142`
`handleImageMessage` calls `extract(ctx, client,
config.PathStorages, img)` at `:150` (the `extract` argument is
`utils.ExtractMedia`, passed at `:55` from `handleMessage`, invoked by
the live event handler on every `*events.Message` at
`src/infrastructure/whatsapp/event_handler.go:60`). Gating is
`shouldIgnoreImageDownload` (`:125-137`): `WhatsappAutoDownloadMedia`
(default `true`, `src/config/settings.go:62`) plus the optional
status-media ignore — no other gate. `ExtractMedia` writes the flat
`<unix>-<uuid>-<displayname>` name directly under the passed root
(`src/pkg/utils/whatsapp.go:1271`), so the file lands at
`storages/<unix>-<uuid>-<name>`. No cleanup exists for these files:
the `os.Remove` sites in `usecase/` clean `senditems` forwards
(`forward.go:136`) and `os.MkdirTemp` working dirs (`send.go:1051,
1878`) only. The Chatwoot staging writer the reviewer also named is
confirmed transient (`chatwoot_rest_send.go:137`
`StoreMediaBytes(config.PathStorages, …)`, removed via
`removeStagedRESTDocument` at `:149, :161, :169, :183`), and the
history-sync JSONs (`history_sync.go:30`) are not media.

**Further sweep for missed writers (brief step 4):** a grep for
`config.PathMedia` across `src/` returns only the three writers now
in §3 (`event_message.go` 9 call sites, `message.go:793-794`,
`newsletter.go:303`) plus read-only uses (`ui/mcp/message.go:152-156`
reads, `ui/rest/app.go:48`, `cmd/rest.go:539-546`). No further writer
into `statics/media` was missed, and no writer into `statics/media`
was found that the sweep should not cover.

### What §3 now says

- Scheduled-sends row corrected to `storages/scheduled/<jobID>/`,
  transient, deleted after dispatch (full citation chain above).
- New "writers that do not land in `statics/media`" table:
  scheduled assets, the durable `storages/` incoming images
  (`handleImageMessage`), transient Chatwoot staging, history-sync
  JSONs (not media).
- §3 now states explicitly that its `statics/media` table is
  exhaustive for writes into the swept tree (verified by the
  `PathMedia` grep above).
- §5's path-shape parenthetical corrected (`storages/scheduled/<jobID>`).
- The `storages/scheduled` exclusion stands on the same transient
  rationale — only the path and citation were wrong.

### Deferred coverage-gap decision as recorded (§10)

Media that lives in `storages/` (scheduled assets + incoming images
downloaded there) is outside the sweep's `statics/media` tree. The
durable `storages/` flat images are a real coverage gap: an incoming
image can exist as two identical copies in two trees and this job
collapses only the `statics/media` one. Sweeping `storages/` wholesale
is NOT the fix — it holds `storages/whatsapp.db`
(`src/config/settings.go:57`), `storages/gowa-lite.db`
(`src/internal/lite/store/store.go:35`), history-sync JSONs and the UI
cache — so covering it needs a design/owner decision on the media
layout, alongside the already-deferred per-tenant media roots. No
owning PR yet; candidate: the per-tenant media-roots work or a
follow-up dedup-scope PR. The sweep tree itself (`statics/media`) is
the defensible reading of the plan's "GOWA's media directory", so no
code change is demanded — stated explicitly in §10.

### Proof of report-only change

`git diff --stat` in worktree `~/workspace/gowa-unified-pr14`
(branch `feat/lite-pr14-dedup`): only
`.superpowers/sdd/2026-12-11-single-binary/task-14-report.md` modified.
No code touched, no push, no PR created.
