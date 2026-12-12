# Task 19 review — PR19: Setup passcode field (D34)

- **Verdict: GO** — merge when CI is green.
- Reviewer: subagent review, 2026-12-12 ~03:00 EET.
- Reviewed: worktree `~/workspace/gowa-unified-pr19`, branch
  `feat/lite-pr19-setup-passcode-field`, base main @ `8e24f84`, head `447123c`
  (1 commit, 46 files, +94/−67). Lite commit `b79c7ee` (9 files, +405/−5).
- Spec: D34 (design §2.12, rulings R-SP1–R-SP5). Plan: Task 19.
- No code was changed, committed, pushed, or PR'd by the reviewer.

## 1. Spec conformance (D34 acceptance, R-SP4)

All four acceptance points verified in code, in tests I ran myself, in a
live smoke I ran myself, and in screenshots I inspected myself.

### (i) Empty DB + ADMIN_PASSCODE set → field shows; correct passcode creates the first super-admin + session

- `AuthStatus` gains `passcodeRequired`
  (`src/internal/lite/service/auth.go:142-165`):
  `passcodeRequired = os.Getenv("ADMIN_PASSCODE") != ""`, computed only
  inside `if !initialized`, i.e. no active super-admin AND env set.
  `CountSuperAdmins` counts ACTIVE super-admins only
  (`src/internal/lite/store/tenancy.go:515-518`, pinned by
  `TestCountSuperAdminsCountsActiveOnly` in `store/auth_test.go:210`), so
  the deactivated-super-admin recovery case re-opens the field — exactly
  the same gate `Setup` uses (`service/auth.go:173-189`, untouched; see §2).
  Definition matches Setup's gate exactly. [مؤكد]
- `/auth/status` returns it (`src/internal/lite/handler/auth.go:153-170`).
- Lite: contract `passcode_required` (`Gowa-Lite src/api/contracts/auth.ts`),
  `App.tsx` carries `res.passcode_required` through `setBootState` into
  `<SetupPage passcodeRequired={...} />`, `SetupPage` renders the
  «رمز الإعداد» password field (`#setup-passcode`, `type="password"`,
  `required`) only when true, and `submitInitialSetup` sends `passcode`
  only when the field is shown (`src/pages/setup.tsx`, `src/api/requests/auth.ts`).
- Live smoke (reviewer, binary built from the worktree, virgin DBs,
  ports 3111/3112): virgin+passcode →
  `passcode_required:true, setup_available:true, initialized:false`;
  correct passcode → 201, super-admin created + token;
  status flips to `initialized:true, passcode_required:false`.
- Screenshot `setup-field-390-ar-dark.png` (inspected): RTL dark, the
  «رمز الإعداد» field renders between password-confirm and the gowa
  section. ✓

### (ii) Wrong passcode → rejected with a clear Arabic message, no admin created

- Server verification unchanged: `Setup` still 403s
  `{"code":"INVALID_PASSCODE"}` (`handler/auth_test.go:174-185`,
  `TestAuthSetupWrongPasscode`, untouched, passes).
- Lite maps `INVALID_PASSCODE` → `t.setup.invalidPasscode`
  (`src/pages/setup.tsx` catch block); API message stays English.
  Keys added in BOTH ar + en (`src/lib/i18n.ts` /
  `src/lib/i18n-en.ts`: `setup.passcode` «رمز الإعداد» /
  "Setup Passcode", `setup.invalidPasscode`
  «رمز الإعداد غير صحيح، يرجى التحقق والمحاولة مجددًا.» /
  "The setup passcode is incorrect. Please check it and try again.").
- Live smoke (reviewer): wrong passcode → 403 `INVALID_PASSCODE`;
  status stays `initialized:false, passcode_required:true` (no admin).
- Screenshot `setup-wrong-passcode-1280-ar-dark.png` (inspected): the
  Arabic message renders in the red error banner; no English backend
  text visible; the field stays filled (masked). ✓

### (iii) ADMIN_PASSCODE unset + virgin DB → no field, setup works as before (regression)

- `passcodeRequired` is false when the env var is unset; `SetupPage`
  default prop is `false`; payload omits `passcode` when hidden.
- Live smoke (reviewer): virgin no-passcode →
  `passcode_required:false`; setup without passcode → 201, as before.
- Screenshot `setup-nofield-1280-en-light.png` (inspected): LTR light,
  form goes straight from Confirm Password to the gowa section — no
  field. ✓
