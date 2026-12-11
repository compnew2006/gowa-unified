# Task 13 scoped re-review — PR13 fix round 1/5

- **Branch:** `feat/lite-pr13-business-hours` (worktree `~/workspace/gowa-unified-pr13`)
- **Fix commit reviewed:** `ad031a2` — "PR13 fix round 1: atomic away-reply claim (I-1), wire DeviceOwnJID (I-2)", FIX_BASE (previous review) `d7405f5`
- **Review package:** `review-d7405f5..ad031a2.diff` (227 lines, 5 files, +142/−10) — matches `git diff --stat d7405f5..ad031a2` re-run by me
- **Previous review:** `task-13-review.md` (verdict NEEDS FIXES: I-1, I-2; Minors M-1–M-7 deferred)
- **Reviewer verdict: GO** — both Important findings are addressed, scope is clean, gates pass. No new findings. Minors M-1–M-7 remain untouched, as instructed.

## Verdict rationale

Both fixes do exactly what the previous review asked, and I reproduced both REDs myself on the old code (in a `/tmp` copy — see §4) and the GREENs on the fix. The `withImmediateTx` helper is correct on every path I traced, the claim body is byte-identical apart from the `*sql.Tx` → `*sql.Conn` plumbing, the 30s busy timeout is real in both SQLite drivers, and the `DeviceOwnJID` wiring cannot weaken the `GetDeviceTenant` check — I traced `evt.DeviceID` on both the sink and webhook paths and confirmed `Ingest` drops unknown devices before the hook ever runs.

## 1. I-1 — claim atomicity — ADDRESSED

**`src/internal/lite/store/migrations.go:1119-1147` — `withImmediateTx`**

- (a) Helper correctness — verified by reading the function end to end:
  - Dedicated connection: `s.db.Conn(ctx)` at :1130, `defer conn.Close()` at :1133 — the connection is released on every path, including a `BEGIN IMMEDIATE` failure (return at :1136 runs the deferred close; no leaked connection).
  - Explicit `BEGIN IMMEDIATE` (:1135), `COMMIT` on closure success (:1141), `ROLLBACK` on closure error (:1138-1140) and on commit failure (:1142-1144). No commit-after-rollback path exists: the error branch returns before any `COMMIT`, and the commit-failure branch rolls back and returns the error.
  - One non-finding observation: like the pre-existing `withTx` next to it, the helper does not recover a panic inside `fn` — a panic would leave the transaction open on a connection returned to the pool. The claim closure has no panic path in practice (straight-line SQL + `LastInsertId`), and this is parity with the existing pattern, not a new risk. Not a finding.
- (c) 30s busy timeout — verified in the DSN builder, not taken from the appendix: `src/pkg/sqlite/sqlite_cgo.go:23` sets `_busy_timeout=30000` and `src/pkg/sqlite/sqlite_purego.go:17` sets `_pragma=busy_timeout(30000)`; `OpenLiteDB` (`src/internal/lite/store/store.go:79`) builds its DSN through `sqlite.FormatChatStorageURI(..., true, true)`. A second `BEGIN IMMEDIATE` therefore waits up to 30s for the first writer's commit instead of failing immediately. The claim holds the write lock only for a few ms of SQL, so the wait is far inside the timeout in practice.
- (e) No schema change — confirmed: the `migrations.go` hunk adds only the helper function (30 lines); no `CREATE TABLE`/`ALTER`/index in the diff, no migration-version churn.

**`src/internal/lite/store/businesshours.go:245-247` — claim body**

- (b) Body unchanged apart from plumbing — verified by comparing `git show d7405f5:src/internal/lite/store/businesshours.go` against the current file: every statement (cooldown `SELECT`, pending-exists `SELECT`, pending `INSERT`, `away_reply_log` upsert, `LastInsertId`, `claimed` construction) is identical; only the wrapper changed from `s.withTx(ctx, func(tx *sql.Tx) error` to `s.withImmediateTx(ctx, func(tx *sql.Conn) error`. The doc comment now says "ONE immediate (BEGIN IMMEDIATE) transaction" (:237-240) — the promise now matches the mechanism.

**`src/internal/lite/store/businesshours_test.go:72` — `TestClaimPendingAwayReplyConcurrent`**

