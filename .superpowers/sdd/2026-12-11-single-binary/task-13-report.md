# Task 13 report — PR13: business hours

- **Branch:** `feat/lite-pr13-business-hours` (worktree `~/workspace/gowa-unified-pr13`)
- **Base:** `main @ ac5b140`
- **Commit:** `d7405f5` — "PR13: business hours (Lite parity)"
- **Status:** DONE, not pushed, no PR created (coordinator handles push/PR/merge after review)
- **Lite oracle:** Gowa-Lite @ `0814ff8`

## 1. What was built

### Service — `src/internal/lite/service/businesshours.go`

`BusinessHoursService`: settings CRUD + the delayed away reply, ported from
Lite's `server/services/business-hours-service.ts` +
`server/db/business-hours-repo.ts` + `shared/business-hours.ts`.

Exact signatures:

```go
func NewBusinessHoursService(st *store.Store, devices *DeviceService, sender AwayReplySender, hub ws.Broadcaster, opts ...BusinessHoursOption) *BusinessHoursService
func WithBusinessHoursNow(now func() time.Time) BusinessHoursOption
func WithBusinessHoursRand(rand func() float64) BusinessHoursOption
func (s *BusinessHoursService) GetSettings(ctx context.Context, deviceID, connectionID string) (*store.BusinessHoursSettings, error)
func (s *BusinessHoursService) UpdateSettings(ctx context.Context, deviceID, connectionID string, in store.BusinessHoursSettingsInput) (*store.BusinessHoursSettings, error)
func (s *BusinessHoursService) MaybeScheduleAwayReply(ctx context.Context, tenantID string, in InboundAwayReply) (*store.PendingAwayReply, error)
func (s *BusinessHoursService) FirePendingAwayReply(ctx context.Context, pendingID int64) (AwayReplyOutcome, error)
func (s *BusinessHoursService) RearmPendingAwayReplies(ctx context.Context) (int, error)
func (s *BusinessHoursService) Start(ctx context.Context) func()   // re-arms; returns Stop
func (s *BusinessHoursService) Stop()
func (s *BusinessHoursService) HandleIngestEvent(ctx context.Context, tenantID string, evt IngestEvent)

// Pure rules (port of shared/business-hours.ts)
func DefaultBusinessHoursWindows() []store.BusinessHourWindow
func IsWithinBusinessHours(windows []store.BusinessHourWindow, now time.Time, utcOffsetMin int) bool
func NextOpeningTime(windows []store.BusinessHourWindow, now time.Time, utcOffsetMin int) (atMs int64, label string, ok bool)

// Sender contract (the fire path's gateway call)
type AwayReplySender interface {
    SendAwayReply(ctx context.Context, tenantID, connectionID, deviceID, jid, text, idempotencyKey string) (messageID string, err error)
}
type SendServiceAwayReplySender struct{ Send *SendService }
func (a SendServiceAwayReplySender) SendAwayReply(ctx context.Context, tenantID, connectionID, deviceID, jid, text, idempotencyKey string) (string, error)

// Outcomes
type AwayReplyOutcome string
const (AwayReplySent AwayReplyOutcome = "sent"; AwayReplyCancelled = "cancelled"; AwayReplyFailed = "failed"; AwayReplyGone = "gone")

// Inbound hook input (Lite InboundMessageInput, minus fields the Go ingest path already owns)
type InboundAwayReply struct {
    DeviceID, ChatJID, SenderJID, ConnectionID, DeviceOwnJID string
    IsFromMe bool
    EventTimestampMs int64
}
```

