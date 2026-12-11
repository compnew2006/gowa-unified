# Task 14 fix round 1/5 brief — PR14: dedup job (report-only fix)

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr14-dedup`, commit `b00203a`, base `main @ 960634b`. Worktree: `~/workspace/gowa-unified-pr14` (already exists — do NOT create a new worktree; work in this one).
- Review: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-review.md` — read it fully first. Verdict: NEEDS FIXES (1 Important, 0 Critical, 1 Minor).
- Original brief: `task-14-brief.md`. Implementer's report: `task-14-report.md`.
- Ponytail (full level) still applies — see the original brief. License rule still applies (never "both MIT").
- Skills: verification-before-completion, systematic-debugging. Go commands run from `src/` if you need them (no code change is expected — see below). Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Scope: fix I-1 ONLY. It is a REPORT-ONLY fix — no code change is demanded. Do NOT fix Minor M-1 in this round — it is recorded in the review for the final whole-branch review triage.

### I-1 — Report §3 media-directory verification is wrong (verify first, then correct)

The reviewer claims two errors in report §3 ("Verified media-directory path"):

1. Scheduled sends do NOT write to `statics/media/scheduled/<jobID>/` — `src/usecase/schedule.go:193` joins `s.mediaRoot`, and the only production construction passes `config.PathStorages` (`src/cmd/root.go:860`), so scheduled assets live at `storages/scheduled/<jobID>/` and are deleted after dispatch.
2. A live writer was missed entirely: incoming images are also downloaded to `storages/` flat files by `handleImageMessage` (`src/infrastructure/whatsapp/event_message_handler.go:150`, wired from the live event handler, auto-download defaults on), with no cleanup — so a whole class of duplicate media sits outside the sweep's reach.

Your job:

1. **Verify each claim against the code yourself** (do not take the reviewer's file:line claims on trust). Trace `schedule.go:193` + its `mediaRoot` construction(s) + `root.go:860`; trace `handleImageMessage` + its wiring + the auto-download defaults + whether its output is cleaned up anywhere. If a claim turns out to be wrong, say so with evidence and do NOT "correct" the report to match a wrong claim — record the verification outcome either way.
2. **Correct report §3** to match what the code actually does: fix the scheduled-sends row (correct path + deletion-after-dispatch if verified), add the `storages/` writer row(s) with exact paths and citations, and correct any other §3 row the verification proves wrong.
3. **Record the coverage gap as a deferred design decision** in the report (§10 or a new §3 note): media that lives in `storages/` (scheduled assets + incoming images downloaded there) is outside the sweep's `statics/media` tree. Sweeping `storages/` wholesale is NOT the fix (it holds `whatsapp.db`, `gowa-lite.db`, history JSONs) — record it as a deferred decision needing an owner decision on media layout, alongside the already-deferred per-tenant media roots. The sweep tree itself (`statics/media`) is the defensible reading of the plan, so no code change is demanded — state that explicitly.
4. If the verification surfaces any further media writer that writes into `statics/media` and was missed, add it to §3 with citations. If it surfaces a writer into `statics/media` that the sweep should NOT cover, record that too with reason.

## Gates

No code change is expected, so no build/test gates are required. If you touch any code at all (you should not need to), run `go build`, `go vet`, and the scoped Lite tests and report the results. Do run a final `git diff --stat` to prove the change is report-only (only `task-14-report.md` modified).

## Commit + report

- Commit on branch `feat/lite-pr14-dedup` in the existing worktree. Do NOT push, do NOT create a PR.
- Append a fix-round appendix to `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-14-report.md` ("Appendix — Fix round 1/5") with: the verification outcome per reviewer claim (with file:line evidence), what §3 now says, the deferred coverage-gap decision as recorded, and confirmation that M-1 was left untouched.
