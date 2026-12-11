# Task 15 review — PR15: backups + settings

- **Branch**: `feat/lite-pr15-backups-settings` (worktree `~/workspace/gowa-unified-pr15`)
- **Head**: `2bf7c6d` (base `main @ 5a9d125`)
- **Reviewer**: subagent reviewer, 2026-12-11 ~23:00 EET
- **Lite oracle**: `~/workspace/Gowa-Lite @ 0814ff8` (verified `0814ff83fec6672d53534e3bdee403d53b60cfa3`)
- **Verdict**: **NEEDS FIXES** — 2 Important findings (both wrong behaviour vs Lite in the settings service), 12 Minor findings. No Critical findings.

## Verdict rationale

The PR is large but largely Lite-faithful: migration 013, the VACUUM INTO backup job, the pre-migration hook, the settings KV, the inbox-policy enforcement point, the close-rating prompt send/retry/ingest, and the call auto-reject routes all check out against the cited Lite sources, and every gate I ran passes (see Gates). The two Important findings are both in `TestGowaSettings`/`gowaConfig` — places the brief explicitly demands Lite-exactness — and both are real, triggerable behaviour deviations, not nits. They are small fixes. Everything else is Minor and can be triaged to the final whole-branch review, except M2/M4/M5 which are cheap enough to fold into the fix round.

## Hard constraints — checked first

| # | Constraint | Result |
|---|---|---|
| 1 | Lite UI only; backend reimplemented in Go | PASS — no Lite backend code copied; all new logic is Go. |
| 2 | Surgical injection; `git merge upstream/main` stays possible | PASS — files touched are all inside `src/internal/lite/*`, plus `src/cmd/rest.go` (mount/hook/startup only) and `scripts/rebuild-lite-ui.sh`. No GOWA file outside the Lite tree and `rest.go` was modified. |
| 3 | No feature removed | PASS — the `CloseChat` gating change is the documented Lite-exact correction (queue only when enabled), not a removal. |
| 4 | No secrets in the repo | PASS — passwords stored `enc:v1:` only; nothing new resembling a secret in the diff. |
| 5 | Tenancy: `(tenant_id, key)`; cross-tenant → 404 | PASS — verified in code (`store/settings.go`) and tests (service + handler cross-tenant 404 for close-ratings and auto-reject). Backup/restore round-trip test proves tenant boundaries intact. |
| 6 | `usecase/TestStickerGIFConversionFailureCleansUp` out of scope | PASS (not flagged) — I confirmed it fails standalone with the known ffmpeg group/world-writable error (`sticker_gif_test.go:237`). |
| 7 | License: GOWA MIT, vendored Lite UI Proprietary | PASS — no "both MIT" text anywhere in the PR; vendored `LICENSE-GOWA-LITE` is byte-identical to `~/workspace/Gowa-Lite/LICENSE` (`cmp` clean); the script fails on a missing source license. |
| 8 | Migration 013 owns `settings` only; no `user_preferences` re-creation | PASS — `user_preferences` appears in `migrations.go` only in migration 002 and in comments; 013 creates `settings` only; inventory comment correct. |

## Important findings (must fix before merge)

