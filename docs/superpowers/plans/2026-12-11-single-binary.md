# Single Binary (GOWA + Gowa-Lite UI) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship one binary that serves the Gowa-Lite UI at `/` plus the full GOWA API, with Lite's backend features reimplemented in Go under `src/internal/lite/`, zero-config, no GOWA feature removed, `git merge upstream/main` always possible.

**Architecture:** New Go packages `src/internal/lite/{store,service,handler,ws,jobs}` follow GOWA's layered contracts (transport in `handler`, orchestration in `service`, DTOs local to lite packages). The Lite frontend is vendored as built `dist/` and embedded with `go:embed`. Wiring only in `src/cmd/rest.go` (+ env/flags in `src/cmd/root.go` if needed). Lite data lives in a separate `gowa-lite.db` with append-only migrations.

**Tech Stack:** Go 1.26, Fiber v3, whatsmeow (pinned in `src/go.mod`), SQLite (`node:sqlite` is Lite-only; Go side uses GOWA's existing SQLite stack), React+Vite+Tailwind frontend (built, not edited), `gh` for PRs.

**Spec:** `docs/superpowers/specs/2026-12-11-single-binary-design.md` — the plan argues from the spec; executors read both.

## Global Constraints

- Go commands run from `src/`; module `github.com/aldinokemal/go-whatsapp-web-multidevice`.
- Do NOT modify existing GOWA files except minimal wiring (route mounts in `src/cmd/rest.go`, env/flags in `src/cmd/root.go`). New code lives in `src/internal/lite/*`.
- From Gowa-Lite take ONLY the UI (frontend). No Lite server code moves over; Lite backend features are reimplemented in Go.
- Lite UI source is Lite `main@0814ff8` only; admin-assign cross-device is OUT of scope.
- Device scope uses `client.Store.ID.ToNonAD().String()`, never the user-facing alias.
- No secrets, `.env`, SQLite DBs, sessions, QR codes, or media in commits. Public repo.
- NEVER deploy to any live server. No live changes of any kind.
- Gates per task: `go build`, `go vet`, `go test ./...` (from `src/`), frontend `npm run build` + `tsc --noEmit` (when the frontend is touched), smoke boot (binary starts, `/` + `/health` answer, no pairing).
- One worktree + one branch per PR (`feat/lite-prN-<name>`), one implementer + one reviewer per task, sequential PRs, `gh pr create` + merge when gates are green. No two agents in one worktree, no two tasks in one worktree.
- SDD workspace: run `bash scripts/sdd-workspace <plan file>` from the repo before PR0; briefs/reports/review packages live there. Ledger is `PROGRESS.md` (not the SDD ledger file).
- The owner overrode the pipeline's approval gates for this project (recorded in PROGRESS.md): PRs merge when gates are green, no waiting for approval. Silence: no questions to the owner; decide by best practice and record rulings in PROGRESS.md.

## Review Focus

- A request without a valid Lite session reaching `/api` must get 401 — test in PR2 (auth), re-checked by PR8 (RBAC).
- A user reading another device's chats must get nothing (device-scoped queries everywhere) — test in PR4 (inbox read).
- Inbound WhatsApp events must not block the event loop (bounded async ingest + broadcast) — test in PR5 (live WS).
- A scheduled send must fire exactly once per occurrence across restarts (pinned message id + lease recovery, mirroring GOWA's `schedule.go` discipline) — test in PR6.
- A Lite DB migration must never apply twice or corrupt on upgrade (append-only migrations + integrity check at boot) — test in PR2, re-checked in PR14.

---

### Task 0: PR0 — repo layout + CI gates

**Files:**
- Create: `src/internal/lite/doc.go` (package docs for `store`, `service`, `handler`, `ws`, `jobs` — one `doc.go` per package or a single layout file; implementer decides, records it)
- Create: `.github/workflows/lite-ci.yml` (jobs: `go build`, `go vet`, `go test ./...` from `src/`; frontend `npm run build` + `tsc --noEmit` from the Lite UI dir once PR1 adds it — PR0 wires the Go jobs only and stubs the frontend job with a TODO comment)
- Modify: none in GOWA-owned code

**Interfaces:**
- Consumes: spec D2 (layout), D12 (gates)
- Produces: package skeleton importable as `github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/{store,service,handler,ws,jobs}`; CI workflow that runs on PRs

**Steps:**
- [ ] Step 1: Create the package skeleton files with `package store|service|handler|ws|jobs` + a one-line doc comment each.
- [ ] Step 2: Run `go build ./...` from `src/` — expect PASS (empty packages compile).
- [ ] Step 3: Write `.github/workflows/lite-ci.yml` with the Go jobs (checkout, setup-go 1.26, `go build ./...`, `go vet ./...`, `go test ./...` from `src/`).
- [ ] Step 4: Validate the YAML (`python3 -c "import yaml; yaml.safe_load(open('.github/workflows/lite-ci.yml'))"` or `actionlint` if installed) — expect no parse errors.
- [ ] Step 5: Commit on branch `feat/lite-pr0-layout-ci`, push, `gh pr create`, merge when CI is green.

### Task 1: PR1 — embed Lite frontend + serve at `/`

**Files:**
- Create: `src/internal/lite/ui/embed.go` (go:embed `dist/*`, Fiber static handler + SPA fallback for non-`/api` paths)
- Create: `src/internal/lite/ui/dist/` (vendored built output of Lite@0814ff8 — build with `npm run build` in `~/workspace/Gowa-Lite` at commit `0814ff8`, copy `dist/`)
- Create: `scripts/rebuild-lite-ui.sh` (rebuilds `dist/` from the pinned Lite commit; refuses to run with a dirty Lite tree or a different commit unless `--force` is passed and the override is recorded)
- Create: `src/internal/lite/ui/inventory.md` (full endpoint inventory: every route in Lite `server/routes/*.ts` + every call in `src/api/requests/*.ts`, method + path + auth/permission; this inventory is the contract oracle for PR2–PR14)
- Modify: `src/cmd/rest.go` (mount Lite UI at `/`, move gowa-ui to `/gowa`; keep `/health` public and `/api` unshadowed)
- Test: `src/internal/lite/ui/embed_test.go` (Fiber `app.Test`: `/` returns Lite `index.html`, unknown SPA path returns `index.html`, `/gowa` returns gowa-ui, `/api/__lite_missing__` returns 404 not the SPA)

**Interfaces:**
- Consumes: spec D1 (serving), D5 (vendored dist), PR0 skeleton
- Produces: `liteui.Handler() fiber.Handler` (or equivalent name — record the exact symbol in the task report); inventory file all later PRs read

**Steps:**
- [ ] Step 1: Write the failing test `TestLiteUIServesIndex` in `embed_test.go` (GET `/` → 200 + `text/html` + contains the Lite root div marker from `dist/index.html`).
- [ ] Step 2: Run it — expect FAIL (no handler yet).
- [ ] Step 3: Build Lite `dist/` at `0814ff8`, copy to `src/internal/lite/ui/dist/`, write `scripts/rebuild-lite-ui.sh`.
- [ ] Step 4: Implement `embed.go` (embed + static + SPA fallback that never captures `/api/*`, `/health`, `/gowa/*`, `/statics/*`, `/mcp/*`).
- [ ] Step 5: Wire the mounts in `src/cmd/rest.go` (Lite at `/`, gowa-ui at `/gowa`).
- [ ] Step 6: Run the test + `go build` + `go vet` — expect PASS.
- [ ] Step 7: Smoke boot: `go run . rest` (or built binary) with a temp dir, `curl /` → Lite HTML, `curl /gowa` → gowa-ui, `curl /health` → OK. No pairing.
- [ ] Step 8: Write `inventory.md` (method + path + permission for every Lite route; count the endpoints and record the total).
- [ ] Step 9: Commit on branch `feat/lite-pr1-embed-ui`, push, `gh pr create`, merge when gates are green. Record the diff surface vs upstream in PROGRESS.md.

### Task 2: PR2 — auth (admin login/sessions, passcode bootstrap) + Lite store

**Files:**
- Create: `src/internal/lite/store/store.go` (open `gowa-lite.db`, default `storages/gowa-lite.db`, env `LITE_DB_PATH`; integrity check at boot)
- Create: `src/internal/lite/store/migrations.go` (append-only migrations; first migration creates Lite's auth tables: users, sessions, roles, permissions — schema inventoried from Lite `server/db.ts` + `server/db/`; record the inventoried tables in the task report)
- Create: `src/internal/lite/store/auth.go` (user/session repository: create user, verify password with bcrypt, create/revoke session tokens)
- Create: `src/internal/lite/service/auth.go` (login, logout, logout-everywhere, me, preferences, ws-ticket issue, auth status; passcode bootstrap only when no admin exists; production boot refuses `ADMIN_PASSCODE` with an active admin — same guard as Lite Task 1.4/S7)
- Create: `src/internal/lite/handler/auth.go` (Fiber routes per inventory: `POST /api/auth/login`, `POST /api/auth/logout`, `POST /api/auth/logout-everywhere`, `GET /api/auth/me`, `GET /api/auth/status`, `POST /api/auth/setup`, `PUT /api/me/preferences`, `POST /api/auth/ws-ticket`, `GET /api/me/ratings`)
- Test: `src/internal/lite/service/auth_test.go`, `src/internal/lite/handler/auth_test.go` (temp SQLite DBs; login success/failure, session required → 401, passcode bootstrap once, boot-refusal guard)
- Modify: `src/cmd/rest.go` (mount the lite `/api` group — one mount point all later PRs extend; record the exact mount in the report)

**Interfaces:**
- Consumes: spec D4 (Lite DB), D6 (auth), inventory.md (auth routes)
- Produces: `store.OpenLiteDB(path string) (*Store, error)`; `service.AuthService` with `Login/Login/Logout/Me/IssueWsTicket` (exact signatures in the report); `handler.RegisterAuthRoutes(r fiber.Router, svc)`; session middleware `RequireAuth` usable by all later PRs

**Steps:**
- [ ] Step 1: Inventory Lite's auth tables + session mechanism from `server/db.ts`, `server/db/`, `server/middleware/auth.ts`, `server/services/session*` — write the inventory as a comment block at the top of `migrations.go`.
- [ ] Step 2: Write failing tests: login with correct password → 200 + session; wrong password → 401; `/api/auth/me` without session → 401; passcode setup with existing admin → refused.
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement store + migrations + service + handler (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Smoke boot: create admin via passcode, log in through the served Lite UI login page flow (`curl` the login endpoint), then `GET /api/auth/me` with the session → 200.
- [ ] Step 7: Commit on branch `feat/lite-pr2-auth`, push, `gh pr create`, merge when gates are green. Record diff surface in PROGRESS.md.

### Task 3: PR3 — devices/accounts + gateway connections

**Files:**
- Create: `src/internal/lite/service/devices.go` (list devices, alias, status, QR image, login/code/logout/reconnect — delegating lifecycle to GOWA's `DeviceManager`; storage identity via `Store.ID.ToNonAD().String()`)
- Create: `src/internal/lite/service/gateway.go` (remote-GOWA HTTP client mirroring Lite's `gowa-client.ts`: base URL + Basic Auth + per-connection webhook secret; embedded device manager as the default connection)
- Create: `src/internal/lite/handler/devices.go` (routes per inventory: `GET /api/devices`, `POST /api/devices`, `PATCH /api/devices/:id/alias`, `DELETE /api/devices/:id`, `GET /api/devices/:id/login`, `POST /api/devices/:id/login/code`, `POST /api/devices/:id/logout`, `POST /api/devices/:id/reconnect`, `GET /api/devices/:id/status`, `GET /api/devices/:id/qr-image`, `GET /api/unified/accounts`, `GET /api/users/assignable-accounts`)
- Create: `src/internal/lite/handler/gateway.go` (gateway-connections CRUD per inventory)
- Test: `src/internal/lite/service/devices_test.go` (fake device manager; scope uses `ToNonAD`, never alias), `src/internal/lite/service/gateway_test.go` (mock remote GOWA HTTP server)

**Interfaces:**
- Consumes: PR2 `RequireAuth` + session; GOWA `whatsapp.GetDeviceManager()`; spec D7 (device scope), D8 (gateways)
- Produces: `service.DeviceService`, `service.GatewayService`, `handler.RegisterDeviceRoutes`, `handler.RegisterGatewayRoutes`

**Steps:**
- [ ] Step 1: Write failing tests: device list returns the embedded manager's devices with storage IDs; QR endpoint returns an image for a logged-out device; remote client GETs the mock server with Basic Auth.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement service + handler (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Smoke boot + UI check: devices page lists the (zero) devices; no pairing performed.
- [ ] Step 6: Commit on branch `feat/lite-pr3-devices`, push, `gh pr create`, merge when gates are green. Record diff surface. (If the remote client proves too big, split: PR3a embedded devices, PR3b remote client — record the split as a ruling.)

### Task 4: PR4 — unified inbox (read)

**Files:**
- Create: `src/internal/lite/service/inbox.go` (chats, messages, search, lists, media, thumbnail; device-scoped queries against GOWA's chat storage via the `IChatStorageRepository` interface — never global lookups)
- Create: `src/internal/lite/handler/inbox.go` (routes per inventory: `inbox-chats`, `inbox-lists`, `inbox-messages`, `inbox-media` incl. `/api/unified/media/thumbnail`)
- Test: `src/internal/lite/service/inbox_test.go` (seeded temp chat-storage DB: device A sees only device A's chats; thumbnail returns a valid image for a seeded media row)

**Interfaces:**
- Consumes: PR2 auth, PR3 devices, GOWA `domains/chatstorage.IChatStorageRepository`
- Produces: `service.InboxService`, `handler.RegisterInboxRoutes`

**Steps:**
- [ ] Step 1: Decide the thumbnail implementation (Go image dependency — prefer `golang.org/x/image/draw`; record the choice + why in the task report; run `go mod tidy` if a dependency is added).
- [ ] Step 2: Write failing tests: cross-device leak test (device B chat invisible to device A scope), message list pagination, thumbnail content-type.
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement service + handler (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Commit on branch `feat/lite-pr4-inbox-read`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 5: PR5 — send/receive + webhooks + live WebSocket

**Files:**
- Create: `src/internal/lite/service/send.go` (send text/media via GOWA's send usecase — delegate, do not reimplement whatsmeow sending; idempotency per Lite semantics)
- Create: `src/internal/lite/service/events.go` (ingest GOWA WhatsApp events → lite store + WS broadcast; bounded async work, never blocks the event loop)
- Create: `src/internal/lite/ws/hub.go` (Lite WS protocol: ticket auth via `/api/auth/ws-ticket`, batch frames per Lite `src/lib/events.ts:313`, catch-up per `src/lib/ws-catchup.ts`; device-scoped subscriptions)
- Create: `src/internal/lite/handler/send.go` (send routes per inventory), `src/internal/lite/handler/webhook.go` (keep `POST /api/webhooks/gowa[/:connectionId]` as the internal event-ingestion endpoint for GOWA-format payloads — compat, same store path as `events.go`)
- Test: `src/internal/lite/ws/hub_test.go` (ticket auth, subscribe → broadcast on event, catch-up after reconnect), `src/internal/lite/service/send_test.go` (fake send usecase; idempotent re-send returns the same result)

**Interfaces:**
- Consumes: PR2–PR4, GOWA `usecase` send/chat/message services, GOWA event handler registration (wiring only — register the lite event sink in `src/cmd/rest.go` or the existing event registration point, minimal diff)
- Produces: `service.SendService`, `service.EventIngest`, `ws.Hub`, `handler.RegisterSendRoutes`, `handler.RegisterWebhookRoutes`

**Steps:**
- [ ] Step 1: Write failing tests: WS connect with bad ticket → rejected; with valid ticket → subscribed; event ingest → broadcast frame received; send twice with same idempotency key → one stored message.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement service + ws + handler (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Smoke boot: open the Lite UI inbox page flow (no pairing); verify WS connects with a ticket and no errors in logs.
- [ ] Step 6: Commit on branch `feat/lite-pr5-send-ws`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 6: PR6 — schedules

**Files:**
- Create: `src/internal/lite/service/schedules.go` (CRUD + pause/resume/cancel; Lite-specific fields — owner, permissions — in lite store)
- Create: `src/internal/lite/handler/schedules.go` (routes per inventory: `schedules.ts` + `inbox-schedules.ts`)
- Create: `src/internal/lite/jobs/scheduler.go` (durable worker; FIRST inventory GOWA's `usecase/schedule.go` + `ScheduleService` and reuse it via a thin adapter — do not duplicate the worker/lease logic; the lite layer only maps Lite schedule rows to GOWA scheduled sends)
- Test: `src/internal/lite/service/schedules_test.go` (create → fires at time; restart → still fires once; cancel → never fires; pinned message id reused on retry)

**Interfaces:**
- Consumes: PR2–PR5, GOWA `ScheduleService` (adapter, not a copy)
- Produces: `service.ScheduleService`, `handler.RegisterScheduleRoutes`, `jobs.Scheduler`

**Steps:**
- [ ] Step 1: Inventory GOWA's schedule usecase (worker, leases, `pending_message_id`, `recoverInterrupted`) — write the reuse plan as a comment in `jobs/scheduler.go`.
- [ ] Step 2: Write failing tests: schedule fires once; after simulated restart the occurrence still fires once (not zero, not twice).
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement service + handler + adapter (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Commit on branch `feat/lite-pr6-schedules`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 7: PR7 — canned responses

**Files:**
- Create: `src/internal/lite/service/canned.go` (CRUD, owner-scoped)
- Create: `src/internal/lite/handler/canned.go` (routes per inventory)
- Test: `src/internal/lite/service/canned_test.go` (CRUD round-trip; another user's canned response not visible without permission)

**Interfaces:**
- Consumes: PR2 auth + lite store
- Produces: `service.CannedService`, `handler.RegisterCannedRoutes`

**Steps:**
- [ ] Step 1: Write failing tests for CRUD + scoping.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr7-canned`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 8: PR8 — roles/permissions

**Files:**
- Create: `src/internal/lite/service/rbac.go` (`RequirePermission(resource, action)` middleware + role/permission store; permission model inventoried from Lite `server/middleware/auth.ts` + `server/routes/*.ts` `requirePermission(...)` calls)
- Create: `src/internal/lite/handler/users.go` (user CRUD per inventory incl. ratings endpoints), `src/internal/lite/handler/roles.go` (role CRUD per inventory)
- Modify: all lite handlers (apply `RequirePermission` per the inventory — one commit touching the handlers, no behavior change beyond enforcement)
- Test: `src/internal/lite/service/rbac_test.go` (plain agent → 403 on admin-only route; admin → 200; supervisor view where Lite grants it), `src/internal/lite/handler/users_test.go`

**Interfaces:**
- Consumes: PR2 auth + session, inventory.md permission column
- Produces: `service.RequirePermission(resource, action)` middleware; `handler.RegisterUserRoutes`, `handler.RegisterRoleRoutes`

**Steps:**
- [ ] Step 1: Write failing tests: agent without `users:write` POSTs `/api/users` → 403; admin → 201.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement rbac + users + roles handlers; apply permission checks to every lite route per inventory.
- [ ] Step 4: Run tests + `go vet` + full suite — expect PASS (no earlier PR's tests break).
- [ ] Step 5: Commit on branch `feat/lite-pr8-rbac`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 9: PR9 — analytics

**Files:**
- Create: `src/internal/lite/service/analytics.go` (counters + aggregations over lite store + GOWA chat storage, device-scoped)
- Create: `src/internal/lite/handler/analytics.go` (routes per inventory)
- Test: `src/internal/lite/service/analytics_test.go` (seeded data → figures match hand-computed values)

**Interfaces:**
- Consumes: PR2–PR4, lite store, chat storage
- Produces: `service.AnalyticsService`, `handler.RegisterAnalyticsRoutes`

**Steps:**
- [ ] Step 1: Write failing tests with hand-computed expected figures on seeded data.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr9-analytics`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 10: PR10 — groups

**Files:**
- Create: `src/internal/lite/service/groups.go` (delegate to GOWA's group usecase; Lite-specific scoping in lite store)
- Create: `src/internal/lite/handler/groups.go` (routes per inventory: unified groups, per-device groups, participants, requests, invite links, photo, name/topic/locked/announce)
- Test: `src/internal/lite/service/groups_test.go` (fake group usecase; participant add/remove; request approve/deny)

**Interfaces:**
- Consumes: PR2–PR4, GOWA group usecase
- Produces: `service.GroupService`, `handler.RegisterGroupRoutes`

**Steps:**
- [ ] Step 1: Write failing tests for list/create/participants/requests.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr10-groups`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 11: PR11 — notes / ratings / chat lifecycle

**Files:**
- Create: `src/internal/lite/service/lifecycle.go` (close/reopen/release/archive; access revokes on close/release per Lite semantics; notes CRUD; ratings read/write)
- Create: `src/internal/lite/handler/lifecycle.go` (routes per inventory: `chat-lifecycle.ts`, `inbox-notes.ts`, ratings endpoints)
- Test: `src/internal/lite/service/lifecycle_test.go` (close → assigned agent loses access; reopen → access returns; note CRUD; rating recorded once)

**Interfaces:**
- Consumes: PR2–PR5, PR8 RBAC
- Produces: `service.LifecycleService`, `handler.RegisterLifecycleRoutes`

**Steps:**
- [ ] Step 1: Write failing tests for close/revoke, reopen/restore, notes, ratings.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr11-lifecycle`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 12: PR12 — business hours

**Files:**
- Create: `src/internal/lite/service/businesshours.go` (CRUD + enforcement: outside-hours behavior per Lite semantics — inventoried from Lite `server/routes/business-hours.ts` + its service)
- Create: `src/internal/lite/handler/businesshours.go` (routes per inventory)
- Test: `src/internal/lite/service/businesshours_test.go` (in-hours → allowed; out-of-hours → Lite's defined behavior; CRUD round-trip)

**Interfaces:**
- Consumes: PR2 auth + lite store
- Produces: `service.BusinessHoursService`, `handler.RegisterBusinessHoursRoutes`

**Steps:**
- [ ] Step 1: Write failing tests for CRUD + enforcement.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr12-business-hours`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 13: PR13 — dedup job

**Files:**
- Create: `src/internal/lite/jobs/dedup.go` (SHA-256 sweep over GOWA's media directory — exact path verified from code in this task; hardlink duplicates; never delete the last copy; skip files modified < 60s; 15-minute sweep; first run 5 min after boot; dry-run flag `LITE_DEDUP_DRY_RUN`)
- Create: `src/internal/lite/jobs/dedup_test.go` (temp dirs: duplicate files link to one inode + bytes freed counted; last copy untouched; recent file skipped; dry-run links nothing)
- Modify: wiring only — start the job from the lite startup path (record the exact hook in the report)

**Interfaces:**
- Consumes: lite store (dedup index table, same design as Lite's `media_dedup` table), GOWA media dir
- Produces: `jobs.DedupJob` with `Start/Stop/Sweep` (exact signatures in the report)

**Steps:**
- [ ] Step 1: Verify GOWA's media directory path from code (do not guess) + inventory Lite's dedup semantics from the Lite dedup design doc + `media_dedup` table.
- [ ] Step 2: Write failing tests: duplicates link, last copy kept, dry-run is a no-op.
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Commit on branch `feat/lite-pr13-dedup`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 14: PR14 — backups + settings

**Files:**
- Create: `src/internal/lite/jobs/backup.go` (scheduled backup of `gowa-lite.db` every 6h + before migrations; retention per Lite semantics — inventoried in this task)
- Create: `src/internal/lite/handler/settings.go` (settings API per inventory: `GET/PUT /api/settings/gowa`, `POST /api/settings/gowa/test`)
- Test: `src/internal/lite/jobs/backup_test.go` (backup file appears; content restores to an equal DB; pre-migration backup runs before a migration applies)

**Interfaces:**
- Consumes: PR2 store/migrations, PR3 gateway client (for the settings test endpoint)
- Produces: `jobs.BackupJob`, `handler.RegisterSettingsRoutes`

**Steps:**
- [ ] Step 1: Write failing tests: backup appears on schedule tick; restore equality.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr14-backups-settings`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 15: Final — whole-branch verify + converge + archive

**Files:**
- Modify: `PROGRESS.md` (all items DONE, final diff surface, upstream merge result)
- Create: `docs/superpowers/specs/2026-12-11-single-binary-design.md` — already exists; this task appends a converge note (what was built vs spec, gaps parked with rulings)

**Interfaces:**
- Consumes: all PRs merged, spec, plan
- Produces: final review package + archived spec

**Steps:**
- [ ] Step 1: Dispatch a final whole-branch reviewer (most capable model) with the full branch diff + spec + plan; review = spec compliance first, then code quality.
- [ ] Step 2: Run the single fix wave for Critical/Important findings (one implementer, scoped re-review).
- [ ] Step 3: Run full gates on merged main: `go build`, `go vet`, `go test ./...`, frontend `npm run build` + `tsc --noEmit`.
- [ ] Step 4: Upstream merge dry run: `git fetch upstream && git merge --no-commit --no-ff upstream/main` — expect clean; abort the merge after verification.
- [ ] Step 5: Smoke boot on merged main: `/` → Lite UI, `/gowa` → gowa-ui, `/health` → OK, login flow works, no pairing.
- [ ] Step 6: Append the converge note to the spec; mark all PROGRESS.md items DONE; commit on main.

## Self-Review (plan vs spec)

- Spec §2.1 (zero-config boot) → PR1 + smoke steps. §2.2 (auth) → PR2 + PR8. §2.3 (inbox live) → PR4 + PR5. §2.4 (send) → PR5. §2.5 (schedules/canned/groups/notes/analytics/hours) → PR6, PR7, PR9, PR10, PR11, PR12. §2.6 (upstream merge) → per-PR diff surface + Task 15 step 4. §2.7 (gates) → per-PR gates + Task 15 step 3.
- Spec §3 out-of-scope items have no task (by design): no Lite Node code moves; no admin-assign; no gowa-ui removal; no single-process multi-tenancy; no live deploy.
- Type/signature consistency: every task's Produces block names the exact symbols the next task Consumes; the implementer's report must record the actual signatures, and the next task's brief carries them verbatim.
- Review Focus: all five failure modes have owning tasks with tests (PR2, PR4, PR5, PR6, PR2/PR14).
- Proportion: the plan is longer than the spec because 15 PRs need exact file paths; no task transcribes implementation bodies — bodies are the implementer's job.
