# Review — PR18 / Task 18: Groups unread badge cleanup (R-E3, spec D32)

- Branch: `feat/lite-pr18-badge-cleanup`, base `d8b2bec` (main @ PR17 merge), head `ca8740e`
- Worktree: `~/workspace/gowa-unified-pr18` — single commit `ca8740e` on top of `d8b2bec`, `git status` clean
- Review package: `.superpowers/sdd/2026-12-11-single-binary/review-d8b2bec..ca8740e.diff`
- Reviewer date: 2026-12-12 ~01:30 EET
- Spec: D32 (R-B1–R-B6) + §2.11; plan Task 18

## Verdict: GO

No Critical or Important findings. The change does exactly what D32 asks, the
three new tests pass, and the gates are green except the known sandbox-only
sticker failure. The one real gap — pre-existing stale rows in a tenant that
never removes another device are never cleaned — is adjudicated below as
verdict **(a) acceptable as-is, deferred follow-up**, with exact ledger wording.
It is NOT a merge blocker: R-B4 explicitly permits the removal-only trigger,
and the D30-exception fix belongs to a follow-up PR + owner decision, not
silent work in this PR.

## Critical

None.

## Important

None.

## Minor (deferred to final triage — do not block)

1. **Prune-error path is untested** — `service/devices.go:1172-1180`
   (`pruneRemovedDeviceCache`): the fail-silent error branch (log + return)
   has no test; the store method's error path would need a broken DB to
   exercise. Why it matters: only the log line proves the failure mode, and
   a future refactor could turn the silent failure into a loud one
   unnoticed. Smallest fix (follow-up, not this PR): a test with a closed
   store asserting `DeleteDevice` still succeeds when the prune errors.
2. **Prune DELETE has no `tenant_id`-first index on `cached_messages`**
   — `store/events.go:274-286`. Existing indexes start with
   `connection_id` / `seq`, so the DELETE scans the tenant's cached rows
   (the `NOT EXISTS` side is indexed via `idx_tenant_devices_tenant_id`).
   Why it matters: only at scale; this is a cache table and the prune runs
   only on device removal, so it is fine today. Smallest fix (follow-up, if
   the table grows): `CREATE INDEX ... ON cached_messages(tenant_id)`.
   [مرجح] it is a non-issue at current volumes — no measurement taken.

## Observations (non-blocking notes)

1. **The prune inherits the `device_id`-only identity model — correctly.**
   `tenant_devices` has no `connection_id` column
   (`store/migrations.go:250-256`), so R-B2's
   `(tenant_id, connection_id, device_id)` triple reduces to
   `(tenant_id, device_id)`, exactly as the implementer records. The DELETE
   therefore matches `UnmapDevice`'s own keying
   (`store/tenancy.go:696-702`) — no new semantics introduced. Corollary
   [مرجح]: if the same storage id were ever live on a second connection
   (same account paired via embedded + remote gateway), removing it from
   one connection would prune its rows tenant-wide, because `UnmapDevice`
   already drops the single mapping row; ingest re-caches on new messages.
   Pre-existing model, not a PR18 regression — no action.
2. **Removal outside Lite bypasses both mapping and prune — pre-existing.**
   The only `UnmapDevice` callers are the three `DeleteDevice` paths
   (`service/devices.go:1123,1135,1159`), and the only `DeleteDevice`
   caller is `handler/devices.go:126`. A device deleted through GOWA's own
   (non-Lite) API would leave both its mapping row and its cached rows,
   and no prune would fire. That gap predates PR18 (the mapping would go
   stale the same way) and the periodic-sweep follow-up below is the fix
   for it too — no action in this PR.
3. **`MigrateDeviceMapping` cannot orphan live rows** — verified
   (`store/tenancy.go:654-692`): it moves the mapping alias→storage-id in
   one transaction and deletes only the old alias row; cached rows are
   keyed by the storage id, which ingest requires to resolve
   (`GetDeviceTenant`, `service/events.go:177-185`). The implementer's
   open item 2 is correct; no action. [مؤكد for the code path.]
4. **No read-time guard was added — correct per R-B2.** The owner chose
   cleaning, not filtering; the badge is fixed by deleting the rows, and
   the tests prove `GroupsUnread` 3 → 2 after the prune. Nothing to add.
5. **No secrets, no `.env`/DB/session/QR/media committed; no migration;
   no GOWA-owned file touched; no UI change.** Diff surface verified below.

## Spec conformance (D32 R-B1–R-B6 + plan Task 18) — all met [مؤكد]

- **R-B1 (location, no D30 exception):** `cached_messages` is Lite-DB-only;
  grep finds zero non-`src/internal/lite/*` references to it, and the diff
  touches only `src/internal/lite/*`. No GOWA-owned file touched. ✓