### I1. `TestGowaSettings` drops saved credentials when the tested URL differs only by trailing slash/path — Lite reuses by same-origin
- **File**: `src/internal/lite/service/settings.go:304`
- **What is wrong**: `canReuse := url == savedURL` — raw string equality. Lite's `canReuseSavedGowaCredentials` (`server/security.ts:79-84`) returns true when either URL is empty and otherwise compares **origins** (`hasSameOrigin`, `:71-77`: `new URL(a).origin === new URL(b).origin`). The saved URL is trailing-slash-trimmed by `gowaConfig`, but the body URL in `TestGowaSettings` is only `TrimSpace`d, so testing the exact saved URL with a trailing slash (`http://127.0.0.1:3000/` vs saved `http://127.0.0.1:3000`), or with a path, makes Go probe with empty username/password while Lite probes with the saved credentials — a spurious auth failure.
- **Why it matters**: the setup page sends the URL exactly as the user typed it; a trailing slash is the most ordinary variation. The probe then reports unreachable/unauthorized for a working server with saved credentials.
- **Violated**: Lite `server/services/auth-settings-handlers.ts` (`testGowaSettings` via `canReuseSavedGowaCredentials`) + `server/security.ts:79-84`.
- **Fix**: implement same-origin comparison in Go (parse both URLs, compare scheme+host+port; true when either side is empty, mirroring Lite), and normalise the body URL the same way `gowaConfig` normalises the saved one before comparing. Add a test: saved `http://127.0.0.1:3000` with creds, test body `http://127.0.0.1:3000/` → probe receives the saved username/password.

### I2. `gowaConfig` legacy branch falls back to env when a stored key is an empty string — Lite uses the stored empty value
- **File**: `src/internal/lite/service/settings.go:165-166`
- **What is wrong**: `firstNonEmpty(storedURL, os.Getenv("GOWA_URL"))` (same for username) treats a *present-but-empty* stored key as absent. Lite `getGowaConfig` (`server/db/config-repo.ts:80-99`) uses `(storedUrl ?? env)` — presence, not non-emptiness. A PUT with an empty URL writes `gowa_url=""` via `SetSetting`, so after clearing the URL, a subsequent GET returns the `GOWA_URL` env value in Go but `""` in Lite (same for `gowa_username`).
- **Why it matters**: "clear the URL" silently un-clears itself whenever the bootstrap env var is set — the exact env that is set in deployed environments. The brief explicitly requires legacy-KV-first precedence to be Lite-exact.
- **Violated**: Lite `server/db/config-repo.ts:80-99`.
- **Fix**: key off presence (`hasURL`/`hasUsername`, already computed) instead of non-emptiness, e.g. `url = storedURL; if !hasURL { url = env }`, then trim + strip trailing slashes as now. Add a test: store `gowa_url=""` with `GOWA_URL` set in the environment → GET returns `""`. (The password branch is correct as written: env default, overridden only when the key is present.)

## Minor findings (deferred to final whole-branch review triage unless noted)

### M1. Test-endpoint envelope differs from Lite; the report misstates the success message
- **File**: `src/internal/lite/handler/settings.go:58,60`
- **What is wrong**: the handler always returns `code: "SUCCESS"` with message `تم الاتصال بنجاح` on ok (no device count) and `تعذر الاتصال بخادم gowa` on failure. Lite (`server/services/auth-settings-handlers.ts`, `testGowaSettings`) returns `تم الاتصال بنجاح (<n> حساب)` on ok, and on failure `code: result.code || 'FAILED'` with `message: result.error`. The implementer report claims the success message includes `(<n> حساب)` — the code does not.
- **Why it matters**: cosmetic only — the vendored UI (`src/pages/setup.tsx`, `src/lib/http.ts`) reads `results.ok` / `results.devicesCount` / `results.error`, so user-visible behaviour is equivalent. But the report's claim is false and the envelope is not Lite-exact.
- **Violated**: Lite `auth-settings-handlers.ts` (`testGowaSettings`).
- **Fix**: include `got.DevicesCount` in the success message and mirror Lite's failure code/message; correct the report line. (ProbeResult already carries `DevicesCount`/`Error`/`Code` — no shape change needed.)