- (d) Real concurrency test — read end to end: two `Store` handles on the same file DB (each `MaxOpenConns(1)`, so two real SQLite connections), 8 goroutines behind a `ready`-channel barrier, half per store, 10 rounds with a fresh customer JID each, asserting `require.NoError` on every claim, exactly one non-nil claim, and exactly one stored pending row per round. The two-handle design is necessary and correct — a single handle would serialize at the pool and hide the race.
- RED reproduced by me (see §4): on the old code it fails with `database is locked` (`SQLITE_BUSY_SNAPSHOT`, the deferred-tx failure mode) — i.e. the old failure mode is an error return, not a duplicate row, and the test's `require.NoError` catches exactly that. GREEN on the fix: PASS with `-count=3` (3/3).

## 2. I-2 — `DeviceOwnJID` wired — ADDRESSED

**`src/internal/lite/service/businesshours.go:802` — wiring**

- (a) Branch can now fire: `HandleIngestEvent` passes `DeviceOwnJID: evt.DeviceID` into `MaybeScheduleAwayReply`, whose branch at :580 (`own == senderJID` → skip) previously had no production caller setting the field. The branch itself is unchanged.
- (b) Cannot weaken the `GetDeviceTenant` check — traced `evt.DeviceID` on each path:
  - Sink path: `src/cmd/rest.go:499-508` — the sink derives the id as `client.Store.ID.ToNonAD().String()`, "the storage identity (spec D7), never the alias" — a canonical storage JID, so `DeviceOwnJID == sender` means the sender IS the device.
  - Webhook path: `src/internal/lite/service/events.go:601-611` — `evt.DeviceID` is the envelope's `device_id` (fallback `session_id`), possibly an alias rather than a JID. An alias can never equal a sender JID after the shared `normalizeWhatsAppJID` comparison at :580 (a letter alias normalizes to `@s.whatsapp.net`, never a real sender JID).
  - Decisive extra guard: `Ingest` (`events.go:169-172`) drops events for unknown devices via `GetDeviceTenant` *before* the hook is invoked (`events.go:225-226`). So by the time `HandleIngestEvent` runs, `evt.DeviceID` is always a mapped `tenant_devices` id. If `DeviceOwnJID == sender`, the sender is that mapped device (or its digits-alias) — exactly the set the `GetDeviceTenant` check at :586 would skip anyway. The check still runs after the branch for every other sender. No weakening.
  - Checked corner, not a finding: a purely numeric slot alias would normalize to `<digits>@s.whatsapp.net` and could equal a sender JID — but that would mean the sender's phone is literally the device's alias string, i.e. the sender is the device's own number by construction. Aliases are slot names, not numbers; no action.
- (d) Stale struct comment corrected: `businesshours.go:364-369` no longer claims the own JID comes "from the sink's is_from_me"; it now states `DeviceOwnJID` carries the event's device id (storage JID on sink, possibly alias on webhook) and is "an additional own-device guard only — the GetDeviceTenant check still runs after it". Accurate against the code traced above.

**Tests — `src/internal/lite/service/businesshours_test.go`**

- (c) `TestBusinessHoursHandleIngestEventOwnDevice` (:295): drives the production entry point with an unmapped device JID (`9999999999@s.whatsapp.net`, settings seeded at store level so the `GetDeviceTenant` check cannot catch it), asserts zero pending rows. RED reproduced by me on the old code: one pending row was scheduled (`Should be empty, but was [0x...]`). GREEN on the fix: PASS.
- The `"own device JID"` sub-case added to `TestBusinessHoursScheduleSkips` (:268) is the branch regression test with an unmapped JID — passes on the fix (it would also pass on old code, as the appendix notes; the wiring test above is the decisive one). All 6 skip sub-cases pass.

## 3. Scope — only I-1/I-2 touched; M-1–M-7 untouched — CONFIRMED

- Diff file list is exactly the 5 files in the review package; no other file changed (`git diff --stat d7405f5..ad031a2`).
- Grepped the diff for every Minor's surface — `parseHHMM` (M-1), fire error paths / `FirePendingAwayReply` (M-2), variant indexing / `pickVariant` (M-3), `normalizeWhatsAppJID` (M-4), PUT decode / `decodeJSON` (M-5), `Start()` re-arm handling (M-6), schema-only table defaults (M-7): **zero matches**. No other behaviour changed.

