# Task 12 brief — PR12: notes / ratings / chat lifecycle

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr12-lifecycle`, base `main @ 0e5e835` (PR11 merged, PR #12).
- Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 12. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D7, D13–D20 tenancy).
- Lite source (UI + behaviour oracle ONLY, never copy its backend): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: test-driven-development (RED → GREEN → refactor), verification-before-completion, requesting-code-review, finishing-a-development-branch, using-git-worktrees, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before coding. Go commands run from `src/`.
- Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Hard constraints

1. From Gowa-Lite take ONLY the UI. Lite backend features are reimplemented in Go.
2. Surgical injection: do NOT modify existing GOWA files except minimal wiring (`src/cmd/rest.go` mount only). New code only in `src/internal/lite/*`. `git merge upstream/main` must stay possible.
3. No feature removed from either project. No live deploy, no live changes.
4. TDD: failing test first (RED), minimal code (GREEN), refactor. Gates per step: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), live smoke boot (login page + `/health`, no pairing).
5. No secrets in the repo, ever.
6. Tenancy (R-T3/R-T4): every Lite table created here carries `tenant_id` NOT NULL; every query tenant-scoped; cross-tenant access → **404** (not 403). Include a cross-tenant leak test (tenant B's note/rating/lifecycle row → 404 for tenant A). A single missed scope leaks data — this is the highest-risk item in the PR.
7. Pre-existing sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable) is OUT of scope; GitHub-runner CI is the arbiter. Do NOT weaken `lite-ci.yml` and do NOT fix the upstream sticker test inside this PR.
8. Known sandbox load flakes: a full-suite run occasionally fails once on an unrelated test (`TestMcpDocumentUpload` i/o timeout, `TestScheduleInboxRoutes`) which then passes standalone — rerun the failing package alone before treating it as real.

## What to build

Per plan Task 12:

- Create `src/internal/lite/service/lifecycle.go` — `LifecycleService`: close/reopen/release/archive; access revokes on close/release per Lite semantics; notes CRUD; ratings read/write.
- Create `src/internal/lite/handler/lifecycle.go` — routes per inventory: `chat-lifecycle.ts`, `inbox-notes.ts`, ratings endpoints (see `src/internal/lite/ui/inventory.md`).
- Create `src/internal/lite/service/lifecycle_test.go` — close → assigned agent loses access; reopen → access returns; note CRUD; rating recorded once.
- Migration 010 (next number; last were 008+009 in PR9): PR12-owned Lite tables, inventoried from Lite `server/db/schema.ts` — `conversation_notes`, `note_edit_history`, `chat_assignments`, `chat_lifecycle_events`, `chat_device_states`, `deleted_chats`, `chat_close_ratings`. Each carries `tenant_id` NOT NULL. Update the inventory comment block atop `src/internal/lite/store/migrations.go` (PR12 owns these tables; do NOT re-create tables owned by earlier PRs).
- Mount the routes in `src/cmd/rest.go` only (extend `registerLiteAPI`; admin group stays LAST — Fiber v3 group-middleware trap, see PR4 report). Gates per inventory via PR9 RBAC (`RequirePermission` / `RequireAnyPermission`); verify the exact permission keys against Lite's route files, not from memory.

## Carry-overs this PR must close (do not defer again)

1. **PR5 route deferrals** (R12): archive/pin/block/clear/delete belong to PR12 — implement them here per Lite's `inbox-chats.ts` semantics (this PR, not a later one).
2. **PR7 CHAT_DELETED + content redaction**: when a chat is deleted, schedules targeting it / cached content handling per Lite semantics — implement the Lite behaviour here (cancel-on-delete vs keep: follow Lite's verified source; record the ruling + Lite citation in your report).
3. **PR10 DG-1 wiring**: `openChats`, `waitingChats`, `closedToday`, `assignedNow`, per-agent `closedToday` in analytics are currently documented 0 placeholders — wire them to the new `chat_assignments` / `chat_lifecycle_events` tables in this PR (AnalyticsService reads them; no invented figures — if a figure cannot be derived soundly, keep it 0 and say so in the report with the reason).
4. **PR3 ownership**: implement `GET /api/me/ratings` here (excluded from PR3 by preflight ruling).
5. **PR9 context**: `chats:revoke` is already implemented in PR9 (`RevokeMessage` bypass) — do not re-implement; verify the lifecycle routes do not break it.

## Behaviour sources (verify, do not guess)

- Lite route files: `~/workspace/Gowa-Lite/server/routes/chat-lifecycle.ts`, `~/workspace/Gowa-Lite/server/routes/inbox-notes.ts`, plus the ratings endpoints (find them in Lite `server/routes/` — grep for `ratings`).
- Lite schema: `~/workspace/Gowa-Lite/server/db/schema.ts` (the 7 tables above, incl. indexes and the `chat_close_ratings` partial indexes).
- Lite service semantics for close/reopen/release/archive + assignment revocation: grep Lite `server/services/` for the lifecycle/assignment logic; cite the exact files/lines in your report.
- PR6 R15 decision stands: VERIFY embedded, remote gateway call is itself the verification — apply the same rule to any lifecycle mutation that touches a remote device.
- Close semantics: closing a chat revokes the assigned agent's access (implicit-access rule from the PR9 RBAC model: access derives from the open assignment; release/close/reassign/delete revokes it). Reopen restores access. Deleted-chat resurrection must NOT restore old access (same rule as the unmerged admin-assign design).
- Ratings: a rating is recorded once per close (idempotency — a second rating for the same close does not create a duplicate; follow Lite's `chat_close_ratings` semantics incl. `pending`/`queued`/`rated` states).

## Steps (plan Task 12)

1. Step 1: Write failing tests for close/revoke, reopen/restore, notes, ratings. Include the cross-tenant test.
2. Step 2: Run tests — expect FAIL (RED evidence).
3. Step 3: Implement (minimal code to pass).
4. Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check, smoke boot (port of your choice, temp run dir, no pairing: `/health` 200, `/` Lite HTML, unauthenticated `/api` → 401, lifecycle routes 401 without session, close/reopen flow with a session).
5. Step 5: Commit on branch `feat/lite-pr12-lifecycle` (create the worktree with `git worktree add`, do NOT push, do NOT create the PR — the coordinator handles push/PR/merge after review).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-12-report.md` with: exact signatures implemented, migration 010 contents, Lite citations (file:line) for every behaviour decision, the CHAT_DELETED ruling, DG-1 wiring outcome per field, gates run + results (incl. RED evidence and any load flake with standalone re-run evidence), diff surface vs upstream (list modified GOWA-owned files + line counts), and anything deferred (with reason + owning PR, if any). Do NOT push or open a PR.
