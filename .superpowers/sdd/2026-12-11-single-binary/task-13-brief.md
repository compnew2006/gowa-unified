# Task 13 brief — PR13: business hours

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr13-business-hours`, base `main @ e9429b7` (PR12 merged, PR #13).
- Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 13. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D7, D13–D20 tenancy).
- Lite source (UI + behaviour oracle ONLY, never copy its backend): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: test-driven-development (RED → GREEN → refactor), verification-before-completion, requesting-code-review, finishing-a-development-branch, using-git-worktrees, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before coding. Go commands run from `src/`.
- Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Hard constraints

1. From Gowa-Lite take ONLY the UI. Lite backend features are reimplemented in Go.
2. Surgical injection: do NOT modify existing GOWA files except minimal wiring (`src/cmd/rest.go` mount only). New code only in `src/internal/lite/*`. `git merge upstream/main` must stay possible.
3. No feature removed from either project. No live deploy, no live changes.
4. TDD: failing test first (RED), minimal code (GREEN), refactor. Gates per step: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), live smoke boot (login page + `/health`, no pairing).
5. No secrets in the repo, ever.
6. Tenancy (R-T3/R-T4): every Lite table created here carries `tenant_id` NOT NULL; every query tenant-scoped; cross-tenant access → **404** (not 403). Include a cross-tenant leak test (tenant B's business-hours rules → 404 for tenant A).
7. Pre-existing sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable) is OUT of scope; GitHub-runner CI is the arbiter. Do NOT weaken `lite-ci.yml` and do NOT fix the upstream sticker test inside this PR.
8. Known sandbox load flakes: a full-suite run occasionally fails once on an unrelated test (`TestMcpDocumentUpload` i/o timeout, `TestScheduleInboxRoutes`) which then passes standalone — rerun the failing package alone before treating it as real.
9. License: GOWA is MIT; the vendored Gowa-Lite UI is Proprietary (evaluation only — see `NOTICE.md` and `src/internal/lite/ui/LICENSE-GOWA-LITE`). Never write "both MIT" or describe the UI as MIT in any text you add.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before coding. Smallest change that fully solves the task; reuse-first ladder — existing GOWA usecase/domain/infrastructure helper first, then stdlib/platform, then installed dep, then one line, then minimum code; deletion beats addition; bug fix at the root cause once in shared code; new non-trivial logic leaves one small test. The plan still names the files per PR — Ponytail decides the smallest implementation inside those boundaries. NEVER use ultra (do not question the ordered scope) or lite (no questions to the owner). NEVER cut tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic. Before committing, run a trim pass over your own code (dead code, duplicate helpers, single-use abstractions) and report what you trimmed — and what you kept, with reason.

## What to build

Per plan Task 13:

- Create `src/internal/lite/service/businesshours.go` — `BusinessHoursService`: CRUD + enforcement (outside-hours behaviour per Lite semantics — inventoried from Lite `server/routes/business-hours.ts` + its service).
- Create `src/internal/lite/handler/businesshours.go` — routes per inventory (see `src/internal/lite/ui/inventory.md`).
- Create `src/internal/lite/service/businesshours_test.go` — in-hours → allowed; out-of-hours → Lite's defined behaviour; CRUD round-trip.
- Migration 011 (next number; last was 010 in PR12): PR13-owned Lite tables, inventoried from Lite `server/db/schema.ts` — `device_business_settings`, `business_hour_windows`, `away_reply_log`, `pending_away_replies`, `device_daily_reset_settings`, `call_auto_reject_logs`. Each carries `tenant_id` NOT NULL. Update the inventory comment block atop `src/internal/lite/store/migrations.go` (PR13 owns these tables; do NOT re-create tables owned by earlier PRs).
- Mount the routes in `src/cmd/rest.go` only (extend `registerLiteAPI`; admin group stays LAST — Fiber v3 group-middleware trap, see PR4 report). Gates per inventory via PR9 RBAC (`RequirePermission` / `RequireAnyPermission`); verify the exact permission keys against Lite's route files, not from memory.

## Behaviour sources (verify, do not guess)

- Lite route file: `~/workspace/Gowa-Lite/server/routes/business-hours.ts` (routes, gates, validation).
- Lite service semantics: find the business-hours service in Lite `server/services/` (grep for `business`); cite exact files/lines in your report. Cover: windows CRUD (days/times), away-reply behaviour (variants — schema comment says "JSON array of 1-4 variants"), pending away replies, daily reset, call auto-reject logs.
- Lite schema: `~/workspace/Gowa-Lite/server/db/schema.ts` (`device_business_settings` ~:607, `business_hour_windows` ~:619, `device_daily_reset_settings` ~:494, `call_auto_reject_logs` ~:507, plus `away_reply_log` / `pending_away_replies` — find their exact lines).
- Enforcement point: determine from Lite where outside-hours behaviour is actually enforced (send path? ingest? a job?) and implement the same enforcement point in Go — or, if Lite enforces it only in its Node backend paths that have no Go equivalent yet, implement the CRUD + the enforcement hook that fits this codebase and record exactly what is enforced where (with Lite citations). Do NOT invent enforcement Lite does not have.
- Timezone: verify from Lite which timezone the windows are evaluated in (device timezone? server timezone? Riyadh?) and match it; record the ruling with citation.
- PR12 carry-over note: PR12 deferred the inbox-policy + close-ratings settings routes to PR15 — those are NOT this PR's scope. Do not pull them in.

## Steps (plan Task 13)

1. Step 1: Write failing tests for CRUD + enforcement. Include the cross-tenant test.
2. Step 2: Run tests — expect FAIL (RED evidence).
3. Step 3: Implement (minimal code to pass).
4. Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check, smoke boot (port of your choice, temp run dir, no pairing: `/health` 200, `/` Lite HTML, unauthenticated `/api` → 401, business-hours routes 401 without session, CRUD round-trip with a session, cross-tenant 404).
5. Step 5: Commit on branch `feat/lite-pr13-business-hours` (create the worktree with `git worktree add`, do NOT push, do NOT create the PR — the coordinator handles push/PR/merge after review).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-report.md` with: exact signatures implemented, migration 011 contents, Lite citations (file:line) for every behaviour decision, the enforcement-point + timezone rulings, the Ponytail trim pass (what was trimmed, what was kept and why), gates run + results (incl. RED evidence and any load flake with standalone re-run evidence), diff surface vs upstream (list modified GOWA-owned files + line counts), and anything deferred (with reason + owning PR, if any). Do NOT push or open a PR.