- **R-B2 (DELETE the stale rows):** one tenant-scoped `DELETE ... WHERE
  tenant_id = ? AND NOT EXISTS (tenant_devices ...)`
  (`store/events.go:274-286`); no read-time filter substituted. ✓
- **R-B3 (device-exists source):** `tenant_devices`, keyed by `device_id`
  only (no `connection_id` column); `MapDevice` refuses cross-tenant
  mapping; ingest drops events for unknown devices
  (`service/events.go:177-185`), so a cached row can only exist while its
  mapping existed. Prune deletes only rows with no mapping for that
  tenant; pruned count logged per run (dedup-job precedent). ✓
- **R-B4 (trigger):** removal hook in `DeviceService.DeleteDevice`, all
  three success paths — explicit-connection (`devices.go:1125`),
  embedded (`devices.go:1138`), remote fallback (`devices.go:1162`) —
  each after its `UnmapDevice` calls, so the just-removed device's rows
  are prunable. Tenant-wide, so each removal also cleans rows orphaned
  before this PR. The "and/or periodic cleanup" alternative was
  considered and rejected with recorded reasons (needs D30 exception —
  verified below). No new table. ✓
- **R-B5 (acceptance):** `TestPruneCachedMessagesForRemovedDevices` —
  stale gone (2 rows), live kept (group ref + direct read), tenant B
  untouched, second run a no-op (0 pruned); `TestGroupsUnreadLiveDevicesOnlyAfterPrune`
  — badge 3 → 2 live-only, tenant B still 1; `TestDeviceDeletePrunesCachedMessages`
  — delete hook end-to-end, other live device's rows survive. All pass
  (run by reviewer, see Gates). ✓
- **R-B6 (Ponytail-full, gates, no deploy):** 5 files, +200/−0, all
  Lite-side; no duplication (one store method, one 3-line helper, three
  one-line calls); no over-engineering; no existing test weakened
  (`TestDeviceDeleteUnmaps` still passes per implementer report; full
  suite green except the known failure). No migration. ✓
- **Fail-silent on prune error:** acceptable for a cleanup — the hook must
  never fail a device delete, matching the surrounding `_ = UnmapDevice`
  style; the error is logged with the tenant id
  (`devices.go:1176`). Adequate. ✓
- **RED check (spot-check by reading, per brief):**
  `PruneCachedMessagesForRemovedDevices` is absent at base
  (`git show d8b2bec:.../store/events.go | grep -c` → 0), so the three new
  tests could not have compiled before the implementation — the RED claim
  holds by construction. Not re-run as RED (would need stashing the
  implementation).

## Adjudication of the open item (brief point 2) — verdict (a)

**Question:** the prune runs ONLY on device removal. A tenant with
pre-existing stale rows that never removes another device is never cleaned.
Does that satisfy D32 R-B4/R-B5, and is the implementer's D30 claim right?

**Findings:**

1. **R-B4/R-B5 as written are satisfied [مؤكد].** R-B4: "prune when a
   device is removed (hook into the device-delete path) **and/or** a
   periodic cleanup" — the "and/or" makes the removal hook alone a
   permitted minimal trigger, and the implementer picked it with recorded
   reasons. R-B5 acceptance is conditional — "**after cleanup** the badge
   reflects the correct count" — and the tests prove exactly that
   (seed stale + live → run cleanup → stale gone, live kept, badge
   correct; tenant B untouched). Removal-only is spec-compliant.
2. **The residual gap is real and must be stated plainly.** A tenant
   whose stale rows predate this PR and that performs no further removal
   keeps its stale badge indefinitely. In particular, the owner's own
   currently-stale "1" — the defect that motivated PR18 — is **not**
   fixed by this PR alone; it is cleaned only on the next device removal
   in that tenant. This is a trigger-coverage gap, not a correctness gap
   in what was built.
3. **The D30 claim is verified [مؤكد].** Every periodic Lite job is
   started from GOWA-owned `src/cmd/rest.go`: `startLiteBackupJob()` at
   `:429` and `startLiteDedupJob(st)` at `:495` (definitions `:583-628`);
   `BusinessHours.Start` is likewise called from `rest.go`. The
   `jobs/` package only defines jobs — there is **no Lite-side periodic
   trigger** that could start a sweep without new wiring in `cmd/rest.go`.
   Under D30/HANDOFF.md C8 that wiring needs a flagged, owner-granted
   exception, and PR18 has none. The implementer was right to stop and
   flag it instead of doing it silently.