- Screenshots: all 17 PNGs present in
  `~/workspace/gowa-unified-pr19-screenshots/` (16 field/no-field +
  1 wrong-passcode, D29 satisfied).

### (iv) Server verification unchanged — Setup still 403s a wrong/missing passcode

- `Setup` (`service/auth.go:173-189`) has NO diff hunk in
  `8e24f84..447123c` — byte-identical. Only `AuthStatus` (signature +
  one computed line) and the `/auth/status` handler changed on the Go
  side. `TestAuthSetupWrongPasscode` (handler/auth_test.go:174-185)
  pins the 403 and passes.

## 2. D30 — no GOWA-owned file touched

- Diff surface (verified with `git diff --stat` + `--name-only`):
  6 hand-written files + 40 re-vendored `dist/` files.
  Hand-written: `.github/workflows/lite-ci.yml` (pin only),
  `scripts/rebuild-lite-ui.sh` (pin only),
  `src/internal/lite/handler/auth.go`, `src/internal/lite/handler/auth_test.go`,
  `src/internal/lite/service/auth.go`, `src/internal/lite/service/auth_test.go`.
  All Go code is in `src/internal/lite/*`; the only other changes are
  the two pin spots and re-vendored `dist/`. No other upstream file changed.
- `dist/` diff is renames (hash swaps from the rebuild) + the new
  `setup`/`i18n` chunks + `index.html` hash updates only; verified the
  `index.html` hunk is hash-only.
- Lite commit `b79c7ee` touches only Lite source + its 2 test files
  (9 files, +405/−5); nothing GOWA-owned.
- Pins: `758002f` → `b79c7ee` in BOTH spots
  (`scripts/rebuild-lite-ui.sh`, `.github/workflows/lite-ci.yml`).
  `git ls-remote` on `https://github.com/compnew2006/Gowa-Lite.git`:
  HEAD and `refs/heads/main` are both
  `b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b` — the Lite commit is on
  GitHub main (the coordinator pushed it after the implementer's report
  said "not pushed"; verified, not assumed).
- `scripts/rebuild-lite-ui.sh --check` run by the reviewer: OK
  (dist/ + LICENSE-GOWA-LITE match a fresh build of Lite@`b79c7ee`).
- Vendored bundle verified by the reviewer to contain
  `passcode_required` (`index-zTx5jxBv.js`), «رمز الإعداد» +
  the Arabic invalid-passcode message (`i18n-CKn7GcF-.js`),
  `setup-passcode` (`setup-BTNYl0ac.js`).

## 3. Code quality + Ponytail (full)

