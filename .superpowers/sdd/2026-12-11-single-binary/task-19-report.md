# Task 19 report — PR19: Setup passcode field (D34)

- Worktree: `~/workspace/gowa-unified-pr19`, branch `feat/lite-pr19-setup-passcode-field`, base main @ `8e24f84`
- Commit: `447123c` — **not pushed, no PR opened** (coordinator owns push/PR)
- Lite commit (separate repo, committed there first): `b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b` (`feat(setup): show setup passcode field when the server requires it (D34)`), new pin `b79c7ee` (was `758002f`)
- Date: 2026-12-12 ~02:05–02:55 EET

## 1. What was verified in code (before changing anything)

**The bug, confirmed [مؤكد]:** empty DB + `ADMIN_PASSCODE` set → the Setup screen
showed with NO field for the passcode, and saving returned 403 `INVALID_PASSCODE`.
Server side verified: `Setup` (`src/internal/lite/service/auth.go:173-189`
pre-change) requires the passcode when the env var is set, else `ErrInvalidPasscode`
→ handler 403 `{"code":"INVALID_PASSCODE"}` (`handler/auth.go:82-85`); `/auth/setup`
already accepts a `passcode` field. UI side verified (Lite @ `758002f`):
`src/pages/setup.tsx` has no passcode field, `submitInitialSetup`
(`src/api/requests/auth.ts:13-25`) sends no `passcode`, the `AuthStatus` contract
(`src/api/contracts/auth.ts:78-89`) carries no passcode-required signal,
`App.tsx` `needs_setup` boot state carries no flag, `SetupPage` takes no props,
and a wrong/missing passcode surfaces via `toApiError(err).message` verbatim —
English "invalid admin passcode" — with no i18n key for it anywhere in Lite src/.

**Store primitives reused:** `CountSuperAdmins` (counts ACTIVE super-admins only)
and `CountUsers`, both already used by `AuthStatus`/`Setup`. `passcode_required`
mirrors `Setup`'s own gate exactly: no active super-admin AND `ADMIN_PASSCODE`
set — so a deactivated-super-admin recovery state also re-opens the field, same
as `Setup` would accept the passcode there.

**No migration needed** — verified: the change adds a computed signal only; no
schema, store, or migration file touched.

**No GOWA-owned file touched (D30):** all Go code in `src/internal/lite/*`; the
only Lite-source change is in `~/workspace/Gowa-Lite`. The two pin spots updated
are the PR1 mechanism (`scripts/rebuild-lite-ui.sh` + `.github/workflows/lite-ci.yml`).

## 2. What changed

### Go (gowa-unified worktree)
- `src/internal/lite/service/auth.go` — `AuthStatus` now returns
  `(initialized, setupAvailable, passcodeRequired bool, user, err)`:
  `passcodeRequired = !initialized && os.Getenv("ADMIN_PASSCODE") != ""`
  (service/auth.go:142-165). Doc comment updated (D25 + D34). **The only caller
  is `handler/auth.go:153`.** `Setup` itself is **untouched** — no verification change.
- `src/internal/lite/handler/auth.go` — `/auth/status` returns
  `"passcode_required": passcodeRequired` alongside the existing fields
  (handler/auth.go:153-170). The field leaks nothing (only whether a bootstrap
  passcode is configured, never the value).
- `src/internal/lite/service/auth_test.go` — `TestAuthStatus` extended with
  `passcodeRequired` assertions on all 5 rows: virgin/no-passcode → false;
  virgin+passcode → true; super-admin exists → false (both unauthenticated and
  authenticated calls); tenant-users/no-super-admin/no-passcode → false;
  tenant-users/no-super-admin/with-passcode → true.
- `src/internal/lite/handler/auth_test.go` — `TestAuthStatusEndpoint` and
  `TestAuthStatus` assert `passcode_required` on the wire (true virgin+passcode,
  false after setup, false virgin/no-passcode). Existing
  `TestAuthSetupWrongPasscode` already pins Setup 403ing a wrong passcode
  (acceptance iv) — untouched.