### M2. Empty-patch PUT on close-ratings / call auto-reject succeeds; Lite 400s
- **File**: `src/internal/lite/service/settings.go` — `UpdateCloseRatings`, `UpdateCallAutoReject`
- **What is wrong**: a PUT body of `{}` is accepted as a no-op 200. Lite's `closeRatingSettingsSchema` (`server/validation/schemas.ts:193-203`) and `callAutoRejectSettingsSchema` (`:205-...`) both refine-require at least one field, 400 `يرجى تحديد إعداد واحد على الأقل للتحديث`. (The inbox-policy PUT is fine: Lite's `updateInboxPolicy` has no such refine.)
- **Why it matters**: silent no-op writes; a client bug that sends an empty patch looks like success.
- **Violated**: Lite `server/validation/schemas.ts` (both schemas).
- **Fix**: return `&ValidationError{Msg: "يرجى تحديد إعداد واحد على الأقل للتحديث"}` when all patch fields are absent (`enabled == nil && prompt == nil`; `enabled == nil && replyMessage == nil && !resetMessage`).

### M3. Close-ratings PUT accepts an undocumented `prompt` alias Lite does not have
- **File**: `src/internal/lite/handler/settings.go:108,115`
- **What is wrong**: the body struct accepts `prompt` in addition to `prompt_message`. Lite's `closeRatingSettingsSchema` accepts only `prompt_message`; no Lite caller sends `prompt`.
- **Why it matters**: speculative compat surface; Ponytail — unneeded code with no caller.
- **Violated**: Ponytail (reuse-first / no speculative surface); Lite `server/validation/schemas.ts:193`.
- **Fix**: remove the `PromptLegacy` field, or cite a caller that needs it.

### M4. Backup filename stamp hardcodes milliseconds as `000`
- **File**: `src/internal/lite/jobs/backup.go:119`
- **What is wrong**: `o.now().UTC().Format("2006-01-02T15-04-05-000Z")` — the `-000` is literal text, so every backup in the same second shares a stamp. Lite (`scripts/backup-db.ts`) uses the real ISO instant with `:`/`.` replaced. Two same-label backups inside one second (e.g. a manual `BackupNow` in the same second as the boot periodic tick) collide and the second fails with "backup already exists" → an `ALERT` log for a routine event. Different labels don't collide, so boot (pre-migration + periodic) is safe.
- **Why it matters**: spurious backup-failure alert; deviates from Lite's naming.
- **Violated**: Lite `scripts/backup-db.ts` (`toISOString().replace(/[:.]/g, '-')`).
- **Fix**: format with real milliseconds (`2006-01-02T15-04-05.000Z` then replace `.`/`:` — or `Format("2006-01-02T15-04-05-000Z07:00")` with the ms value substituted).

### M5. Hook-ordering test does not assert the failed open left zero migrations applied
- **File**: `src/internal/lite/jobs/backup_test.go:231-245` (`TestPreMigrationHookRunsBeforeMigrations`)
- **What is wrong**: the success branch proves the hook sees `COUNT(*) FROM schema_migrations == 0` (good). The failing-hook branch only asserts that re-opening with a nil hook reaches version 13 — which would also hold if some migrations had applied before the failure. It never asserts the failed open's DB has zero recorded migrations.
- **Why it matters**: the brief explicitly asked for proof that "a failing hook leaves zero migrations applied". The code path makes it true (hook runs before the migration loop), but the test doesn't prove it.
- **Violated**: task-15 brief, "prove it in a test".
- **Fix**: after the failed `OpenLiteDB`, open the file and assert `COUNT(*) FROM schema_migrations == 0` before re-opening.

### M6. Policy exemption is broader than Lite's: newsletters and status broadcast are also exempt
- **File**: `src/internal/lite/service/lifecycle_pr15.go:199`
- **What is wrong**: Lite's `enforceInboxPolicyBeforeSend` (`server/services/chat-lifecycle-policy.ts:98-115`) early-returns only for group JIDs (`isGroupJid`, `@g.us`). Go also exempts `@newsletter` and `status@broadcast`. Under `require_claim`, Lite would 409 a newsletter/status send with no assignment row; Go allows it. The code comment claims the Lite `isGroupJid` early return, which covers groups only.
- **Why it matters**: behaviour vs Lite in a policy-enforcement path; the comment over-claims Lite-exactness.
- **Violated**: Lite `chat-lifecycle-policy.ts:98-115`.
- **Fix**: either drop the two extra exemptions to match Lite, or keep them and document the deliberate deviation with a reason (newsletters/status have no assignment lifecycle in Go).

