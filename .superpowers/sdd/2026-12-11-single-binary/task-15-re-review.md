# Task 15 re-review — PR15 fix round 1

- **Branch**: `feat/lite-pr15-backups-settings` (worktree `~/workspace/gowa-unified-pr15`)
- **FIX_BASE**: `2bf7c6d`; **fix head**: `e72076d` ("lite: PR15 fix round 1 — same-origin credential reuse, presence-based gowaConfig, empty-patch 400s, real backup milliseconds, hook zero-migration assertion")
- **Review package**: `review-2bf7c6d..e72076d.diff` — 4 files, +184/−5 (verified with `git diff 2bf7c6d e72076d --stat`)
- **Reviewer**: subagent re-reviewer, 2026-12-11 ~23:00 EET
- **Lite oracle**: `~/workspace/Gowa-Lite @ 0814ff8` (verified `0814ff83fec6672d53534e3bdee403d53b60cfa3`)
- **Verdict**: **GO** — all 5 assigned findings are genuinely addressed, the D4 claim holds, no scope creep, no new breakage, no new finding that needs a round 2.

## Verdict rationale

Every one of the five fixes was checked against the implementation, the Lite source it claims to mirror, and the test that is supposed to prove it — and each holds up. `sameOrigin`/`urlOrigin` reproduce `URL.origin` semantics including the edge cases the test does not cover (different scheme/port, userinfo, unparseable URLs, default ports, case); `gowaConfig` now keys off presence exactly like Lite's `??`; both empty-patch guards sit after device resolution (404-before-400) with Lite's exact Arabic message; the backup stamp carries real milliseconds in Lite's `toISOString().replace(/[:.]/g, '-')` shape; and the hook-ordering test now asserts `COUNT(*) FROM schema_migrations == 0` after the failed open, against a code path whose ordering (table created → hook → first migration transaction) I verified in `store/migrations.go`. The fix report's RED→GREEN claims are consistent with what I can re-verify post-hoc (the new tests reference the new symbols and pass; the M5 assertion passes against unmodified code, which is itself the expected evidence for a test-proof gap). The D4 tenant-admin 200 was spot-checked and re-run: the test uses a real tenant admin (created via `CreateTenantWithAdmin`, logged in through the real login) hitting the real route with a real session, and the gate is exactly Lite's gate.

## Per-finding verdicts

### I1 — same-origin credential reuse: ADDRESSED
- **Impl**: `src/internal/lite/service/settings.go:311` (body URL normalised with `TrimRight` like `gowaConfig`), `:313` (`canReuse := sameOrigin(url, savedURL)`), `:336-368` (`sameOrigin`/`urlOrigin`).
- **Lite-faithful** (`server/security.ts:71-84`): true when either side is empty (`canReuseSavedGowaCredentials` `:79-84`); otherwise compares origins (`hasSameOrigin`, `new URL().origin`). Go matches: empty-side → true; scheme+host compared with default ports 80/443 dropped, scheme/host lower-cased — the way `URL.origin` drops them.
- **Edge cases verified empirically** (standalone harness copying the two functions verbatim from the worktree): trailing slash → reuse; path-only difference → reuse; different scheme → no reuse; different port → no reuse; userinfo in URL → reuse (both sides ignore userinfo, as `URL.origin` does); `http://host` vs `http://host:80` → reuse; `https` vs `:443` → reuse; uppercase scheme/host → reuse; unparseable URL (`://bad`) → no reuse; IPv6 `[::1]` → reuse. All 15 cases matched Lite semantics.
- **Test genuinely proves it**: `settings_test.go:160` (`TestSettingsGowaTestReusesSavedCredentialsOnSameOrigin`) — two fake GOWA servers returning the GOWA envelope; saved `http://127.0.0.1:PORT` + `admin`/`s3cret`, body `http://127.0.0.1:PORT/` → probe sends `Basic YWRtaW46czNjcmV0`; different-port server → probe sends no credentials. Re-run by me: **PASS** (0.53s).
- **Test-proof note**: the probe target URL is normalised twice (once here, once inside `TestCandidate` → `ValidateGowaURL`, `gateway.go:177-186`, which also strips trailing slashes) — harmless belt-and-braces; the comparison itself is what `sameOrigin` decides.
- **`sync/atomic.String` claim — sanity-checked TRUE**: the fix report says this sandbox's Go 1.26 toolchain module lacks `sync/atomic.String`, so the test records headers behind a `sync.Mutex`. I verified independently: a trivial program using `atomic.String` fails with `undefined: atomic.String` under `go1.26.0` (toolchain `golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64`), and that toolchain's `src/sync/atomic/type.go` contains `Bool`, `Pointer[T]`, `Int32`, `Int64` but zero occurrences of `String`. The Mutex approach in the test (`settings_test.go`, `mu` guarding `seen`, locked on both write and read) is correct. No production impact.

