# Task 14 review brief — PR14: dedup job

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr14-dedup`, commit `b00203a`, base `main @ 960634b`. Worktree: `~/workspace/gowa-unified-pr14`.
- Review package: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/review-960634b..b00203a.diff` (1,455 lines, 14 files, +1277/−10).
- Implementer's report: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-report.md` — read it fully first.
- Original brief: `task-14-brief.md`. Plan: `docs/superpowers/plans/2026-12-11-single-binary.md`, Task 14. Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` (§2.2/§2.3, D9 dedup, D13–D20 tenancy).
- Lite source (behaviour oracle ONLY): `~/workspace/Gowa-Lite @ main@0814ff8`. Lite dedup design doc: `~/workspace/Gowa-Lite/docs/superpowers/specs/2026-12-07-media-dedup-design.md`. Lite live implementation: `server/services/media-dedup.ts` + `server/db/media-dedup-repo.ts`.
- Skills: requesting-code-review, verification-before-completion, systematic-debugging. Read `~/workspace/gowa-unified/AGENTS.md` + the scoped `src/` AGENTS.md files relevant to this task before reviewing. Go commands run from `src/`.

## Your job

Review the branch for **spec-conformance first, then code quality**. Verdict: GO or NEEDS FIXES, with findings ranked Critical / Important / Minor. A Critical or Important finding blocks the merge and goes to a fix round; Minors are recorded as deferred for the final whole-branch review triage — do NOT ask the implementer to fix Minors now.

## Ponytail (owner order, full level — applies from PR12 onward)

Read `~/workspace/gowa-unified/docs/superpowers/ponytail.md` and `~/workspace/custom-skills/ponytail/SKILL.md` before reviewing. You MUST flag unnecessary new code — a new file, new abstraction, new option, or "for later" code the task did not require — and send it back as an Important finding (or Critical if it is large). The implementer claims a trim pass in report §7; verify it: check for dead code, duplicate helpers, and abstractions with a single caller. NEVER use ultra (do not question the owner's ordered scope) or lite (no questions to the owner). NEVER demand cuts to tenant isolation, auth, validation, error handling, security, or tests for non-trivial logic — those outrank any size saving.

## What to verify (checklist)

1. **Spec/plan conformance**: `DedupJob` with `Start/Stop/Sweep`; SHA-256 sweep; hardlink duplicates; never delete the last copy; skip files modified < 60s; 15-min sweep; first run 5 min after boot; `LITE_DEDUP_DRY_RUN`; migration 012 creates exactly the `media_dedup` table with `tenant_id` NOT NULL; no other tables re-created.
2. **Tenancy (highest risk)**: the index is tenant-scoped on every read/write; the job is bound to one `(tenantID, dir)` pair; the cross-tenant test is genuine (two jobs, two dirs, one shared store, identical bytes — each tenant's own duplicates link, no file of A ever shares an inode with any file of B). Hand-trace the sweep: could a file indexed under tenant A ever be linked to a canonical indexed under tenant B? Check the `soleTenant` boot + per-tick re-check: what happens if a second tenant is created while the job is running mid-sweep — is the pause clean (no partial sweep under the wrong tenant)? Verify the claim "cross-tenant linking impossible by construction".
3. **Lite fidelity**: spot-check the implementer's Lite citations against the Lite source (do not take file:line claims on trust) — especially: backup-rename-then-link (not unlink-then-link), SHA-256 verification of both copies before unlinking + re-hash after linking, overlap guard set synchronously before the first await, index path-keyed with SHA-256 index, mtime+size reuse check, `first_seen_at` kept on upsert, prune promotes oldest survivor, `ensureCanonicalForHash`, missing-dir skips cleanly, dry-run still indexes/prunes.
4. **Media directory**: verify `statics/media` (`config.PathMedia`) is the right tree from the writers cited (`pkg/utils/whatsapp.go`, `usecase/message.go`, `usecase/schedule.go`, `usecase/newsletter.go`) — and that `senditems`/`qrcode` are correctly excluded. Verify the path resolves relative to the process cwd and that the smoke run never pointed at real media.
5. **Link safety (the anti-goal)**: trace `linkDuplicateToCanonical` by hand — verify size + SHA-256 of both copies before touching anything, re-hash immediately before unlinking, backup-rename before linking, restore on ANY failure, and that a failed link leaves the file untouched. Check the backup-name uniqueness (`randomHex`) cannot collide with a leftover backup and destroy bytes. Check the "never delete the last copy" invariant holds even when the canonical itself is deleted mid-sweep (promotion path).
6. **Overlap guard + timers**: verify the mutex-guarded `running` bool makes a concurrent `Sweep` a no-op (not a queue, not a panic); verify `Start`'s self-rescheduling `time.AfterFunc` + generation counter cannot leak a goroutine or fire after `Stop`; verify `Stop` is safe repeatedly and before `Start`.
7. **Dry-run + quota**: dry-run links nothing and frees nothing but reports would-link/would-free; verify `Linked`/`BytesFreed` are zero in dry-run. Verify dedup never touches `tenant_storage_usage` (no write path from the job to that counter).
8. **Wiring**: `startLiteDedupJob` in `registerLiteAPI` after `ingest.Start()`; job starts only for exactly one tenant, otherwise logs a warning and returns nil (non-fatal); stop on shutdown next to `liteBusinessHoursStop`. Verify the job can never block startup or request handling (a slow first sweep must not delay the server coming up — check whether the first sweep runs on a timer or inline).
9. **Surgical injection**: only `src/cmd/rest.go` modified outside `src/internal/lite/*` (+49/−0, additive only); no GOWA behaviour changed; no feature removed; `git merge upstream/main` stays possible; `go.mod`/`go.sum` untouched; no UI change. Verify the 8 store test files changed only the schema-version assertion (11→12).
10. **Gates**: run `go build`, `go vet`, and the scoped Lite tests from `src/` yourself (do not modify the worktree). Run the full suite once if time allows; the known sandbox-only `usecase/TestStickerGIFConversionFailureCleansUp` failure is out of scope, and a single load flake that passes standalone is not a finding — record it with evidence.
11. **Tests**: new non-trivial logic has tests; RED→GREEN evidence in the report is plausible; no weakened tests. Check the 12 dedup tests assert real behaviour (inode sharing, bytes freed, last copy kept, recent skip, dry-run no-op, promotion after prune, cross-tenant isolation, missing dir, concurrent sweeps).
12. **License**: nothing in the PR describes the vendored Lite UI as MIT (GOWA is MIT; the UI is Proprietary — see `NOTICE.md` on main). Flag any "both MIT" wording.
13. **Deferrals in report §10**: assess each — per-tenant media roots (job only runs with exactly one tenant; no owning PR yet), pre-migration backup hook for 012 (PR15), no dedup HTTP API (Lite has none), no dedup of `senditems`/`qrcode`.

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-review.md` with: verdict (GO / NEEDS FIXES), per-finding status with file:line evidence, Ponytail assessment (what was checked, any unnecessary code found), gates you ran + results, and anything you did not check. Do NOT push, merge, or modify the branch. Do NOT open a PR.