Constants (Lite-exact): `DefaultUTCOffsetMin = 180`,
`DefaultMinDelayMin = 2`, `DefaultMaxDelayMin = 5`,
`DefaultAwayMessage` (Lite's Arabic default with `{open_time}`),
`MaxAwayMessages = 4`, `MaxAwayMessageRunes = 1000`,
`MaxBusinessHourWindows = 14`, offset bounds −720..840, delays 0..60.

### Store — `src/internal/lite/store/businesshours.go`

```go
type BusinessHourWindow struct { ID int64; Days []int; StartTime, EndTime string }
type BusinessHoursSettings struct { DeviceID string; Enabled bool; UTCOffsetMin int; AwayMessages []string; MinDelayMin, MaxDelayMin int; Windows []BusinessHourWindow }
type BusinessHoursSettingsInput struct { Enabled bool; UTCOffsetMin int; AwayMessages []string; MinDelayMin, MaxDelayMin int; Windows []BusinessHourWindow }
type PendingAwayReply struct { ID int64; TenantID, ConnectionID, DeviceID, JID string; ScheduledAt, CreatedAt int64 }
type AwayReplyLogEntry struct { DeviceID, JID string; LastSentAt int64; LastVariantIdx int }

func (s *Store) GetBusinessHoursSettings(ctx, tenantID, connectionID, deviceID string) (*BusinessHoursSettings, error) // ErrNotFound when never saved
func (s *Store) UpsertBusinessHoursSettings(ctx, tenantID, connectionID, deviceID string, in BusinessHoursSettingsInput) (*BusinessHoursSettings, error)
func (s *Store) ClaimPendingAwayReply(ctx, tenantID, connectionID, deviceID, jid string, scheduledAtMs, nowMs int64) (*PendingAwayReply, error) // nil = cooldown active or already pending
func (s *Store) ListPendingAwayReplies(ctx) ([]*PendingAwayReply, error) // boot re-arm, system scope (see §4)
func (s *Store) GetPendingAwayReply(ctx, id int64) (*PendingAwayReply, error)
func (s *Store) DeletePendingAwayReply(ctx, tenantID string, id int64) (bool, error) // tenant-scoped
func (s *Store) GetAwayReplyLog(ctx, tenantID, connectionID, deviceID, jid string) (*AwayReplyLogEntry, error)
func (s *Store) UpdateAwayReplyLog(ctx, tenantID, connectionID, deviceID, jid string, lastSentAtMs int64, lastVariantIdx int) error
func (s *Store) HasOutgoingMessageSince(ctx, tenantID, connectionID, deviceID, chatJID string, sinceMs int64) (bool, error)
```

### Handler — `src/internal/lite/handler/businesshours.go`

```go
func RegisterBusinessHoursRoutes(r fiber.Router, svc *service.BusinessHoursService)
```

- `GET /api/accounts/:deviceId/business-hours` — `accounts:read`; library
  defaults for a device with no saved row.
- `PUT /api/accounts/:deviceId/business-hours` — `accounts:write`; Lite's
  Arabic success message `تم حفظ إعدادات ساعات العمل والرد التلقائي`.

## 2. Migration 011 contents

`src/internal/lite/store/migrations.go`, version 11, name `011_business_hours`.
Six Lite tables (DDL shapes from `server/db/schema.ts`, see citations in
§3), each with `tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE
CASCADE`:

| Table | Shape notes |
| --- | --- |
| `device_business_settings` | PK `(tenant_id, connection_id, device_id)`; `enabled` DEFAULT 0, `utc_offset_min` DEFAULT 180, `away_messages` TEXT DEFAULT `'[]'`, `min/max_delay_min` DEFAULT 2/5, `updated_at` INTEGER unix seconds (Go convention) |
| `business_hour_windows` | `id` AUTOINCREMENT, `days` TEXT JSON, `start/end_time`; index `(tenant_id, connection_id, device_id)`; UNIQUE `(tenant_id, connection_id, device_id, days, start_time, end_time)` (Lite's unique index plus `tenant_id`) |
| `away_reply_log` | PK `(tenant_id, connection_id, device_id, jid)`; `last_sent_at` INTEGER ms, `last_variant_idx` DEFAULT −1 |
| `pending_away_replies` | `id` AUTOINCREMENT; `scheduled_at`/`created_at` INTEGER ms; indexes `(tenant_id, connection_id, device_id, jid)` and `(tenant_id, scheduled_at)` |
| `device_daily_reset_settings` | PK `(tenant_id, connection_id, device_id)`; `reset_hour` CHECK 0..23, `timezone`/`last_run_date` TEXT, `last_run_at` TEXT (Lite ISO strings — no Go reader yet), `last_reset_count`, `updated_at` INTEGER |
| `call_auto_reject_logs` | PK `(tenant_id, connection_id, device_id, call_id)`; `reject_status` / `reply_status` CHECKs (Lite's 4/5 values); `created_at` TEXT (Lite ISO), `created_at_ms` INTEGER; index `(tenant_id, connection_id, device_id, created_at_ms DESC)` |

Deliberate deviations (same reasons as PR12): NO foreign key on
`connection_id` — Lite references `gowa_connections(id)`, but the embedded
connection (`""`, spec D8) has no row there. The inventory comment block atop
`migrations.go` now records "Created by migration 011" for the PR13 tables.

Only the business-hours settings + windows + away-reply tables get a service
in this PR; `device_daily_reset_settings` and `call_auto_reject_logs` are
schema-only here (their routes land in later PRs — see §8).

## 3. Lite citations for every behaviour decision

Lite checkout: `~/workspace/Gowa-Lite @ 0814ff8`. All paths relative to it.

| Decision | Lite citation |
| --- | --- |
| Routes + gates: GET `accounts:read`, PUT `accounts:write` on `/api/accounts/:deviceId/business-hours`; GET returns library defaults when no row | `server/routes/business-hours.ts:32-35,47,55-58,68` + `src/internal/lite/ui/inventory.md` (`business-hours.ts` (2)) |
| Settings shape: `enabled`, `utc_offset_min`, `away_messages` JSON array 1–4 variants, `min/max_delay_min`, windows one row each; PUT replaces windows entirely (delete + re-insert) | `server/db/schema.ts:605-629` (comment "JSON array of 1-4 variants"), `server/db/business-hours-repo.ts` (`upsertBusinessHoursSettings`) |
| Window dedup: canonical (sorted) days, exact duplicates skipped, UNIQUE index on `(connection_id, device_id, days, start_time, end_time)` | `server/db/business-hours-repo.ts` (`deduplicateBusinessHourWindows`, Task 3.8/D11 comment), `server/db/schema.ts:750-755` |
| Validation: offset −720..840; variants 1..4 × 1..1000 chars; delays 0..60, min ≤ max; ≤14 windows; days unique 0..6; start `HH:MM` (never 24:00), end `HH:MM` or 24:00; no overlapping windows | `server/validation/schemas.ts:251-326` (`businessHourWindowSchema`, `businessHoursUpdateSchema`) |
| Defaults: offset 180 (Riyadh), delays 2/5, default Arabic away message with `{open_time}`, windows Sat–Thu 08:00–15:00 + 16:00–24:00, Fri 16:00–24:00 | `shared/business-hours.ts:19-33` |
| Fail-silent: empty windows or any invalid window reads as inside hours | `shared/business-hours.ts:8-12` + `isWithinBusinessHours` |
| Days 0=Sunday..6=Saturday; overnight windows split across midnight | `shared/business-hours.ts` (header comment, `isWithinBusinessHours`, `dayIntervals`) |
| 12h cooldown, reserved at schedule time (`last_sent_at = nowMs` on claim); one pending row per customer; future `last_sent_at` never blocks | `shared/business-hours.ts:19`, `server/db/business-hours-repo.ts` (`claimPendingAwayReply` comment + code) |
| Variant rotation: uniform pick, never repeats the last variant for the same customer | `shared/business-hours.ts` (`pickVariantIndex`) |
| Delay sampled uniformly in [min, max] minutes | `shared/business-hours.ts` (`sampleDelayMs`) |
| `{open_time}` rendered fresh at send time from `nextOpeningTime` | `shared/business-hours.ts` (`renderAwayMessage`, `nextOpeningTime`, `formatOpenTimeLabel`) |
| Schedule guards: 1:1 only (no group/newsletter/status), not from-me, not internal library numbers, not blocked chat, late event for a deleted chat dropped before any write, enabled, outside hours | `server/services/business-hours-service.ts:164-220` (`maybeScheduleAwayReply`) |
| Fire re-checks: still enabled, still outside hours, no agent reply since scheduling, opening exists; send failure or persist-after-send failure drops the pending row with no retry; sent message persisted before broadcast | `server/services/business-hours-service.ts:225-330` (`firePendingAwayReply`) |
| Re-arm on boot: overdue rows fire immediately, future rows keep remaining delay; stop disarms all timers | `server/services/business-hours-service.ts:331-353` (`rearmPendingAwayReplies`, `startBusinessHoursProcessor`) |
| Daily-reset table shape | `server/db/schema.ts:494-505`, `server/db/daily-reset-repo.ts` |
| Call auto-reject log shape + statuses | `server/db/schema.ts:507-522`, `server/services/call-auto-reject.ts` (settings live in the PR15 `settings` KV, not in a table — hence schema-only here) |

## 4. Rulings

### Enforcement point — [مؤكد] from Lite code

Lite enforces in the ws-bridge upstream relay:
`server/ws-bridge/upstream-relay.ts:591` (`maybeScheduleBusinessHoursReply`),
called for **every 1:1 inbound MESSAGE frame after the message was persisted
(WS and webhook alike)** — the comment there says so explicitly, and both
paths flow through `relayScopedEvent`. There is no enforcement on the send
path, no cron/job, and no other hook.

Go equivalent: `EventIngest.Ingest` (`src/internal/lite/service/events.go`) —
both the whatsmeow sink (`HandleWhatsmeowEvent`) and the webhook receiver
(`IngestWebhook`) flow through it. This PR adds the minimal hook:

- `EventIngest.BusinessHoursHook func(ctx, tenantID, evt IngestEvent)`,
  invoked after a message is persisted + broadcast (the service itself
  filters to `MESSAGE_RECEIVED` only — edits must not re-trigger).
- `BusinessHoursService.HandleIngestEvent` adapts the event (sender JID,
  `IsFromMe` from the sink, event timestamp) and is fail-silent by contract.
- Wiring in `registerLiteAPI` (`src/cmd/rest.go`): the service is created
  after `SendService` (its sender), the hook is set, `Start()` re-arms
  pending rows, and **only then** `ingest.Start()` runs — so the first
  ingested event already reaches the hook. Shutdown calls the returned stop
  func before `ingest.Stop()`.

Deviations from Lite, recorded (not invented behaviour):

1. **Internal numbers:** Lite passes the relay's full set of upstream
   devices' own JIDs. The Go ingest event carries no such set, so the
   service checks the sender against the device mapping instead
   (`store.GetDeviceTenant(senderJID)` — a sender that resolves to a mapped
   device is an internal library number and gets no reply). The device
   itself is still covered by the sink-derived `IsFromMe`.
2. **`ListPendingAwayReplies` is system-scope** (all tenants), like Lite's
   global `listPendingAwayReplies` — it exists only for the boot re-arm;
   the fire path re-checks each row under its own `tenant_id` before
   sending anything.
3. **No `''`-scope fallback on read:** Lite's `getBusinessHoursSettings`
   reads the exact connection scope, then falls back to `''` (because its
   settings route wrote `''` while the fire path read the real connection).
   Go never writes a `''`-scoped row for a real connection — rows are keyed
   by the RESOLVED connection (PR12 convention), and the embedded
   connection IS `''` (spec D8) — so no fallback is needed.
4. **Sender:** Lite sends via `gowaFetch('/send/message')` with no user.
   Go reuses `SendService.SendText` through `SendServiceAwayReplySender`
   (user id 0 = the system sender; `sent_message_idempotency.user_id`
   carries no FK). `SendText` also persists the sent message as a from-me
   cached message, which is Lite's fire-path cache step — so the service
   does not cache again (documented on the `AwayReplySender` interface).
   The idempotency key is `away-reply-<pending id>`, so a retried fire
   never double-sends.

### Timezone — [مؤكد] from Lite code

Windows are evaluated in the device's **`utc_offset_min`** — a fixed minute
offset from UTC (`shared/business-hours.ts` `toLocalParts`: `new Date(nowMs
+ offset * 60_000)`, UTC getters). Default 180 = Riyadh
(`DEFAULT_UTC_OFFSET_MIN`, `shared/business-hours.ts:22`). There is no
server-timezone reading and no named device timezone anywhere in Lite's
business-hours code (`device_daily_reset_settings.timezone` is a separate,
unused-by-this-PR daily-reset field). Matched exactly. The `{open_time}`
label is rendered in Lite's `ar-EG` style (latin digits, 12-hour with ص/م,
Arabic weekday when another day) by `formatOpenTimeLabel`.

## 5. Tests

- `src/internal/lite/service/businesshours_test.go` (RED first):
  defaults, CRUD round-trip (incl. window replacement on second PUT),
  15 validation cases + valid 24:00/overnight windows, cross-tenant 404
  (tenant B's device via tenant A's session, GET + PUT), in-hours →
  allowed, out-of-hours → schedules (12h cooldown reserved at schedule
  time; second inbound schedules nothing), schedule skips (disabled,
  group/newsletter/status/from-me/internal number, empty windows
  fail-silent), fire sends (rendered `{open_time}`, log updated, pending
  gone, second fire → `gone`), fire cancelled by agent reply, fire
  cancelled inside hours, fire send failure drops pending, variant
  rotation (no immediate repeat, 13h later past cooldown), re-arm count,
  pure-rule cases (`IsWithinBusinessHours` incl. overnight, `NextOpeningTime`).
- `src/internal/lite/store/businesshours_test.go`:
  `TestMigration011CreatesBusinessHoursTables` — version 11, settings
  round-trip, claim + cooldown refusal, tenant-scoped delete.
- `src/internal/lite/handler/businesshours_test.go`: 401 without session
  (GET + PUT), full HTTP flow (defaults → PUT → GET, Arabic message,
  invalid → 400 `VALIDATION_ERROR`), cross-tenant GET + PUT → 404.

## 6. Gates run + results

| Gate | Result |
| --- | --- |
| RED evidence (Step 2) | `go test ./internal/lite/service/ -run TestBusinessHours` failed to **compile**: `undefined: service.BusinessHoursService`, `store.BusinessHoursSettingsInput`, … (test written before any implementation) |
| `go build ./...` (from `src/`) | PASS |
| `go build -o /tmp/gowa-pr13 .` | PASS |
| `go vet ./...` | PASS (clean) |
| `gofmt -l internal/lite/ cmd/` | Clean (after a `gofmt -w` pass on the 4 new files) |
| `go test ./internal/lite/service/` (targeted) | PASS |
| `go test ./internal/lite/handler/` (targeted) | PASS |
| `go test ./internal/lite/store/` (targeted) | PASS |
| `go test ./internal/lite/...` (all 6 packages) | PASS |
| `go test ./...` (full suite) | **All green except the known out-of-scope sandbox failure** (see below) |
| `bash scripts/rebuild-lite-ui.sh --check` | OK — vendored dist/ matches a fresh build of Lite@0814ff8 |
| Smoke boot (live) | Green, fail=0 — see §7 |

Full-suite runs (3 total):

1. **Run 1:** only `TestStickerGIFConversionFailureCleansUp` failed — the
   pre-existing sandbox-only ffmpeg failure (out of scope per the brief;
   GitHub-runner CI is the arbiter).
2. **Run 2:** additionally failed `TestBusinessHoursFireSends`,
   `TestBusinessHoursVariantRotation`, and 6 store migration tests. Two
   real causes, both fixed, not flakes:
   - **Zero-delay timer race (mine):** the test input used min=max=0 delay,
     so the timer armed by `MaybeScheduleAwayReply` could fire in the
     background before the test's explicit `FirePendingAwayReply`, making
     it return `gone`. Fix: test input now uses a 5-minute delay (the
     armed timer can never fire mid-test; the test fires explicitly).
   - **Hardcoded schema version (pre-existing tests):** 7 store tests
     asserted `require.Equal(t, 10, version)`; the schema is now 11.
     Bumped to 11 in `auth/canned/gateway/inbox/lifecycle/send/tenancy_test.go`
     (same bump PR12 did for 9→10).
3. **Run 3 (after both fixes):** only the sticker failure, plus
   `TestLifecycleHTTPBulk` (PR12 handler test) — **load flake**: passes
   standalone (`go test ./internal/lite/handler/ -run TestLifecycleHTTPBulk`
   → PASS in 0.27s) and the whole handler package passes alone
   (26.2s). Per the brief's known-flake rule, not treated as real.

## 7. Smoke boot (live)

Binary `/tmp/gowa-pr13-smoke/gowa`, run dir `/tmp/gowa-pr13-smoke-run`,
port 3135, script `/tmp/pr13-smoke.sh`, log `/tmp/gowa-pr13-smoke-run/smoke.log`.
Command: `APP_HOST=127.0.0.1 APP_PORT=3135 APP_UI_AUTO_UPDATE=false
LITE_DB_PATH=/tmp/gowa-pr13-smoke-run/gowa-lite.db
ADMIN_PASSCODE=smoke-pr13-pass /tmp/gowa-pr13-smoke/gowa rest`.
Server terminated cleanly via trap; no `gowa` process left; port 3135 free.

Results (final run, fail=0): `GET /health` 200 (`OK` body — Go's health
endpoint returns plain `OK`, not Lite's JSON); `GET /` 200 Lite HTML;
`GET /api` (no session) 401; business-hours routes 401 without session;
root setup 201; plan created; tenants A+B 201; logins OK;
`POST /api/devices` 201 (disconnected `main-a-smoke`); `GET
business-hours` 200 defaults (disabled, offset 180, 3 windows); `PUT`
200 (Arabic saved message, enabled, 1 window); `GET` 200 reads the saved
row; `PUT` invalid offset → 400 `VALIDATION_ERROR`; cross-tenant GET +
PUT → 404.

Smoke caveats (script-level, not product bugs — same class as PR12's):
first run failed because the login helper printed its check line to stdout,
polluting the captured token (header parse 400s); fixed to stderr. Second
run failed because `POST /api/devices main-a` returned 500 — the device
registry lives in `src/storages/` (gitignored), shared across runs, so the
second run collided with the first run's `main-a`; fixed with a unique
device id per run (`main-a-smoke`).

## 8. Diff surface vs upstream (surgical injection)

Commit `d7405f5`: 16 files, +2075/−9.

- Only GOWA-owned file modified outside `src/internal/lite/*`:
  `src/cmd/rest.go` (+29/−1 — mount only: business-hours service creation,
  route mount, hook wiring, `ingest.Start()` moved after the hook is set,
  stop func on shutdown, mount comment).
- Inside `src/internal/lite/*`:
  - New: `service/businesshours.go` (805), `service/businesshours_test.go`
    (483), `store/businesshours.go` (402), `store/businesshours_test.go`
    (58), `handler/businesshours.go` (51), `handler/businesshours_test.go`
    (110).
  - Modified: `service/events.go` (+16 — `BusinessHoursHook` field + call
    after persist), `store/migrations.go` (+115 — migration 011 + inventory
    comment), 7 pre-existing store test files (+1/−1 each — schema version
    10→11).
- `git merge upstream/main` stays possible: no upstream GOWA behaviour
  changed (no feature removed; the only behavioural change to existing
  code is the moved `ingest.Start()` — same worker, started a few lines
  later, before any event can be enqueued — and the additive ingest hook,
  nil unless wired).

## 9. Ponytail trim (owner order, full level, applied before commit)

| Trimmed | Lines saved | Why safe |
| --- | --- | --- |
| Pure helpers unexported (`parseHHMM`, `isValidBusinessWindow`, `windowsOverlap`, `pickVariantIndex`, `sampleDelayMs`, `renderAwayMessage`, `businessHoursCooldownMs`) | ~0 (renames) | Zero callers outside their own file; the exported surface is now only what tests / other packages use: `IsWithinBusinessHours`, `NextOpeningTime`, `DefaultBusinessHoursWindows` |
| No `''`-scope fallback on settings read | ~10 | Go never writes a `''`-scoped row for a real connection (rows keyed by resolved connection); Lite's fallback exists only for its legacy split |
| No separate sent-message cache in the fire path | ~15 | `SendService.SendText` already caches via `cacheSentText`; the contract is documented on `AwayReplySender` instead of duplicated |
| No `TableColumns` store helper for the migration test | ~20 avoided | Would have been production API for one test; the migration test proves the tables via round-trips (the PR12 pattern) |
| No per-id fire mutex | ~10 avoided | A pending row has exactly one timer (re-arm stops the old one first) and no other fire caller exists in production; the race only existed in tests and was fixed there (5-minute delay) |

**Kept, with reason (trimming would risk the brief's requirements):**
- Full zod validation in `validateBusinessHoursInput` (trust-boundary
  validation — never cut).
- Tombstone + blocked-chat + internal-number guards in
  `MaybeScheduleAwayReply` (Lite's exact guard list; each is a
  spam/privacy guard).
- Fire-time re-checks (enabled / hours / agent reply / opening) and the
  no-retry drop on failure (Lite's defined behaviour).
- Tenant scoping on every store call + cross-tenant 404 via
  `ResolveDevice` (R-T3/R-T4).
- All tests for non-trivial logic (pure rules, CRUD, validation,
  cooldown, rotation, fire outcomes, re-arm, cross-tenant, HTTP gates).

**Skipped / not built:** nothing in scope was skipped. The service has no
daily-reset or call-reject behaviour (schema-only tables by design).

## 10. Deferred (with reason + owning PR)

| Item | Reason | Owner |
| --- | --- | --- |
| Daily-reset routes (`GET/PUT /api/devices/:deviceId/daily-reset`, `POST .../run` — Lite `account.ts`) | Table created in migration 011; the routes + service belong with the account-routes PR, not business hours | Later PR (account routes — not PR14/PR15 as scoped; coordinator to assign) |
| Call auto-reject routes (`GET/PUT /api/devices/:deviceId/call/auto-reject`, `POST .../call/reject` — Lite `misc.ts`) | Log table created in migration 011; the settings live in the PR15 `settings` KV (`call_auto_reject_enabled/message:<pair>`, `server/services/call-auto-reject.ts:43-55`), so the routes need PR15's table | Later PR (misc routes; settings part PR15) |
| Inbox-policy + close-ratings settings routes | PR12 carry-over, explicitly not this PR | PR15 (per PR12 report) |
| Close-rating prompt send | PR12 carry-over (needs PR15 settings table) | PR15 |
| Away-reply send on remote (non-embedded) connections | Wired through the same `SendService` remote path as any send (gateway `POST /send/message`); no live remote gateway existed in the smoke env, so only the embedded path was exercised live — the remote path is the already-tested `SendText` remote branch | Covered by existing send tests; live remote verification needs a gateway (out of scope) |

---

## Appendix — Fix round 1/5 (review NEEDS FIXES → I-1, I-2)

- **Branch:** `feat/lite-pr13-business-hours`, worktree `~/workspace/gowa-unified-pr13`, base commit `d7405f5` (reviewed). Fix commit: `ad031a2` ("PR13 fix round 1: atomic away-reply claim (I-1), wire DeviceOwnJID (I-2)"). Not pushed, no PR created.
- **Scope:** I-1 and I-2 ONLY. Minors M-1–M-7 left untouched (no changes to `parseHHMM`, fire error paths, variant guard, JID normalization, PUT zero-values, `Start()` re-arm logging, or the schema-only tables). `git diff --stat` at fix time: 5 files, all inside the two findings.
- **Live smoke boot:** skipped per the brief — neither fix changes runtime wiring (I-1 is store-internal transaction mechanics; I-2 fills one field on an existing call path). Both are covered by the new tests below.

### I-1 — `ClaimPendingAwayReply` atomicity (reviewer's preferred fix: BEGIN IMMEDIATE)

**What changed**

- `src/internal/lite/store/migrations.go` — new `withImmediateTx` helper (next to `withTx`): grabs one dedicated connection via `db.Conn`, executes `BEGIN IMMEDIATE`, runs the closure, then `COMMIT` (or `ROLLBACK` on error / failed commit). `database/sql` has no `TxOptions` for this, so the transaction is driven explicitly. Comment records why: a deferred transaction takes no lock until its first write, and in WAL mode the second writer then fails with `SQLITE_BUSY_SNAPSHOT` ("database is locked") instead of waiting. The DSN's 30s busy timeout lets a second `BEGIN IMMEDIATE` wait for the first writer to commit.
- `src/internal/lite/store/businesshours.go:245` — `ClaimPendingAwayReply` now runs through `withImmediateTx` (closure parameter type `*sql.Tx` → `*sql.Conn`; body statements unchanged, same signatures). Doc comment updated to "ONE immediate (BEGIN IMMEDIATE) transaction". No UNIQUE index added (the reviewer's preferred mechanism was chosen; no schema change, no migration-version churn). Fire-time re-check and all other behaviour untouched.
- `src/internal/lite/store/businesshours_test.go` — new `TestClaimPendingAwayReplyConcurrent`: two `Store` handles on the SAME file DB (each owns a single-connection pool, so the claims run on two real SQLite connections), 8 goroutines behind a start barrier, half per store, 10 rounds with a fresh customer JID each; asserts exactly one non-nil claim and exactly one stored pending row per round.

**Why two stores:** a single store's `MaxOpenConns(1)` pool serializes transactions at the pool level, so a concurrency test through one handle would pass even on the old code and hide the race. The test exercises transaction-level atomicity — the property Lite guarantees and the fix restores — independent of the pool setting. (In production the pool currently serializes too, so the fix is defence-in-depth: the guarantee now holds at the transaction level regardless of pool size.)

**RED evidence (old code, test only, fix stashed):** `TestClaimPendingAwayReplyConcurrent` FAILS on the pre-fix code — `database is locked` from a concurrent claim (round 1, `businesshours_test.go:109`), reproduced twice: once on the first run, once with `-count=3` after `git stash push` of the two production files only. The failure mode is the `SQLITE_BUSY_SNAPSHOT` path described above: a deferred tx that has read, then tries to write after the other connection committed, errors immediately instead of waiting. After restoring the fix: PASS, `-count=3` (3/3).

### I-2 — `DeviceOwnJID` dead code (wired, not deleted)

**What changed**

- `src/internal/lite/service/businesshours.go:802` — `HandleIngestEvent` now passes `DeviceOwnJID: evt.DeviceID` (one line). The branch at :580 was kept as-is. The `GetDeviceTenant` internal-number check still runs after it, so wiring weakens nothing: it is an additional guard only. On the sink path `evt.DeviceID` is the storage JID (`cmd/rest.go` sink comment: "the storage identity, never the alias"); on the webhook path it may be an alias, which can never equal a sender JID, so no false skip is possible there.
- `src/internal/lite/service/businesshours.go:364-369` — `InboundAwayReply` doc comment updated: it previously claimed the own JID came "from the sink's is_from_me"; it now states `DeviceOwnJID` carries the event's device id and is an additional guard only.
- `src/internal/lite/service/businesshours_test.go` —
  - New sub-case `"own device JID"` in `TestBusinessHoursScheduleSkips`: `DeviceOwnJID` = sender = `9999999999@s.whatsapp.net`, an UNMAPPED JID, so only the `DeviceOwnJID` branch can skip it (the `GetDeviceTenant` check would not catch it). This passes on old code too (the branch existed) — it is the branch regression test.
  - New `TestBusinessHoursHandleIngestEventOwnDevice`: drives the production entry point — settings seeded at store level for the deliberately unmapped device JID `9999999999@s.whatsapp.net`, `HandleIngestEvent` with `DeviceID == SenderJID ==` that JID, asserts zero pending rows. This is the decisive wiring test.

**RED evidence (old code):** `TestBusinessHoursHandleIngestEventOwnDevice` FAILS before the wiring fix — one pending row was scheduled for the own-device sender (`Should be empty, but was [0x...]`), i.e. the dead-code bug reproduced. After the fix: PASS.

### Gates (all run from `src/`, Go 1.26.0 via `$HOME/go/bin/go`)

| Gate | Result |
| --- | --- |
| `go build ./...` | PASS |
| `go vet ./internal/lite/... ./cmd/` | PASS (clean) |
| `gofmt -l` on the 5 touched files | clean (no output) |
| Scoped Lite tests `go test ./internal/lite/... -count=1` | PASS — all 6 packages (handler 42.2s, service 66.9s, store 5.7s, jobs, ui, ws) |
| Full suite `go test ./... -count=1` | Only failure: `usecase/TestStickerGIFConversionFailureCleansUp` — the known out-of-scope sandbox-only ffmpeg failure (same as the reviewer's runs). No other failure, no load flake. |
| `bash scripts/rebuild-lite-ui.sh --check` | PASS — "vendored dist/ matches a fresh build of Lite@0814ff8" |
| Live smoke boot | Skipped per brief (no runtime-wiring change; see above) |

### Minors M-1–M-7 — confirmation untouched

No edits to `parseHHMM` (M-1), `FirePendingAwayReply` error paths (M-2), variant indexing (M-3), `normalizeWhatsAppJID` (M-4), handler PUT decoding (M-5), `Start()` re-arm error handling (M-6), or migration 011 schema-only tables (M-7). Full diff files: `store/migrations.go` (helper only), `store/businesshours.go` (claim only), `store/businesshours_test.go` (concurrency test only), `service/businesshours.go` (wiring line + struct comment), `service/businesshours_test.go` (two tests only).