### I2 — presence-based `gowaConfig`: ADDRESSED
- **Impl**: `src/internal/lite/service/settings.go:165-177` — `url = storedURL; if !hasURL { url = os.Getenv("GOWA_URL") }` (same for username), then trim + strip trailing slashes as before. Password branch untouched.
- **Lite-faithful** (`server/db/config-repo.ts:80-99`): `(storedUrl ?? process.env.GOWA_URL ?? '').trim().replace(/\/+$/, '')` — presence (`??`), not non-emptiness. Go now matches exactly, including the per-field fallback (only `gowa_password` present → URL still falls back to env, as in Lite).
- **No other caller depends on the old fallback**: `gowaConfig` has exactly two callers, `GetGowaSettings` (`:213`) and `TestGowaSettings` (`:305`); `firstNonEmpty` is no longer used for URL/username anywhere in `settings.go` (remaining uses in the package are display names, error messages, MIME types — none touch the legacy keys). `SetSetting` upserts even an empty value (`store/settings.go:37-45`), so a stored `""` reads back as present — the test's premise holds.
- **Test**: `settings_test.go:216` (`TestSettingsGowaStoredEmptyWinsOverEnv`) — `GOWA_URL`/`GOWA_USERNAME` set in env, store `gowa_url=""` + `gowa_username=""` → GET returns `""` / `""`. Re-run by me: **PASS** (0.71s).

### M2 — empty-patch 400: ADDRESSED
- **Impl**: `src/internal/lite/service/settings.go:533-535` (`UpdateCloseRatings`: `enabled == nil && prompt == nil`) and `:635-637` (`UpdateCallAutoReject`: `enabled == nil && replyMessage == nil && !resetMessage`), both returning `&ValidationError{Msg: "يرجى تحديد إعداد واحد على الأقل للتحديث"}`.
- **Placement (404-before-400) verified**: in both functions the guard sits after `resolveSettingsDevice` returns (and after the tenant check), so a cross-tenant device still 404s first. The exact message matches Lite's refine message (`server/validation/schemas.ts:193-203` and `:205-...`); the auto-reject condition matches Lite's refine (`enabled !== undefined || reply_message !== undefined || reset_message === true`).
- **HTTP path**: the handler body structs use `*bool`/`*string` pointers with no defaults (`handler/settings.go:104-115, 140-152`), so a `{}` body reaches the service as all-nil and the guard fires; `writeError` already maps `ValidationError` to 400 (proven by the existing inbox-policy 400 test). Inbox-policy PUT untouched — confirmed, no such refine in Lite.
- **Tests**: `settings_test.go:343` (`TestSettingsCloseRatingsEmptyPatch`) and `:354` (`TestSettingsCallAutoRejectEmptyPatch`) — assert `*service.ValidationError` with the exact message. Re-run by me: **PASS** (0.60s / 0.59s).