## 4. Ponytail assessment — `withImmediateTx`

- Minimum that works: one ~20-line helper, single caller (`ClaimPendingAwayReply`, the only `withImmediateTx` call site in `src/`), no abstraction beyond what the claim needs — no options, no config, no generic "immediate transaction" framework.
- No existing helper could have served it: `withTx` (next to it in `migrations.go`) is deliberately deferred (`BeginTx(nil)`), and `database/sql` has no `TxOptions` for `BEGIN IMMEDIATE` — the explicit `BEGIN`/`COMMIT`/`ROLLBACK` on a dedicated `*sql.Conn` is the only way, and the comment says so.
- Placement follows the existing pattern (`withTx` already lives in `migrations.go`, not in a store-helpers file), so no new file was needed. No unnecessary new code in this round.

## 5. Gates run by the reviewer (worktree untouched by the gates)

Go toolchain: `$HOME/go/bin/go`, go1.26.0. All commands from `src/` in `~/workspace/gowa-unified-pr13`.

| Gate | Command | Result |
| --- | --- | --- |
| Build | `go build ./...` | PASS |
| Vet | `go vet ./internal/lite/... ./cmd/` | PASS (clean) |
| gofmt | `gofmt -l` on the 5 touched files | clean (no output) |
| Concurrency test | `go test ./internal/lite/store/ -run TestClaimPendingAwayReplyConcurrent -count=3` | PASS (3/3) |
| Wiring tests | `go test ./internal/lite/service/ -run 'TestBusinessHoursHandleIngestEventOwnDevice\|TestBusinessHoursScheduleSkips' -count=1` | PASS |
| Scoped Lite tests | `go test ./internal/lite/... -count=1` | PASS — all 6 packages (handler 40.4s, service 63.8s, store 5.3s, jobs, ui, ws) |
| Full suite | `go test ./... -count=1` | Only failure: `usecase/TestStickerGIFConversionFailureCleansUp` — the known out-of-scope sandbox-only ffmpeg failure. 21 packages ok. No load flake in my runs. |

### RED reproduction (my own, in a `/tmp` copy — worktree never modified for this)

- Copied the worktree to `/tmp/pr13-red`, reverted only the 3 production files to `d7405f5` (`git checkout d7405f5 -- <files>`, tests kept), ran both new tests:
  - `TestClaimPendingAwayReplyConcurrent` — **FAIL**: `database is locked` at `businesshours_test.go:109` (round 1), matching the appendix's RED.
  - `TestBusinessHoursHandleIngestEventOwnDevice` — **FAIL**: `Should be empty, but was [0x...]` at `businesshours_test.go:309` (one pending row scheduled for the own-device sender), matching the appendix's RED.
- Both tests PASS on the fix (see gates above). The `/tmp` copy was deleted afterwards.

### Worktree-state note (reviewer-caused, repaired)

- The `/tmp` copy was made with `cp -a` of a linked worktree, so its `.git` file pointed at the same worktree gitdir as the real worktree — my `git checkout d7405f5 -- ...` inside the copy therefore updated the **shared index** (staged the pre-fix versions) while leaving the real worktree files untouched. I caught this via `git status` (`MM` on the 3 production files), repaired it with `git reset -q` in the real worktree (index back to HEAD, worktree files untouched), and verified afterwards: `git status` clean, `git diff HEAD` empty, HEAD still `ad031a2`, `git diff d7405f5..HEAD --stat` still the 5-file review package. No branch, push, merge, or PR action taken.

## 6. What was not checked

- Live behaviour against a real WhatsApp device / remote gateway (no gateway in the review env); the remote away-reply send remains verified only through the already-tested `SendText` remote branch, as in the previous review.
- Live smoke boot — not re-run; neither fix changes runtime wiring (I-1 is store-internal transaction mechanics; I-2 fills one field on an existing call path), same reasoning as the fix-round appendix.
- `scripts/rebuild-lite-ui.sh --check` — not re-run; the diff touches no UI files. The appendix records it passing; I did not independently verify it.
- Concurrent-claim behaviour under production pool settings (`MaxOpenConns(1)` serializes writes in production, as the appendix notes) — the test proves transaction-level atomicity, which is the property Lite guarantees; production pool behaviour is defence-in-depth on top of it.
