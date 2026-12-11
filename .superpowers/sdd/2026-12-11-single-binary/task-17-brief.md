# Task 17 implementer brief — PR17: AuthStatus distinguishes "admin exists" from "passcode setup available" (D2)

## Context (read first)

- Repo: `~/workspace/gowa-unified-pr17` (worktree — created by the coordinator after PR16 merges), branch `feat/lite-pr17-passcode-setup`, base main @ the PR16 merge commit (the coordinator will tell you the exact hash when dispatching; verify with `git log --oneline -1` in the worktree).
- Origin: https://github.com/compnew2006/gowa-unified (PUBLIC). Upstream: `aldinokemal/go-whatsapp-web-multidevice` — **do NOT touch it**.
- Spec: `docs/superpowers/specs/2026-12-11-single-binary-design.md` — read decision **D25 (R-P1–R-P4)** + UI item 1 acceptance + **D30** (standing rule) + **D29** (pin/rebuild mechanism). Plan: `docs/superpowers/plans/2026-12-11-single-binary.md` — **Task 17** (exact files/interfaces/steps).
- Lite source (UI ONLY): `~/workspace/Gowa-Lite` @ `main@c0eece1` (new pin after PR16 — verify with `git log --oneline -1` there; the rebuild script's `PINNED_COMMIT` is the authority). Never touch the upstream repo. Never hand-edit vendored `dist/`.
- Ledger: `~/workspace/gowa-unified/PROGRESS.md` (read the PR16 entry + D30/D31; do NOT edit it — the coordinator owns it).
- Skills (read before coding): `~/workspace/custom-skills/subagent-driven-development/SKILL.md`, `~/workspace/custom-skills/test-driven-development/SKILL.md`, `~/workspace/custom-skills/ponytail/SKILL.md` (**Ponytail FULL** — smallest change that fully solves the task; reuse-first ladder; deletion beats addition; NEVER ultra, NEVER lite; NEVER cut tenant isolation, auth, validation, error handling, security, or tests), `~/workspace/custom-skills/verification-before-completion/SKILL.md`.
- Go commands run from `src/`. Go 1.26.0 via `~/go/bin/go` (PATH: `export PATH=$HOME/go/bin:$PATH`). Node v24.22.1.
- Commit identity (repo-local, already set in the worktree): noiemany `<51255434+compnew2006@users.noreply.github.com>`.

## The bug (owner defect D2 — local test report 2026-12-11 ~22:48 EET, main @915de0f)

With `ADMIN_PASSCODE` set and a virgin DB the UI shows the login screen instead of first-admin setup. Mechanism, verified in code [مؤكد]: `AuthStatus` reports `initialized = n > 0 || ADMIN_PASSCODE != ""` (`service/auth.go:141`) — with passcode set and a virgin DB it claims initialized, so the UI never offers setup; `Setup` itself allows passcode bootstrap (`service/auth.go:157-169`).

## What to do (plan Task 17 + spec D25)

1. **Step 1 — verify from code** the current `AuthStatus` implementation + the UI's setup-vs-login branching (Lite `getAuthStatus` + `App.tsx` gating). Write failing tests FIRST (TDD RED) pinning the truth table:
   - virgin + passcode → `setup_available` true, `initialized` false (fixes D2);
   - virgin, no passcode → setup offered;
   - super-admin exists → `initialized` true, `setup_available` false;
   - users exist but no super-admin and no passcode → `initialized` false, `setup_available` false (setup correctly refused);
   - users exist, no super-admin, passcode set → setup offered (passcode bootstrap still valid).
2. **Step 2** — run tests, expect FAIL.
3. **Step 3 — implement (Ponytail-full, minimal code to pass):**
   - Modify `src/internal/lite/service/auth.go` (`AuthStatus`) + `src/internal/lite/handler/auth.go` (status route response shape — ADD a field, do NOT silently change the meaning of `initialized`).
   - The status response carries TWO signals: `initialized` = a super-admin exists (the platform has been bootstrapped), and `setup_available` = Setup would accept a bootstrap attempt (no super-admin exists AND (`ADMIN_PASSCODE` is set OR zero users exist)).
   - **Setup semantics do NOT change:** passcode bootstrap while no super-admin exists; virgin-only setup when no passcode is set; `ErrAlreadyBootstrapped` once a super-admin exists.
   - **Lite change only if the UI needs the new field:** check Lite's `getAuthStatus` response shape FIRST — if Lite already distinguishes these, mirror its field; do not invent a second vocabulary. If a Lite change is needed: commit in `~/workspace/Gowa-Lite` first, PUSH to GitHub (CI fetches the new pin from GitHub — D29 mechanism), update BOTH pin spots (`scripts/rebuild-lite-ui.sh` `PINNED_COMMIT` + `.github/workflows/lite-ci.yml` frontend job `ref:`), then re-vendor with `scripts/rebuild-lite-ui.sh`. Never hand-edit vendored `dist/`. Never use `--force` to bypass the pin.
   - Reuse the existing status endpoint — no new endpoint.
   - Tenancy: the status endpoint is unauthenticated by design (it reports whether setup is available); the new field leaks nothing — it says only whether a bootstrap is possible, never who exists.
4. **Step 4** — run tests + `go vet`, expect PASS. Then full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), smoke boot (passcode + virgin DB → UI offers setup; existing admin → login).
5. **Step 5** — commit on branch `feat/lite-pr17-passcode-setup`. Do NOT push, do NOT open a PR (the coordinator does that). Record the diff surface (including the re-vendored `dist/` + the Lite commit it tracks, if any).

