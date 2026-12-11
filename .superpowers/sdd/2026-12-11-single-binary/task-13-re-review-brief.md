# Task 13 scoped re-review brief — PR13 fix round 1/5

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr13-business-hours`, fix commit `ad031a2`, FIX_BASE (what the previous review saw) `d7405f5`. Worktree: `~/workspace/gowa-unified-pr13`.
- Review package: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/review-d7405f5..ad031a2.diff` (227 lines, 5 files, +142/−10).
- Previous review: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-review.md` (verdict NEEDS FIXES: I-1, I-2; Minors M-1–M-7 deferred).
- Fix-round appendix: appended to `task-13-report.md` ("Appendix — Fix round 1/5").
- Lite source (behaviour oracle ONLY): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: requesting-code-review, verification-before-completion. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before reviewing. Go commands run from `src/`.

## Your job

Scoped re-review of fix round 1/5 ONLY. Verdict: GO or NEEDS FIXES (further round). Check exactly these items:

1. **I-1 — claim atomicity**: the claim now runs in a `BEGIN IMMEDIATE` transaction via the new `withImmediateTx` helper. Verify: (a) the helper is correct — dedicated connection, explicit BEGIN IMMEDIATE / COMMIT / ROLLBACK on every path (no leaked connection, no un-rolled-back tx on error, no commit-after-rollback); (b) the claim body is unchanged apart from the tx plumbing (`*sql.Tx` → `*sql.Conn`); (c) the 30s busy timeout genuinely lets a second BEGIN IMMEDIATE wait rather than fail; (d) the new `TestClaimPendingAwayReplyConcurrent` is a real concurrency test — two Store handles on one file DB, 8 goroutines behind a barrier, 10 rounds, exactly one pending row per round — and it actually fails on the old code (the appendix claims RED evidence `database is locked` / SQLITE_BUSY_SNAPSHOT with the fix stashed; reproduce the RED yourself if you can do so cheaply by stashing the fix in a /tmp copy — do NOT modify the worktree); (e) no schema change was needed and none was made.
2. **I-2 — DeviceOwnJID wired**: `HandleIngestEvent` now passes `DeviceOwnJID: evt.DeviceID`. Verify: (a) the branch at the use site can now fire; (b) wiring it cannot weaken the `GetDeviceTenant` check (webhook-path alias can never equal a sender JID — confirm by tracing what `evt.DeviceID` is on each path); (c) the new `TestBusinessHoursHandleIngestEventOwnDevice` test genuinely fails on old code and passes on the fix (reproduce RED in a /tmp copy if cheap); (d) the stale struct comment was corrected.
3. **Scope**: only I-1/I-2 touched — confirm M-1–M-7 are untouched (grep the diff for parseHHMM, fire error paths, variant guard, JID normalization, PUT decode, Start() error handling, schema-only table defaults) and no other behaviour changed.
4. **No new breakage**: run `go build`, `go vet`, and the scoped Lite tests from `src/` yourself (do not modify the worktree). Run the full suite once if time allows; the known sandbox-only `usecase/TestStickerGIFConversionFailureCleansUp` failure is out of scope, and a single load flake that passes standalone is not a finding — record it with evidence.
5. **Ponytail**: the new `withImmediateTx` helper is new shared code — verify it is the minimum that works (no abstraction beyond what the claim needs) and that it has no other caller that would have been better served by an existing helper. Flag any unnecessary new code.

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-re-review.md` with: verdict (GO / NEEDS FIXES), per-finding status (ADDRESSED / NOT ADDRESSED) with file:line evidence, gates you ran + results, and anything you did not check. Do NOT push, merge, or modify the branch. Do NOT open a PR.
