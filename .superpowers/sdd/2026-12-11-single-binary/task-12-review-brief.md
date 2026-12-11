# Task 12 review brief — PR12: notes / ratings / chat lifecycle

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr12-lifecycle`, commit `6bda258`, base `main @ ed2dfda`. Worktree: `~/workspace/gowa-unified-pr12`.
- Review package: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/review-ed2dfda..6bda258.diff` (5,193 lines, 20 files, +4839/−33).
- Implementer's report: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-12-report.md` — read it fully first.
- Original brief: `task-12-brief.md`. Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 12. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D7, D13–D20 tenancy).
- Lite source (behaviour oracle ONLY): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: requesting-code-review, verification-before-completion, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before reviewing. Go commands run from `src/`.

## Your job

Review the branch for **spec-conformance first, then code quality**. Verdict: GO or NEEDS FIXES, with findings ranked Critical / Important / Minor. A Critical or Important finding blocks the merge and goes to a fix round; Minors are recorded as deferred for the final whole-branch review triage — do NOT ask the implementer to fix Minors now.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before reviewing. You MUST flag unnecessary new code — a new file, new abstraction, new option, or "for later" code the task did not require — and send it back as an Important finding (or Critical if it is large). The implementer claims a trim pass in report §9; verify it: check for dead code, duplicate helpers, and abstractions with a single caller. NEVER use ultra (do not question the owner's ordered scope) or lite (no questions to the owner). NEVER demand cuts to tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic — those outrank any size saving.

## What to verify (checklist)

1. **Spec/plan conformance**: all 21 routes exist per inventory (`chat-lifecycle.ts`, `inbox-notes.ts`, ratings endpoints) with the right gates; migration 010 creates exactly the 7 PR12-owned tables with `tenant_id` NOT NULL; no other tables re-created; `GET /api/me/ratings` implemented.
2. **Carry-overs closed**: PR5 route deferrals (archive/pin/block/clear/delete) implemented; PR7 CHAT_DELETED/redaction behaviour matches Lite (KEEP ruling — no cancel-on-delete; new writes 404 before any write); PR10 DG-1 all 5 analytics fields wired to real counts (none left at 0, none invented); PR9 `chats:revoke` untouched.
3. **Tenancy (highest risk)**: every query tenant-scoped; cross-tenant access → 404 (not 403). Verify the cross-tenant test is genuine (tenant B's rows invisible to tenant A across notes/ratings/lifecycle). Trace at least one read path and one write path by hand.
4. **Lite fidelity**: spot-check the implementer's Lite citations against the Lite source (do not take file:line claims on trust) — especially: the supervisor correction (`hasSupervisorView` includes the admin role, `chat-lifecycle-shared.ts:36`, `rbac.ts:291-293`); notes-on-pending denial; GET-notes-on-deleted-chat 200-empty; close/reopen no-op rules; rating idempotency; bulk max-100/dedupe; archive/pin/block/clear/delete local-vs-remote rules.
5. **The two smoke-found fixes**: (a) `callEmbeddedChatState` recovers ONLY `ErrNotConnected`/`ErrNotLoggedIn` panics — verify no other panic is swallowed and the recovery cannot mask a real bug; (b) `decodeRouteParam`/`lifeTarget` — verify every one of the 16 chat routes decodes, and that invalid encoding → 400 (not a panic or 500).
6. **Deadlock fix**: `UpdateConversationNote` no longer queries `s.db` inside `withTx` (store is `MaxOpenConns(1)`) — verify no other PR12 store method does the same.
7. **Surgical injection**: only `src/cmd/rest.go` modified outside `src/internal/lite/*` (+8 mount lines); no GOWA behaviour changed; no feature removed; `git merge upstream/main` stays possible. Verify the diff surface matches the report §8.
8. **Gates**: run `go build`, `go vet`, and the scoped Lite tests from `src/` yourself (do not modify the worktree). Run the full suite once if time allows; the known sandbox-only `usecase/TestStickerGIFConversionFailureCleansUp` failure is out of scope, and a single load flake that passes standalone is not a finding — record it with evidence.
9. **Tests**: new non-trivial logic has tests; RED→GREEN evidence in the report is plausible; no weakened tests (check the rewritten access-matrix tests still assert the same rules via `ListNotes` redaction).
10. **License**: nothing in the PR describes the vendored Lite UI as MIT (GOWA is MIT; the UI is Proprietary — see `NOTICE.md` on main). Flag any "both MIT" wording.
11. **Coordinator flags in report §11**: assess each — (1) pre-existing `%40` gap in inbox/schedules/groups handlers (confirm it is real and out of PR12 scope, don't demand it here); (2) deferred `MarkChatRead` redacted reply (confirm the deferral is reasonable); (3) supervisor correction (verify the Lite citations; if the correction is wrong, that is Critical).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-12-review.md` with: verdict (GO / NEEDS FIXES), per-finding status with file:line evidence, Ponytail assessment (what was checked, any unnecessary code found), gates you ran + results, and anything you did not check. Do NOT push, merge, or modify the branch. Do NOT open a PR.
