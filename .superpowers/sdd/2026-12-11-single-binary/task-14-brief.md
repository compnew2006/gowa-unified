# Task 14 brief — PR14: dedup job

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr14-dedup`, base `main @ a4dea54` (PR13 merged, PR #14).
- Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 14. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D9 dedup, D13–D20 tenancy).
- Lite source (UI + behaviour oracle ONLY, never copy its backend): `~/workspace/Gowa-Lite @ main@0814ff8`. Lite dedup design doc (the semantics this PR ports): `~/workspace/Gowa-Lite/docs/superpowers/specs/2026-12-07-media-dedup-design.md` — read it fully. Lite's live dedup implementation in Gowa-Lite (the code the design became) is also in the Lite repo — find it and cite it.
- Skills: test-driven-development (RED → GREEN → refactor), verification-before-completion, requesting-code-review, finishing-a-development-branch, using-git-worktrees, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before coding. Go commands run from `src/`.
- Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Hard constraints

1. From Gowa-Lite take ONLY the UI. Lite backend features are reimplemented in Go.
2. Surgical injection: do NOT modify existing GOWA files except minimal wiring (lite startup path only, to start the job). New code only in `src/internal/lite/*`. `git merge upstream/main` must stay possible.
3. No feature removed from either project. No live deploy, no live changes.
4. TDD: failing test first (RED), minimal code (GREEN), refactor. Gates per step: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), live smoke boot (login page + `/health`, no pairing).
5. No secrets in the repo, ever.
6. Tenancy (R-T3/R-T4): the dedup index is tenant-scoped (`tenant_id` NOT NULL); a sweep only links files within the same tenant's storage; quota accounting stays per tenant. Include a cross-tenant test: identical bytes owned by two tenants are NEVER linked together. A single missed scope leaks data — this is the highest-risk item in the PR.
7. Pre-existing sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable) is OUT of scope; GitHub-runner CI is the arbiter. Do NOT weaken `lite-ci.yml` and do NOT fix the upstream sticker test inside this PR.
8. Known sandbox load flakes: a full-suite run occasionally fails once on an unrelated test (`TestMcpDocumentUpload` i/o timeout, `TestScheduleInboxRoutes`, `TestLifecycleHTTPBulk`) which then passes standalone — rerun the failing package alone before treating it as real.
9. License: GOWA is MIT; the vendored Gowa-Lite UI is Proprietary (evaluation only — see `NOTICE.md` and `src/internal/lite/ui/LICENSE-GOWA-LITE`). Never write "both MIT" or describe the UI as MIT in any text you add.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before coding. Smallest change that fully solves the task; reuse-first ladder — existing GOWA usecase/domain/infrastructure helper first, then stdlib/platform, then installed dep, then one line, then minimum code; deletion beats addition; bug fix at the root cause once in shared code; new non-trivial logic leaves one small test. The plan still names the files per PR — Ponytail decides the smallest implementation inside those boundaries. NEVER use ultra (do not question the ordered scope) or lite (no questions to the owner). NEVER cut tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic. Before committing, run a trim pass over your own code (dead code, duplicate helpers, single-use abstractions) and report what you trimmed — and what you kept, with reason.

## What to build

Per plan Task 14:

- Create `src/internal/lite/jobs/dedup.go` — `DedupJob` with `Start/Stop/Sweep` (exact signatures in your report): SHA-256 sweep over GOWA's media directory; hardlink duplicates; never delete the last copy; skip files modified < 60s; 15-minute sweep; first run 5 min after boot; dry-run flag `LITE_DEDUP_DRY_RUN`.
- Create `src/internal/lite/jobs/dedup_test.go` — temp dirs: duplicate files link to one inode + bytes freed counted; last copy untouched; recent file skipped; dry-run links nothing.
- Modify wiring only — start the job from the lite startup path (record the exact hook in your report).
- Migration 012 (next number; last was 011 in PR13): the dedup index table, same design as Lite's `media_dedup` table (inventoried from Lite `server/db/schema.ts` + the dedup design doc). It carries `tenant_id` NOT NULL. Update the inventory comment block atop `src/internal/lite/store/migrations.go` (PR14 owns this table; do NOT re-create tables owned by earlier PRs).

## Behaviour sources (verify, do not guess)

- Step 1 (plan): verify GOWA's media directory path from code — do NOT guess. Starting point already known: `src/config/settings.go:51-53` (`PathQrCode = "statics/qrcode"`, `PathSendItems = "statics/senditems"`, `PathMedia = "statics/media"`) — verify which of these (or what else) is the directory the sweep must cover, from the code that writes media there, and record the exact path resolution (relative to what working directory, and how it behaves under the lite run dir).
- Lite dedup semantics: the design doc + Lite's live implementation. Cover: exact SHA-256 only (no fuzzy/perceptual matching); hardlink duplicates to one canonical copy; never delete the last copy; never break a message's media link; never block Lite startup or request handling; index path-keyed with a SHA-256 index (unchanged files not re-hashed every sweep); sweep every 15 minutes, first run 5 minutes after boot; skip files modified within the previous 60 seconds; re-check canonical existence/size before linking; promote another copy if canonical was pruned; log hashed/linked/bytes-freed each sweep; overlap guard so concurrent sweeps do not race. If Lite's live code differs from its design doc on any of these, follow the live code and record the deviation with citations.
- Tenant mapping for files: media files on disk carry no tenant label — determine from Lite's design/implementation (and from this repo's `tenant_devices` / `connection_devices` mapping) how a file's tenant is decided for the index, and record the ruling. The cross-tenant test must prove identical bytes owned by two tenants are never linked together — the mechanism must make that true by construction, not by test fixture luck.
- Dry-run: `LITE_DEDUP_DRY_RUN` env flag (default off). Dry-run reports would-link/would-free counts but links nothing and frees nothing.
- Quota accounting: dedup frees bytes — record how (if at all) the freed bytes interact with per-tenant storage quota accounting (`tenant_storage_usage`); if Lite has no such interaction, say so and do not invent one.

## Steps (plan Task 14)

1. Step 1: Verify GOWA's media directory path from code + inventory Lite's dedup semantics (design doc + live code).
2. Step 2: Write failing tests: duplicates link, last copy kept, dry-run is a no-op. Include the cross-tenant test.
3. Step 3: Run tests — expect FAIL (RED evidence).
4. Step 4: Implement (minimal code to pass).
5. Step 5: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check, smoke boot (port of your choice, temp run dir, no pairing: `/health` 200, `/` Lite HTML, unauthenticated `/api` → 401, and — if safely observable without touching live media — evidence the job started: first-run delay / a sweep log line; do NOT point the smoke run at a real media directory with real files).
6. Step 6: Commit on branch `feat/lite-pr14-dedup` (create the worktree with `git worktree add`, do NOT push, do NOT create the PR — the coordinator handles push/PR/merge after review).

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-report.md` with: exact signatures implemented, migration 012 contents, the verified media-directory path + how it resolves, Lite citations (file:line) for every behaviour decision, the tenant-mapping ruling for files, the dry-run + quota rulings, the wiring hook (exact location), the Ponytail trim pass (what was trimmed, what was kept and why), gates run + results (incl. RED evidence and any load flake with standalone re-run evidence), diff surface vs upstream (list modified GOWA-owned files + line counts), and anything deferred (with reason + owning PR, if any). Do NOT push or open a PR.
