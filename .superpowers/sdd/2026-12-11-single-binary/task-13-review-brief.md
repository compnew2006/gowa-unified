# Task 13 review brief — PR13: business hours

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr13-business-hours`, commit `d7405f5`, base `main @ ac5b140`. Worktree: `~/workspace/gowa-unified-pr13`.
- Review package: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/review-ac5b140..d7405f5.diff` (2,273 lines, 16 files, +2075/−9).
- Implementer's report: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-report.md` — read it fully first.
- Original brief: `task-13-brief.md`. Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 13. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D7, D13–D20 tenancy).
- Lite source (behaviour oracle ONLY): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: requesting-code-review, verification-before-completion, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before reviewing. Go commands run from `src/`.

## Your job

Review the branch for **spec-conformance first, then code quality**. Verdict: GO or NEEDS FIXES, with findings ranked Critical / Important / Minor. A Critical or Important finding blocks the merge and goes to a fix round; Minors are recorded as deferred for the final whole-branch review triage — do NOT ask the implementer to fix Minors now.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before reviewing. You MUST flag unnecessary new code — a new file, new abstraction, new option, or "for later" code the task did not require — and send it back as an Important finding (or Critical if it is large). The implementer claims a trim pass in report §9; verify it: check for dead code, duplicate helpers, and abstractions with a single caller. NEVER use ultra (do not question the owner's ordered scope) or lite (no questions to the owner). NEVER demand cuts to tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic — those outrank any size saving.

## What to verify (checklist)

1. **Spec/plan conformance**: GET/PUT `/api/accounts/:deviceId/business-hours` exist with the right gates (`accounts:read` / `accounts:write`); migration 011 creates exactly the 6 PR13-owned tables with `tenant_id` NOT NULL; no other tables re-created; `device_daily_reset_settings` and `call_auto_reject_logs` are schema-only as claimed (no routes, no service behaviour).
2. **Tenancy (highest risk)**: every query tenant-scoped; cross-tenant access → 404 (not 403). Verify the cross-tenant tests are genuine. Trace at least one read path and one write path by hand. Check the system-scope `ListPendingAwayReplies` (boot re-arm only): confirm the fire path re-checks each row under its own `tenant_id` before sending, so a cross-tenant row can never be fired by the wrong tenant.
3. **Lite fidelity**: spot-check the implementer's Lite citations against the Lite source (do not take file:line claims on trust) — especially: validation bounds (offset −720..840, variants 1–4 × 1–1000, delays 0..60, ≤14 windows, 24:00 end, overnight split); defaults (offset 180, delays 2/5, Sat–Thu 08:00–15:00 + 16:00–24:00, Fri 16:00–24:00); fail-silent empty/invalid windows; 12h cooldown reserved at schedule time; variant rotation (never repeats last); `{open_time}` rendered fresh at send time; fire re-checks + no-retry drop.
4. **The two rulings**: (a) timezone = device `utc_offset_min` (default 180) — verify no server-timezone reading sneaks in; (b) enforcement point = inbound-message hook after persistence in `EventIngest.Ingest` (WS + webhook alike), no send-path enforcement — verify the hook is actually invoked on both paths and that edits do not re-trigger.
5. **Wiring risks**: `ingest.Start()` moved after the hook is set — verify no event can be enqueued before the hook is wired and the shutdown order (stop func before `ingest.Stop()`) is correct. `BusinessHoursService.Start()` re-arms pending rows at boot — verify overdue rows fire immediately and future rows keep remaining delay, and that stop disarms all timers.
6. **Sender + idempotency**: the away-reply send goes through `SendService.SendText` with idempotency key `away-reply-<pending id>` — verify a retried fire never double-sends, and that the sent message is persisted once (not twice — the report claims `SendText` already caches; verify).
7. **Internal-number deviation**: Lite passes the relay's full set of upstream devices' own JIDs; Go checks the sender against the device mapping instead — verify the check actually covers the device itself plus other mapped devices, and that a legitimate customer JID can never resolve to a mapped device.
8. **Surgical injection**: only `src/cmd/rest.go` modified outside `src/internal/lite/*` (+29/−1 mount only); no GOWA behaviour changed; no feature removed; `git merge upstream/main` stays possible. Verify the diff surface matches the report §8. Verify the 7 pre-existing store test files changed only the schema-version assertion (10→11).
9. **Gates**: run `go build`, `go vet`, and the scoped Lite tests from `src/` yourself (do not modify the worktree). Run the full suite once if time allows; the known sandbox-only `usecase/TestStickerGIFConversionFailureCleansUp` failure is out of scope, and a single load flake that passes standalone is not a finding — record it with evidence.
10. **Tests**: new non-trivial logic has tests; RED→GREEN evidence in the report is plausible; no weakened tests. Check the zero-delay timer race fix (5-minute delay in tests) is a test-only change, not a production behaviour change.
11. **License**: nothing in the PR describes the vendored Lite UI as MIT (GOWA is MIT; the UI is Proprietary — see `NOTICE.md` on main). Flag any "both MIT" wording.
12. **Deferrals in report §10**: assess each — daily-reset routes, call auto-reject routes, inbox-policy + close-ratings settings (PR15), close-rating prompt send (PR15), remote-connection away-reply send (unexercised live — confirm the remote path is genuinely the already-tested `SendText` remote branch, not a new untested path).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-review.md` with: verdict (GO / NEEDS FIXES), per-finding status with file:line evidence, Ponytail assessment (what was checked, any unnecessary code found), gates you ran + results, and anything you did not check. Do NOT push, merge, or modify the branch. Do NOT open a PR.
