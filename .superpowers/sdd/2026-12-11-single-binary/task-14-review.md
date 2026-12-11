# Task 14 review — PR14: dedup job

- **Branch:** `feat/lite-pr14-dedup`, commit `b00203a`, base `main @ 960634b`
- **Worktree reviewed:** `~/workspace/gowa-unified-pr14` (clean, no modifications by reviewer)
- **Review package:** `review-960634b..b00203a.diff` (1,455 lines, 14 files, +1277/−10) — matches `git diff --stat`
- **Verdict: NEEDS FIXES** — one Important finding (I-1, report-only fix + a recorded scope decision, no code change demanded). No Critical findings. One Minor (M-1) deferred to final triage.

## Findings

### I-1 [Important] — Report §3 media-directory verification is wrong on one writer and misses another; the sweep's coverage is narrower than the report claims

The implementation itself sweeps `statics/media` (`config.PathMedia`), which is the defensible reading of the plan's "GOWA's media directory". What fails is the Step-1 verification the scope decision rests on, so checklist item 4 cannot be certified as passed.

**(a) Scheduled sends do NOT write under `statics/media/scheduled/<jobID>/`.**
Report §3 claims that path citing `usecase/schedule.go:193`. Line 193 is
`dir := filepath.Join(s.mediaRoot, "scheduled", jobID)` — but `mediaRoot` is
`config.PathStorages` (`"storages"`), passed at the only production
construction site, `src/cmd/root.go:860`:
`usecase.NewScheduleService(chatStorageRepo, baseSendUsecase, dm, config.PathStorages)`.
Scheduled assets therefore live at `storages/scheduled/<jobID>/` and are
deleted after dispatch (`cleanupAssets`, `usecase/schedule.go:665-667`,
called at :288, :310, :495, :581, :606, :645). The sweep never sees them.
Excluding them is defensible (transient working files, same rationale as
`senditems`/`qrcode`), but the report's citation and path are false.