### M7. A recorded rating reply is still marked as an unread candidate
- **File**: `src/internal/lite/service/events.go:224` (with `src/internal/lite/service/lifecycle_pr15.go`, `HandleCloseRatingIngest`)
- **What is wrong**: ingest persists every inbound message with `MarkUnreadCandidate: true` and only afterwards runs the rating hook. Lite (`server/services/chat-sync.ts:456-470`) captures the rating first and passes `markUnreadCandidate: !rating`, so a "1–5" reply to a prompt never counts as unread.
- **Why it matters**: a customer's rating reply makes the (closed) chat show as unread in Go, where Lite suppresses it. Small, but it is a direct consequence of this PR's hook placement.
- **Violated**: Lite `chat-sync.ts:456` + `upsertCachedMessages(..., {markUnreadCandidate: !rating})`.
- **Fix**: run the capture before the persist and pass `MarkUnreadCandidate: !ratingRecorded` (requires `HandleCloseRatingIngest` to report its outcome), or record the deviation as accepted. Note: Go has no auto-reopen-on-customer-message step, so Lite's companion suppression (`if (rating) return null` for the lifecycle payload) has no Go counterpart to miss.

### M8. `readAssignment` lacks Lite's `''`-connection fallback — undocumented
- **File**: `src/internal/lite/service/lifecycle.go:396-406` (`readAssignment`, used by `EnforceInboxPolicyBeforeSend`)
- **What is wrong**: Lite reads the exact-connection assignment row, else the `''` (pre-migration) row (`readChatAssignmentRowWithFallback`, `server/db/lifecycle-assignments.ts:186-196`). Go reads the exact connection only. In a pure-Go DB this is inert — Go's model (`lifecycle.go:51`) deliberately never forks shadow `''` rows, and all Go assignment rows are written under their resolved connection — but the enforcement code's "Lite-exact" comment does not mention the omission.
- **Why it matters**: documentation accuracy; if any `''` assignment row ever exists (e.g. a future migration), enforcement would silently miss a closed assignment and allow a send Lite would block.
- **Violated**: Lite `lifecycle-assignments.ts:186` (by omission, not by contradiction).
- **Fix**: add one comment at `readAssignment` stating the fallback is intentionally not ported because Go never creates legacy `''` rows (cite `lifecycle.go:51`), or add the fallback.

### M9. Plaintext legacy `gowa_password` is used but never auto-upgraded to ciphertext on read
- **File**: `src/internal/lite/service/settings.go:165-178` (`gowaConfig`)
- **What is wrong**: Lite `getGowaConfig` (`server/db/config-repo.ts:80-99`) decrypts a plaintext stored password and re-encrypts it in place (`wasPlaintext` upgrade). Go's `decryptSecret` returns plaintext as-is (correct value — verified at `service/gateway.go:289-291`) but never writes the upgraded ciphertext back, so a plaintext password persists in the DB until the next PUT.
- **Why it matters**: security hygiene only; the value returned is correct.
- **Violated**: Lite `config-repo.ts:80-99` (plaintext-upgrade behaviour).
- **Fix**: after a successful plaintext read, `SetSetting(ctx, tenantID, "gowa_password", encryptSecret(plain, ...))` (best-effort, like Lite), or record as accepted.

### M10. `WithBackupNow` is dead public API (Ponytail)
- **File**: `src/internal/lite/jobs/backup.go:96-99`
- **What is wrong**: the option is defined but has no caller — not in production code, not in tests (only `WithBackupLabel` is used, at `:346,:361`). The `BackupOption`/`now` plumbing exists solely for it.
- **Why it matters**: Ponytail — code nobody asked for; smallest change wins.
- **Violated**: Ponytail (deletion beats addition).
- **Fix**: delete `WithBackupNow` (and the `now` field if nothing else uses it — `BackupDatabase` falls back to `time.Now`), or use it in a test that pins the filename stamp.

