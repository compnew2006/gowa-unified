# Task 15 brief — PR15: backups + settings

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr15-backups-settings`, base `main @ 935cee9` (PR14 merged, PR #15).
- Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 15. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D10 backups, D13–D20 tenancy).
- Lite source (UI + behaviour oracle ONLY, never copy its backend): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: test-driven-development (RED → GREEN → refactor), verification-before-completion, requesting-code-review, finishing-a-development-branch, using-git-worktrees, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before coding. Go commands run from `src/`.
- Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Hard constraints

1. From Gowa-Lite take ONLY the UI. Lite backend features are reimplemented in Go.
2. Surgical injection: do NOT modify existing GOWA files except minimal wiring (lite startup path only, to start the backup job + hook the pre-migration backup into the migration runner). New code only in `src/internal/lite/*`. `git merge upstream/main` must stay possible.
3. No feature removed from either project. No live deploy, no live changes.
4. TDD: failing test first (RED), minimal code (GREEN), refactor. Gates per step: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), live smoke boot (login page + `/health`, no pairing).
5. No secrets in the repo, ever.
6. Tenancy (R-T3/R-T4): the `settings` KV is per-tenant — key becomes `(tenant_id, key)`; every settings read/write is tenant-scoped; cross-tenant access → **404** (not 403). The backup covers the whole tenant-scoped Lite DB (all tenants in one file); restoring it keeps tenant boundaries intact — include a test proving tenant A's data is still invisible to tenant B after a backup/restore round-trip. Platform settings under `/api/admin` (PR2) are out of scope here.
7. Pre-existing sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable) is OUT of scope; GitHub-runner CI is the arbiter. Do NOT weaken `lite-ci.yml` and do NOT fix the upstream sticker test inside this PR.
8. Known sandbox load flakes: a full-suite run occasionally fails once on an unrelated test (`TestMcpDocumentUpload` i/o timeout, `TestScheduleInboxRoutes`, `TestLifecycleHTTPBulk`) which then passes standalone — rerun the failing package alone before treating it as real.
9. License: GOWA is MIT; the vendored Gowa-Lite UI is Proprietary (evaluation only — see `NOTICE.md` and `src/internal/lite/ui/LICENSE-GOWA-LITE`). Never write "both MIT" or describe the UI as MIT in any text you add.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before coding. Smallest change that fully solves the task; reuse-first ladder — existing GOWA usecase/domain/infrastructure helper first, then stdlib/platform, then installed dep, then one line, then minimum code; deletion beats addition; bug fix at the root cause once in shared code; new non-trivial logic leaves one small test. The plan still names the files per PR — Ponytail decides the smallest implementation inside those boundaries. NEVER use ultra (do not question the ordered scope) or lite (no questions to the owner). NEVER cut tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic. Before committing, run a trim pass over your own code (dead code, duplicate helpers, single-use abstractions) and report what you trimmed — and what you kept, with reason.

## What to build

Per plan Task 15:

- Create `src/internal/lite/jobs/backup.go` — `BackupJob`: scheduled backup of `gowa-lite.db` every 6h + before migrations; retention per Lite semantics — inventoried in this task (see below).
- Create `src/internal/lite/handler/settings.go` — settings API per inventory: `GET/PUT /api/settings/gowa`, `POST /api/settings/gowa/test` (Lite `server/routes/auth.ts:46-48`, gates `settings:read` / `settings:write`).
- Create `src/internal/lite/jobs/backup_test.go` — backup file appears; content restores to an equal DB; pre-migration backup runs before a migration applies.
- Migration 013 (next number; last was 012 in PR14): the `settings` KV table, Lite's shape (`server/db/schema.ts:136-140`: `key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT`) adapted per-tenant — PK becomes `(tenant_id, key)`. Update the inventory comment block atop `src/internal/lite/store/migrations.go` (PR15 owns `settings`; do NOT re-create tables owned by earlier PRs). **Do NOT re-create `user_preferences`** — PR3 R2: it was created in migration 002 and PR15 must not re-create it.
- Mount the routes in `src/cmd/rest.go` only (extend `registerLiteAPI`; admin group stays LAST — Fiber v3 group-middleware trap, see PR4 report). Gates per inventory via PR9 RBAC.

## Behaviour sources (verify, do not guess)

- **Backup semantics — inventory from Lite:** Lite's backup tool is `scripts/backup-db.ts` (imported by `server/db/migrate-multi-gateway.ts:15`): VACUUM INTO + integrity_check, never a bare copy of the main file, into `<dbDir>/backups`, BEFORE any write; no partial backup is trusted (`migrate-multi-gateway.ts:34-38, 580-597`). Retention/rotation is `pruneBackups` in the same tool — read it and record the exact retention rule + file naming. Port the semantics to Go: use SQLite's VACUUM INTO equivalent (do NOT copy the live DB file while SQLite may be writing to it — a bare copy can be corrupt; verify your method produces a restorable DB under a write load in a test, or record why it is safe). The 6h schedule + pre-migration hook are this PR's job; the migration runner hook must run BEFORE a migration applies (prove it in a test: a migration that fails mid-way still leaves the pre-migration backup file in place).
- **Settings API:** Lite `server/routes/auth.ts:46-48` + the settings service/handler it calls (`settings.getGowaSettings` / `putGowaSettings` / `testGowaSettings` — find them in Lite `server/`). The test endpoint tests the GOWA connection — reuse PR4's gateway probe (do not build a second prober). Verify the exact request/response shapes against Lite + the vendored UI's calls (grep the UI for `/api/settings/gowa`).
- **Settings KV keys in scope:** the generic KV (`(tenant_id, key)`) must serve the keys other PRs deferred to it: `inbox_policy` (PR12), `close_rating_enabled:<pair>` / `close_rating_prompt:<pair>` (PR12, Lite `chat-close-rating.ts:39-55`), `call_auto_reject_enabled:<pair>` / `call_auto_reject_message:<pair>` (PR13, Lite `call-auto-reject.ts:43-55`). Implement the KV + the settings API; the per-feature routes that read these keys are listed under "Carry-overs" below.

## Carry-overs this PR must close (do not defer again)

1. **PR12 — inbox-policy settings routes:** `GET/PUT /api/settings/inbox-policy` (Lite `chat-lifecycle.ts:38,47`; policy defaults `auto_claim`/`block`, settings key `inbox_policy`, Lite `chat-lifecycle-policy.ts:41,94`). Also wire the send-path policy enforcement (`enforceInboxPolicyBeforeSend`) — find where Lite enforces it on send and implement the same enforcement point in Go (or record with citations why the Go send path needs no hook).
2. **PR12 — close-ratings settings routes:** `GET/PUT /api/devices/:deviceId/close-ratings` (Lite `account.ts` — find the exact routes/gates; settings keys `close_rating_enabled:` / `close_rating_prompt:`).
3. **PR12 — close-rating prompt send:** Lite queues a rating only when the close-rating setting is enabled; PR12 queues a dormant row (no WhatsApp prompt goes out; row expires after 48h). Wire the prompt send now: on close, if the setting is enabled, send the prompt (Lite `chat-close-rating.ts` — find `captureChatCloseRating` and where it is called from ingest); `RecordRating` (PR12) is the record rule — do not re-implement it.
4. **PR13 — call auto-reject settings part:** the settings keys live in the PR15 KV (see above). Implement the misc routes `GET/PUT /api/devices/:deviceId/call/auto-reject` (Lite `misc.ts:49-50`, gate `misc:calls.reject`) — they are thin wrappers over the KV; verify against Lite's `call-auto-reject.ts` (settings read/write + the reject behaviour, if any, that the routes trigger). If the routes involve live call handling beyond the KV, implement the KV part here and record exactly what remains with citations.
5. **PR14 — pre-migration backup hook for 012:** the backup-before-migration hook built here must cover ALL migrations (012 included) — prove it in the backup test (see above). 012 creates a brand-new table, so there is no data to lose, but the hook must still run.
6. **NOT this PR:** daily-reset routes (`GET/PUT /api/devices/:deviceId/daily-reset`, `POST .../run`, Lite `account.ts:85,101,119`) — PR13 assigned them to a later account-routes PR, not PR15. Do not pull them in. Platform settings under `/api/admin` stay PR2's.

## Small additional item — LICENSE-GOWA-LITE freshness (parent instruction, license correction follow-up)

`scripts/rebuild-lite-ui.sh` must copy/verify `LICENSE-GOWA-LITE` on every rebuild so the vendored copy never goes stale: on rebuild, copy the full UI license text from the Lite checkout (`~/workspace/Gowa-Lite` — find the license file there; if the Lite repo has no single license file, record that and copy from the authoritative source you find, with a citation) into `src/internal/lite/ui/LICENSE-GOWA-LITE`; `--check` must fail if the vendored copy differs from the source. The CI frontend job (rebuild + diff) then covers it. Keep this change minimal (script + license file only, no Go code) and record it separately in your report. If the Lite checkout has no license text to copy from, do NOT invent one — record the blocker and leave the vendored file untouched.

## Steps (plan Task 15)

1. Step 1: Write failing tests: backup appears on schedule tick; restore equality. Restore keeps tenant boundaries intact (tenant A's data still invisible to tenant B). Include a cross-tenant settings test (tenant B's settings → 404 for tenant A).
2. Step 2: Run tests — expect FAIL (RED evidence).
3. Step 3: Implement (minimal code to pass).
4. Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check, smoke boot (port of your choice, temp run dir, no pairing: `/health` 200, `/` Lite HTML, unauthenticated `/api` → 401, settings routes 401 without session, settings CRUD round-trip with a session, backup file appears on disk).
5. Step 5: Commit on branch `feat/lite-pr15-backups-settings` (create the worktree with `git worktree add`, do NOT push, do NOT create the PR — the coordinator handles push/PR/merge after review).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-15-report.md` with: exact signatures implemented, migration 013 contents, Lite citations (file:line) for every behaviour decision, the backup method + retention rule + pre-migration hook proof, the settings API shapes, each carry-over's outcome (implemented / deferred with reason + owning PR), the LICENSE-GOWA-LITE item outcome, the Ponytail trim pass (what was trimmed, what was kept and why), gates run + results (incl. RED evidence and any load flake with standalone re-run evidence), diff surface vs upstream (list modified GOWA-owned files + line counts), and anything deferred (with reason + owning PR, if any). Do NOT push or open a PR.
