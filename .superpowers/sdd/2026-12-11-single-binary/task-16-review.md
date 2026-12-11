# Task 16 review — PR16: embedded/local account creatable + listed from the UI (D1, TOP PRIORITY)

- **Branch**: `feat/lite-pr16-embedded-accounts` (worktree `~/workspace/gowa-unified-pr16`)
- **Head**: `6dec789` (base `main @ 44dcb69`)
- **Reviewer**: subagent reviewer, 2026-12-11 ~22:00–22:15 EET
- **Lite oracle**: `~/workspace/Gowa-Lite @ c0eece1` (`c0eece196de4448c1d878dcef47bc4a525f19e9e`, verified pushed — `git ls-remote https://github.com/compnew2006/Gowa-Lite.git HEAD` returns exactly `c0eece1`)
- **Review package**: `review-44dcb69..6dec789.diff` (1,463,549 bytes; 40 files, +47/−47 — matches `git diff --stat`)
- **Verdict**: **GO** — spec-conformance verified item by item below; all gates I re-ran pass; no Critical, no Important findings. 3 Minors (deferred to final triage) + 3 open items (screenshots judged, R-E3 follow-up, EN-rendered test).

## Verdict rationale

Every spec item checks out against the code, not the report: the Lite dialog always offers «الخادم المدمج» first and maps the sentinel to an omitted `connection_id` (proven by a live smoke re-run I did myself: 201, `connection_id ""`, `connection_name "Embedded"`, `state "disconnected"`); the empty-list R-E5 case is a genuine test (I reproduced RED 0/5 on a temp worktree at `0814ff8` and GREEN 5/5 at `c0eece1`); the single-remote auto-preselect removal reads the owner acceptance faithfully; the R-E3 "1" citation chain holds in code and the "not fixed, needs owner decision" call is the correct Ponytail call; the diff surface is exactly the two pin spots + vendored `dist/` (D30 clean — no Go source, no `rest.go`, no upstream file); both pin spots are `c0eece1` and `--check` passes. The only D29 rule formally unmet is the screenshots — judged below (open item O1, not a blocker for this dialog-only change, but it needs an explicit coordinator decision, not silent dropping).

## Spec-conformance — checked first

### 1. D24 R-E1 — embedded offered + creatable + listed — PASS

- Lite `src/features/accounts/create-device-dialog.tsx:17` (`EMBEDDED_CONNECTION_VALUE = 'embedded'`), `:44-52` (`connectionOptions` = embedded first + enabled remotes), `:71` (mutation maps the sentinel to `connection_id: undefined`), `:147` (select `disabled` only while loading — the old `enabledConnections.length === 0` disable is gone).
- Submit gating is `disabled={mutation.isPending || !connectionId}` (`:185`); with the embedded-only pre-select (`:57-63`) the form is submittable on an empty list. The created slot appears via the existing `['devices', connectionId]` query invalidation (`invalidateConnectionScopedQueries`, `:80`) — no `accounts.tsx` change was needed, and none was made.
- Live proof (my own smoke re-run, fresh DB, port 3102): `POST /api/devices` with no `connection_id` → **201**, `connection_id: ""`, `connection_name: "Embedded"`, `state: "disconnected"`, no phone/JID; `GET /api/devices` lists `dev-smoke`. The vendored chunk carries the strings: `embedded` ×3 and `QUOTA_EXCEEDED` ×1 in `src/internal/lite/ui/dist/assets/accounts-B2kquivn.js`; `الخادم المدمج` ×1 in `i18n-CxogStel.js`; `Embedded server` ×1 in `i18n-en-Rs9neGxm.js` (counted with `grep -o … | wc -l`).

### 2. R-E5 — empty connection list, never stranded — PASS (RED independently reproduced)