### M11. Redundant second nil-check of `ratingPromptSender`
- **File**: `src/internal/lite/service/lifecycle_pr15.go:102` (first check at `:65`)
- **What is wrong**: `sendQueuedRatingPrompt` checks `s.ratingPromptSender == nil` at the top and again after reading the prompt, with no intervening reassignment path in the function (the field is only set once at boot via `SetRatingPromptSender`).
- **Why it matters**: trivial dead check; reader noise.
- **Violated**: Ponytail (smallest readable code).
- **Fix**: delete the second check.

### M12. First-enabled connection ordering can differ from Lite's
- **File**: `src/internal/lite/store/gateway.go:130` (`ORDER BY created_at, id`)
- **What is wrong**: Lite picks the first enabled connection by `ORDER BY rowid ASC` (`server/db/config-repo.ts`, `getFirstEnabledConnectionRow`). Go orders by `created_at` (integer seconds) then random `id` — two connections created in the same second tie-break by random id, so the "first enabled" connection used by `gowaConfig` and by the `UpdateGowaSettings` write-through can differ from Lite's.
- **Why it matters**: narrow (same-second creation), but it decides which connection a legacy PUT overwrites.
- **Violated**: Lite `config-repo.ts` (`getFirstEnabledConnectionRow`).
- **Fix**: order by `rowid` in `ListGatewayConnections` (the table has a rowid), or document the tie-break difference. Note this is PR4-owned code touched only in its effect here; fixing the query is a one-line change.

### M13. Policy enforcement is not atomic, unlike Lite's transaction
- **File**: `src/internal/lite/service/lifecycle_pr15.go` (`EnforceInboxPolicyBeforeSend`)
- **What is wrong**: Lite runs the assignment read + auto-claim/reopen write inside `withImmediateTransaction` (`chat-lifecycle-policy.ts:118`). Go reads the assignment, then writes via `SaveAssignmentEvent` in a separate step, so two concurrent sends to the same pending chat can both auto-claim and emit duplicate `auto_claimed` events.
- **Why it matters**: low impact (outcome is idempotent — the chat ends up claimed by one of them — but duplicate lifecycle events / a lost claim race are possible).
- **Violated**: Lite `chat-lifecycle-policy.ts:118`.
- **Fix**: accept as a known race (document it), or wrap the read+write in a store transaction. Recommend documenting, not fixing, in this PR.

## Per-carry-over verdict

| Carry-over | Verdict |
|---|---|
| PR12 inbox-policy routes + send-path enforcement | **Implemented with minor gaps** (M6, M8, M13). Routes, gates, defaults, Arabic messages, and the enforcement point (after target resolution, before the idempotency claim, in both `SendText` and `SendMedia` — verified in `service/send.go`) match Lite. |
| PR12 close-ratings routes | **Implemented with minor gaps** (M2, M3). Keys, defaults, 1000-char cap, report shape (`count`/`average`/`by_user`/`recent`, LIMIT 10 — verified vs `close-rating-repo.ts:39`), cross-tenant 404 all verified. |
| PR12 close-rating prompt send + ingest capture | **Implemented with a minor gap** (M7). Enabled-gating correction is Lite-exact: `CloseChat` queues only when `close_rating_enabled:<pair>` is set (`chat-close-rating.ts:201-221`), the two updated PR12 tests (`TestRatingsRecordedOnce`, `TestLifecycleHTTPFlow`) were the only ones asserting unconditional queueing (verified by the full lite test pass and the diff). Prompt send, 48h window, backoff `[1m,5m,15m,1h]` then hourly until 24h (`close-rating-repo.ts:181-191`, Go `store/lifecycle.go:1266-1294` — verified identical), 60s resume tick, and ingest capture (Arabic digits, `1–5` / `n / 5`, `!isFromMe`, no media, 1:1 only) all match Lite. |
| PR13 call auto-reject settings part | **Implemented with a minor gap** (M2). Keys, defaults, reset semantics, recent LIMIT 15 (verified vs `call-reject-repo.ts:33`), gate `misc:calls.reject` on both verbs all match Lite (`call-auto-reject.ts`, `misc.ts:49-50`). |
| PR14 pre-migration hook for 012 | **Implemented** (test-proof gap M5 only). Hook runs once before the first pending migration, covers all migrations, aborts the open on failure — verified in code (`store/migrations.go`) and by the hook-ordering test (hook observes 0 recorded migrations). |
| Daily-reset routes | **Correctly not in this PR** — deferral legitimate (assigned to a later account-routes PR; `account.ts:85,101,119` confirmed present in Lite and absent here). |
| Platform settings under `/api/admin` | **Untouched** — correct, out of scope. |
| Live call auto-reject behaviour | **Deferred with reason — legitimate**. Lite handles it via the webhook/WS path (`gowa-webhook.ts:109`, `chat-sync.ts:308`, `event-routing.ts:143`, `CALL.OFFER` codes in `call-auto-reject.ts`); Go's `EventIngest` has no call-offer handling (verified: no `call` in `service/events.go`). Needs a later PR with a Go ingest call-offer path. |
| `POST /api/devices/:deviceId/call/reject` | **Deferred — legitimate**, same reason as above. |