## Acceptance (owner file item 1, verbatim — spec D25, authoritative, shared with PR20)

Empty DB with the var and without it, then a configured DB: the right path in all three cases; login, refresh, and direct-link opening take each role to the right place or show an understandable denial; the default page must not request another role's data; server permissions stay as they are. Verify the item on the target branch before modifying (baseline `915de0f`).

## Hard constraints (non-negotiable)

1. **D30 (standing rule): NO touching the original GOWA project.** All UI work in the Gowa-Lite SOURCE only. All new Go code only in `src/internal/lite/*` as separate files. If this PR needs to touch a GOWA-owned file (it should not — `AuthStatus` lives in `internal/lite`), STOP and report it as a flagged exception needing the owner's decision — do NOT do it silently.
2. From Gowa-Lite take ONLY the UI. No Lite server code moves over.
3. No feature removed from either project. No live deploy, no live changes.
4. No secrets in the repo, ever (no `.env`, DBs, sessions, QR codes, media in commits).
5. Known sandbox-only failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable) is OUT OF SCOPE — do not fix it, do not weaken `lite-ci.yml`. GitHub-runner CI is the arbiter for `go test ./...`. Full-suite runs under load occasionally flake once on an unrelated test — rerun the failing package alone; if it passes standalone, record it as a load flake, do not chase it.
6. Migration: none expected — verify; if one is needed, take the next number (PR15 is 013, PR16 has none) and record why.
7. Keep the current look and dark identity (D29). UI tests for the changed paths if the UI changes; test DB + fake numbers, never real messages. Before/after screenshots at 390 and 1280px, Arabic RTL + English LTR, dark + light if the UI changes; if no live browser is available, record that explicitly as an open item (do not silently drop it).
8. Do NOT change the meaning of `initialized` — only ADD `setup_available`. The vendored UI reads the status response; a silent meaning change would break the setup/login gating it relies on.

## Report back

Write your report to `~/workspace/gowa-unified/.superpowers/sdd/2026-12-11-single-binary/task-17-report.md` (main checkout, NOT the worktree — `.superpowers/` is ignored there; the coordinator force-adds it later) and reply with a short summary. The report must contain: what you verified in code (current `AuthStatus` + UI branching, with file:line citations), whether a Lite change was needed (and the Lite commit hash + new pin if so), files changed + diff surface, gates run with exact results (build/vet/test full suite/rebuild check/smoke boot), and what remains untested. If you are blocked, say exactly what blocks you — do not stay silent.
