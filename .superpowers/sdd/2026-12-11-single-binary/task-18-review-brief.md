# Review brief — Task 18 / PR18: Groups unread badge cleanup (R-E3, spec D32)

You are the REVIEWER for PR18 of the gowa-unified project. You do NOT write code
and you do NOT fix anything — you review, judge, and report. If you find issues,
list them with severity; the coordinator decides the fix round.

## What to review

- **Worktree:** `~/workspace/gowa-unified-pr18` (branch `feat/lite-pr18-badge-cleanup`)
- **Base:** `d8b2bec` (main @ PR17 merge) — **Head:** `ca8740e`
- **Review package:** `.superpowers/sdd/2026-12-11-single-binary/review-d8b2bec..ca8740e.diff`
  (also readable via `git diff d8b2bec..ca8740e` in the worktree)
- **Implementer report:** `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-18-report.md`
- **Spec:** `docs/superpowers/specs/2026-12-11-single-binary-design.md` — decision **D32
  (R-B1–R-B6)** + §2.11 criterion 11 + §5 checklist row.
- **Plan:** `docs/superpowers/plans/2026-12-11-single-binary.md` — **Task 18**.
- **Change (claimed):** 5 files, +200/−0, all in `src/internal/lite/*`:
  `Store.PruneCachedMessagesForRemovedDevices(ctx, tenantID)` (tenant-scoped DELETE
  of `cached_messages` rows whose `device_id` has no `tenant_devices` row for that
  tenant), hooked into `DeviceService.DeleteDevice` at all three success paths
  (explicit-connection, embedded, remote fallback). Fail-silent, logs pruned count.
  3 new tests (store prune, `GroupsUnread` 3→2 live-only, `DeleteDevice` hook),
  TDD RED→GREEN claimed.

## Review order (spec-conformance FIRST, then code quality)

1. **Spec conformance (D32 R-B1–R-B6 + plan Task 18):** does the change do exactly
   what the spec says — badge reflects the correct count after cleanup; NO messages
   of existing devices deleted; regression test proves it; tenant scoping (cross-
   tenant rows untouched); no migration; no GOWA-owned file touched (D30 — verify
   with `git diff d8b2bec..ca8740e --stat` and grep for `cached_messages` outside
   `src/internal/lite/*`).
2. **Adjudicate the implementer's open item (the main judgment call):** the prune
   runs ONLY on device removal. Pre-existing stale rows in a tenant that never
   removes another device are NOT cleaned by any hook. The implementer claims a
   periodic `jobs/` sweep would need wiring in GOWA-owned `cmd/rest.go` (D30
   exception, which PR18 does not have). Judge:
   - Does prune-on-removal-only satisfy D32 R-B4/R-B5 (badge correct after cleanup)
     for a tenant that already has stale rows and performs no further removal?
   - Verify the implementer's D30 claim (is there really no Lite-side trigger —
     e.g. pruning on the `GroupsUnread` read path or on device-list load — that
     avoids touching a GOWA-owned file?). If a Lite-side trigger exists and is
     small, say so explicitly; if none exists without a D30 exception, say so.
   - Verdict on this item must be one of: (a) acceptable as-is — record the gap
     as a deferred follow-up (D30 exception or one-off manual prune) with the
     exact wording for the ledger; (b) MUST FIX in this PR (Critical/Important)
     with the concrete smallest fix; (c) acceptable with a narrower scope note.
   - Do NOT invent a new scope: if the fix needs a D30 exception, that is a
     follow-up PR + owner decision, not silent work in this PR.
3. **Correctness of the device-existence source:** `tenant_devices` is keyed by
   `device_id` only (no `connection_id` column); `cached_messages.device_id` is the
   storage identity (spec D7). Verify the DELETE cannot remove rows of a live
   device — check every writer/reader of both tables in the diff's reach, and the
   ingest guard (`GetDeviceTenant`, `service/events.go:177-185`). Check the three
   `DeleteDevice` success paths really all call the prune, and what happens on a
   prune error (fail-silent — is that acceptable for a cleanup, and is the log
   adequate?).
4. **Tests:** run the new tests; verify they fail without the fix (spot-check by
   reading, or actually run RED if cheap). Verify tenant isolation in the tests
   (tenant B untouched), idempotency, and that no existing test was weakened.
5. **Ponytail-full (owner order):** smallest change that fully solves the task;
   reuse-first; flag ANY unnecessary new code, duplication, or over-engineering
   and send it back. Never cut tenant isolation, auth, validation, error handling,
   security, or tests for non-trivial logic.
6. **Gates (run them yourself in the worktree, from `src/`):** `go build`, `go vet`,
   `go test ./...` (full suite). Known sandbox-only failure to IGNORE:
   `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable
   in this sandbox; GitHub-runner CI is the arbiter — do NOT weaken `lite-ci.yml`,
   do NOT fix it inside this PR). A load flake (one unrelated test failing once,
   passing standalone and on rerun) is recorded as a flake with evidence, not
   chased. Also verify: no secrets, no `.env`/DB/session/QR/media committed,
   `git status` clean apart from the implementer's commit.

## Deliverable

Write your review to:
`~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-18-review.md`
(force-add applies — the file is under ignored `.superpowers/`; write it anyway,
the coordinator commits it.)

Structure: Verdict (**GO** or **NEEDS FIXES**), then findings grouped as
**Critical** (blocks merge), **Important** (must fix before merge), **Minor**
(deferred to final triage — list them, do not block), **Observations** (non-blocking
notes). For each finding: file:line, what is wrong, why it matters (spec clause
or concrete failure), and the smallest fix. End with: gates run + results, diff
surface verified, and the adjudication of the open item (point 2 above) with its
verdict (a/b/c).

## Rules

- Review only. Do NOT edit any file except your review file. Do NOT commit, push,
  or open a PR.
- Do NOT touch `~/workspace/Gowa-Lite` or the upstream repo. Do NOT deploy anything.
- If you cannot verify something, say exactly what and why — do not assert it.
- Confidence labels where a judgment is not code-proven: [مؤكد] / [مرجح] / [تخمين].