4. **A Lite-side read-path trigger technically exists and is small — but
   I do NOT mandate it in this PR.** One fail-silent call to
   `PruneCachedMessagesForRemovedDevices` inside
   `GroupService.GroupsUnread` (`service/groups.go:1164`, which already
   holds the store + tenant id) — or on device-list load — would
   self-heal the badge on next view, Lite-side only, no D30 exception.
   Against mandating it: (i) it turns a hot GET into a DELETE on every
   badge poll — a write on SQLite's single writer plus latency on nav,
   and a hidden mutation in a read path, against this codebase's
   read/write separation; (ii) R-B4 enumerates only the removal hook
   and/or a periodic job — a read-path prune is a third trigger type the
   spec does not bless, and R-B2's "one line in shared code" allowance
   covers a read-time *filter* as defense-in-depth, not a read-time
   prune; (iii) mandating it would be inventing scope the owner never
   approved. It is a legitimate candidate for the follow-up decision,
   alongside the spec-blessed periodic sweep — not a Critical/Important
   fix for this PR.
5. **No other Lite-side trigger exists.** Boot/login-time hooks would
   need the same `rest.go` wiring (auth service construction + route
   registration both live there), and per-message ingest pruning would
   run a DELETE on every inbound message. Neither is small or sane.

**Verdict: (a) acceptable as-is — record the gap as a deferred follow-up
(D30 exception for a periodic sweep, or a one-off manual prune), with the
exact ledger wording below.**

Note on the "one-off manual prune" option: no admin endpoint or CLI
exposes the store method (its only production caller is the new
`pruneRemovedDeviceCache` helper), so a one-off today means running the
equivalent `DELETE` directly against the production `gowa-lite.db`
(with a backup first), or a follow-up PR adding a trigger. The periodic
sweep (dedup-job pattern, D30 exception) is the durable fix and the one
R-B4 itself names.

**Exact wording for the ledger (deferred follow-up, PR18):**

> PR18 (D32, merged <date>): prune-on-removal only — `cached_messages`
> rows of removed devices are deleted by a hook in
> `DeviceService.DeleteDevice` (all three success paths), tenant-scoped,
> fail-silent. KNOWN GAP (deferred, not a defect in the PR): a tenant
> with pre-existing stale rows that never removes another device is
> never cleaned — its Groups badge stays stale until any device removal
> in that tenant. Follow-up needs an owner decision: (1) D30 exception
> to wire a periodic sweep in GOWA-owned `cmd/rest.go` (dedup-job
> pattern, spec R-B4's second option) in a follow-up PR, and/or (2)
> one-off manual prune of the production Lite DB (backup first; no admin
> endpoint exposes the store method). The owner's own stale "1" that
> motivated PR18 is in this gap until one of the two happens.

## Gates run (reviewer, worktree `~/workspace/gowa-unified-pr18`, from `src/`, Go 1.26.0 via `~/go/bin/go`)

- `go build -o /tmp/gowa-pr18-review .` — **clean** (BUILD_OK).
- `go vet ./...` — **clean**, no output (VET_OK).
- New tests, run by reviewer — **all PASS**:
  - `TestPruneCachedMessagesForRemovedDevices` (store, 0.03s)
  - `TestGroupsUnreadLiveDevicesOnlyAfterPrune` (service, 0.38s)
  - `TestDeviceDeletePrunesCachedMessages` (service, 0.20s; log line
    `lite devices: pruned 2 stale cached messages for tenant tnt_...`
    observed)
- `go test ./... -count=1` — run three times:
  - Run 1 (parallel): only failing package `usecase`
    (`TestStickerGIFConversionFailureCleansUp` — the known sandbox-only
    ffmpeg failure, ignored per brief).
  - Run 2 (parallel, summary): extra failures `cmd/TestMcpDocumentUpload`
    + `[build failed]` on `infrastructure/chatstorage`,
    `infrastructure/whatsapp`, `internal/lite/handler` — all four pass
    standalone on immediate rerun (chatstorage 5.7s, handler 27.6s,
    whatsapp 12.8s, `TestMcpDocumentUpload` 0.50s), i.e. parallel-load
    flakes on this 1.5-CPU sandbox, not regressions. Recorded as flakes
    with evidence, not chased, per the brief.
  - Run 3 (serial, `-p 1`, full log `/tmp/pr18-gates-run3.log`):
    **21 packages ok, 1 FAIL (`usecase` — the known sticker test only)**.
    `internal/lite/{store,service,jobs,handler,ws,ui}` all ok
    (service 68.7s, handler 27.8s, store 3.8s).
- No load flakes in run 3; no unrelated test failed once and passed on
  rerun except the four run-2 flakes above, each re-verified standalone.

## Diff surface verified

- `git diff d8b2bec..ca8740e --stat`: **5 files, +200/−0**, all under
  `src/internal/lite/*` — matches the implementer report exactly:
  `service/devices.go` (+22), `service/devices_test.go` (+38),
  `service/groups_test.go` (+48), `store/events.go` (+23),
  `store/events_test.go` (+69).
- `grep -rn cached_messages src/ --include="*.go" -l | grep -v internal/lite`
  → no non-Lite files. No GOWA-owned file touched; no D30 exception
  needed or used. No migration file changed. No secrets/`.env`/DB/
  session/QR/media in the diff; `git status` clean apart from the
  single commit `ca8740e`.