### Lite (Gowa-Lite repo, committed there first, 9 files, +405/−5)
- `src/api/contracts/auth.ts` — `AuthStatus` gains `passcode_required: boolean`
  (with a D34 comment).
- `src/stores/auth.ts` — boot state gains `passcodeRequired: boolean` (default
  `false`), carried by `setBootState` (this was the "existing shape needs it"
  case: `App.tsx` renders `<SetupPage>` from the store's `needs_setup` status,
  so the flag has to live in the store).
- `src/App.tsx` — `needs_setup` boot passes `res.passcode_required` into the
  store and renders `<SetupPage passcodeRequired={passcodeRequired} />`.
- `src/pages/setup.tsx` — `SetupPage({passcodeRequired = false})`; the
  «رمز الإعداد» password field (`#setup-passcode`, `required`) renders only
  when true; `submitInitialSetup` sends `passcode` only when the field is
  shown; `INVALID_PASSCODE` errors render `t.setup.invalidPasscode` instead of
  the backend's English message.
- `src/api/requests/auth.ts` — `submitInitialSetup` payload gains optional
  `passcode?: string`.
- `src/lib/i18n.ts` + `src/lib/i18n-en.ts` — new keys, kept aligned (enforced
  by the `AppTranslations` type + `i18n-parity.test.ts`): `setup.passcode`
  («رمز الإعداد» / "Setup Passcode") and `setup.invalidPasscode`
  («رمز الإعداد غير صحيح، يرجى التحقق والمحاولة مجددًا.» / "The setup
  passcode is incorrect. Please check it and try again.").
- `tests/setup-passcode.test.ts` + `tests/setup-passcode-dom.ts` — jsdom tests
  (6 cases, React 19 + mock HTTP server, same harness pattern as PR16's
  create-device-dialog test): field renders iff `passcodeRequired` (true /
  false / prop omitted), submit payload includes `passcode` when shown and
  omits it when hidden, wrong passcode → Arabic message, no English backend
  text, no session. The DOM companion adds a `WebSocket` stub because
  `SetupPage` calls `wsClient.sync()` after a successful setup.

### Pins + re-vendor (gowa-unified worktree)
- `scripts/rebuild-lite-ui.sh` + `.github/workflows/lite-ci.yml` — pin
  `758002f` → `b79c7ee` (full SHA `b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b`).
- Re-vendored with `scripts/rebuild-lite-ui.sh`: 46 files in the commit
  (+94/−67) — 6 hand-written files + 40 re-vendored `dist/` files (36
  hashed-asset swaps detected as renames, plus `index.html` hash updates
  and the new `setup`/`i18n` chunks). `LICENSE-GOWA-LITE` unchanged (no
  diff). `--check` passes.
- Vendored bundle verified to contain the new behaviour: `passcode_required`
  in `index-zTx5jxBv.js`, «رمز الإعداد» in `i18n-CKn7GcF-.js`,
  `setup-passcode` in `setup-BTNYl0ac.js`.

## 3. TDD RED → GREEN evidence

- Go RED: new test assertions failed to compile — "assignment mismatch: 5
  variables but auth.AuthStatus returns 4 values" (7 call sites). After the
  implementation: `TestAuthStatus` + `TestAuthStatusEndpoint`/`TestAuthStatus`/
  `TestAuthSetup*` PASS.
- Lite RED: `shows the «رمز الإعداد» password field when passcodeRequired is
  true` failed ("passcode field renders when required"); the two submit tests
  failed as knock-ons (no `#setup-passcode` to fill). After the implementation:
  all 6 new tests PASS, `i18n-parity` PASS, `tsc --noEmit` clean.

## 4. Gates run (exact results)

- `go build ./...` (from `src/`) — OK.
- `go vet ./internal/lite/...` — clean (no output).
- Lite: `npm test` — **1108 tests pass, 0 fail** (239 suites, incl. the 6 new
  ones); `npm run lint` (`tsc --noEmit`) — clean; `npm run build` (`vite
  build`) — OK in 4.80s (pre-existing chunk-size warning only, unchanged).
- `scripts/rebuild-lite-ui.sh --check` — OK (dist/ + LICENSE-GOWA-LITE match
  a fresh build of Lite@`b79c7ee`).
- `go test ./...` (full, `-count=1`, ~9.5 min): **only failure is the known
  sandbox-only `usecase/TestStickerGIFConversionFailureCleansUp`** (ffmpeg
  group/world-writable in this sandbox; ignored per the brief, GitHub CI is
  the arbiter). Two further packages failed under full-suite load and were
  verified as flakes, not chased:
  - `internal/lite/handler` — `TestDeviceHTTPRemoteDevicesEndToEnd` +
    `TestDeviceHTTPCrossTenantIs404` failed in the full run; both PASS
    standalone (`-count=1`, 3.16s).
  - `infrastructure/chatstorage` — package FAIL in the full run with no
    individual test failure; PASS standalone (`-count=1`, 391.8s). It does
    not import `internal/lite` at all, so this PR cannot affect it.
  A cached rerun (`go test ./...` without `-count=1`) confirmed the same
  three packages as the only failures.
- **Environment note:** the first full-suite attempt failed to compile
  `go-sqlite3` with "No space left on device" — `/tmp` is a 512 MB tmpfs and
  the Go assembler ran out of room. Fixed by pointing `GOTMPDIR` at
  `~/.cache/go-tmp` (on the 109 GB home disk) for all Go commands after that;
  stale `/tmp/go-build*` dirs were removed. Worth remembering for future
  full-suite runs in this sandbox.

## 5. Smoke boot result

Binary built from the worktree (`go build -o /tmp/pr19-smoke/whatsapp .`),
run from `src/` with `APP_HOST=127.0.0.1`, `LITE_DB_PATH` in `/tmp`
(virgin DBs), servers killed afterwards, temp files removed. Port 3000 is
held by a pre-existing `./whatsapp rest` (pid 2147, not mine, untouched);
smoke used 3101/3102. First start attempt failed with a fatal
`APP_BASIC_AUTH is empty ... APP_HOST "0.0.0.0" is not a loopback address` —
resolved with `APP_HOST=127.0.0.1` (no auth change, loopback-only bind).

| Case | `GET /api/auth/status` | Result |
|---|---|---|
| Virgin DB + `ADMIN_PASSCODE=smoke-passcode` | `initialized:false, setup_available:true, passcode_required:true, authenticated:false` | Setup offered, field required |
| `POST /auth/setup`, wrong passcode | 403 `INVALID_PASSCODE` | No admin (status still `initialized:false, passcode_required:true`) |
| `POST /auth/setup`, missing passcode | 403 `INVALID_PASSCODE` | Same |
| `POST /auth/setup`, correct passcode | 201, super-admin created + token + `gowa_session` cookie | Status flips to `initialized:true, setup_available:false, passcode_required:false` |
| Virgin DB, no passcode | `initialized:false, setup_available:true, passcode_required:false` | Setup without passcode → 201, works as before |

Real-UI wrong-passcode check (Playwright, fresh virgin+passcode server):
the setup form shows «رمز الإعداد غير صحيح، يرجى التحقق والمحاولة مجددًا.»
and the English backend text "invalid admin passcode" does NOT appear;
status stays `initialized:false` (no admin created).

## 6. Screenshots (D29, REQUIRED — taken)

16 PNGs, live-served UI via Playwright + cached Chromium (not the live
browser; the subagent has none). With-field server = virgin DB +
`ADMIN_PASSCODE` (port 3101); without-field server = virgin DB, no passcode
(port 3102). All 8 with-field shots show the «رمز الإعداد» / "Setup Passcode"
field; all 8 without-field shots show no field. Two samples visually checked
(390 AR dark with field — RTL correct, field between password-confirm and the
gowa section; 1280 EN light without field — LTR, light theme correct).

Location: `~/workspace/gowa-unified-pr19-screenshots/` (outside any repo, so
the branch commit stays code-only):

- With field: [setup-field-390-ar-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-390-ar-dark.png), [setup-field-390-ar-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-390-ar-light.png), [setup-field-390-en-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-390-en-dark.png), [setup-field-390-en-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-390-en-light.png), [setup-field-1280-ar-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-1280-ar-dark.png), [setup-field-1280-ar-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-1280-ar-light.png), [setup-field-1280-en-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-1280-en-dark.png), [setup-field-1280-en-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-field-1280-en-light.png)
- Without field: [setup-nofield-390-ar-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-390-ar-dark.png), [setup-nofield-390-ar-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-390-ar-light.png), [setup-nofield-390-en-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-390-en-dark.png), [setup-nofield-390-en-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-390-en-light.png), [setup-nofield-1280-ar-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-1280-ar-dark.png), [setup-nofield-1280-ar-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-1280-ar-light.png), [setup-nofield-1280-en-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-1280-en-dark.png), [setup-nofield-1280-en-light.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-nofield-1280-en-light.png)
- Wrong passcode (AR, 1280, dark): [setup-wrong-passcode-1280-ar-dark.png](sandbox://workspace/gowa-unified-pr19-screenshots/setup-wrong-passcode-1280-ar-dark.png)

Note: the "light" shots force light by removing the `dark` class in the page
(the setup page has no theme toggle; dark is the boot default). The light
rendering is the app's real light theme, not a mock.

## 7. Diff surface vs upstream

- gowa-unified commit `447123c` (1 commit on `feat/lite-pr19-setup-passcode-field`,
  base `8e24f84`): 46 files, +94/−67 — 6 hand-written files (Go service +
  handler + their tests, rebuild script pin, lite-ci pin) + 40 re-vendored
  `dist/` files (36 hashed-asset swaps + `index.html` + `setup`/`i18n` chunks).
- Lite commit `b79c7ee` (separate repo, `~/workspace/Gowa-Lite`, main): 9
  files, +405/−5 — 7 source files + 2 test files. Untracked docs files that
  were already in that checkout (`docs/superpowers/plans/2026-11-28-…` etc.)
  were left untracked and uncommitted, untouched.
- Signatures for the next task: `AuthService.AuthStatus(ctx, rawToken)
  (initialized, setupAvailable, passcodeRequired bool, user
  *store.SessionUser, err error)`; `/auth/status` results gain
  `passcode_required: boolean`; Lite `AuthStatus.passcode_required: boolean`,
  `submitInitialSetup` payload gains optional `passcode?: string`,
  `SetupPage({passcodeRequired?: boolean})`, auth store gains
  `passcodeRequired` in `setBootState`.

## 8. What remains untested / open items

1. **CI (GitHub) is the arbiter** for `go test ./...` (known sandbox-only
   `TestStickerGIFConversionFailureCleansUp`) and for the Lite CI job at the
   new pin — not run here beyond the local gates above.
2. **No App.tsx boot-branch UI test.** The flag's flow through `App.tsx`
   (`res.passcode_required` → store → `<SetupPage>`) is covered by the
   end-to-end smoke boot + served-bundle text + the `SetupPage` jsdom tests,
   not by a test rendering full `App` in jsdom (no existing harness does
   that; same call as PR17's report item 2).
3. **Screenshots are Playwright/headless-Chromium renders**, not captures
   from the owner's live browser — the subagent has no live browser. Two
   samples were visually inspected; the other 14 were verified by DOM text
   + field-presence assertions in the capture script.
4. The Lite commit `b79c7ee` is committed on `~/workspace/Gowa-Lite` main
   but **not pushed** (the brief said commit there first; it did not say
   push — flagging so the coordinator decides; the gowa-unified commit is
   also unpushed with no PR, per the brief).
