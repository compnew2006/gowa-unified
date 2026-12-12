# Single Binary (GOWA + Gowa-Lite UI) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship one binary that serves the Gowa-Lite UI at `/` plus the full GOWA API, with Lite's backend features reimplemented in Go under `src/internal/lite/`, zero-config, multi-tenant from the start (tenant_id scoping on all Lite tables, super-admin + plans), no GOWA feature removed, `git merge upstream/main` always possible.

**Architecture:** New Go packages `src/internal/lite/{store,service,handler,ws,jobs}` follow GOWA's layered contracts (transport in `handler`, orchestration in `service`, DTOs local to lite packages). The Lite frontend is vendored as built `dist/` and embedded with `go:embed`. Wiring only in `src/cmd/rest.go` (+ env/flags in `src/cmd/root.go` if needed). Lite data lives in a separate `gowa-lite.db` with append-only migrations. Tenancy is built in from the start: every Lite tenant-owned table carries a non-null `tenant_id`, the tenant is resolved from the logged-in user's session, and super-admin routes live under `/api/admin`.

**Tech Stack:** Go 1.26, Fiber v3, whatsmeow (pinned in `src/go.mod`), SQLite (`node:sqlite` is Lite-only; Go side uses GOWA's existing SQLite stack), React+Vite+Tailwind frontend (built, not edited), `gh` for PRs.

**Spec:** `docs/superpowers/specs/2026-12-11-single-binary-design.md` — the plan argues from the spec; executors read both.

## Global Constraints

- Go commands run from `src/`; module `github.com/aldinokemal/go-whatsapp-web-multidevice`.
- STANDING RULE (owner restatement 2026-12-11, spec D30; governs PR16 onward): NO touching the original GOWA project. All UI work in the Gowa-Lite SOURCE only (never vendored dist JS, never GOWA's own UI). All new Go code only in `src/internal/lite/*` as separate files. If a PR needs to touch a GOWA-owned file, flag it in that PR's spec as an exception needing the owner's decision and record it in the ledger — never silently. (PR0–PR14 merged history + PR15 in flight are grandfathered under the old minimal-wiring rule; no new GOWA-owned wiring from PR16 on without a flagged exception.)
- STANDING WORKFLOW (owner-confirmed 2026-12-11, spec D31): merge upstream regularly — check weekly AND on each upstream release; merge `upstream/main`, resolve conflicts (parent/coordinator owns conflict resolution), CI must stay green after each merge; never let upstream drift far. Merging fixes conflicts/build breaks but NOT silent bypasses — the PR23 regression test (D22 R-S3) is the tripwire for those.
- From Gowa-Lite take ONLY the UI (frontend). No Lite server code moves over; Lite backend features are reimplemented in Go.
- Lite UI source is Lite `main@0814ff8` only; admin-assign cross-device is OUT of scope.
- Device scope uses `client.Store.ID.ToNonAD().String()`, never the user-facing alias.
- Tenancy (spec D13–D20 / R-T1–R-T8): `tenant_id` NOT NULL on all Lite tenant-owned tables; every Lite query filters by `tenant_id` through tenant-scoped repository helpers — no unscoped queries on tenant-owned tables; cross-tenant object access returns 404 (not 403); tenant resolved from the session; quotas enforced at device creation (`max_devices`), user creation (`max_users`), media upload/ingest (storage quota); expired tenant login blocked with `TENANT_EXPIRED`, data retained; super-admin is platform-scoped (tenant_id NULL) and manages tenants + plans under `/api/admin`; GOWA's own `whatsapp.db` is NOT tenant-scoped — the Lite layer maps GOWA device storage IDs to tenants.
- Every PR after PR2 carries a cross-tenant leak test (tenant B's data invisible to tenant A → 404).
- No secrets, `.env`, SQLite DBs, sessions, QR codes, or media in commits. Public repo.
- NEVER deploy to any live server. No live changes of any kind.
- Gates per task: `go build`, `go vet`, `go test ./...` (from `src/`), frontend `npm run build` + `tsc --noEmit` (when the frontend is touched), smoke boot (binary starts, `/` + `/health` answer, no pairing).
- One worktree + one branch per PR (`feat/lite-prN-<name>`), one implementer + one reviewer per task, sequential PRs, `gh pr create` + merge when gates are green. No two agents in one worktree, no two tasks in one worktree.
- SDD workspace: run `bash scripts/sdd-workspace <plan file>` from the repo before PR0; briefs/reports/review packages live there. Ledger is `PROGRESS.md` (not the SDD ledger file).
- The owner overrode the pipeline's approval gates for this project (recorded in PROGRESS.md): PRs merge when gates are green, no waiting for approval. Silence: no questions to the owner; decide by best practice and record rulings in PROGRESS.md.

## Review Focus

- A request without a valid Lite session reaching `/api` must get 401 — test in PR3 (auth), re-checked by PR9 (RBAC).
- A user reading another device's chats must get nothing (device-scoped queries everywhere) — test in PR5 (inbox read).
- Inbound WhatsApp events must not block the event loop (bounded async ingest + broadcast) — test in PR6 (live WS).
- A scheduled send must fire exactly once per occurrence across restarts (pinned message id + lease recovery, mirroring GOWA's `schedule.go` discipline) — test in PR7.
- A Lite DB migration must never apply twice or corrupt on upgrade (append-only migrations + integrity check at boot) — test in PR3, re-checked in PR15.
- Tenancy isolation: a user of tenant A reading tenant B's data, devices, or users must get 404 — leak test in every PR after PR2 (spec R-T4, U6).
- Quotas must be enforced at the three points (device creation, user creation, media upload/ingest) with an error naming the limit — test in PR4 (devices), PR9 (users), PR6 (media).
- An expired tenant's login must be blocked with `TENANT_EXPIRED` + renewal notice, data retained — test in PR3.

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
- Create: `src/internal/lite/ui/inventory.md` (full endpoint inventory: every route in Lite `server/routes/*.ts` + every call in `src/api/requests/*.ts`, method + path + auth/permission; this inventory is the contract oracle for PR3–PR15)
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

### Task 2: PR2 — tenant/plan model + super-admin

**Files:**
- Create: `src/internal/lite/store/store.go` (open `gowa-lite.db`, default `storages/gowa-lite.db`, env `LITE_DB_PATH`; integrity check at boot)
- Create: `src/internal/lite/store/migrations.go` (append-only migrations; first migration creates the tenancy tables: `tenants` (`plan_id`, `expires_at`), `plans` (`max_devices`, `max_users`, storage quota, duration), device→tenant mapping — schema per spec D13–D20 / R-T2–R-T3; record the inventoried table list in the task report)
- Create: `src/internal/lite/store/tenancy.go` (tenant/plan/device-mapping repository: tenant CRUD, plan CRUD, map/unmap device to tenant, quota reads; every query tenant-scoped)
- Create: `src/internal/lite/service/tenancy.go` (`TenantService`, `PlanService`: create tenant + its admin, assign plan/expiry, extend expiry, quota checks)
- Create: `src/internal/lite/service/tenant_context.go` (tenant resolution from session: `TenantFromSession` / `RequireTenant` middleware; super-admin bypass — platform scope, tenant_id NULL)
- Create: `src/internal/lite/handler/tenancy.go` (tenant-scoped tenancy routes), `src/internal/lite/handler/admin.go` (super-admin routes under `/api/admin`: tenant CRUD, plan CRUD, assign plan/expiry)
- Test: `src/internal/lite/store/tenancy_test.go`, `src/internal/lite/service/tenancy_test.go` (temp SQLite DBs; tenant isolation, plan CRUD, quota model, super-admin bootstrap via passcode, expired-tenant login block as a service-level test)
- Modify: `src/cmd/rest.go` (mount the lite `/api` group — one mount point all later PRs extend; record the exact mount in the report)

**Interfaces:**
- Consumes: PR0 skeleton, PR1 inventory (mount conventions; `/api/admin` routes are new and NOT in the inventory)
- Produces: `store.OpenLiteDB(path string) (*Store, error)`; `service.TenantService` with `CreateTenant(ctx, name, planID, expiresAt)`, `AssignPlan(ctx, tenantID, planID)`, `ExtendExpiry(ctx, tenantID, expiresAt)`, `CheckDeviceQuota(ctx, tenantID) error`, `CheckUserQuota(ctx, tenantID) error`, `CheckStorageQuota(ctx, tenantID, bytes) error`; `service.PlanService` with `CreatePlan`, `GetPlan`, `ListPlans` (exact signatures in the report); `service.RequireTenant` middleware + `service.TenantFromSession(ctx) (tenantID string, isSuperAdmin bool, err error)`; `handler.RegisterTenancyRoutes(r fiber.Router, svc)`, `handler.RegisterAdminRoutes(r fiber.Router, svc)`; tenant-scoped repository helpers usable by all later PRs

**Steps:**
- [ ] Step 1: Inventory Lite's tenant-owned tables from `server/db.ts` + `server/db/` (users, devices mapping, schedules, canned responses, notes, ratings, business hours, gateway connections, dedup index, settings, etc.) — the exact list is this PR's implementer inventory; write it as a comment block at the top of `migrations.go`. Every listed table gets a NOT NULL `tenant_id` (spec R-T3).
- [ ] Step 2: Write failing tests: tenant A cannot read tenant B's data (store-level isolation); plan CRUD round-trip; quota model (device/user/storage limits read from the tenant's plan); super-admin bootstrap via passcode (service-level: creating the platform super-admin when no admin exists — the HTTP setup route lands in PR3); expired-tenant login block as a service-level test (session validation against `tenants.expires_at` — the login route lands in PR3).
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement store + migrations + service + handler (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Smoke boot: bootstrap the super-admin via passcode, create a tenant + its admin + a plan via `/api/admin`, verify the tenant admin's session resolves to the tenant.
- [ ] Step 7: Commit on branch `feat/lite-pr2-tenancy`, push, `gh pr create`, merge when gates are green. Record diff surface in PROGRESS.md.

### Task 3: PR3 — auth (admin login/sessions, passcode bootstrap) + Lite store

**Files:**
- Modify: `src/internal/lite/store/migrations.go` (append a second migration creating Lite's auth tables: users, sessions, roles, permissions — schema inventoried from Lite `server/db.ts` + `server/db/`; record the inventoried tables in the task report; users/sessions carry a NOT NULL `tenant_id`, spec R-T3)
- Create: `src/internal/lite/store/auth.go` (user/session repository: create user, verify password with bcrypt, create/revoke session tokens; all queries tenant-scoped via the PR2 repository helpers)
- Create: `src/internal/lite/service/auth.go` (login, logout, logout-everywhere, me, preferences, ws-ticket issue, auth status; passcode bootstrap creates the PLATFORM super-admin (spec R-T1) only when no admin exists; production boot refuses `ADMIN_PASSCODE` with an active admin — same guard as Lite Task 1.4/S7; login resolves the tenant from the user and blocks an expired tenant with error code `TENANT_EXPIRED` + renewal notice, data retained — spec R-T6; super-admin login is platform-scoped, tenant_id NULL)
- Create: `src/internal/lite/handler/auth.go` (Fiber routes per inventory: `POST /api/auth/login`, `POST /api/auth/logout`, `POST /api/auth/logout-everywhere`, `GET /api/auth/me`, `GET /api/auth/status`, `POST /api/auth/setup`, `PUT /api/me/preferences`, `POST /api/auth/ws-ticket`. EXCLUDED by preflight ruling: `GET /api/me/ratings` is NOT implemented here — it is owned by the lifecycle PR (PR12).)
- Test: `src/internal/lite/service/auth_test.go`, `src/internal/lite/handler/auth_test.go` (temp SQLite DBs; login success/failure, session required → 401, passcode bootstrap once, boot-refusal guard, expired-tenant login → `TENANT_EXPIRED`, super-admin login is platform-scoped)
- Modify: `src/cmd/rest.go` (extend the lite `/api` mount from PR2 with the auth routes; record the exact mount in the report)

**Interfaces:**
- Consumes: PR2 tenancy (`RequireTenant` / `TenantFromSession`, tenant-scoped repository helpers); spec D4 (Lite DB), D6 (auth), D13–D20 (tenancy); inventory.md (auth routes)
- Produces: `service.AuthService` with `Login/Login/Logout/Me/IssueWsTicket` (exact signatures in the report); `handler.RegisterAuthRoutes(r fiber.Router, svc)`; session middleware `RequireAuth` usable by all later PRs; users/sessions carry `tenant_id` — every session resolves its tenant via PR2
- Tenancy: users/sessions are tenant-scoped (NOT NULL `tenant_id`); login resolves the tenant from the user; expired tenant → `TENANT_EXPIRED` login block (spec R-T6); super-admin login is platform-scoped (tenant_id NULL, spec R-T1/R-T8)

**Steps:**
- [ ] Step 1: Inventory Lite's auth tables + session mechanism from `server/db.ts`, `server/db/`, `server/middleware/auth.ts`, `server/services/session*` — write the inventory as a comment block at the top of `migrations.go` (appended after the PR2 tenancy inventory).
- [ ] Step 2: Write failing tests: login with correct password → 200 + session; wrong password → 401; `/api/auth/me` without session → 401; passcode setup with existing admin → refused; expired-tenant login → `TENANT_EXPIRED` + renewal notice; super-admin login carries no tenant.
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement store + migrations + service + handler (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Smoke boot: create admin via passcode (platform super-admin), create a tenant + tenant admin via `/api/admin`, log in as the tenant admin through the served Lite UI login page flow (`curl` the login endpoint), then `GET /api/auth/me` with the session → 200 with the tenant resolved; log in as an expired tenant's user → `TENANT_EXPIRED`.
- [ ] Step 7: Commit on branch `feat/lite-pr3-auth`, push, `gh pr create`, merge when gates are green. Record diff surface in PROGRESS.md.

### Task 4: PR4 — devices/accounts + gateway connections

**Files:**
- Create: `src/internal/lite/service/devices.go` (list devices, alias, status, QR image, login/code/logout/reconnect — delegating lifecycle to GOWA's `DeviceManager`; storage identity via `Store.ID.ToNonAD().String()`)
- Create: `src/internal/lite/service/gateway.go` (remote-GOWA HTTP client mirroring Lite's `gowa-client.ts`: base URL + Basic Auth + per-connection webhook secret; embedded device manager as the default connection)
- Create: `src/internal/lite/handler/devices.go` (routes per inventory: `GET /api/devices`, `POST /api/devices`, `PATCH /api/devices/:id/alias`, `DELETE /api/devices/:id`, `GET /api/devices/:id/login`, `POST /api/devices/:id/login/code`, `POST /api/devices/:id/logout`, `POST /api/devices/:id/reconnect`, `GET /api/devices/:id/status`, `GET /api/devices/:id/qr-image`, `GET /api/unified/accounts`, `GET /api/users/assignable-accounts`)
- Create: `src/internal/lite/handler/gateway.go` (gateway-connections CRUD per inventory)
- Test: `src/internal/lite/service/devices_test.go` (fake device manager; scope uses `ToNonAD`, never alias), `src/internal/lite/service/gateway_test.go` (mock remote GOWA HTTP server)

**Interfaces:**
- Consumes: PR3 `RequireAuth` + session; GOWA `whatsapp.GetDeviceManager()`; spec D7 (device scope), D8 (gateways)
- Produces: `service.DeviceService`, `service.GatewayService`, `handler.RegisterDeviceRoutes`, `handler.RegisterGatewayRoutes`
- Tenancy: devices are tenant-scoped via the PR2 device→tenant mapping; device list/QR/status filter by the caller's tenant; device creation enforces `plans.max_devices` (quota error naming the limit, spec R-T5); gateway connections are tenant-owned

**Steps:**
- [ ] Step 1: Write failing tests: device list returns the embedded manager's devices with storage IDs; QR endpoint returns an image for a logged-out device; remote client GETs the mock server with Basic Auth; cross-tenant device access → 404; device creation beyond `max_devices` → quota error naming the limit.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement service + handler (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Smoke boot + UI check: devices page lists the (zero) devices; no pairing performed.
- [ ] Step 6: Commit on branch `feat/lite-pr4-devices`, push, `gh pr create`, merge when gates are green. Record diff surface. (If the remote client proves too big, split: PR4a embedded devices, PR4b remote client — record the split as a ruling.)

### Task 5: PR5 — unified inbox (read)

**Files:**
- Create: `src/internal/lite/service/inbox.go` (chats, messages, search, lists, media, thumbnail; device-scoped queries against GOWA's chat storage via the `IChatStorageRepository` interface — never global lookups)
- Create: `src/internal/lite/handler/inbox.go` (routes per inventory: `inbox-chats`, `inbox-lists`, `inbox-messages`, `inbox-media` incl. `/api/unified/media/thumbnail`)
- Test: `src/internal/lite/service/inbox_test.go` (seeded temp chat-storage DB: device A sees only device A's chats; thumbnail returns a valid image for a seeded media row)

**Interfaces:**
- Consumes: PR3 auth, PR4 devices, GOWA `domains/chatstorage.IChatStorageRepository`
- Produces: `service.InboxService`, `handler.RegisterInboxRoutes`
- Tenancy: inbox queries filter by `tenant_id` AND device scope; a cross-tenant chat read → 404; leak test required in `inbox_test.go`

**Steps:**
- [ ] Step 1: Decide the thumbnail implementation (Go image dependency — prefer `golang.org/x/image/draw`; record the choice + why in the task report; run `go mod tidy` if a dependency is added).
- [ ] Step 2: Write failing tests: cross-device leak test (device B chat invisible to device A scope), message list pagination, thumbnail content-type; cross-tenant leak test (tenant B chat invisible to tenant A scope → 404).
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement service + handler (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Commit on branch `feat/lite-pr5-inbox-read`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 6: PR6 — send/receive + webhooks + live WebSocket

**Files:**
- Create: `src/internal/lite/service/send.go` (send text/media via GOWA's send usecase — delegate, do not reimplement whatsmeow sending; idempotency per Lite semantics)
- Create: `src/internal/lite/service/events.go` (ingest GOWA WhatsApp events → lite store + WS broadcast; bounded async work, never blocks the event loop)
- Create: `src/internal/lite/ws/hub.go` (Lite WS protocol: ticket auth via `/api/auth/ws-ticket`, batch frames per Lite `src/lib/events.ts:313`, catch-up per `src/lib/ws-catchup.ts`; device-scoped subscriptions)
- Create: `src/internal/lite/handler/send.go` (send routes per inventory), `src/internal/lite/handler/webhook.go` (keep `POST /api/webhooks/gowa[/:connectionId]` as the internal event-ingestion endpoint for GOWA-format payloads — compat, same store path as `events.go`)
- Test: `src/internal/lite/ws/hub_test.go` (ticket auth, subscribe → broadcast on event, catch-up after reconnect), `src/internal/lite/service/send_test.go` (fake send usecase; idempotent re-send returns the same result)

**Interfaces:**
- Consumes: PR3–PR5, GOWA `usecase` send/chat/message services, GOWA event handler registration (wiring only — register the lite event sink in `src/cmd/rest.go` or the existing event registration point, minimal diff)
- Produces: `service.SendService`, `service.EventIngest`, `ws.Hub`, `handler.RegisterSendRoutes`, `handler.RegisterWebhookRoutes`
- Tenancy: sends and WS subscriptions are tenant-scoped; events broadcast only to the owning tenant's subscribers; media ingest counts against the tenant's storage quota (spec R-T5)

**Steps:**
- [ ] Step 1: Write failing tests: WS connect with bad ticket → rejected; with valid ticket → subscribed; event ingest → broadcast frame received; send twice with same idempotency key → one stored message; an event for tenant B never reaches tenant A's WS subscription; media upload beyond the storage quota → quota error.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement service + ws + handler (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Smoke boot: open the Lite UI inbox page flow (no pairing); verify WS connects with a ticket and no errors in logs.
- [ ] Step 6: Commit on branch `feat/lite-pr6-send-ws`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 7: PR7 — schedules

**Files:**
- Create: `src/internal/lite/service/schedules.go` (CRUD + pause/resume/cancel; Lite-specific fields — owner, permissions — in lite store)
- Create: `src/internal/lite/handler/schedules.go` (routes per inventory: `schedules.ts` + `inbox-schedules.ts`)
- Create: `src/internal/lite/jobs/scheduler.go` (durable worker; FIRST inventory GOWA's `usecase/schedule.go` + `ScheduleService` and reuse it via a thin adapter — do not duplicate the worker/lease logic; the lite layer only maps Lite schedule rows to GOWA scheduled sends)
- Test: `src/internal/lite/service/schedules_test.go` (create → fires at time; restart → still fires once; cancel → never fires; pinned message id reused on retry)

**Interfaces:**
- Consumes: PR3–PR6, GOWA `ScheduleService` (adapter, not a copy)
- Produces: `service.ScheduleService`, `handler.RegisterScheduleRoutes`, `jobs.Scheduler`
- Tenancy: schedules are tenant-owned (`tenant_id` NOT NULL); the worker only fires a tenant's schedules for that tenant's devices; cross-tenant schedule read → 404

**Steps:**
- [ ] Step 1: Inventory GOWA's schedule usecase (worker, leases, `pending_message_id`, `recoverInterrupted`) — write the reuse plan as a comment in `jobs/scheduler.go`.
- [ ] Step 2: Write failing tests: schedule fires once; after simulated restart the occurrence still fires once (not zero, not twice); a schedule of tenant B is invisible to tenant A (404).
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement service + handler + adapter (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Commit on branch `feat/lite-pr7-schedules`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 8: PR8 — canned responses

**Files:**
- Create: `src/internal/lite/service/canned.go` (CRUD, owner-scoped)
- Create: `src/internal/lite/handler/canned.go` (routes per inventory)
- Test: `src/internal/lite/service/canned_test.go` (CRUD round-trip; another user's canned response not visible without permission)

**Interfaces:**
- Consumes: PR3 auth + lite store
- Produces: `service.CannedService`, `handler.RegisterCannedRoutes`
- Tenancy: canned responses are tenant-owned (`tenant_id` NOT NULL); owner-scoping applies within the tenant; cross-tenant access → 404

**Steps:**
- [ ] Step 1: Write failing tests for CRUD + scoping (tenant scoping: another tenant's canned response → 404).
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr8-canned`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 9: PR9 — roles/permissions

**Files:**
- Create: `src/internal/lite/service/rbac.go` (`RequirePermission(resource, action)` middleware + role/permission store; permission model inventoried from Lite `server/middleware/auth.ts` + `server/routes/*.ts` `requirePermission(...)` calls)
- Create: `src/internal/lite/handler/users.go` (user CRUD per inventory; ratings endpoints EXCLUDED — owned by the lifecycle PR, PR12), `src/internal/lite/handler/roles.go` (role CRUD per inventory)
- Modify: all lite handlers (apply `RequirePermission` per the inventory — one commit touching the handlers, no behavior change beyond enforcement)
- Test: `src/internal/lite/service/rbac_test.go` (plain agent → 403 on admin-only route; admin → 200; supervisor view where Lite grants it), `src/internal/lite/handler/users_test.go`

**Interfaces:**
- Consumes: PR3 auth + session, inventory.md permission column
- Produces: `service.RequirePermission(resource, action)` middleware; `handler.RegisterUserRoutes`, `handler.RegisterRoleRoutes`
- Tenancy: roles/permissions are tenant-scoped; tenant admins manage only their own tenant's users; the super-admin (platform scope) bypasses tenant scoping via the `/api/admin` routes (PR2, spec R-T8); user creation enforces `plans.max_users` (spec R-T5)

**Steps:**
- [ ] Step 1: Write failing tests: agent without `users:write` POSTs `/api/users` → 403; admin → 201; tenant A's admin POSTs to tenant B's user → 404 (not 403 — never reveal another tenant's existence, spec R-T4); user creation beyond `max_users` → quota error.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement rbac + users + roles handlers; apply permission checks to every lite route per inventory.
- [ ] Step 4: Run tests + `go vet` + full suite — expect PASS (no earlier PR's tests break).
- [ ] Step 5: Commit on branch `feat/lite-pr9-rbac`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 10: PR10 — analytics

**Files:**
- Create: `src/internal/lite/service/analytics.go` (counters + aggregations over lite store + GOWA chat storage, device-scoped)
- Create: `src/internal/lite/handler/analytics.go` (routes per inventory)
- Test: `src/internal/lite/service/analytics_test.go` (seeded data → figures match hand-computed values)

**Interfaces:**
- Consumes: PR3–PR5, lite store, chat storage
- Produces: `service.AnalyticsService`, `handler.RegisterAnalyticsRoutes`
- Tenancy: analytics aggregate only the caller's tenant data; cross-tenant figures never leak

**Steps:**
- [ ] Step 1: Write failing tests with hand-computed expected figures on seeded data. Seed two tenants; figures for tenant A exclude tenant B's data.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr10-analytics`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 11: PR11 — groups

**Files:**
- Create: `src/internal/lite/service/groups.go` (delegate to GOWA's group usecase; Lite-specific scoping in lite store)
- Create: `src/internal/lite/handler/groups.go` (routes per inventory: unified groups, per-device groups, participants, requests, invite links, photo, name/topic/locked/announce)
- Test: `src/internal/lite/service/groups_test.go` (fake group usecase; participant add/remove; request approve/deny)

**Interfaces:**
- Consumes: PR3–PR5, GOWA group usecase
- Produces: `service.GroupService`, `handler.RegisterGroupRoutes`
- Tenancy: group operations are tenant-scoped via the device→tenant mapping (PR2); a group on another tenant's device → 404

**Steps:**
- [ ] Step 1: Write failing tests for list/create/participants/requests. Include a cross-tenant test: a group on tenant B's device is invisible to tenant A.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr11-groups`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 12: PR12 — notes / ratings / chat lifecycle

**Files:**
- Create: `src/internal/lite/service/lifecycle.go` (close/reopen/release/archive; access revokes on close/release per Lite semantics; notes CRUD; ratings read/write)
- Create: `src/internal/lite/handler/lifecycle.go` (routes per inventory: `chat-lifecycle.ts`, `inbox-notes.ts`, ratings endpoints)
- Test: `src/internal/lite/service/lifecycle_test.go` (close → assigned agent loses access; reopen → access returns; note CRUD; rating recorded once)

**Interfaces:**
- Consumes: PR3–PR6, PR9 RBAC
- Produces: `service.LifecycleService`, `handler.RegisterLifecycleRoutes`
- Tenancy: notes/ratings/lifecycle rows carry `tenant_id` (NOT NULL); cross-tenant access → 404. Owns `GET /api/me/ratings` (excluded from auth PR3 by preflight ruling).

**Steps:**
- [ ] Step 1: Write failing tests for close/revoke, reopen/restore, notes, ratings. Include a cross-tenant test: tenant B's note/rating → 404 for tenant A.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr12-lifecycle`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 13: PR13 — business hours

**Files:**
- Create: `src/internal/lite/service/businesshours.go` (CRUD + enforcement: outside-hours behavior per Lite semantics — inventoried from Lite `server/routes/business-hours.ts` + its service)
- Create: `src/internal/lite/handler/businesshours.go` (routes per inventory)
- Test: `src/internal/lite/service/businesshours_test.go` (in-hours → allowed; out-of-hours → Lite's defined behavior; CRUD round-trip)

**Interfaces:**
- Consumes: PR3 auth + lite store
- Produces: `service.BusinessHoursService`, `handler.RegisterBusinessHoursRoutes`
- Tenancy: business-hours rules are tenant-owned (`tenant_id` NOT NULL); cross-tenant access → 404

**Steps:**
- [ ] Step 1: Write failing tests for CRUD + enforcement. Include a cross-tenant test: tenant B's rules → 404 for tenant A.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr13-business-hours`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 14: PR14 — dedup job

**Files:**
- Create: `src/internal/lite/jobs/dedup.go` (SHA-256 sweep over GOWA's media directory — exact path verified from code in this task; hardlink duplicates; never delete the last copy; skip files modified < 60s; 15-minute sweep; first run 5 min after boot; dry-run flag `LITE_DEDUP_DRY_RUN`)
- Create: `src/internal/lite/jobs/dedup_test.go` (temp dirs: duplicate files link to one inode + bytes freed counted; last copy untouched; recent file skipped; dry-run links nothing)
- Modify: wiring only — start the job from the lite startup path (record the exact hook in the report)

**Interfaces:**
- Consumes: lite store (dedup index table, same design as Lite's `media_dedup` table), GOWA media dir
- Produces: `jobs.DedupJob` with `Start/Stop/Sweep` (exact signatures in the report)
- Tenancy: the dedup index is tenant-scoped (`tenant_id` NOT NULL); a sweep only links files within the same tenant's storage; quota accounting stays per tenant

**Steps:**
- [ ] Step 1: Verify GOWA's media directory path from code (do not guess) + inventory Lite's dedup semantics from the Lite dedup design doc + `media_dedup` table.
- [ ] Step 2: Write failing tests: duplicates link, last copy kept, dry-run is a no-op. Include a cross-tenant test: identical bytes owned by two tenants are never linked together.
- [ ] Step 3: Run tests — expect FAIL.
- [ ] Step 4: Implement (minimal code to pass).
- [ ] Step 5: Run tests + `go vet` — expect PASS.
- [ ] Step 6: Commit on branch `feat/lite-pr14-dedup`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 15: PR15 — backups + settings

**Files:**
- Create: `src/internal/lite/jobs/backup.go` (scheduled backup of `gowa-lite.db` every 6h + before migrations; retention per Lite semantics — inventoried in this task)
- Create: `src/internal/lite/handler/settings.go` (settings API per inventory: `GET/PUT /api/settings/gowa`, `POST /api/settings/gowa/test`)
- Test: `src/internal/lite/jobs/backup_test.go` (backup file appears; content restores to an equal DB; pre-migration backup runs before a migration applies)

**Interfaces:**
- Consumes: PR3 store/migrations, PR4 gateway client (for the settings test endpoint)
- Produces: `jobs.BackupJob`, `handler.RegisterSettingsRoutes`
- Tenancy: the backup covers the whole tenant-scoped Lite DB (all tenants in one file); settings are per-tenant, except platform settings under `/api/admin` (PR2)

**Steps:**
- [ ] Step 1: Write failing tests: backup appears on schedule tick; restore equality. Restore keeps tenant boundaries intact (tenant A's data still invisible to tenant B).
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr15-backups-settings`, push, `gh pr create`, merge when gates are green. Record diff surface.

### Task 16: PR16 — embedded/local account creatable + listed from the UI (D1, TOP PRIORITY)

**Files:**
- Lite change (in `~/workspace/Gowa-Lite`, committed there first — separate repo, separate commit): the Accounts screen — the connection list the screen reads must include the embedded connection (connection_id `""`, display name "Embedded") as a pickable entry, and the create-account flow must offer creating a local slot (no number required at creation; linking/QR comes after). Update the pinned Lite HEAD the rebuild script checks (PR1 mechanism) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh`. Update `src/internal/lite/ui/inventory.md` if the UI calls change.
- Go side (this repo): only if the investigation proves a backend gap — the create path already exists (`DeviceService.CreateDevice` with an empty connectionID creates an embedded slot via `AddDevice(id, nil)`, no phone needed; `service/devices.go:979-997`). If the backend already supports it, Go work is regression tests only. Record in the report what the Go side needed (if anything).

**Interfaces:**
- Consumes: PR4 devices (`CreateDevice` empty-connectionID path; `EmbeddedConnectionID = ""` / `EmbeddedConnectionName = "Embedded"` in `service/devices.go:33-47,185`), PR1 vendored UI (`accounts.tsx:45` shared `['devices', connectionId]` query; device-selector defaults connectionId to `''`)
- Produces: embedded/local account creatable + listed from the Accounts UI; linking testable after that
- Tenancy: creation stays tenant-scoped (`tenantForWrite` + `CheckDeviceQuota` unchanged); the embedded slot maps to the owning tenant (`MapDevice`). Cross-tenant test: tenant B must not see tenant A's local slot (existing 404 behavior, keep the test).
- Investigation item: determine what the Groups "1" is (owner saw Groups count 1 while Accounts counted 0; PR11 smoke with zero devices showed `groups_count: 0`) — expected (e.g. the screen counts the embedded connection/device itself) or a symptom of the same connection-model gap. Record the answer with code citations in the report; if it is a symptom, fix it in this PR.

**Steps:**
- [ ] Step 1: Trace, from code, the connection-list source the Accounts screen reads (which query/endpoint populates the "choose connection" list) + the create-device path end to end (UI form → POST → `CreateDevice`). Write failing tests: the Accounts screen lists the embedded connection; creating a local account from the UI succeeds (slot created, listed, no number required); tenant B cannot see tenant A's local slot. The empty-connection-list case is a REQUIRED test (Instinct screenshot answer 2026-12-11 23:01:34 EET, spec R-E5): with an empty connection list the embedded/local account must still be creatable and listed — the form must never strand on an empty list with no action.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; Lite change + re-vendor; Go change only if the investigation proves a backend gap — do NOT rebuild the backend to work around a UI gap).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), smoke boot (Accounts screen shows the embedded/local account; create flow works; the slot itself needs no pairing).
- [ ] Step 5: Commit on branch `feat/lite-pr16-embedded-accounts`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks).

**Acceptance (owner file, verbatim — see spec D24; authoritative):** embedded server with no external connection → create a test account from the UI, it appears immediately and after refresh as «غير مرتبط» and counted among registered accounts; external mode → no connection chosen on the user's behalf when more than one exists, dialog never stops on an empty list with no action; at plan limit an understandable message instead of `QUOTA_EXCEEDED` with form inputs kept; creation/counter testing needs no QR or real number. Verify the item on the target branch before modifying (baseline `915de0f`).

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 17: PR17 — AuthStatus distinguishes "admin exists" from "passcode setup available" (D2)

**Files:**
- Modify: `src/internal/lite/service/auth.go` (`AuthStatus`) + `src/internal/lite/handler/auth.go` (status route response shape — add a field, do NOT silently change the meaning of `initialized`).
- Lite change if needed (in `~/workspace/Gowa-Lite`, committed there first): the UI reads AuthStatus to decide setup-vs-login; if it needs the new field, that is a Lite change + re-vendor via `scripts/rebuild-lite-ui.sh` (update the pinned Lite HEAD first, PR1 mechanism). Check Lite's `getAuthStatus` response shape FIRST — if Lite already distinguishes these, mirror its field; do not invent a second vocabulary.

**Interfaces:**
- Consumes: PR3 auth (`AuthStatus`, `Setup` — Setup semantics do NOT change: passcode bootstrap while no super-admin exists; virgin-only setup when no passcode is set; `ErrAlreadyBootstrapped` once a super-admin exists)
- Produces: a status response carrying TWO signals — `initialized` = a super-admin exists (the platform has been bootstrapped), and `setup_available` = Setup would accept a bootstrap attempt (no super-admin exists AND (`ADMIN_PASSCODE` is set OR zero users exist))
- Tenancy: the status endpoint is unauthenticated by design (it reports whether setup is available); the new field leaks nothing — it says only whether a bootstrap is possible, never who exists.
- Truth table the tests must pin: virgin + passcode → setup offered (fixes D2); virgin, no passcode → setup offered; super-admin exists → login; users exist but no super-admin and no passcode → login (setup correctly refused); users exist, no super-admin, passcode set → setup offered (passcode bootstrap still valid).

**Steps:**
- [ ] Step 1: Verify the current `AuthStatus` implementation + the UI's setup-vs-login branching (Lite `getAuthStatus` + `App.tsx` gating) from code. Write failing tests: passcode set + virgin DB → `setup_available` true, `initialized` false; super-admin exists → `initialized` true, `setup_available` false; users exist, no super-admin, no passcode → `initialized` false, `setup_available` false.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; reuse the existing status endpoint, no new endpoint; Lite change only if the UI needs the new field).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check, smoke boot (passcode + virgin DB → UI offers setup; existing admin → login).
- [ ] Step 5: Commit on branch `feat/lite-pr17-passcode-setup`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks, if any).

**Acceptance (owner file item 1, verbatim — see spec D25; authoritative, shared with PR24):** empty DB with the var and without it, then a configured DB: the right path in all three cases; login, refresh, and direct-link opening take each role to the right place or show an understandable denial; the default page must not request another role's data; server permissions stay as they are. Verify the item on the target branch before modifying (baseline `915de0f`).

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 18: PR18 — Groups unread badge cleanup — prune cached_messages of removed devices (R-E3 fix)

**Files:**
- Modify: `src/internal/lite/store/events.go` (pruning query for stale `cached_messages` rows) + the trigger: either the device-delete path in `src/internal/lite/service/devices.go` (prune on removal) or a cleanup job under `src/internal/lite/jobs/` reusing the dedup/backup tick pattern — the implementer picks the minimal trigger and records the choice.
- Test: extend the existing store/service tests for groups/unread (new test file only if no suitable test file exists).

**Interfaces:**
- Consumes: PR5 `cached_messages` (migration 004), PR6 ingest (`UpsertCachedMessages`), PR11 `GroupsUnread` (`service/groups.go:1164-1188`) + `ListCachedGroupChatRefs` (`store/events.go:225-244`)
- Produces: stale `cached_messages` rows pruned; the Groups unread badge counts only live devices
- Tenancy: every prune/delete is scoped by `tenant_id`; cross-tenant leak test: tenant A's cleanup never touches tenant B's rows. No GOWA-owned file is touched (verified: zero non-lite files reference `cached_messages`) — no D30 exception needed; if the implementer finds otherwise, it stops and flags it.

**Steps:**
- [ ] Step 1: Verify from code what counts as "device exists" for a tenant (candidates: `tenant_devices` mapping + live embedded registry) and record the source with citations. Write failing tests: seed stale rows (device removed) + live rows (device exists) → run cleanup → stale rows gone, live rows kept, `GroupsUnread` returns the live-only count; cross-tenant test: tenant B's stale rows untouched by tenant A's cleanup.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement the prune (minimal code to pass — Ponytail-full; reuse the existing store query patterns and, if a periodic job, the existing `jobs/` tick pattern). No new table expected.
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr18-badge-cleanup`, push, `gh pr create`, merge when gates are green. Record diff surface.

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 19: PR19 — Setup passcode field (Instinct PR17 evaluation, D34)

**Files:**
- Modify (Go, this repo): `src/internal/lite/service/auth.go` — `AuthStatus` gains the `passcode_required` signal (no active super-admin AND `ADMIN_PASSCODE` set; mirrors `Setup`'s own gate exactly); `src/internal/lite/handler/auth.go` — `/auth/status` returns it. `Setup` itself is UNTOUCHED (no verification change). Tests: extend the existing `AuthStatus`/`Setup` tests (new test file only if no suitable test file exists).
- Modify (Lite source, `~/workspace/Gowa-Lite`, committed there first — separate repo, separate commit): `src/api/contracts/auth.ts` (`AuthStatus` gains `passcode_required`), `src/App.tsx` (carry it through the `needs_setup` boot state into `<SetupPage passcodeRequired={...} />`), `src/stores/auth.ts` (boot state, only if the existing shape needs it), `src/pages/setup.tsx` (the «رمز الإعداد» password field, shown only when required), `src/api/requests/auth.ts` (`submitInitialSetup` payload gains optional `passcode`), `src/lib/i18n.ts` + `src/lib/i18n-en.ts` (new keys: field label + INVALID_PASSCODE Arabic message — keep the two files aligned). Update the pinned Lite HEAD the rebuild script checks (PR1 mechanism) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh` (vendored `dist/` + `LICENSE-GOWA-LITE` verification as usual).

**Interfaces:**
- Consumes: PR17 `AuthStatus` (D25) + PR1 re-vendor mechanism
- Produces: setup page with a passcode field exactly when the server requires it; correct passcode creates the first super-admin from the browser; wrong passcode → clear Arabic message
- Tenancy: no tenant data involved (platform super-admin setup). No GOWA-owned file touched — no D30 exception; if the implementer finds otherwise, it stops and flags it.

**Steps:**
- [ ] Step 1: Verify from code the `AuthStatus`/`Setup` gates + the setup form's fields + the error-display path. Write failing tests: Go — `AuthStatus` returns `passcode_required:true` (virgin DB + passcode set) and `false` (passcode unset, and admin-exists); Lite jsdom — the field renders iff `passcode_required`, and the submit payload includes `passcode` when shown.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal — Ponytail-full; do NOT change server verification; do NOT show the field when no passcode is required).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), frontend `npm run build` + `tsc --noEmit`, rebuild check, smoke boot (virgin DB + passcode: `setup_available:true, passcode_required:true`; submit correct passcode → admin created + session; wrong passcode → 403 INVALID_PASSCODE, no admin; passcode unset: `passcode_required:false`, no field, setup works). Screenshots (D29, required — pixels change): setup page with + without the field, 390 + 1280px, AR RTL + EN LTR, dark + light.
- [ ] Step 5: Commit on branch `feat/lite-pr19-setup-passcode-field`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks).

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 20: PR20 — GitHub release v0.0.1 prep (owner decision 2026-12-12 02:15 EET, D35)

**Files:**
- Modify: `.github/workflows/release.yml` — publish target in BOTH GoReleaser configs → owner `compnew2006`, name `gowa-unified` (currently `aldinokemal` / `go-whatsapp-web-multidevice`, lines 146 + 220); disable/skip the `release-sdks` job (upstream-only; e.g. `if: false` — prefer keeping the job text so upstream merges stay easy; record the choice). No other workflow change.
- Modify: `src/config/settings.go` — `AppVersion` `v9.12.0` → `v0.0.1` (source constant; release builds do not inject it with ldflags).
- Test: no Go behavior change expected (display constant only) — extend no test unless a version assertion exists; verify the edited YAML parses (YAML load check) and `go build` / `go vet` / `go test ./...` stay green.

**Interfaces:**
- Consumes: PR18 + PR19 merged (release content), PR0 CI (release workflow as inherited from upstream)
- Produces: release workflow publishable to `compnew2006/gowa-unified` + `AppVersion` v0.0.1; then (coordinator step, after merge) tag `v0.0.1` + GitHub release with 8 artifacts
- Tenancy: no tenant data involved. D30 EXCEPTION (flagged in D35, authorized by the owner's 02:15 EET release decision): this PR touches TWO upstream-owned files (`release.yml` + `settings.go` — repo-level release config, no runtime behavior change). Any OTHER GOWA-owned touch still needs its own flagged exception + owner decision.

**Steps:**
- [ ] Step 1: Verify from code the four facts (8 build targets; publish owner/name in both configs; `AppVersion`; `release-sdks` job + missing secret) and check for any other `aldinokemal` reference in `release.yml`.
- [ ] Step 2: Make the three edits (publish target x2, `AppVersion`, disable/skip `release-sdks`). Nothing else.
- [ ] Step 3: Validate the YAML parses; run `go build`, `go vet`, `go test ./...` (from `src/`) — expect PASS. Note: CI cannot verify the release workflow itself on a PR (it only runs on tags) — the tag push after merge IS the verification.
- [ ] Step 4: Commit on branch `feat/lite-pr20-release-prep`, push, `gh pr create`, merge when gates are green. Record diff surface.
- [ ] Step 5 (coordinator, AFTER merge — NOT part of the PR): tag `v0.0.1` on main, push the tag, verify with `gh release view v0.0.1` — release in `compnew2006/gowa-unified` with all 8 files (`whatsapp_v0.0.1_*` zips + checksums). If publish fails, fix forward on main (small fix PR) — do NOT re-tag the same version.

**Migration:** none.

### Task 21: PR21 — Misc Statuses & Channels unavailable state (Instinct local test, D33)

**Files:**
- Modify (Lite source, `~/workspace/Gowa-Lite`, committed there first — separate repo, separate commit): `src/pages/misc.tsx` + the tab/query gating it uses (verify the exact tab components + `listMiscStatuses`/newsletters query `enabled` flags from code first): Statuses + Channels tabs render «غير متاح في الإصدار ده» and do NOT fire their queries. Calls tab untouched (call auto-reject IS implemented). Update the pinned Lite HEAD the rebuild script checks (PR1 mechanism) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh` (vendored `dist/` + `LICENSE-GOWA-LITE` verification as usual).
- Go side (this repo): NO code change expected — verify the unimplemented routes still behave as before (tenant → 403, super-admin → 400, no-auth → 401) via smoke; if any Go change proves necessary, record it in the report and keep it minimal (Ponytail).

**Interfaces:**
- Consumes: PR15 call auto-reject (Calls tab stays working), PR1 re-vendor mechanism, UI-file item 3 rule
- Produces: misc page with Statuses + Channels as unavailable (Arabic), zero requests to unimplemented routes
- Tenancy: no tenant data involved; the unavailable state shows identically for every tenant. No GOWA-owned file touched — no D30 exception; if the implementer finds otherwise, it stops and flags it.

**Steps:**
- [ ] Step 1: Verify from code the misc page's tab structure + which queries fire for Statuses/Channels (`misc.tsx` + `statuses.ts` + `misc.ts` requests) and the exact error-display path (toast/inline). Write failing tests: Lite UI test — as a tenant admin the Statuses + Channels tabs render «غير متاح في الإصدار ده» and fire no request to `/api/misc/statuses` or `/api/devices/*/newsletters*`; Calls tab still loads.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement in the Lite source (minimal — Ponytail-full; do NOT expand permissions; do NOT implement the backend routes in this PR).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check, smoke boot (tenant admin opens the misc page paths via API: unimplemented routes still 403/400/401 as before — behavior unchanged; served bundle contains the unavailable state).
- [ ] Step 5: Commit on branch `feat/lite-pr21-misc-unavailable`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks).

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 22: PR22 — English-only device/account names on creation

**Files:**
- Modify: the creation-endpoint validation in `src/internal/lite/service/` + `src/internal/lite/handler/` (exact files confirmed by the implementer from the PR4 code — device creation and account creation handlers; reuse the existing validation helper if one exists, e.g. the shared `decodeJSON`/validation path — do NOT invent a second validator).
- Test: extend the existing handler/service tests for creation (new test file only if no suitable test file exists).

**Interfaces:**
- Consumes: PR4 devices/accounts (creation endpoints), PR9 RBAC (gates unchanged)
- Produces: English-only name validation on creation (`^[A-Za-z][A-Za-z0-9 _-]*$` → 400 naming the rule)
- Tenancy: creation endpoints are already tenant-scoped; the rule applies to all tenants, no per-tenant override. Cross-tenant leak test: not applicable to a validation-only change, but the existing creation tests must still pass with tenant scoping intact.

**Steps:**
- [ ] Step 1: Inventory the creation endpoints for devices and accounts from `src/internal/lite/ui/inventory.md` + the PR4 handlers; confirm which name field each creation endpoint accepts and where its validation lives today. Write failing tests: Arabic name → 400, other-script name → 400, symbol-only / empty / leading-digit / leading-space names → 400, valid English names (letters, digits, space, hyphen, underscore, leading letter) → 201/200. Include a test proving an existing non-English-named device is untouched (read/list still works — grandfathering).
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full: reuse the existing validation helper if one exists; if a rename endpoint shares the same helper it inherits the rule — record that in the report; do NOT rebuild the vendored Lite UI — the API error is the enforcement).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr22-english-names`, push, `gh pr create`, merge when gates are green. Record diff surface.


**Migration:** none expected — verify; if one is needed, take the next number and record why.
### Task 23: PR23 — real per-tenant storage limit (disk quota)

**Files:**
- Create/modify: disk-quota enforcement in `src/internal/lite/service/` + `src/internal/lite/store/` (exact files confirmed by the implementer — likely a disk-quota check beside PR2's `CheckStorageQuota` in `service/tenancy.go`, a per-tenant media-inventory repo in `store/`, and a periodic reconciliation job in `jobs/` reusing an existing tick pattern — do NOT invent a second quota system; reuse the existing quota machinery: `planForQuota`, `QuotaError`, the `plans` table).
- Modify (minimal wiring only): the GOWA media-download path — a Lite-registered guard hook consulted before bytes are written, same hook-registry precedent as PR6's `src/infrastructure/whatsapp/client_events.go` (Lite layer owns the allow/skip decision; GOWA-owned code only calls the hook). The implementer must verify the exact download call sites first (PR14 report §3 lists the writers: `event_message.go` ExtractMedia → `statics/media`; `handleImageMessage` → `storages/` flat files; scheduled/newsletter writers) and the size information available at each site.
- **EXCEPTION (D30 — GRANTED by the owner 2026-12-11 ~23:13 EET):** the guard hook above requires a call site in GOWA's media-download path, which is GOWA-owned code. The owner approved it; implement per R-S3 (minimal call site, decision logic in Lite) + the mandatory end-to-end regression test (spec D22 R-S3 + D31). Any OTHER new GOWA-owned touch still needs its own flagged exception + the owner's decision — never silently.
- Test: `src/internal/lite/service/` + `src/internal/lite/store/` + `src/internal/lite/jobs/` tests for the quota check, the inventory, and reconciliation (new test files only where no suitable file exists).

**Interfaces:**
- Consumes: PR2 plans/tenancy (`plans` table, `planForQuota`, `QuotaError`), PR4 devices (device → tenant mapping), PR6 ingest (message/device context), PR14 dedup (media dir + inventory precedent)
- Produces: `plans.disk_quota_bytes` enforcement at download time + computed per-tenant disk usage + periodic reconciliation
- Tenancy: the media inventory is tenant-scoped (`tenant_id` NOT NULL); the guard resolves the tenant from the device and checks only that tenant's usage/quota; one tenant's overage never blocks another tenant. Cross-tenant test: tenant A over quota → A's download skipped, B's download proceeds; A's inventory rows invisible to B.

**Steps:**
- [ ] Step 1: Verify the GOWA media-download call sites from code (do not guess) + the size information available at each site + the existing quota machinery to reuse. Write failing tests: over-quota download skipped (message still stored); other tenant unaffected; deleting a file lowers usage after reconciliation; pre-existing (grandfathered) files uncounted; 0 = unlimited unaffected. Include the cross-tenant test. The over-quota test MUST exercise the real download path through the hooked call site end-to-end (not the Lite guard function in isolation) — it is the tripwire against a silent upstream bypass (spec D22 R-S3 + D31): if upstream moves the download to a new path that skips the hook, this test goes red; a guard-only unit test does NOT satisfy this requirement.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; no automatic deletion of existing media; no rebuild of the vendored Lite UI).
- [ ] Step 4: Run tests + `go vet` — expect PASS.
- [ ] Step 5: Commit on branch `feat/lite-pr23-disk-quota`, push, `gh pr create`, merge when gates are green. Record diff surface.

**Migration:** 014 (next number; PR15 is 013, PR16–PR22 have no migration): `plans.disk_quota_bytes` (INTEGER, default 0 = unlimited) + the per-tenant media-inventory table (`tenant_id` NOT NULL). Update the inventory comment block atop `src/internal/lite/store/migrations.go` (PR23 owns these; do NOT re-create tables owned by earlier PRs). `storage_quota_bytes` keeps its existing meaning — do NOT redefine it.

### Task 24: PR24 — super-admin first-run landing

**Files:**
- Lite change (in `~/workspace/Gowa-Lite`, committed there first — separate repo, separate commit): a tenants/plans admin screen consuming the existing `/api/admin` endpoints (PR2); the Setup + Login redirect branches on platform scope (`tenant_id` null → admin area, else `/chats` as today); nav gating so the super-admin is not offered tenant screens whose gated endpoints 403. Update the pinned Lite HEAD the rebuild script checks (PR1 mechanism) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh` (vendored `dist/` + `LICENSE-GOWA-LITE` verification as usual). Update `src/internal/lite/ui/inventory.md` if the new screen adds UI callers for `/api/admin` routes (they are currently among the server routes with no caller).
- Go side (this repo): regression tests only — new test file(s) under `src/internal/lite/handler/` and/or `src/internal/lite/service/` asserting the first-run contract (see Interfaces). NO new backend routes unless the admin screen needs one that does not exist — if so, record it in the report and keep it minimal (Ponytail).

**Interfaces:**
- Consumes: PR2 `/api/admin` (plan/tenant CRUD, super-admin only), PR3 Setup/login (platform-scoped user, `tenant_id` null), PR9 R20 (super-admin denied at tenant gates — UNCHANGED)
- Produces: a working first-run landing for the super-admin (Lite redirect + admin screen) + backend contract tests
- Tenancy: R20 stands — the super-admin is never let through tenant gates and never implicitly reads tenant data. The fix is the landing/UX, not the gate. A platform dashboard with cross-tenant numbers is OUT of scope (deferred — needs its own owner decision).

**Steps:**
- [ ] Step 1: Verify the Lite redirect sites (`src/pages/setup.tsx:62`, `src/pages/login.tsx:45`) + the `/api/admin` shapes the new screen will call + the Setup response's platform-scope marker. Write failing tests: (Go) the R20 403 tests still pass (existing — keep, do not rewrite); (Go, new) Setup returns a platform-scoped user (`tenant_id` null) and the `/api/admin` surface is reachable by that super-admin session; (Lite, new frontend test) Setup/login redirects a platform-scoped user to the admin area and a tenant user to `/chats`. The Lite frontend test MUST cover the Instinct case (spec R-L6, 2026-12-11 23:01:34 EET): after Setup success the platform admin lands in the admin area with NO tenant dashboard-numbers load error on that screen — success message and dashboard error must never appear together.
- [ ] Step 2: Run tests — expect FAIL (RED evidence: the Lite redirect test fails on the unconditional `/chats` navigation; the Go contract tests fail if the admin surface is unreachable).
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; Lite change + re-vendor + Go tests; do NOT widen any tenant endpoint; do NOT weaken R20).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), smoke boot (super-admin Setup → admin area reachable; tenant admin dashboard numbers still load).
- [ ] Step 5: Commit on branch `feat/lite-pr24-super-admin-landing`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks).

**Acceptance (owner file item 1, verbatim — see spec D23; authoritative, shared with PR17):** empty DB with the var and without it, then a configured DB: the right path in all three cases; login, refresh, and direct-link opening take each role to the right place or show an understandable denial; the default page must not request another role's data; server permissions stay as they are. After setup/login the platform admin opens the platform admin page and the tenant admin opens their own dashboard; labels use «مسؤول المنصة» / «مسؤول العميل». Verify the item on the target branch before modifying (baseline `915de0f`).

**Migration:** none expected — verify; if one is needed, take the next number and record why.
### Task 25: PR25 — navigation labels + settings by task/permission (UI item 4, P1)

**Files:**
- Lite change (in `~/workspace/Gowa-Lite`, committed there first, then PUSHED to GitHub — CI fetches the new pin from GitHub, see spec D29): sidebar (expandable with Arabic page names, current item clear; name on hover/focus when collapsed; openable menu on mobile) + settings arrangement by task (move canned replies + inbox policy OUT of "GOWA connection" into "الردود الجاهزة" / "الصندوق"; sections "اتصالات الخوادم", "الردود الجاهزة", "ساعات العمل والرد التلقائي", "الصندوق" if available, "الفريق والصلاحيات"; one primary button per screen; settings page centred on desktop, one column on mobile). Update the pinned Lite HEAD (script + workflow, D29) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh`. Update `src/internal/lite/ui/inventory.md` if routes/calls change.
- Go side (this repo): only if the investigation proves a backend gap; otherwise regression/UI tests only. Record in the report what the Go side needed (if anything).
- Tests: Lite UI tests (navigation by touch + keyboard with a clear focus indicator; back/refresh preserves the open section; tenant admin finds add-account + add-canned-reply from clear paths) + Go tests if any Go change is made.

**Interfaces:**
- Consumes: PR1 vendored UI (sidebar + settings pages), PR8 canned replies, PR12 inbox policy, PR15 settings API, PR9 RBAC (sections shown only to authorized roles)
- Produces: labelled navigation + task-arranged settings; no permission widened — sections are hidden/shown by the existing gates, never by granting access
- Tenancy: navigation/settings visibility is per-role within the tenant; no cross-tenant data exposed by the rearrangement.

**Steps:**
- [ ] Step 1: Verify the item on the target branch before modifying (baseline `915de0f` — sidebar icons-only, canned replies + inbox policy inside "GOWA connection"). Write failing UI tests: sidebar shows Arabic names + current item; canned replies reachable outside "GOWA connection"; back/refresh preserves the open section.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; Lite change + push + pin update + re-vendor; keep the current look and dark identity — usage paths only, no redesign).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test -p 4 ./internal/lite/... ./cmd` (owner file) + full `go test ./...` (from `src/`), rebuild check (`bash scripts/rebuild-lite-ui.sh --check`), before/after screenshots at 390 and 1280px, Arabic RTL + English LTR, dark + light; no horizontal scroll; keyboard/focus checks.
- [ ] Step 5: Commit on branch `feat/lite-pr25-navigation-settings`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks). Report in the PR what was done, what was verified with tests/screenshots, and what is still untested.

**Acceptance (owner file, verbatim — see spec D26; authoritative).**

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 26: PR26 — inbox empty states + mobile two screens (UI item 5, P1)

**Files:**
- Lite change (in `~/workspace/Gowa-Lite`, committed there first, then PUSHED to GitHub — CI fetches the new pin from GitHub, see spec D29): inbox empty states (distinct: no linked account + «ربط واتساب» for the authorized; no chats yet + next step; no search results + «مسح البحث والفلاتر»; loading vs error distinguished; second panel calm with no contradicting instructions when there are no chats) + status filters in one clear row (الكل، لي، المفتوحة، الانتظار، المغلقة) with display filters («غير مقروءة», «وسائط فقط») separately labelled + mobile list-first then full-screen conversation, back returns filters + list position + account name clear in list + header when more than one number is in the inbox + toolbar buttons with clear accessible names. Update the pinned Lite HEAD (script + workflow, D29) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh`.
- Go side (this repo): only if the investigation proves a backend gap; otherwise regression/UI tests only.
- Tests: Lite UI tests with controlled test data for each empty state (search change → the right text; clear button clears filters + search together; multi-number inbox shows the account name in list + header); Go tests if any Go change is made.

**Interfaces:**
- Consumes: PR5/PR6 inbox (list, filters, read states), PR4 devices (account identity per chat), PR1 vendored UI (inbox pages)
- Produces: distinct inbox empty states + mobile two-screen flow; no behaviour change to message data — display only
- Tenancy: empty states are per-tenant (a tenant with no linked account sees "no linked account", never another tenant's chats).

**Steps:**
- [ ] Step 1: Verify the item on the target branch before modifying (baseline `915de0f` — "no matching conversations" with empty search; "choose a conversation" with no conversations). Write failing UI tests for each state with controlled test data.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; Lite change + push + pin update + re-vendor; keep the current look and dark identity).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test -p 4 ./internal/lite/... ./cmd` (owner file) + full `go test ./...` (from `src/`), rebuild check, before/after screenshots at 390 and 1280px, Arabic RTL + English LTR, dark + light; no horizontal scroll; keyboard/focus checks.
- [ ] Step 5: Commit on branch `feat/lite-pr26-inbox-empty-states`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks). Report in the PR what was done, what was verified with tests/screenshots, and what is still untested.

**Acceptance (owner file, verbatim — see spec D27; authoritative).** Provenance (Instinct screenshot answers, 2026-12-11 23:01:34 EET): the mobile two-screens suggestion in this item is a PROPOSED improvement, NOT a mobile-tested defect — keep it in PR26 as planned; do not treat it as a confirmed bug.

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 27: PR27 — users table + roles screen (UI item 6, P2)

**Files:**
- Lite change (in `~/workspace/Gowa-Lite`, committed there first, then PUSHED to GitHub — CI fetches the new pin from GitHub, see spec D29): users table (name, role, status primary on mobile; extra details in the user view; named actions «تعديل المستخدم», «حسابات واتساب المسموحة», «حذف المستخدم»; delete confirmed with the user's name; current account's permissions shown as-is without unavailable actions) + roles screen (system roles «دور نظامي • للقراءة فقط» with «نسخ لدور مخصص» as the clear action; Arabic description prominent, permission keys like `chats:read` secondary; permission grouping + search kept; clear state for unsaved changes). Update the pinned Lite HEAD (script + workflow, D29) after the Lite commit, then re-vendor with `scripts/rebuild-lite-ui.sh`.
- Go side (this repo): only if the investigation proves a backend gap (e.g. a missing copy-role endpoint — PR9 has role CRUD; verify first); otherwise regression/UI tests only.
- Tests: Lite UI tests (open a system role → nothing suggests editable; copy → custom role with its edits, original unchanged; permission search returns the right result; back with unsaved changes warns; edit user + assign an account with local data; actions available only to authorized roles) + Go tests if any Go change is made.

**Interfaces:**
- Consumes: PR9 RBAC (users/roles CRUD, permission catalog, gates), PR4 devices (assignable accounts), PR1 vendored UI (users/roles pages)
- Produces: named user actions + clearly read-only system roles with copy-to-custom; no permission widened — actions shown only to authorized roles, enforced server-side as today
- Tenancy: users/roles are per-tenant; system roles are platform-wide read-only templates; copying a system role creates a tenant-scoped custom role.

**Steps:**
- [ ] Step 1: Verify the item on the target branch before modifying (baseline `915de0f` — wide users table, icon-only actions, system roles already read-only). Write failing UI tests: system role not editable; copy produces a custom role; unsaved-changes warning on back; actions gated by role.
- [ ] Step 2: Run tests — expect FAIL.
- [ ] Step 3: Implement (minimal code to pass — Ponytail-full; Lite change + push + pin update + re-vendor; keep the current look and dark identity).
- [ ] Step 4: Run tests + `go vet` — expect PASS. Then run the full gates: `go build`, `go vet`, `go test -p 4 ./internal/lite/... ./cmd` (owner file) + full `go test ./...` (from `src/`), rebuild check, before/after screenshots at 390 and 1280px, Arabic RTL + English LTR, dark + light; no horizontal scroll; keyboard/focus checks.
- [ ] Step 5: Commit on branch `feat/lite-pr27-users-roles`, push, `gh pr create`, merge when gates are green. Record diff surface (including the re-vendored `dist/` + the Lite commit it tracks). Report in the PR what was done, what was verified with tests/screenshots, and what is still untested.

**Acceptance (owner file, verbatim — see spec D28; authoritative).**

**Migration:** none expected — verify; if one is needed, take the next number and record why.

### Task 28: Final — whole-branch verify + converge + archive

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
- [ ] Step 6: Tenancy smoke: seed two tenants; verify cross-tenant reads return 404, quotas are enforced at all three points, and an expired tenant's login is blocked with `TENANT_EXPIRED` while its data is retained.
- [ ] Step 7: Append the converge note to the spec; mark all PROGRESS.md items DONE; commit on main.

## Self-Review (plan vs spec)

- Spec §2.1 (zero-config boot) → PR1 + smoke steps. §2.2 (auth) → PR3 + PR9. §2.3 (inbox live) → PR5 + PR6. §2.4 (send) → PR6. §2.5 (schedules/canned/groups/notes/analytics/hours) → PR7, PR8, PR10, PR11, PR12, PR13. §2.6 (upstream merge) → per-PR diff surface + Task 28 step 4. §2.7 (gates) → per-PR gates + Task 28 step 3. §2.8 (tenancy) → PR2 (model + super-admin) + PR3 (expiry block) + per-PR leak tests + Task 28 step 6. §2.9 (embedded account from the UI) → PR16 (Task 16). §2.10 (passcode setup) → PR17 (Task 17). §2.11 (Groups unread badge cleanup) → PR18 (Task 18). §2.12 (setup passcode field) → PR19 (Task 19). §2.13 (GitHub release v0.0.1 prep) → PR20 (Task 20). §2.14 (misc Statuses & Channels unavailable state) → PR21 (Task 21). §2.15 (English-only names) → PR22 (Task 22). §2.16 (real storage limit) → PR23 (Task 23). §2.17 (super-admin landing) → PR24 (Task 24). §2.18 (navigation + settings by task) → PR25 (Task 25). §2.19 (inbox empty states) → PR26 (Task 26). §2.20 (users table + roles) → PR27 (Task 27).
- Spec §3 out-of-scope items have no task (by design): no Lite Node code moves; no admin-assign; no gowa-ui removal; billing/payment collection (super-admin assigns plans manually); no live deploy. The silo model is a deployment option, not the product model.
- Type/signature consistency: every task's Produces block names the exact symbols the next task Consumes; the implementer's report must record the actual signatures, and the next task's brief carries them verbatim.
- Review Focus: all eight failure modes have owning tasks with tests (PR3, PR5, PR6, PR7, PR3/PR15, tenancy leak per PR, quotas in PR4/PR9/PR6, expiry in PR3).
- Proportion: the plan is longer than the spec because 28 PRs need exact file paths; no task transcribes implementation bodies — bodies are the implementer's job.
