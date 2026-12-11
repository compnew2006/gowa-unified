# Task 14 scoped re-review brief — PR14 fix round 1/5 (report-only)

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr14-dedup`, commit `b00203a`, base `main @ 960634b`. Worktree: `~/workspace/gowa-unified-pr14` (clean at `b00203a` — the fix touched no code).
- This fix round is REPORT-ONLY: the corrected file is `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-report.md`, an uncommitted modification in the main checkout (the report lives on main, not on the PR branch — same layout as the PR13 fix-round appendix, which the coordinator committed via a ledger commit).
- Review package: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/review-report-only-b00203a..fix1.diff` (182 lines: the §3 correction + the fix-round appendix).
- Previous review: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-review.md` (verdict NEEDS FIXES: I-1 report-only, M-1 deferred).
- Fix-round appendix: appended to `task-14-report.md` ("Appendix — Fix round 1/5", line 437).
- Lite source (behaviour oracle ONLY): `~/workspace/Gowa-Lite @ main@0814ff8`.
- Skills: requesting-code-review, verification-before-completion. Read `~/workspace/gowa-unified/AGENTS.md` before reviewing.

## Your job

Scoped re-review of fix round 1/5 ONLY. Verdict: GO or NEEDS FIXES (further round). Check exactly these items:

1. **Claim 1(a) — scheduled sends live in `storages/`, not `statics/media`**: verify against the code yourself (do not take the implementer's or the reviewer's citations on trust): `src/usecase/schedule.go:193` (`persistAssets`, `filepath.Join(s.mediaRoot, "scheduled", jobID)`), the `mediaRoot` constructor arg (`schedule.go:67-68`), the only production construction site (`src/cmd/root.go:860` passing `config.PathStorages`), and the deletion-after-dispatch claim (`cleanupAssets`, `schedule.go:665-667`, called at `:288, :310, :495, :581, :606, :645`; orphan GC `garbageCollectAssets` at `:404`; create-failure cleanup at `:87`). Confirm the corrected §3 scheduled-sends row now matches the code.
2. **Claim 1(b) — incoming images also downloaded to `storages/`**: verify: `src/infrastructure/whatsapp/event_message_handler.go:142` (`handleImageMessage`), `:150` (`extract(ctx, client, config.PathStorages, img)`), called from `handleMessage` (`:55`), invoked by the live event handler on every `*events.Message` (`event_handler.go:60`); the gate (`shouldIgnoreImageDownload`, `:125-137`: `WhatsappAutoDownloadMedia` default `true`, `settings.go:62`); the flat `<unix>-<uuid>-<name>` shape via `ExtractMedia` (`pkg/utils/whatsapp.go:1271`); and the "no cleanup anywhere" claim (check that no `os.Remove` site cleans these files — the implementer claims the `usecase/` removals clean only `senditems` forwards and `os.MkdirTemp` working dirs). Confirm the new "writers that do not land in `statics/media`" table is accurate.
3. **Exhaustiveness**: the implementer claims a `config.PathMedia` grep across `src/` returns only the three writers now in §3 plus read-only uses — spot-check that grep yourself and confirm no further `statics/media` writer was missed, and that §3 now states its table is exhaustive for writes into the swept tree.
4. **Deferred decision recorded**: confirm §10 records the `storages/` flat-image coverage gap as a deferred design decision alongside per-tenant media roots, states sweeping `storages/` wholesale is NOT the fix (with the correct reason — it holds `whatsapp.db`, `gowa-lite.db`, history JSONs, UI cache), needs an owner decision on media layout, has no owning PR yet, and states explicitly that the sweep tree (`statics/media`) is the defensible reading of the plan so no code change is demanded. Confirm the §5 parenthetical correction (`storages/scheduled/<jobID>`) is consistent.
5. **Scope**: the change is report-only — confirm via `git diff --stat` in the main checkout that only `task-14-report.md` is modified (137 insertions, 4 deletions) and the worktree `~/workspace/gowa-unified-pr14` is still clean at `b00203a`. Confirm M-1 was left untouched (no code change at all, so nothing to check in code — confirm the appendix says so).
6. **No code gates needed**: this is a report-only fix; do NOT run build/test gates. You may run read-only greps/file reads only. Do NOT modify the worktree or the main checkout.

## Report

Write `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-re-review.md` with: verdict (GO / NEEDS FIXES), per-claim status (CONFIRMED / NOT CONFIRMED) with file:line evidence you verified yourself, and anything you did not check. Do NOT push, merge, commit, or modify anything. Do NOT open a PR.