### M4 — real-milliseconds backup stamp: ADDRESSED
- **Impl**: `src/internal/lite/jobs/backup.go:119` — `strings.ReplaceAll(o.now().UTC().Format("2006-01-02T15-04-05.000Z"), ".", "-")` → `2026-12-11T10-00-00-123Z`.
- **Lite-faithful** (`scripts/backup-db.ts:119`): `(options.now?.() ?? new Date()).toISOString().replace(/[:.]/g, '-')` produces the identical shape. The stamp matches `backupFileRe` (`backup.go:72`, `\d{3}Z` milliseconds), so pruning/restore filename parsing is unaffected.
- **Test**: `jobs/backup_test.go:72` (`TestBackupFilenameUsesRealMilliseconds`) — fixed times `.123` and `.456` in the same second, same label `periodic` → both succeed, filenames contain `2026-12-11T10-00-00-123Z` / `...-456Z`, paths differ. Re-run by me: **PASS** (0.06s). Live corroboration: the hook test's log line in my run shows a real-ms stamp (`...T21-05-52-217Z.bak.db`).
- **`WithBackupNow` (M10, deferred)**: not deleted, but now used by this test to pin the stamp — exactly the use the original review suggested. That is not a fix of M10, and M10 stays deferred.

### M5 — hook-ordering zero-migrations assertion: ADDRESSED
- **Test**: `jobs/backup_test.go:259-266` — after the failed `OpenLiteDB`, the test opens the file directly and asserts `COUNT(*) FROM schema_migrations == 0` before re-opening.
- **Code path verified** (`store/migrations.go:1100-1131`): `applyMigrations` creates the `schema_migrations` table first, collects pending migrations, runs `MigrationBackupHook` before the first migration transaction, and a hook error returns before any `INSERT INTO schema_migrations`. So the assertion proves what the brief asked — the failed open applied nothing.
- **Fix report's "passed against unmodified code" claim**: holds up as a test-proof gap, not a code bug — the assertion passed on my re-run too (the code was already correct; the test now pins it). Re-run by me: **PASS** (0.05s, full `TestPreMigrationHookRunsBeforeMigrations`).

## D4 — tenant-admin `GET /api/settings/inbox-policy` returns 200: HOLDS
- **Gate**: `src/internal/lite/handler/settings.go:64` — `service.RequireAnyPermission("chats:read", "settings:read", "settings:write")`, exactly the Lite gate per the brief.
- **Test spot-check**: `src/internal/lite/handler/settings_test.go:86-117` (`TestSettingsInboxPolicyHTTPFlow`) logs in with `mustTenantAdmin(t, app, st, 0, "set-pol")`. `mustTenantAdmin` (`handler/devices_test.go:184-200`) creates a real tenant with a plan via `CreateTenantWithAdmin` and logs in through the real login (`loginAs`), returning a real bearer token — it is a tenant admin, NOT the super-admin. The test then hits the real route (`GET /api/settings/inbox-policy`) with that session and asserts 200 with `auto_claim`/`block`. Re-run by me: **PASS** (0.31s).
- **Conclusion**: the owner's reported 403 (main @915de0f, before this PR's routes) does not reproduce on this branch. No gate change was needed and none was made. This does not block the PR15 merge.

## Scope creep — none
- Diff is exactly 4 files, +184/−5: `service/settings.go`, `service/settings_test.go`, `jobs/backup.go`, `jobs/backup_test.go` (verified via `git diff 2bf7c6d e72076d --stat`).
- **Deferred minors untouched**: M1 (handler envelope) and M3 (`prompt` alias at `handler/settings.go:108,115`) — no handler file in the diff; M6–M8, M11, M13 (lifecycle) — no lifecycle file in the diff; M9 (plaintext upgrade) — password branch untouched; M10 (`WithBackupNow`) — kept, now used by the M4 test; M12 (gateway ordering) — no gateway file in the diff. No new files, no new public API, no new dead code.
- **Ponytail**: the new code is the smallest Lite-faithful form in each case (30-line `sameOrigin`/`urlOrigin` pair after the `fetchBinary` reuse check was rejected for the right reasons; one-line M4; two 3-line M2 guards; presence checks reusing already-computed `hasURL`/`hasUsername`). No unnecessary new code found in the fix.