## Other verification notes (checked, no finding)

- **Migration 013**: shape matches Lite `server/db/schema.ts:136-140` adapted per-tenant (`PRIMARY KEY (tenant_id, key)`); `updated_at` INTEGER seconds per Go convention; index present. Eight store version-pin tests now assert 13 (verified `auth_test.go:31`, `tenancy_test.go:42`, et al.).
- **Backups**: VACUUM INTO + integrity_check before/after, `wal_checkpoint(TRUNCATE)` with busy abort, `busy_timeout 5000`, mode 0600, partial removed on failure, SHA-256 + row counts, `<dbDir>/backups`, `<base>.<label>-<stamp>.bak.db`, retention periodic 7d / pre-migration 30d by mtime, unknown labels and non-matching files kept — all verified line-by-line against `scripts/backup-db.ts` and `server.ts:54,64,363-366` (6h + boot run). Restore semantics (journal_mode note, delete `-wal`/`-shm`) match Lite's restore note. `VerifyBackup`/`PruneBackups`/`RunScheduledBackup`/`BackupBeforeMigration` signatures as reported.
- **Settings API shapes**: `GET/PUT /api/settings/gowa`, `POST /api/settings/gowa/test` gates `settings:read`/`settings:write` match `auth.ts:46-48`; test reuses PR4 `TestCandidate` (no second prober — verified); PUT to an unreachable URL succeeds (verified in service + handler tests); no probe on save (verified: write-through uses `store.UpdateGatewayConnection`, a plain UPDATE, not `GatewayService.UpdateConnection`); password crypto reuses `encryptSecret`/`decryptSecret` (`service/gateway.go:253,285` — verified, including plaintext passthrough).
- **Wiring**: `registerLiteAPI` changes are mount/hook/startup only; admin group stays LAST (`rest.go:548` settings, `:579` admin — verified); shutdown stops both new jobs (`liteBackupStop`, `liteCloseRatingStop`); `SendSystemText` bypass is used only for the rating prompt (verified: sole caller is the `SetRatingPromptSender` closure in `rest.go`); the prompt send caches via the normal `cacheSentText` path, matching Lite's `upsertCachedMessages` after send.
- **`webhook_configured` deviation is justified**: Lite checks the `GOWA_WEBHOOK_SECRET` env; Go has a per-connection webhook receiver (`handler/webhook.go`, PR6) with per-connection secrets, so embedded → `true` and remote → `WebhookSecretEnc != ""` is the correct Go equivalent, not a gap.
- **Lite `''`-scope single-enabled-connection fallbacks** (`isCloseRatingEnabled`, `getRatingPrompt`, `getCallAutoRejectMessage` via `singleEnabledConnectionId()`) were **not** ported. This is defensible, not a finding: those fallbacks exist to migrate Lite's legacy bare device keys, which never exist in a Go DB (settings are written under the resolved pair from day one, and the pair key is used consistently by both the routes and the close/rating checks — the three-colon key behaviour the report debugged). Flagging only so the final review knows it was considered.
- **Ponytail trim pass**: verified — the reported removals (dead `scanCloseRatingRow`, unused `SendQueuedRatingPrompt` wrapper, debug probe test + `println`, `sql.NullInt` → `sql.NullInt64`) are all absent from the tree; single `firstNonEmpty` in `gateway.go:675`; reuse confirmed (probe, crypto, `DedupJob` timer shape, `firstNonEmpty`). Kept-public surface (`BackupNow`, `ResumeQueuedRatings`, `VerifyBackup`/`PruneBackups`/`RunScheduledBackup`, `PolicyError`) is each used by the job/hook/tests/handler. New dead code found by this review: only M10 (`WithBackupNow`).
- **No `PUT /api/settings/gowa` connection-reset gap**: Lite's handler resets the first connection after save (`wsBridge.resetConnection`); Go builds gateway clients per call (no client cache found in `GatewayService`), so no reset is needed. No finding.
- **Diff surface**: 30 files, +3336/−48 as reported; all files inside `src/internal/lite/*` except `src/cmd/rest.go` and `scripts/rebuild-lite-ui.sh`.