- Test 1 (`tests/create-device-dialog-embedded.test.ts:261-282`) is a genuine proof: renders the real `AccountsPage` + dialog against a mock server returning `[]` for `GET /api/settings/gateways`, asserts the `الخادم المدمج` option is listed, `select.disabled === false`, `select.value === 'embedded'`, submit enabled.
- RED evidence holds — I verified it myself instead of trusting the report: temp worktree at `0814ff8` + the two new test files copied in → **0/5 pass, 5/5 fail**, every failure a timeout waiting for the embedded option to appear (the pre-fix select has only the placeholder, disabled, submit disabled — the exact owner-reported stranding). At `c0eece1` → **5/5 pass**. (Test 4 fails pre-fix on the option-count wait, not on the pre-select assertion — still a genuine RED for the suite.)
- Test 2 (`:284-312`) proves create + list end to end: asserts `'connection_id' in postedBodies[0]` is false and the slot appears in the list after invalidation/refetch.

### 3. Behaviour change — single-remote auto-preselect removed — PASS (reading faithful)

- Old code (`0814ff8`): `if (enabledConnections.length === 1) setConnectionId(enabledConnections[0].id)`. New code (`create-device-dialog.tsx:57-63`): pre-select only when `connectionOptions.length === 1`. With embedded always offered, one remote + embedded = two choices → nothing pre-selected.
- The owner acceptance (spec D24, verbatim) says: «لا تختار اتصالًا بالنيابة عن المستخدم لو فيه أكتر من واحد» — "do not choose a connection on the user's behalf when there is more than one". The new behaviour is exactly that reading; the embedded-only auto-select is the one-choice case, which the same acceptance's «الخادم المدمج» automatic wording covers. Test 3 (`:314-340`) is a fair pin: embedded + remote offered, `select.value === ''`, submit disabled until an explicit choice, submit enables after choosing embedded. Test 4 (`:342-357`) pins the two-remote case the same way.
- The change is recorded in the report (§2, §9) as a visible behaviour change for the PR description — correct; an operator with exactly one remote gateway now picks explicitly between it and the embedded server.

### 4. R-E3 — Groups "1" answer — PASS (chain verified; "not fixed" is the right call)