## New findings — none requiring a round 2

One non-blocking observation, recorded for the final whole-branch review triage, not a finding:

- **Observation (I1 edge, fail-closed)**: Go's `url.Parse` rejects invalid percent-escapes in the path (`http://host:3000/%zz` errors), while JS `new URL()` does not throw on them — so a body URL containing an invalid escape would not reuse credentials in Go where Lite would. The direction is fail-closed (probe without credentials rather than leaking them), the saved URL is validated by `ValidateGowaURL`, and a path escape cannot occur in a normal base URL. No fix requested.

## Gates run + results

All commands from the worktree unless noted. Go `go1.26.0` (`~/go/bin/go`, not on default PATH).

- `go build ./...` (from `src/`) — **PASS**.
- `go vet ./...` (from `src/`) — **PASS**.
- `gofmt -l` over all 4 changed files — **clean**.
- Targeted re-runs by me (all `-count=1`): the 4 new service tests **PASS** (I1 0.53s, I2 0.71s, M2 0.60s/0.59s); the 2 jobs tests **PASS** (M4 0.06s, M5 0.05s); `TestSettingsInboxPolicyHTTPFlow` **PASS** (0.31s).
- `bash scripts/rebuild-lite-ui.sh --check` (from worktree root) — **PASS** (`--check OK: vendored dist/ matches a fresh build of Lite@0814ff8`; `--check OK: vendored LICENSE-GOWA-LITE matches Lite@0814ff8`).
- `go test ./internal/lite/... -count=1` — **PASS on re-run**: jobs 11.5s, service 152.7s, store 15.0s, ui 0.2s, ws 1.0s, handler 94.6s→**FAIL once, then PASS standalone (32.3s)**. The single handler failure under the parallel lite run did not reproduce standalone and matches the fix report's load-flake account (same class as the review's known `cmd/TestMcpDocumentUpload` flake); no failing test name was captured from that run's truncated tail, and the full-suite run below passed the handler package outright, so this is recorded as a load flake, not a regression.
- `go test ./... -count=1` (from `src/`, full suite, log `/tmp/task15-fulltest.log`) — **only 2 failures, both known**: `cmd/TestMcpDocumentUpload` (i/o timeout — load flake; **passes standalone**, re-run by me, 0.45s) and `usecase/TestStickerGIFConversionFailureCleansUp` (known sandbox-only ffmpeg group/world-writable error, `sticker_gif_test.go:237` — **out of scope per brief, not flagged**). All lite packages ok (handler 77.8s, jobs 4.3s, service 113.6s, store 9.7s, ui 0.2s, ws 1.1s).
- **RED→GREEN evidence**: not independently re-verifiable post-hoc (it predates the implementation); the new tests reference the new symbols and pass, the M5 assertion's pass-against-unmodified-code behaviour is consistent with the fix report's test-proof-gap account, and the I1 test fails without the fix by construction (raw string equality cannot match a trailing-slash URL). No reason to doubt the fix report's RED→GREEN claims.
- **Live smoke boot**: not re-run — no startup/wiring change in this round (no `rest.go`, mount, hook, or job-scheduling change); every changed behaviour is exercised by tests, including an HTTP-level handler test (D4) and a live-probe test against a fake GOWA server (I1).

## Deferred (with reason + owning PR, if any)

- M1, M3, M6–M13 — untouched in this round, per the fix brief; recorded for final whole-branch review triage by the coordinator. (M10's `WithBackupNow` is now used by the M4 test, which does not close M10.)
- `usecase/TestStickerGIFConversionFailureCleansUp` — out of scope per brief; GitHub-runner CI is the arbiter.
- The `%zz` invalid-escape observation above — negligible, fail-closed; for final-triage awareness only.