## Gates run + results

All commands from the worktree unless noted. Go `go1.26.0` (`~/go/bin/go`).

- `go build ./...` (from `src/`) — **PASS**.
- `go vet ./...` (from `src/`) — **PASS**.
- `go test ./internal/lite/... -count=1` — **PASS**, all 6 packages ok: handler 45.0s, jobs 3.3s, service 75.4s, store 7.5s, ui 0.08s, ws 1.0s.
- `go test ./... -count=1` — **only 2 failures, both known**: `cmd/TestMcpDocumentUpload` (i/o timeout) — **passes standalone**, confirming the brief's known sandbox load flake; `usecase/TestStickerGIFConversionFailureCleansUp` — fails standalone with the known ffmpeg group/world-writable error, **out of scope per brief, not flagged**.
- `bash scripts/rebuild-lite-ui.sh --check` (from worktree root) — **PASS** (`--check OK: vendored dist/ matches a fresh build of Lite@0814ff8`; `--check OK: vendored LICENSE-GOWA-LITE matches Lite@0814ff8`). `cmp` confirms the vendored license is byte-identical to `~/workspace/Gowa-Lite/LICENSE`.
- `gofmt -l` over all changed Go files — **clean**.
- **RED evidence**: not independently re-verifiable post-hoc (it predates the implementation); the new tests reference the new symbols, which is consistent with the claim. No reason to doubt it.
- **Live smoke boot**: **not re-run**, per the brief — no reason to doubt the implementer's smoke evidence. The paths it exercised (401 without session, settings CRUD round-trip, cross-tenant 404, probe `ok:false` on unreachable URL, pre-migration backup log line) are all covered by the handler/service/job tests I ran, and the pre-migration log line is corroborated by the hook-ordering test.

## Deferred (with reason + owning PR, if any)

- Live call auto-reject behaviour + `POST /api/devices/:deviceId/call/reject` — later PR (needs a Go ingest call-offer path); see carry-overs table.
- Daily-reset routes — later account-routes PR (per PR13 assignment).
- `usecase/TestStickerGIFConversionFailureCleansUp` — out of scope per brief; GitHub-runner CI is the arbiter.
- M13 (non-atomic policy enforcement) — recommend documenting as a known race rather than fixing in this PR.
- M8 (missing `''` fallback) — documentation-only; the fallback is inert in a pure-Go DB.
