# Task 15 review brief — PR15: backups + settings

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr15-backups-settings`, worktree `~/workspace/gowa-unified-pr15`, head commit `2bf7c6d` (base `main @ 5a9d125`).
- Implementer report: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-15-report.md` — read it fully first.
- Original brief: `task-15-brief.md` (same dir). Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 15. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D10 backups, D13–D20 tenancy).
- Lite source (behaviour oracle ONLY): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: requesting-code-review, verification-before-completion, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before reviewing. Go commands run from `src/` (worktree `src/`).
- Commit identity is irrelevant — do NOT commit, push, or open a PR. You only review.

## Hard constraints (check these first — a violation is Critical)

1. From Gowa-Lite take ONLY the UI. Lite backend features reimplemented in Go — no Lite backend code copied.
2. Surgical injection: no existing GOWA file modified except minimal wiring (`src/cmd/rest.go` mount/hook + `scripts/rebuild-lite-ui.sh` license copy). New code only in `src/internal/lite/*`. `git merge upstream/main` must stay possible.
3. No feature removed from either project. No live deploy, no live changes.
4. No secrets in the repo.
5. Tenancy (R-T3/R-T4): the `settings` KV is per-tenant — key is `(tenant_id, key)`; every settings read/write tenant-scoped; cross-tenant access → **404** (not 403). Backup covers the whole tenant-scoped Lite DB; restore must keep tenant boundaries intact.
6. Pre-existing sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable) is OUT of scope; GitHub-runner CI is the arbiter. Do NOT flag it, and do NOT ask for the upstream sticker test to be fixed here.
7. License: GOWA is MIT; the vendored Gowa-Lite UI is Proprietary (see `NOTICE.md` and `src/internal/lite/ui/LICENSE-GOWA-LITE`). Never write "both MIT" or describe the UI as MIT — flag any text in this PR that does.
8. Do NOT re-create `user_preferences` (PR3 R2, migration 002). Migration 013 must own `settings` only.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before reviewing. Flag unnecessary new code and send it back: smallest change that fully solves the task; reuse-first ladder; deletion beats addition; bug fix at the root cause once in shared code; new non-trivial logic leaves one small test. NEVER cut tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic. Verify the implementer's trim pass claims (what was trimmed, what was kept and why) — call out anything kept that should have been trimmed, or trimmed that should have been kept.

## What to check — spec-conformance FIRST, then code quality

Verify each claim in the implementer report against the code and the Lite oracle (do not take the report's word for it — spot-check the Lite citations by reading the cited Lite files):

1. **Migration 013**: `settings` table shape matches Lite's `server/db/schema.ts:136-140` adapted per-tenant (PK `(tenant_id, key)`); `user_preferences` NOT re-created; inventory comment atop `migrations.go` correct; eight store version pins moved 12→13.
2. **Backups**: VACUUM INTO + integrity_check (never a bare copy); `wal_checkpoint(TRUNCATE)`; backup dir/naming/mode 0600; retention (periodic 7d, pre-migration 30d) matches Lite's `pruneBackups` in `scripts/backup-db.ts`; the 6h schedule + boot run mirror Lite `server.ts:54`; restore semantics (journal_mode note) sound; the pre-migration hook runs ONCE before the FIRST pending migration, covers ALL migrations (012 included), and aborts the open on failure — verify the hook-ordering test actually proves this (does the hook see version 0? does a failing hook leave zero migrations applied?).
3. **Settings API**: `GET/PUT /api/settings/gowa`, `POST /api/settings/gowa/test` shapes match Lite `server/routes/auth.ts:46-48` + the settings service it calls; the test endpoint reuses PR4's gateway probe (no second prober); no probe on save (PUT to an unreachable URL succeeds); legacy-KV-first precedence is Lite-exact; password crypto reuses PR4's `encryptSecret`/`decryptSecret` (no second encryptor).
4. **Carry-overs**: PR12 inbox-policy routes + send-path enforcement point (verify against Lite `chat-lifecycle-policy.ts` — is the enforcement point the same place Lite enforces it?); PR12 close-ratings routes + prompt send (verify the enabled-gating correction against Lite `queueChatCloseRating` — is "queue only when enabled" really Lite-exact, and were the two updated PR12 tests the only ones asserting unconditional queueing?); PR12 ingest capture (`captureChatCloseRating` — Arabic-digit normalization, 1–5 range, `!isFromMe`, same-device); PR13 call auto-reject KV routes + gates (`misc:calls.reject`); PR14 pre-migration hook coverage of 012. Daily-reset routes must NOT be in this PR; platform settings under `/api/admin` untouched.
5. **LICENSE-GOWA-LITE**: `rebuild-lite-ui.sh` copies on rebuild and fails `--check` on drift; the vendored copy is byte-identical to the Lite source; the script fails (not invents) when the Lite source is missing.
6. **Wiring**: `src/cmd/rest.go` changes are mount/hook/startup only; admin group stays LAST (Fiber v3 group-middleware trap); shutdown stops the new jobs; the send-policy enforcer is called in both `SendText` and `SendMedia` before the idempotency claim; `SendSystemText` bypass is used ONLY for the rating prompt (not a general policy hole).
7. **Tenancy**: every new route/query tenant-scoped; cross-tenant settings/device access → 404; the backup/restore round-trip test proves tenant boundaries intact; super-admin scoping correct.
8. **Tests**: RED evidence claimed (four packages failing with `undefined:`) — verify the new tests genuinely cover the risky paths (hook ordering, restore equality, tenant boundaries, cross-tenant settings 404, over-quota/policy enforcement branches, rating retry backoff). Flag untested risky paths.
9. **Gates**: run `go build`, `go vet`, and the lite-package tests yourself from the worktree `src/` (full `go test ./...` if time permits — the sandbox-only usecase failure is out of scope). Run `bash scripts/rebuild-lite-ui.sh --check` from the worktree. Do NOT run a live smoke boot with a real session (the implementer's smoke evidence stands unless you find a reason to doubt it — say so explicitly if you do).

## Verdict format

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-15-review.md` with:

- Verdict: **GO** or **NEEDS FIXES**.
- Findings grouped: Critical (blocks merge — spec violation, tenant leak, data-loss risk, broken backup/restore, wrong enforcement point), Important (must fix before merge — wrong behaviour vs Lite, missing gate, untested risky path, Ponytail violation), Minor (deferred to the final whole-branch review triage — record, do not block).
- For each finding: file:line, what is wrong, why it matters, the Lite citation or spec section it violates, and the concrete fix.
- A per-carry-over verdict (implemented correctly / implemented with a gap / deferred with reason — and whether the deferral is legitimate).
- Confirmation of the gates you ran + results, and whether the implementer's RED evidence and smoke evidence hold up.
- Anything deferred (with reason + owning PR, if any).

Do NOT fix anything yourself. Do NOT commit, push, or open a PR. Report back with the verdict + finding counts + the review file path.