**(b) A live media writer the report misses entirely: incoming images are also downloaded to `storages/`.**
`src/infrastructure/whatsapp/event_message_handler.go:150` —
`extract(ctx, client, config.PathStorages, img)` inside `handleImageMessage`,
called from `handleMessage` (:55), which the live event handler invokes
(`src/infrastructure/whatsapp/event_handler.go:60`). It is gated only by
`WhatsappAutoDownloadMedia` (default `true`, `src/config/settings.go:62`).
These are durable flat `<unix>-<uuid>-<name>` copies with no cleanup, so an
incoming image can exist as two identical copies in two trees
(`statics/media/…` via the webhook-payload path in `event_message.go`,
`storages/…` via `handleImageMessage`) — exactly the duplicates dedup
exists to collapse — and this job will never touch the `storages/` copy.
Report §3 presents its writer table as exhaustive ("Verified from the code
that writes media there"); it is not.

**Fix round (report-only, no code change demanded):**
1. Correct report §3: scheduled-sends row → `storages/scheduled/<jobID>/`,
   transient, cleaned up after dispatch; `senditems`/`qrcode` exclusion stands.
2. Add the `storages/` writers to §3 (scheduled assets; `handleImageMessage`
   flat images; note also the transient Chatwoot staging via
   `StoreMediaBytes(config.PathStorages, …)` in
   `infrastructure/whatsapp/chatwoot_rest_send.go:137` and history-sync JSONs
   in `storages/history-*.json`, which are not media).
3. Record the `storages/` flat-image coverage gap as a deferred decision:
   sweeping `storages/` wholesale is NOT the fix — it holds `whatsapp.db`,
   `gowa-lite.db`, history JSONs and the UI cache — so covering it needs a
   design/owner decision (owning PR: none yet; candidate: per-tenant media
   roots work or a follow-up dedup-scope PR). Do not extend the sweep in
   this PR on reviewer say-so; that would be a scope expansion.

The other three §3 rows verified correct: `ExtractMedia`/`MediaPath`
(`src/pkg/utils/whatsapp.go:1088,1271`, called with `config.PathMedia` from
`src/infrastructure/whatsapp/event_message.go:480,498,517,536,554,573,637,644,651`);
message re-download `statics/media/<phone>/<date>/`
(`src/usecase/message.go:793-794`); newsletters
`statics/media/<dir>/<date>/` (`src/usecase/newsletter.go:303`).
`PathMedia = "statics/media"`, `PathSendItems`, `PathQrCode`
(`src/config/settings.go:51-53`) and boot creation of the dirs
(`src/cmd/root.go:823`) confirmed. `senditems`/`qrcode` correctly excluded.

### M-1 [Minor] — Mid-sweep sole-tenant pause is tick-granular, not clean (deferred, do not fix now)

`soleTenant` is checked in `tick()` (`src/internal/lite/jobs/dedup.go`, before
`Sweep`), and exported `Sweep()` has no tenant check at all. If a second
tenant is created while a sweep is in flight, that sweep runs to completion
and can index/link the new tenant's files under the first tenant. Report §5's
"pauses the job instead of letting it index that tenant's files under the
first tenant" is therefore true only at tick boundaries.
Impact is bounded: files carry no tenant label; linking only ever joins
byte-identical files (no distinct content can leak either way); `media_dedup`
rows are internal (no API serves them). A truly clean pause needs per-tenant
media roots, already deferred in report §10 — and a re-check before the link
pass would only be a partial mitigation (pass-1 indexing could still include
the new tenant's files), so leave this for final-triage, not a fix round.

## Checklist verification

1. **Spec/plan conformance — PASS.** `DedupJob` with `Start/Stop/Sweep`
   (`jobs/dedup.go`); SHA-256 sweep; hardlink duplicates; last copy never
   deleted; <60s skip (`dedupRecentWindow = 60s`); 15-min interval, 5-min
   first delay (`DefaultDedupInterval`/`DefaultDedupStartupDelay`);
   `LITE_DEDUP_DRY_RUN`; migration 012 creates exactly `media_dedup` with
   `tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE`,
   PK `(tenant_id, path)`, index `(tenant_id, sha256)`
   (`store/migrations.go`, version 12 block). No other table re-created;
   inventory comment updated. Spec D9/D15/D16 confirmed against
   `docs/superpowers/specs/2026-12-11-single-binary-design.md:194,217,224`
   and plan Task 14 (`docs/superpowers/plans/2026-12-11-single-binary.md:334-352`).
2. **Tenancy — PASS modulo M-1.** Every repo method filters by `tenant_id`
   (`store/dedup.go`: `UpsertDedupFile`, `FindDedupFileByPath`,
   `FindDedupFilesByHash`, `FindAllDedupFiles`, `DeleteDedupFileByPath`,
   `SetDedupCanonical`); PK `(tenant_id, path)` lets two tenants share a
   path. Hand-traced the sweep: all index reads/writes carry the job's
   `tenantID`, and linking only ever pairs paths walked from the job's own
   `dir` — a file indexed under A cannot be linked to a canonical under B,
   because the link pass only sees rows returned by tenant-A queries over
   files in A's dir. Cross-tenant test is genuine (two jobs, two dirs, one
   shared store, identical bytes; each tenant's duplicates link, no A file
   shares an inode with any B file, per-tenant hash lookups return only own
   paths — `jobs/dedup_test.go:TestDedupCrossTenant`, passed). FK is live:
   DSN carries foreign-keys-on (`store/store.go:76-77`,
   `sqlite.FormatChatStorageURI(..., true, true)`), so `ON DELETE CASCADE`
   is enforced, not decorative.
3. **Lite fidelity — PASS (spot-checked against Gowa-Lite @ 0814ff8, not taken on trust).**
   Verified: `linkDuplicateToCanonical` — size + SHA-256 of both copies
   before unlinking, re-hash immediately before unlink, backup-rename
   (`.dedup-bak-<pid>-<16 hex>`, 8 random bytes) before `linkSync`, restore
   on any failure, post-link re-hash (`media-dedup.ts:39-160`, Go port
   line-for-line in structure); overlap guard set synchronously before the
   first await in Lite (`:183-199`) → mutex-guarded `running` bool at Sweep
   entry in Go (equivalent); index path-keyed + sha256 index, mtime+size
   reuse (`schema.ts:663-672`, `media-dedup.ts:248-258`); `first_seen_at`
   kept on upsert (`media-dedup-repo.ts:43-52`); prune promotes oldest
   survivor (`:301`, `compareOldestFirst` `:205`); `ensureCanonicalForHash`
   (`:318-325`); missing-dir skip (`:442`); dry-run still indexes/prunes,
   would-link/would-free only (`:379-403`); 15-min/5-min timings
   (`:426-427`, `:456`, `:459`); env names (`:435-436`,
   `.env.example:112,117`); wiring (`server.ts:46,381,395`). The four
   live-code-vs-design-doc deviations in report §4 check out (backup-rename
   supersedes unlink-then-link; canonical SHA-256 verification stronger than
   the doc; overlap guard is a live-code addition; index is path-keyed, not
   hash-keyed).
4. **Media directory — FAIL (I-1).** See finding above. Path resolution
   relative to process cwd confirmed (`cmd/root.go:823`, `cmd/rest.go:539-546`
   comment); smoke run pointing at temp media only — not re-verified by this
   reviewer (see "Not checked").
5. **Link safety — PASS (hand-traced).** `linkDuplicateToCanonical`
   (`jobs/dedup.go`): stats both, SameFile → already linked, size check,
   hash duplicate, hash canonical, re-hash duplicate immediately before
   unlink, rename-to-backup, link, re-hash linked path, restore backup on
   ANY failure path (link failure, re-hash failure, post-link mismatch —
   with explicit care never to write through the link, which would corrupt
   the canonical). Backup-name collision: 64-bit `crypto/rand` suffix +
   pid; even a leftover backup colliding would only lose bytes identical to
   the canonical. "Never delete the last copy": canonical deletion
   mid-sweep is safe — pass 3 re-stats the canonical
   (`ensureCanonicalForHash` row → `os.Stat` fails → group skipped, no
   unlink) and `linkDuplicateToCanonical` re-stats it again; prune promotes
   the oldest survivor when the canonical path is gone (test
   `TestDedupPromotesCanonicalAfterPrune` passed). One edge worth noting,
   not a finding: a leftover `.dedup-bak-*` file from a crashed sweep is
   hashed/indexed like any file on the next sweep and linked as a normal
   duplicate — self-healing, harmless.
6. **Overlap guard + timers — PASS.** Concurrent `Sweep` is a no-op returning
   an empty result (mutex-guarded `running`; test asserts exactly-once
   linking across two racing sweeps). `Start` uses one self-rescheduling
   `time.AfterFunc` + generation counter; re-`Start`/`Stop` mid-tick
   invalidates the old chain (generation check in `tickLoop` before
   re-arming); no goroutine is ever spawned, so none can leak. `Stop` is
   safe repeatedly and before `Start` (`stopLocked` nil-guards the timer).
7. **Dry-run + quota — PASS.** Dry-run counts `WouldLink`/`WouldFree`,
   `Linked`/`BytesFreed` stay zero (test `TestDedupDryRunLinksNothing`
   passed; SameFile pre-check also applies in dry-run, so already-linked
   pairs are not counted as would-link). No write path from the job to
   `tenant_storage_usage` anywhere in the new code (only a comment stating
   the ruling); quota is send-time accounting
   (`service/send.go:216 CheckStorageQuota`, `:261 AddStorageUsage`).
8. **Wiring — PASS.** `startLiteDedupJob` in `registerLiteAPI` after
   `ingest.Start()` (`src/cmd/rest.go`, +49/−0); starts only for exactly one
   tenant, else logs a warning and returns nil (non-fatal); stop on shutdown
   next to `liteBusinessHoursStop`. First sweep runs on a timer
   (`AfterFunc` with the 5-min delay), never inline — a slow first sweep
   cannot delay the server coming up. `Start(ctx) func()` return shape
   follows the PR13 precedent (`BusinessHoursService.Start(ctx) func()`,
   `service/businesshours.go:786`).
9. **Surgical injection — PASS.** Only `src/cmd/rest.go` modified outside
   `src/internal/lite/*` (+49/−0, additive only: one var, one shutdown call,
   one call site, one helper). No GOWA behaviour changed; no feature
   removed; `go.mod`/`go.sum` untouched (empty `git diff --stat` for them);
   no UI change; no "both MIT" wording (grep of the diff for `MIT`: no hits).
   The 8 store test files changed only the schema-version assertion
   (11→12; verified: 8× `require.Equal(t, 12, version)` in,
   8× `11` out, plus the tenancy-test migration-list comment).
10. **Gates — PASS (run by reviewer, see below).** Full suite: every package
    `ok` except `usecase`, failing only on the known out-of-scope
    `TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable).
    No load flakes in this run.
11. **Tests — PASS.** 12/12 dedup tests pass and assert real behaviour:
    inode sharing + bytes freed, last copy kept (inode unchanged), recent
    skip, dry-run no-op, promotion after prune, cross-tenant isolation,
    missing dir, concurrent sweeps, start-skips-when-not-sole-tenant,
    start-runs-first-sweep, repo tenant isolation, upsert keeps first_seen.
    No weakened tests (the 11→12 bumps track the schema, same as PR13's
    10→11). RED evidence in report §8 is plausible (test files reference
    symbols that did not exist pre-implementation) but was not re-run by
    this reviewer.
12. **License — PASS.** Nothing in the PR describes the vendored Lite UI as
    MIT.
13. **Deferrals in report §10 — assessed.** Per-tenant media roots: accepted
    as deferred, but the deferral now also needs to carry the `storages/`
    flat-image coverage gap (I-1.3) — same owning decision. Pre-migration
    backup hook for 012: accepted (PR15 owns it; 012 creates a brand-new
    table, no data to lose, same as PR13's 011). No dedup HTTP API: accepted
    (Lite has none). No dedup of `senditems`/`qrcode`: accepted (transient);
    `storages/scheduled` belongs in this same exclusion with its correct
    rationale once §3 is fixed.

## Ponytail assessment (full level)

Checked for unnecessary new code: new files are exactly the plan-named ones
(`jobs/dedup.go` 587, `jobs/dedup_test.go` 335, `store/dedup.go` 153,
`store/dedup_test.go` 107) — no extra file, abstraction, option, or
"for later" code found.
- `WithDedupInterval` / `WithDedupStartupDelay`: used only by tests, but
  they exist to test `Start` without waiting 5 minutes, and follow the PR13
  precedent (`WithBusinessHoursNow`/`WithBusinessHoursRand`). Kept, justified.
- `WithDedupDryRun`: used by wiring + tests. Kept.
- `scanDedupFile` + `scanDedupFiles`: duplicated field lists, but matches
  the codebase's own pattern (`store/canned.go`). Kept.
- `soleTenant` as a named guard, `randomHex` (uniqueness is load-bearing),
  `linkDuplicateToCanonical` + `ensureCanonicalForHash` as separate
  functions, `oldestFirst` (two callers): all justified, verified in code.
- Trim-pass claims verified by grep: no `DedupSweepResult.Skipped` field,
  no `sort.Strings` remains in `jobs/dedup.go`.
- No dead code, no duplicate helpers, no single-caller abstraction found.
- Nothing was cut that the hard rules protect (tenant isolation, auth,
  validation, error handling, security, tests all intact).
- One observation, not a finding: `TestDedupRepoUpsertKeepsFirstSeen`
  sleeps 1.1s because `first_seen_at`/`updated_at` have 1-second
  resolution — acceptable, but it makes the store package's dedup tests
  the slowest part of that package's run.

## Gates run by reviewer (worktree `~/workspace/gowa-unified-pr14`, `src/`, Go 1.26.0)

- `go build ./...` — OK.
- `go vet ./internal/lite/jobs/ ./internal/lite/store/ ./cmd/` — OK.
- `gofmt -l` on all touched files — clean (no output).
- `go test -count=1 -v -run TestDedup ./internal/lite/jobs/ ./internal/lite/store/` — **12/12 pass**
  (10 jobs + 2 store).
- Full suite `go test -count=1 ./...` (twice; second run captured per-package):
  every package `ok` except `usecase`, which fails only on the known
  out-of-scope `TestStickerGIFConversionFailureCleansUp`
  (`sticker_gif_test.go:237`, ffmpeg group/world-writable — "does not
  contain wrote-partial-output"). No load flakes appeared in either run
  (no `TestMcpDocumentUpload` / `TestScheduleInboxRoutes` /
  `TestLifecycleHTTPBulk` failures), so no standalone re-runs were needed.
- Worktree left clean (`git status --short` empty after the runs); nothing
  pushed, merged, or modified; no PR opened.

## Not checked

- The implementer's smoke boot (report §8, port 3136, temp run dir) was not
  re-run; the claim that it never pointed at real media is accepted on the
  strength of `LITE_DEDUP_DIR` pointing at a temp dir, not independently
  verified. The wiring code itself (timer-first-sweep, non-fatal start)
  supports the claim.
- RED evidence was not re-run (see §11).
- `bash scripts/rebuild-lite-ui.sh --check` was not re-run — no UI file is
  touched by this PR (diff confirms), so there is nothing for it to check.
- The Lite design doc's prose was not re-read; all behaviour decisions were
  verified against Lite's live code instead, which the brief says governs
  on any divergence.
- The report's claim that `cached_messages.url` cannot attribute a file to
  a tenant (report §5) was spot-checked only for the cited lines
  (`service/inbox.go:584,598` exist and read `m.URL`); the wider inbox
  attribution argument was not exhaustively re-verified. It does not affect
  this verdict: the job's tenant binding does not depend on it.