- `groups_count` is provably 0 with zero devices: `src/internal/lite/service/groups.go:1065` returns `GroupsCount: len(items)`, and `items` are built only from per-device `listGroupsForScoped` calls over `ListScopedDevices` (`:883`) filtered to `logged_in`/`connected` (`:891-895`). With zero devices the target list is empty, so there is no code path yielding `groups_count: 1` with zero devices. My smoke re-run confirms on a fresh DB: `GET /api/unified/groups` → `groups_count: 0`, `total_unread: 0`.
- The nav-badge chain holds exactly as cited: Lite `src/components/layout/app-shell.tsx:83` (`totalGroupsUnread`), `:222` (`badgeCount = … isGroups ? totalGroupsUnread : 0`), `:374` (badge render) ← `GroupsUnread` (`service/groups.go:1164-1188`) ← `ListCachedGroupChatRefs` (`store/events.go:225-244`), which reads `cached_messages` rows with `@g.us` JIDs for the tenant. The device-existence gap is real: `userDevicePairs` (`groups.go:844-849`) returns `nil` when the user has no allowed pairs, so `pairSQL` is empty and the query applies **no device filter** — a stale cached group-chat row from a removed device keeps contributing unread. Confidence [مرجح] stands (owner screenshot unavailable, not reproduced against the owner's DB).
- Strengthening note (my own check, not in the report): the Groups page's own `total_unread` is computed from refs built from the per-device fetched groups only (`groups.go:939-…`), so the page itself also shows 0 with zero devices — the nav badge is the only Groups-related number that can be 1 with zero live devices.
- "Not fixed, needs owner decision" is the correct Ponytail call: R-E3 says fix it in this PR **if it is a symptom** of the D1 gap; it is not — the badge does not depend on the connection model, it depends on stale `cached_messages` rows. Fixing it means pruning cached messages of removed devices, a different gap touching inbox data. Out of scope; recorded as open item O2.

### 5. R-E2 — trace correctness; "Go side: no code change" — PASS

- Connection-list source: `GET /api/settings/gateways` → `GatewayService.ListConnections` (`service/gateway.go:929-948`) returns only tenant-registered `gateway_connections` rows (`ListGatewayConnections` / `ListAllGatewayConnections` for super-admin). No synthetic embedded row is ever added — verified in code.
- Create path: UI → `POST /api/devices` → `DeviceService.CreateDevice` (`service/devices.go:979-997`): empty `connectionID` → `AddDevice(ctx, id, nil)` (`:989`), `MapDevice` to the owning tenant, returns `ConnectionID: ""` / `ConnectionName: "Embedded"` (`EmbeddedConnectionID = ""`, `EmbeddedConnectionName = "Embedded"`, `:44,47`). Quota + tenancy on that path unchanged (`tenantForWrite` + `CheckDeviceQuota`, `tenancy.go:216-232`).
- "Go side: no code change" is the right call: the D1 contract is already pinned by existing Go tests, all of which I verified exist and pass (in the `go test ./internal/lite/...` run): `TestDeviceHTTPFlow` (`handler/devices_test.go:232` — POST with no `connection_id` → 201, then listed), `TestDeviceCreateMapsTenantAndAlias` (`service/devices_test.go:294` — empty-connectionID create maps to the owning tenant, no number), `TestDeviceCreateEnforcesMaxDevicesQuota` (`:276`), `TestDeviceCrossTenantAccessIs404` (`:248`) + `TestDeviceHTTPCrossTenantIs404` (`handler/devices_test.go:332`). No migration needed. No backend workaround was built (correct per R-E2 — no synthetic embedded row in `GET /api/settings/gateways`, which would have leaked into settings edit/delete/probe flows).

### 6. R-E4 — tenancy — PASS

- Creation stays tenant-scoped; cross-tenant visibility stays 404. Covered by the existing tests in §5 (verified exist + pass) and by my live smoke re-run: `GET /api/devices/dev-smoke/status` as tenant B → **404 `NOT_FOUND`**.

### 7. D30 — no GOWA touch — PASS

- `git diff 44dcb69..6dec789 --stat`: exactly `.github/workflows/lite-ci.yml`, `scripts/rebuild-lite-ui.sh`, `src/internal/lite/ui/dist/` (37 files) + `index.html`. No Go source file changed, no file under `src/` outside `src/internal/lite/ui/dist/`, no `src/cmd/rest.go` touch, no upstream file touched. `src/internal/lite/ui/inventory.md` unchanged (correct — the dialog calls the same endpoints). No GOWA-owned touch, no exception needed.

### 8. D29 — pin/rebuild mechanism + Lite commit minimality — PASS

- Pin updated in BOTH spots to `c0eece1`: `scripts/rebuild-lite-ui.sh:34-35` (`PINNED_COMMIT`/`PINNED_SHORT`) and `.github/workflows/lite-ci.yml:45` (`ref:`). No stale `0814ff8` remains in `scripts/` or `.github/` (grep clean). `c0eece1` is pushed to GitHub (`ls-remote HEAD` = `c0eece1`), so CI can fetch it.
- `bash scripts/rebuild-lite-ui.sh --check` passes (re-ran myself): vendored `dist/` + `LICENSE-GOWA-LITE` match Lite@c0eece1.
- Lite commit `c0eece1` is minimal (Ponytail-full): 5 files, +518/−23, of which 462 lines are the 5 new tests + jsdom setup. Production change: dialog +68/−23 lines, two i18n keys added + one deleted per language. No scope creep, no dead code: the deleted `accounts.noEnabledConnection` key has zero remaining references (the surviving `noEnabledConnections*` hits are the plural `chats.*` keys — a different, live key). i18n parity AR + EN both present (`embeddedConnection`, `planLimitReached` in `src/lib/i18n.ts:520,526` and `src/lib/i18n-en.ts:517,523-524`); `i18n-parity` test 2/2 pass.

### 9. Quota 409 → friendly message, inputs kept — PASS

- Dialog `create-device-dialog.tsx:90-97`: `QUOTA_EXCEEDED` → `toast.error(t.accounts.planLimitReached)`; dialog stays open because only `onSuccess` clears inputs/closes. Test 5 (`:359-403`) proves it: friendly Arabic message shown, raw `QUOTA_EXCEEDED` never appears in the DOM, dialog stays open, display-name input still `Test Slot`. Live smoke: 3rd device → **409 `QUOTA_EXCEEDED`** (`devices quota exceeded: limit 2, current 2`) as designed.

### 10. Screenshots (D29 standing rule) — JUDGED, see open item O1

- Missing: no before/after screenshots at 390/1280px, Arabic RTL + English LTR, dark + light, no horizontal-scroll check, no new focus check for this dialog (the report notes the dialog reuses the untouched `Dialog` component and existing `dialog-focus` tests cover its focus behaviour).
- **Judgment: NOT a merge blocker for this dialog-only change**, but the D29 rule is formally unmet, so it must be an explicit coordinator decision (arrange or waive) — see O1.

### 11. Smoke evidence — VERIFIED BY RE-RUN (original evidence was not preserved)

- The report's smoke table could not be verified from its artifacts: `/tmp/pr16-smoke-run/smoke.log` (28 lines) holds only the server log; the script's stdout with the curl results was never saved. The server log does corroborate the two device creates (`created device placeholder dev-smoke`, `dev-smoke-2`).
- I re-ran the same script against a fresh DB (`/tmp/pr16-smoke-rerun`, port 3102, binary `/tmp/gowa-pr16`, no pairing, no real number) and confirmed every claimed check: health 200, root 200 (`<title>gowa-lite — صندوق واتساب الموحد</title>`), no-session `GET /api/devices` 401 `UNAUTHORIZED`, setup 201, plan 201 (`plan_63c22fb338b7ca528cc3e05c`, max_devices 2), tenants A+B 201, logins OK, embedded create 201 (see §1), list shows `dev-smoke`, `GET /api/unified/groups` → `groups_count: 0`, `total_unread: 0`, cross-tenant 404, quota 2nd 201 / 3rd 409. Server stopped via trap, port 3102 free afterwards.
- One script defect surfaced (Minor M1): the script's final chunk check greps `index.html` for `assets/accounts-*.js`, but the accounts chunk is lazy-loaded (referenced only in `index-CtdTvoke.js`, ×2), so that step always prints empty/0. The report's chunk-string claims are nevertheless true — I verified them directly from the vendored `dist/` (§1).

## Gates run (fresh, by me — not trusted from the report)

| Gate | Result |
|---|---|
| `bash scripts/rebuild-lite-ui.sh --check` (worktree) | **PASS** — vendored `dist/` + `LICENSE-GOWA-LITE` match Lite@c0eece1 (build 5.57s; pre-existing chunk-size warning only) |
| `go build ./...` (from `src/`) | **PASS** (exit 0) |
| `go vet ./...` (from `src/`) | **PASS** (exit 0) |
| `go test -p 4 ./internal/lite/...` | **PASS** — all 6 packages ok (handler 46.7s, service 77.3s, jobs/store/ui/ws cached) |
| `go test ./...` (from `src/`, 2 runs) | **PASS except the known one** — the only failure is `usecase/TestStickerGIFConversionFailureCleansUp` (sandbox-only ffmpeg error: "sticker tool installation must not be group- or world-writable", expected `wrote-partial-output`); explicitly out of scope per the brief; GitHub-runner CI is the arbiter. No other failure. |
| Lite `npm run lint` (`tsc --noEmit`) | **PASS** (clean) |
| Lite `npm run build` | **PASS** (3.77s; pre-existing chunk-size warning only) |
| Lite 5 new tests (`tsx --test tests/create-device-dialog-embedded.test.ts`) | **PASS — 5/5** (~11.1s) |
| Lite `i18n-parity` (`tsx --test tests/i18n-parity.test.ts`) | **PASS — 2/2** |
| RED check (temp worktree @ `0814ff8` + new test files) | **0/5 pass, 5/5 fail** — genuine RED (see §2) |
| Smoke boot (live re-run, fresh DB, port 3102) | **PASS** — see §11; server stopped, port free |

**Not re-run:** the full Lite `npm test` suite (1102 tests, ~510s per the report) — I ran the 5 new tests + `i18n-parity` instead, per the brief's allowance. The report's full-suite claim is therefore not independently re-verified by me. Real QR pairing / send / receive / sync: out of scope, not tested (slot created + listed only, no real number).

## Minor findings (deferred to final triage — never enter the fix loop)

### M1. Smoke script's final chunk check greps the wrong file (evidence bug, not product bug)
- **File**: `/tmp/pr16-smoke-run/smoke.sh` (implementer's throwaway script, not shipped code)
- **What is wrong**: `CHUNK=$(grep -o 'assets/accounts-[^"]*\.js' "$RUN/index.html" …)` — the accounts chunk is lazy-loaded and never appears in `index.html` (it is referenced ×2 in `index-CtdTvoke.js`), so the step always prints an empty chunk and `0`. The report's chunk-string numbers are still true (verified directly from vendored `dist/` in §1), but they cannot have come from this script's output.
- **Fix**: grep the entry chunk (`index-*.js`) for the `accounts-*.js` reference, or drop the step and cite the direct dist grep.

### M2. `connectionId` state is never reset when the dialog closes without submitting
- **File**: Lite `src/features/accounts/create-device-dialog.tsx:31` (state init) — only `onSuccess` (`:81-83`) clears it.
- **What is wrong**: close the dialog mid-choice and reopen it, and the previous selection survives. Harmless in practice (any retained value is still a valid choice, and the pre-select effect only sets when exactly one option exists and never overwrites a manual choice), but it is stale state. Deferred; a one-line reset in the dialog-close path would close it.

### M3. `connectionOptions` useMemo deps name the query data, not the derived list
- **File**: Lite `src/features/accounts/create-device-dialog.tsx:44-53` — deps `[connectionsQuery.data, t.accounts.embeddedConnection]`, while the memo reads `enabledConnections`.
- **What is wrong**: nothing today — `enabledConnections` derives solely from `connectionsQuery.data`, so the memo is correct. It is fragile under future edits (a second derivation source would silently go stale), and there is no exhaustive-deps lint (Lite `lint` is `tsc --noEmit` only). Deferred; adding `enabledConnections` to the deps is the trivial fix.

## Open items

### O1. Screenshots (D29 standing rule) — missing; judged NOT a blocker, coordinator to decide
- **Missing**: before/after screenshots at 390 and 1280px, Arabic RTL + English LTR, dark + light, no-horizontal-scroll check, and a focus check for this dialog.
- **Why not a blocker here**: this is a dialog-only change with no new component and no layout change — one extra `<option>` in an existing `<select>` plus a toast string, inside the untouched `Dialog` chrome. The UI proof in hand is stronger than usual for a no-browser environment: jsdom renders of the real `AccountsPage` + dialog asserting the exact options, pre-selection, submit gating, POST body and list update (5/5, RED-verified), plus `--check` byte-matching the vendored build against Lite@c0eece1 and the i18n-parity test.
- **What must happen**: the coordinator either arranges the screenshots (live browser) or explicitly waives them for this change. D29 is a standing owner rule — the gap must not be silently dropped. A rendered EN-LTR screenshot would also close O3.

### O2. R-E3 follow-up — stale-cache nav badge, needs its own owner decision
- The Groups-"1" is [مرجح] the nav unread badge fed by stale `cached_messages` rows without a device-existence check (`service/groups.go:1164-1188` → `store/events.go:225-244`; `userDevicePairs` returns nil with no allowed pairs, so no device filter applies). Fixing it means pruning cached messages of removed devices — inbox data, a different gap, out of PR16 scope. Coordinator to raise with the owner as its own item; not a merge blocker for this PR.

### O3. EN-rendered dialog test — open
- The 5 new tests render in Arabic (the default) only. English is covered by the `i18n-parity` test + the served EN chunk check (`Embedded server` in `i18n-en-Rs9neGxm.js`), but no test renders the dialog in English LTR. Deferred; a rendered EN variant of test 1 would close it (or an O1 screenshot in EN LTR).

## What was skipped (Ponytail — agreed)

- No Go code, no new Go tests, no migration, no `accounts.tsx` change, no settings-connections-manager change, no synthetic embedded row in `GET /api/settings/gateways`, no quota-message parsing (static localized string instead), no hint text under the connection select (`createDesc` already explains slot-vs-link). All correct skips.
- Risk to carry into the PR description (from the report §9, agreed): the single-remote auto-preselect is gone — an operator with exactly one remote gateway now picks explicitly between it and the embedded server. Faithful to the acceptance, but visible.
