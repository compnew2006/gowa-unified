# Task 13 fix round 1/5 brief — PR13: business hours

## Context

- Repo: `~/workspace/gowa-unified`, branch `feat/lite-pr13-business-hours`, commit `d7405f5`, base `main @ ac5b140`. Worktree: `~/workspace/gowa-unified-pr13` (already exists — do NOT create a new worktree; work in this one).
- Review: `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-review.md` — read it fully first. Verdict: NEEDS FIXES (2 Important, 0 Critical, 7 Minor).
- Original brief: `task-13-brief.md`. Implementer's report: `task-13-report.md`.
- Ponytail (full level) still applies — see the original brief. License rule still applies (never "both MIT").
- Skills: test-driven-development, verification-before-completion, systematic-debugging. Go commands run from `src/`. Commit identity (repo-local, already set): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## Scope: fix I-1 and I-2 ONLY. Do NOT fix Minors M-1–M-7 in this round — they are recorded in the review for the final whole-branch review triage.

### I-1 — `ClaimPendingAwayReply` is not atomic under concurrency

- Location: `src/internal/lite/store/businesshours.go:245` (+ `src/internal/lite/store/migrations.go:1122`, `withTx` = `BeginTx(nil)`, i.e. DEFERRED).
- Problem: Lite's claim is explicitly "ONE immediate transaction" (`withImmediateTransaction`, `server/db/business-hours-repo.ts:288-302`). The Go port copies the comment's promise but not the mechanism: a deferred transaction takes no write lock until its first write, so two concurrent claims (webhook path calls `Ingest` synchronously from HTTP handler goroutines while the ingest worker runs concurrently) can both read "no existing pending row" and both insert. There is also no UNIQUE constraint on `pending_away_replies (tenant_id, connection_id, device_id, jid)`.
- Fix (reviewer's preference): run the claim in a `BEGIN IMMEDIATE` transaction (matches Lite). Alternative accepted: add the UNIQUE index on the pending key. Pick one; if you pick the UNIQUE index instead of BEGIN IMMEDIATE, say why in the fix report and add a test proving the second concurrent claim fails cleanly (no duplicate row, no 500 — the claim must return the existing-pending outcome).
- Add a test proving the fix: two concurrent claims for the same customer result in exactly one pending row (e.g. run the claim from two goroutines with a sync barrier, or drive it through the store twice in parallel and assert a single row). The test must FAIL on the old code (verify by running it against a stashed/reverted claim if needed, or by reasoning + a comment in the report stating how the RED was evidenced).
- Do not change the fire-time re-check or any other behaviour. Keep the existing comment's promise accurate — if the mechanism changes, update the comment to match.

### I-2 — `DeviceOwnJID` is dead code (Ponytail)

- Location: `src/internal/lite/service/businesshours.go:373-374` (field), `:577` (the only use), `:792-805` (`HandleIngestEvent`, the only production caller — builds `InboundAwayReply` without `DeviceOwnJID`).
- Problem: the own-device branch at :577 can never fire in production; the `GetDeviceTenant` internal-number check already covers the device itself. No test sets the field either.
- Fix (either, reviewer's note): wire it — `DeviceOwnJID: evt.DeviceID` in `HandleIngestEvent` is a one-line fix that makes the Lite `resolveIsFromMe` equivalent live — OR delete the field and the branch. Note: for the webhook path `evt.DeviceID` may be an alias rather than a JID, so wiring it must not weaken the `GetDeviceTenant` check; it is an additional guard only.
- If you wire it: add a test proving the branch fires (own-device sender skipped even when the `GetDeviceTenant` check would not catch it, or at least a unit test through `MaybeScheduleAwayReply` with `DeviceOwnJID` set to the sender). If you delete it: remove the field, the branch, and any now-dead references; confirm with grep that nothing else references it.

## Gates

After the fix: `go build`, `go vet`, scoped Lite tests (`go test ./internal/lite/...`), full suite (`go test ./...` from `src/` — only the known sandbox-only `usecase/TestStickerGIFConversionFailureCleansUp` failure is acceptable; a single load flake that passes standalone is not a finding, record it with evidence), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`). Do NOT re-run the live smoke boot unless a fix changes runtime wiring (neither fix should — say so in the report if you skip it).

## Commit + report

- Commit on branch `feat/lite-pr13-business-hours` in the existing worktree. Do NOT push, do NOT create a PR.
- Append a fix-round appendix to `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-13-report.md` (or write `task-13-fix-round-1.md` — either is fine, but keep it in the same SDD dir) with: what changed per finding (file:line), RED evidence for the new I-1 test, gates run + results, and confirmation that M-1–M-7 were left untouched.
