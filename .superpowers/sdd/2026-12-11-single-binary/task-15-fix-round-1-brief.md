# Task 15 fix round 1 brief — PR15: backups + settings

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr15-backups-settings`, worktree `~/workspace/gowa-unified-pr15`, head commit `2bf7c6d` (base `main @ 5a9d125`).
- Implementer report: `task-15-report.md` (same SDD dir). Original brief: `task-15-brief.md`.
- Review: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-15-review.md` — read it fully first. Verdict: **NEEDS FIXES** — 0 Critical, 2 Important, Minors enumerated M1–M13 (the review header says "12 Minor" but enumerates 13 labels; treat all 13 as recorded).
- Skills: test-driven-development (RED → GREEN → refactor), verification-before-completion, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before coding. Go commands run from `src/` (worktree `src/`).
- Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Hard constraints (unchanged)

1. From Gowa-Lite take ONLY the UI. No Lite backend code copied.
2. Surgical injection: no existing GOWA file modified except minimal wiring. New code only in `src/internal/lite/*`.
3. No feature removed. No live deploy, no live changes.
4. TDD: failing test first (RED), minimal code (GREEN), refactor.
5. No secrets in the repo, ever.
6. Tenancy (R-T3/R-T4): cross-tenant access → **404** (not 403).
7. Pre-existing sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` is OUT of scope; GitHub-runner CI is the arbiter. Do NOT weaken `lite-ci.yml` and do NOT fix the upstream sticker test.
8. License: GOWA is MIT; the vendored Gowa-Lite UI is Proprietary. Never write "both MIT" or describe the UI as MIT.

## Ponytail (owner order, full level)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before coding. Smallest change that fully solves each finding; reuse-first ladder; deletion beats addition; bug fix at the root cause once in shared code; new non-trivial logic leaves one small test. NEVER cut tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic. Before committing, run a trim pass over your own changes and report what you trimmed.

## Fix — exactly these 5 findings (review § Important + M2/M4/M5)

1. **I1** (`service/settings.go:304`): `TestGowaSettings` credential reuse uses raw string equality; Lite reuses by same-origin (`server/security.ts:79-84`, `hasSameOrigin` `:71-77`). Implement same-origin comparison in Go (parse both URLs, compare scheme+host+port; true when either side is empty, mirroring Lite) and normalise the body URL the same way `gowaConfig` normalises the saved one before comparing. Add a test: saved `http://127.0.0.1:3000` with creds, test body `http://127.0.0.1:3000/` → probe receives the saved username/password.
2. **I2** (`service/settings.go:165-166`): `gowaConfig` legacy branch falls back to env on a stored-but-empty key; Lite uses presence (`??`, `server/db/config-repo.ts:80-99`). Key off presence (`hasURL`/`hasUsername`, already computed) instead of non-emptiness, e.g. `url = storedURL; if !hasURL { url = env }`, then trim + strip trailing slashes as now. Add a test: store `gowa_url=""` with `GOWA_URL` set in the environment → GET returns `""`. (The password branch is correct as written.)
3. **M2**: empty-patch PUT on close-ratings / call auto-reject succeeds; Lite 400s (`server/validation/schemas.ts:193-203,205-...`). Return `&ValidationError{Msg: "يرجى تحديد إعداد واحد على الأقل للتحديث"}` when all patch fields are absent (`enabled == nil && prompt == nil`; `enabled == nil && replyMessage == nil && !resetMessage`). (The inbox-policy PUT is fine — no such refine in Lite.)
4. **M4** (`jobs/backup.go:119`): backup filename stamp hardcodes milliseconds as literal `000`. Format with real milliseconds (Lite `scripts/backup-db.ts`: real ISO instant with `:`/`.` replaced).
5. **M5** (`jobs/backup_test.go:231-245`, `TestPreMigrationHookRunsBeforeMigrations`): the failing-hook branch never asserts the failed open left zero migrations applied. After the failed `OpenLiteDB`, open the file and assert `COUNT(*) FROM schema_migrations == 0` before re-opening.

## Do NOT fix (deferred to the final whole-branch review triage)

M1 (test-endpoint envelope + report line), M3 (`prompt` alias), M6 (policy exemption broader than Lite), M7 (rating reply marked unread), M8 (`''`-connection fallback comment), M9 (plaintext password auto-upgrade), M10 (`WithBackupNow` dead API), M11 (redundant nil-check), M12 (first-enabled ordering tie-break), M13 (non-atomic policy enforcement — reviewer's recommended disposition is to document it as a known race, not fix it here). Do not touch these; the coordinator records them in the ledger for final triage.

## D4 acceptance check (owner defect, verify — do not expand scope)

The owner reported (local testing, main @915de0f) that the inbox-policy setting is visible to a tenant admin but its load returns 403. The routes are this PR's (deferred from PR12). Verify as part of this round: a tenant admin (not super-admin) `GET /api/settings/inbox-policy` returns 200 with the policy. Extend a test proving it if no test covers it. If it still fails, do NOT silently expand scope — fix the gate only if the gate is wrong per Lite (`RequireAnyPermission("chats:read","settings:read","settings:write")`); otherwise report it as a blocker in your fix report and stop.

## Steps

1. Step 1: Write failing tests for I1, I2, M2, M4, M5 (+ the D4 tenant-admin load if uncovered).
2. Step 2: Run tests — expect FAIL (RED evidence).
3. Step 3: Implement (minimal code to pass).
4. Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), smoke boot if any behaviour needs it (port of your choice, temp run dir, no pairing).
5. Step 5: Commit on branch `feat/lite-pr15-backups-settings` (same worktree, same branch — do NOT push, do NOT create the PR — the coordinator handles push/PR/merge after re-review).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-15-fix-round-1-report.md` with: each finding addressed (file:line, what changed, RED→GREEN evidence), the D4 verification outcome, gates run + results (incl. any load flake with standalone re-run evidence), and anything you could not fix (with reason). Do NOT push or open a PR.