- Smallest change that fully solves it: one new return value, one
  computed line, one JSON field, one conditional field + one error
  mapping in Lite. Reuse-first throughout — `CountSuperAdmins` /
  `CountUsers` (existing primitives), the existing `setBootState` shape
  (the store field was needed because `App.tsx` renders `<SetupPage>`
  from the store's `needs_setup` status), the existing `toApiError`
  path, the PR16 jsdom harness pattern (incl. the WebSocket stub in
  `setup-passcode-dom.ts`, which follows the established pattern rather
  than inventing a new one). No new dependency, no abstraction, no
  "for later" code. No unnecessary code found; nothing to send back.
- Tests assert the acceptance, not just existence:
  - Go `TestAuthStatus` (service/auth_test.go): 5 rows asserting
    `passcodeRequired` — virgin/no-passcode → false, virgin+passcode →
    true, super-admin exists → false (unauthenticated AND
    authenticated calls), tenant-users/no-super-admin/no-passcode →
    false, tenant-users/no-super-admin/with-passcode → true.
  - Go endpoint tests (handler/auth_test.go): `TestAuthStatusEndpoint`
    asserts `passcode_required` true virgin+passcode, false after
    setup; `TestAuthStatus` asserts false with no passcode and false
    when setup is refused with tenant users present.
  - Lite jsdom, 6 cases (`tests/setup-passcode.test.ts`): field renders
    iff `passcodeRequired` (true / false / prop omitted), submit
    payload includes `passcode` when shown and omits it when hidden,
    wrong passcode → Arabic message + no English backend text + no
    session (and session starts on success).
- Only one non-test caller of `AuthStatus` exists
  (`handler/auth.go:153`, updated); the signature change broke no
  other call site — `go build ./...` passes.

## 4. Gates run by the reviewer

From `src/`, Go 1.26.0 (`~/go/bin/go`), `GOTMPDIR=~/.cache/go-tmp`:

- `go build ./...` — PASS (exit 0).
- `go vet ./internal/lite/...` — clean (exit 0).
- `go test -count=1 -run 'TestAuthStatus|TestAuthSetup'`
  `./internal/lite/service/ ./internal/lite/handler/` — PASS.
- `go test -count=1 ./internal/lite/service/ ./internal/lite/handler/`
  `./internal/lite/store/` (full packages) — all PASS
  (service 101.3s, handler 53.8s, store 16.8s).
- Lite (`~/workspace/Gowa-Lite`, node v24.22.1):
  `npm exec -- tsx --test tests/setup-passcode.test.ts` — 6/6 PASS.
  `npm run lint` (`tsc --noEmit`) — clean.
  `npm exec -- tsx --test tests/i18n-parity.test.ts` — 2/2 PASS.
- `scripts/rebuild-lite-ui.sh --check` — OK (see §2).
- Live smoke (reviewer, §1): all five probes as expected; servers
  killed afterwards, temp files removed (`/tmp/pr19-review` deleted;
  the pre-existing `./whatsapp rest` pid 2147 on port 3000 untouched).
- NOT re-run by the reviewer: full `go test ./...` (implementer ran
  it: only the known sandbox-only
  `usecase/TestStickerGIFConversionFailureCleansUp` failure + two
  load flakes that pass standalone, `TestDeviceHTTPRemoteDevicesEndToEnd`
  / `TestDeviceHTTPCrossTenantIs404` and `infrastructure/chatstorage`;
  GitHub CI is the arbiter) and full Lite `npm test` (implementer:
  1108 pass, 0 fail). The affected packages + the new tests were run
  fresh by the reviewer instead.

## 5. Open item 2 adjudication — no full-App jsdom boot test

**Call: ACCEPTABLE, does not block this PR (same call as PR17).**
Reasoning: the untested seam is narrow — `App.tsx` passing
`res.passcode_required` into the store and the store into
`<SetupPage>`, three lines in `App.tsx` + one store field. That seam
is covered end-to-end by evidence I inspected myself, not only by
unit tests: the Playwright screenshots are renders of the real
vendored bundle served by the real binary, and the field appears in
the with-passcode shots and is absent in the without-passcode shots —
which can only happen if the full `App.tsx` → store → `SetupPage`
chain carried the flag correctly. The 6 jsdom `SetupPage` tests pin
the component behaviour on both sides of the flag, and the Go
endpoint tests pin the server side of the flag. A full-App jsdom
boot harness would duplicate what the served-UI screenshots already
prove; no existing harness renders full `App` in jsdom. Deferred
minor below if the coordinator wants the harness later — it is not
a merge condition.

## 6. Findings

### Critical — none.

### Important — none.

### Minor (deferred for final triage — none blocks the merge)

1. **No direct `TestAuthStatus` row for the deactivated-super-admin
   recovery case.** The definition is correct (both `AuthStatus` and
   `Setup` use `CountSuperAdmins`, active-only), and the active-only
   behaviour is pinned at the store level
   (`TestCountSuperAdminsCountsActiveOnly`), so this is coverage depth,
   not a correctness gap. A 6th row (deactivated sole super-admin +
   passcode set → `passcodeRequired:true`) would pin the composition
   directly. Suggest for a later PR, not this one.
   (`src/internal/lite/service/auth_test.go`, D34)
2. **Screenshots are Playwright/headless-Chromium renders**, not
   captures from the owner's live browser (same standing limitation as
   prior PRs; the subagent has no live browser). The three inspected
   are live-served renders of the real bundle, which is the substance
   D29 needs. No action.
3. **Full-suite scope:** the reviewer did not re-run full
   `go test ./...` or full Lite `npm test` (see §4); CI is the arbiter
   for those, per the brief. No action beyond watching CI green.

## 7. Deferred minors for final triage

- Minor 1 (deactivated-super-admin `TestAuthStatus` row) — optional
  follow-up, not a merge condition.
- Open item 2 (no full-App jsdom boot test) — accepted as-is (see §5);
  no follow-up required.

## 8. What was skipped / risk

- Skipped: full `go test ./...` and full Lite `npm test` re-runs (see
  §4); the implementer's results for those are taken as reported and
  CI is the arbiter.
- Risk: none identified beyond the usual — merge when CI is green;
  the Lite commit is already on GitHub main, so the re-vendor pin
  resolves in CI.
