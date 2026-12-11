# Single Binary: GOWA + Gowa-Lite UI — Design

> **Spec (7-field template, expert-factory-pipeline). Base: upstream GOWA `main @ 586e6ca`
> (2026-12-11). Lite UI source: `~/workspace/Gowa-Lite @ main@0814ff8`. Ledger:
> `~/workspace/gowa-unified/PROGRESS.md`.**

## 1. Why (two lines)

GOWA and Gowa-Lite are two projects, two deploys, and two configs for one
product. One binary — the GOWA engine (Go + whatsmeow) serving the Lite UI
with zero extra setup — makes install, update, and multi-tenant / multi-env
rollout a single artifact.

## 2. What must be true (acceptance criteria)

1. When the binary starts with no config, it serves the Lite UI at `/` and
   answers GOWA REST at its existing paths; the login page loads and
   `/health` returns OK.
2. When an admin logs in through the Lite UI, the session works against the
   Go backend with Lite's auth semantics (admin + roles + device scope).
3. When a device is paired (QR), its chats and messages appear in the Lite
   unified inbox, marked by device, with live updates over the Lite
   WebSocket protocol.
4. When a user sends text/media from the Lite UI, it is delivered via
   whatsmeow and stored with the correct device scope.
5. When schedules, canned responses, group operations, notes, ratings,
   analytics, or business-hours features run in the UI, the Go backend
   answers with the same contract the Lite Node backend did.
6. When `git merge upstream/main` runs, it completes without conflicts in
   GOWA-owned files (diff surface recorded per PR in PROGRESS.md).
7. When the gates run (`go build`, `go vet`, `go test ./...` from `src/`,
   frontend `npm run build` + `tsc --noEmit`, live smoke boot), all are
   green.
8. When two tenants exist, tenant A sees nothing of tenant B — no data,
   devices, or users; quotas are enforced at device creation
   (`max_devices`), user creation (`max_users`), and media upload/ingest
   (storage quota); an expired tenant's login is blocked with a renewal
   notice and its data is retained.
9. In embedded mode the Accounts screen offers the local account: the
    embedded connection (connection_id `""`, display name "Embedded")
    is listed as a pickable connection and a local WhatsApp account
    can be created from the UI without linking a number first (the
    slot is created, listed, and linking/QR comes after).
10. With `ADMIN_PASSCODE` set and a virgin DB, the UI offers
    first-admin setup — not the login screen. The status endpoint
    distinguishes "an admin exists" from "passcode setup is available",
    so a passcode bootstrap is never hidden behind a login form.
11. When a device or account is created, its name is English-only: it
    matches `^[A-Za-z][A-Za-z0-9 _-]*$` (starts with an English letter,
    then English letters, digits, space, hyphen or underscore); anything
    else is rejected with 400 and a clear error naming the rule. Existing
    devices/accounts with non-English names are grandfathered — never
    renamed, never blocked.
12. When inbound WhatsApp media is downloaded for a tenant's devices,
    that tenant's real disk footprint is capped: a separate
    `disk_quota_bytes` per plan (0 = unlimited) limits the tenant's
    downloaded media; over-quota downloads are skipped (the message
    itself is still delivered) and one tenant's overage never blocks
    another tenant. Existing tenants are never instantly flagged
    over-quota by the new cap.
13. After Setup (and on login), the platform super-admin lands on the
    platform admin area (tenants/plans) — never on a tenant screen
    whose numbers 403 for it. R20 stands: the super-admin is never let
    through tenant gates and never implicitly reads tenant data; the
    fix is the landing, not the gate.

## 3. Out of scope (what we will NOT do)

- The Lite **Node backend is not ported** — its features are reimplemented
  in Go. No Lite server code moves over.
- Admin-assign cross-device (unmerged Lite worktree
  `fix/admin-assign-cross-device`) is out of scope.
- No change to GOWA's REST / MCP / webhook / scheduling contracts; the
  gowa-ui dashboard is not removed (it moves to `/gowa`).
- Multi-tenancy in one process is REQUIRED (see §4): `tenant_id` scoping
  on all Lite tables. The silo model (one binary per tenant) remains a
  deployment option, not the product model.
- Billing/payment collection is out of scope — the super-admin assigns
  plans and expiry dates manually.
- No live deploy, no live changes of any kind.

## 4. How (short paragraph)

New Go packages under `src/internal/lite/` (`store`, `service`, `handler`,
`ws`, `jobs`) implement Lite's backend features against GOWA's device
manager and whatsmeow, following GOWA's layered contracts (transport in
`handler`, orchestration in `service`, DTOs local to the lite packages).
The Lite frontend is taken as-is from Lite@0814ff8 — its built `dist/` is
vendored and embedded with `go:embed`, rebuilt by a pinned script. Wiring
is minimal and lives only in `src/cmd/rest.go` (mount `/api` + Lite UI at
`/`, gowa-ui at `/gowa`) plus env/flags in `src/cmd/root.go` if needed.
Lite data lives in a separate `gowa-lite.db` with its own append-only
migrations, never touching GOWA's `whatsapp.db`. The frontend's axios
baseURL is `/api` (same-origin, unchanged); the Go backend adapts to the
frontend's `/api` + WebSocket contracts, never the reverse.

Tenancy is built in from the start: every Lite tenant-owned table carries
a non-null `tenant_id`; the tenant is resolved from the logged-in user's
session (login-scoped; subdomain routing is a later option); a platform
super-admin (tenant_id NULL, created by the passcode bootstrap) manages
tenants and plans (`plans` table: max_devices, max_users, storage quota,
duration; `tenants` table: `plan_id`, `expires_at`); each tenant has its
own admin. GOWA's own `whatsapp.db` is not tenant-scoped; the Lite layer
maps GOWA device storage IDs to tenants in the Lite DB.

## 5. Tasks (checklist)

- [ ] PR0 — repo layout + CI gates (lite package skeleton, embed stub,
  CI runs Go + frontend checks) — verify: `go build` + `go test ./...`
  green on an empty skeleton.
- [ ] PR1 — embed Lite frontend + serve at `/` (vendored `dist/` from
  Lite@0814ff8, rebuild script, gowa-ui moved to `/gowa`) — verify: binary
  boots, `/` returns the Lite `index.html`, `/gowa` returns gowa-ui,
  `/health` OK.
- [ ] PR2 — tenant/plan model + super-admin (tenants + plans tables,
  device→tenant mapping, super-admin bootstrap via passcode, super-admin
  routes under `/api/admin`) — verify: two-tenant isolation holds at the
  store level; super-admin can create a tenant + its admin; plan CRUD
  works; quotas modeled; expired-tenant login block passes at service
  level.
- [ ] PR3 — auth (admin login/sessions, passcode bootstrap, session
  store in `gowa-lite.db`) — verify: login/logout/me/status flow works
  against the Go backend; passcode works only with no admin; production
  boot refuses `ADMIN_PASSCODE` with an active admin; login resolves the
  tenant from the user; expired tenant → `TENANT_EXPIRED` login block.
- [ ] PR4 — devices/accounts + gateway connections (embedded device
  manager as default connection, remote-GOWA HTTP client for extra
  connections) — verify: device list/pair/status/QR flows work in the UI;
  device creation enforces `max_devices`.
- [ ] PR5 — unified inbox (read): chats, messages, media, thumbnail,
  search, lists — verify: seeded device data renders in the UI with
  correct device scope; cross-tenant reads return 404.
- [ ] PR6 — send/receive + webhooks + live WebSocket (Lite WS protocol:
  ticket auth, batch frames, catch-up) — verify: send text/media from the
  UI delivers; inbound messages arrive live without refresh; events never
  cross tenants.
- [ ] PR7 — schedules (create/list/pause/resume/cancel, durable worker) —
  verify: a scheduled send fires at its time and survives a restart.
- [ ] PR8 — canned responses (CRUD) — verify: full CRUD from the UI.
- [ ] PR9 — roles/permissions (users, roles, permission checks on every
  route) — verify: a plain agent gets 403 on admin-only routes; user
  creation enforces `max_users`.
- [ ] PR10 — analytics — verify: UI analytics match the Go-computed
  figures on seeded data.
- [ ] PR11 — groups (list/create/manage/participants/requests) — verify:
  group flows work in the UI against a paired device.
- [ ] PR12 — notes / ratings / chat lifecycle (close/reopen/release,
  archive) — verify: lifecycle transitions work and access revokes on
  close/release as Lite specified.
- [ ] PR13 — business hours — verify: CRUD + enforcement matches Lite
  semantics.
- [ ] PR14 — dedup job (SHA-256 sweep, hardlink, same semantics as Lite)
  — verify: duplicate media links to one copy, last copy never deleted,
  dry-run reports without linking.
- [ ] PR15 — backups + settings (6h scheduled backup of `gowa-lite.db`,
  settings API) — verify: backup file appears on schedule and restores.
- [ ] PR16 — embedded/local account from the UI (owner defect D1,
  top priority, 2026-12-11): the Accounts screen lists the embedded
  connection ("Embedded") and a local account can be created from it
  without linking a number first — verify: the embedded connection is
  offered in the connection picker; creating a local account succeeds
  and the slot is listed; a tenant cannot see another tenant's local
  slot; the Groups "1" the owner saw is explained (expected or fixed
  as a symptom — see D24).
- [ ] PR17 — passcode setup not hidden behind login (owner defect D2,
  2026-12-11): with `ADMIN_PASSCODE` set and a virgin DB the status
  endpoint reports setup available (not initialized) and the UI
  offers first-admin setup — verify: passcode + virgin DB → setup
  offered; an existing admin → login; users exist but no super-admin
  and no passcode → login (setup correctly refused).
- [ ] PR18 — English-only device/account names on creation (owner order
  2026-12-11): name must match `^[A-Za-z][A-Za-z0-9 _-]*$`; anything
  else → 400 naming the rule; existing non-English names
  grandfathered; server-side enforcement only, no UI rebuild — verify:
  Arabic/other-script/symbol/empty/leading-digit names are rejected
  with 400; valid English names create fine; an existing Arabic-named
  device still works untouched.
- [ ] PR19 — real per-tenant storage limit (owner order 2026-12-11):
  separate `disk_quota_bytes` caps downloaded media per tenant;
  over-quota downloads are skipped at download time; usage is
  computed from a per-tenant media inventory reconciled against disk
  (no manual counter); existing tenants never instantly flagged —
  verify: an over-quota tenant's new download is skipped while
  another tenant's download proceeds; deleting a file lowers the
  tenant's usage after reconciliation; a tenant with no quota set
  (0 = unlimited) is unaffected.
- [ ] PR20 — super-admin first-run landing (owner bug report 2026-12-11):
  after Setup/login the super-admin lands on the platform admin area
  (tenants/plans), never on a tenant screen whose numbers 403 for it;
  R20 stands — verify: the super-admin still gets 403 on
  `/api/analytics/overview` and `/api/analytics/agents` (existing
  test kept); the Setup response marks the user platform-scoped
  (`tenant_id` null); the `/api/admin` surface the landing needs is
  reachable by the super-admin session; the Lite redirect is covered
  by a Lite frontend test + the re-vendor check.
- [ ] Final — whole-branch verify + converge + archive: full gates,
  upstream-merge dry run, smoke boot, tenancy smoke, spec archive.

## 6. Done when

All PRs merged with green gates; smoke boot passes (login page + API
health, no pairing); `git merge upstream/main` dry-run is clean; no GOWA
feature removed; no Lite UI feature broken against the Go backend; tenancy
smoke passes (two-tenant isolation check: cross-tenant reads return 404,
quotas enforced, expired login blocked); the spec delta is archived.

## 7. Evidence (implicit in every field)

Every claim cites its source — a file path, a commit, or a command run.
No number without a method. Confidence labels [مؤكد] / [مرجح] / [تخمين]
on every material claim in the plan and in review findings.

---

## Appendix — Recorded design decisions

- **D1 — Serving:** Lite UI at `/`, gowa-ui at `/gowa` (both reachable;
  GOWA's own UI stays). Wiring only in `src/cmd/rest.go` (the two
  `apiGroup.Get("/")` registrations near lines 285/315 are the mount
  points to adapt). [مؤكد: rest.go:219-315, root.go:478 `--ui-enabled`]
- **D2 — Layout:** new code lives in `src/internal/lite/{store,service,
  handler,ws,jobs}`. No existing GOWA file is modified except minimal
  wiring (route mounts, env/flags). `git merge upstream/main` must stay
  possible at all times; diff surface recorded per PR.
- **D3 — API base:** same-origin `/api` (frontend axios `baseURL: '/api'`
  in Lite `src/lib/http.ts:30`, unchanged). The WS endpoint speaks Lite's
  protocol (ticket via `/api/auth/ws-ticket`, batch frames per Lite
  `src/lib/events.ts:313`, catch-up per `src/lib/ws-catchup.ts`); the
  exact path is confirmed by the PR1 endpoint inventory.
- **D4 — Lite data:** separate `gowa-lite.db`, default
  `storages/gowa-lite.db` (next to GOWA's `whatsapp.db`), overridable via
  `LITE_DB_PATH`. Own append-only migrations, same discipline as GOWA's
  `getMigrations()` (never reorder/rewrite applied entries).
- **D5 — Frontend:** built `dist/` from Lite@0814ff8 vendored under
  `src/internal/lite/ui/dist/` + `scripts/rebuild-lite-ui.sh` rebuilding
  from the pinned Lite commit. Committed `dist/` is a deliberate,
  documented exception (build artifact vendored for `go:embed`). The
  backend adapts to the frontend; Lite's frontend source is never edited
  in this repo.
- **D6 — Auth:** mirror Lite semantics — session tokens in
  `gowa-lite.db`; passcode bootstrap only while NO active admin exists;
  production boot refuses `ADMIN_PASSCODE` with an active admin (Lite
  Task 1.4/S7 guard, reimplemented in Go). Passwords bcrypt-hashed; the
  Dec 2 bootstrap trap applies: set a DB password before clearing the
  passcode.
  **Amended 2026-12-11 (ruling R-A1, PR3 review):** boot WARNS (does not
  refuse) when `ADMIN_PASSCODE` is set with an active super-admin. The
  passcode is structurally inert after bootstrap — no passcode-login
  path exists (ruling R3) and Setup refuses 409 — so refusing boot
  would risk gateway downtime for zero security gain, and "production"
  has no clean signal in the Go binary.
- **D7 — Device scope:** storage uses
  `client.Store.ID.ToNonAD().String()`, never the user-facing alias
  (per `src/infrastructure/whatsapp/AGENTS.md` and
  `src/infrastructure/chatstorage/AGENTS.md`).
- **D8 — Gateways:** the embedded device manager is the default
  connection; extra (remote) GOWA connections are served by a Go HTTP
  client mirroring Lite's `gowa-client.ts` semantics (PR4; split PR4a/4b
  if it proves too big).
- **D9 — Dedup:** reimplemented in Go against GOWA's media directory
  (exact path verified in PR14); same semantics as Lite: exact SHA-256,
  hardlink, never delete the last copy, skip files modified < 60s,
  15-minute sweep, first run 5 min after boot, dry-run flag.
- **D10 — Backups:** scheduled backup of `gowa-lite.db` every 6h and
  before migrations, reimplemented in Go (PR15); GOWA's own backup
  behavior untouched.
- **D11 — No removals:** GOWA REST/MCP/webhooks/scheduling stay; every
  Lite UI feature stays functional. Any API contract that cannot be kept
  needs a recorded ruling in PROGRESS.md, not a silent drop.
- **D12 — Gates per PR:** `go build`, `go vet`, `go test ./...` (from
  `src/`), frontend `npm run build` + `tsc --noEmit`, smoke boot
  (binary starts, `/` + `/health` answer, no pairing).
- **D13 — Bootstrap (R-T1):** the passcode bootstrap creates the
  PLATFORM super-admin (platform scope, tenant_id NULL). The super-admin
  then creates tenants and each tenant's admin. Why: clean separation —
  no tenant exists before the first one is created.
- **D14 — Plans (R-T2):** "number of accounts" = max WhatsApp
  devices/accounts per tenant (`plans.max_devices`); `max_users` = max
  Lite users per tenant; storage quota = bytes of tenant media/storage.
  Plans table: max_devices, max_users, storage quota, duration; tenant
  has `plan_id` + `expires_at`. Why: the owner's four knobs (quota,
  accounts, expiry, plans) map one-to-one onto the plan/tenant tables.
- **D15 — Tenant scoping (R-T3):** `tenant_id` is NOT NULL on all Lite
  tenant-owned tables (users, devices mapping, schedules, canned
  responses, notes, ratings, business hours, gateway connections, dedup
  index, settings, etc. — the exact table list is PR2's implementer
  inventory from Lite `server/db.ts`; the spec states the RULE, not the
  full list). Why: a nullable tenant_id would let a row belong to no
  tenant and leak by default.
- **D16 — Isolation (R-T4):** every Lite query filters by `tenant_id`
  through tenant-scoped repository helpers; no unscoped queries on
  tenant-owned tables. Cross-tenant object access returns 404 (not 403
  — never reveal another tenant's existence). Why: a single missed scope
  leaks data across tenants; 404 keeps tenant existence private.
- **D17 — Quotas (R-T5):** enforcement points are device creation
  (`max_devices`), user creation (`max_users`), media upload/ingest
  (storage quota). Enforcement returns a clear quota error naming the
  limit. Why: quotas only work if they bite exactly where the resource
  is created, with an error the user can act on.
- **D18 — Expiry (R-T6):** tenant sessions are validated against
  `tenant.expires_at` on each request; expired tenant login is blocked
  with a renewal notice (error code `TENANT_EXPIRED`); data is retained,
  nothing is deleted; the super-admin can extend expiry to restore
  access. Why: expiry must block access without destroying the tenant's
  data or requiring a rebuild to renew.
- **D19 — GOWA DB untouched (R-T7):** GOWA's own `whatsapp.db` is NOT
  tenant-scoped (upstream, untouched). The Lite layer maps GOWA device
  storage IDs to tenants in the Lite DB (device → tenant mapping table);
  device scope (`Store.ID.ToNonAD`) stays as specified (D7). Why:
  scoping upstream storage would break the upstream merge; the mapping
  table gives tenancy without touching GOWA.
- **D20 — Super-admin routes (R-T8):** super-admin routes live under
  `/api/admin` (platform scope), separate from tenant admin routes. The
  super-admin bypasses tenant scoping; tenant admins are scoped to
  their tenant. Why: platform administration and tenant administration
  are different authorities and must not share a route space.
- **D21 — English-only device/account names on creation (owner order
  2026-12-11 ~22:35 EET; PR18, parent rulings R-N1–R-N5):** (R-N1) Rule:
  the name must match `^[A-Za-z][A-Za-z0-9 _-]*$` — starts with an
  English letter, then English letters, digits, space, hyphen or
  underscore. Anything else (Arabic/other scripts, other symbols,
  empty, leading digit/space) is rejected with 400 and a clear error
  naming the rule. (R-N2) Scope: creation endpoints for devices and
  accounts (tenant-scoped, all tenants, no per-tenant override). If a
  rename endpoint shares the same validation helper it inherits the
  rule. (R-N3) Grandfathering: existing devices/accounts with
  non-English names are never renamed and never blocked; only new
  creations are constrained. (R-N4) Enforcement is server-side in Go
  only; the vendored Lite UI is NOT rebuilt for this — the API error
  is the enforcement and the UI surfaces it. (R-N5) Ponytail-full:
  smallest change; reuse the existing validation helper if one exists;
  one small test per risky path; the reviewer flags unnecessary code.
  Why: the owner ordered English-only names for new devices/accounts;
  server-side enforcement keeps the rule true regardless of client.
- **D22 — Real per-tenant storage limit (owner order 2026-12-11 ~22:37
  EET; PR19, parent rulings R-S1–R-S5).** The gap, verified in code
  2026-12-11 [مؤكد]: `CheckStorageQuota`
  (`src/internal/lite/service/tenancy.go:259`) refuses when
  used+bytes > `plan.StorageQuotaBytes` and 0 = UNLIMITED — but the
  usage counter is ONLY incremented on send (only caller of the check
  is `send.go:216`; only caller of `AddStorageUsage` is `send.go:261`,
  after a successful send) and NOTHING ever decrements it (the store
  helper supports negative deltas, but zero callers pass one). So
  `storage_quota_bytes` today counts outbound sent media only, not
  real disk usage, and inbound downloads are entirely uncounted — one
  tenant can fill the server disk with inbound WhatsApp downloads.
  `MaxMediaUploadBytes` (20 MiB per-file send cap, `send.go:47-48`)
  is separate and stays as-is.
  (R-S1) Separate field, not a redefinition: the new cap is
  `plans.disk_quota_bytes`; `storage_quota_bytes` keeps its existing
  meaning (outbound sent media only). Redefining it would silently
  change existing plans' meaning — a plan's quota would suddenly also
  count inbound downloads, potentially flagging tenants over-quota
  overnight. The disk quota measures inbound media downloaded for the
  tenant's devices, recorded at download time in a per-tenant media
  inventory. The Lite DB share is NOT counted in `disk_quota_bytes`:
  the DB is one shared file (tens of MB vs GBs of media) and
  per-tenant attribution would need SQLite dbstat; excluded by design,
  revisit only if DB growth ever matters (separate follow-up).
  (R-S2) Computed usage, not a manual counter: usage is derived as
  SUM(size_bytes) over the per-tenant media inventory (path → tenant
  + size, recorded at download time), reconciled against disk by a
  periodic job that prunes inventory rows for files no longer on
  disk. No manual increment/decrement: every delete path (prune
  script, dedup, manual rm, message delete) is honored automatically
  at the next reconciliation, because a deleted file's row is pruned
  and the sum falls. Rejected alternative: decrement-on-delete — the
  store helper already supports negative deltas yet zero callers use
  them, and wiring a decrement into every delete path (including the
  external shell prune script, which cannot touch the Lite DB) would
  repeat the exact bug class the current counter already has: a
  missed path inflates usage forever.
  (R-S3) Enforcement points: primary = at download time, via a
  minimal Lite-registered guard hook in GOWA's media-download path
  (same hook-registry precedent as PR6's `client_events.go` — minimal
  wiring in GOWA-owned code, Lite layer owns the decision). Consulted
  before bytes are written; when the tenant's computed usage +
  incoming size would exceed `disk_quota_bytes`, the download is
  skipped (the message text is still stored/delivered; the media is
  marked unavailable) and logged. Secondary = periodic enforcement: a
  periodic job re-measures per-tenant usage from the inventory and
  logs over-quota tenants (no automatic deletion of existing media).
  One tenant's overage never blocks another: the guard resolves the
  tenant from the device and checks only that tenant's usage/quota;
  the skip applies only to that tenant's devices.
  (R-S4) 0 = unlimited preserved (same convention as PR2: 0 =
  unlimited for max_devices, max_users, storage quota). The new field
  defaults to 0.
  (R-S5) No existing tenant is instantly flagged: the new field
  defaults to 0 = unlimited, so no tenant is affected until the
  super-admin sets a quota; the media inventory starts empty at PR19
  and is populated only by downloads after PR19 — pre-existing files
  are grandfathered/uncounted (attribution from disk is impossible
  per PR14's ruling, so backfill-by-scan is not attempted). When a
  quota is first set for a tenant, enforcement applies to new
  downloads only; existing usage is not retroactively counted.
- **D23 — Super-admin first-run landing (owner bug report 2026-12-11
  ~22:47 EET, found in local testing on main @915de0f; PR20, parent
  rulings R-L1–R-L5).** The bug: after Setup the UI reports the
  super-admin account created successfully, then opens a dashboard
  whose numbers 403 — the same dashboard loads fine for a trial
  tenant admin. The mechanism, verified in code [مؤكد]: R20 (PR9 fix
  round 1, I1) denies the platform super-admin at the
  `RequirePermission` gate by design (`rbac.go:125-133` — its session
  carries all 31 keys, but passing would be implicit tenant
  permission; its authority is `/api/admin` only), and
  `analytics_test.go:122-127` explicitly asserts the super-admin gets
  403 on BOTH `/api/analytics/overview` and `/api/analytics/agents`.
  The landing itself is a UI decision, also verified in code: Setup
  navigates unconditionally to `/chats` (Lite `src/pages/setup.tsx:62`)
  and Login does the same (`src/pages/login.tsx:45`), while the UI has
  no super-admin concept at all — zero files reference `/api/admin`
  and no tenants/plans screen exists in Lite `src/pages/`. So the
  super-admin has no screen built for it: every entry point sends it
  to tenant screens whose gated endpoints 403.
  (R-L1) First-run landing: the platform admin area (tenants/plans),
  NOT a platform dashboard with cross-tenant numbers. The
  super-admin's job is managing tenants + plans (R-T8, `/api/admin`
  platform scope). A platform dashboard with cross-tenant numbers is
  a new feature (new platform-scope analytics endpoint + new UI
  screen) and is deferred — the bug is the landing, not missing
  numbers; aggregate tenant numbers also edge toward the data the
  hard rule protects, so they need their own owner decision.
  (R-L2) Where the fix lives: the Lite UI, then re-vendor. The Go
  backend cannot change client-side navigation or conjure a UI screen,
  so the fix requires a Lite change (in `~/workspace/Gowa-Lite`) +
  re-vendor via `rebuild-lite-ui.sh` into gowa-unified. The Lite
  change: (a) a tenants/plans admin screen consuming the existing
  `/api/admin` endpoints (PR2); (b) the Setup + Login redirect branches
  on platform scope — the Setup/login response already carries
  `tenant_id: null` for the super-admin (PR3), so the signal exists,
  no backend change needed for it — super-admin → admin area, tenant
  user → `/chats` as today; (c) nav gating so the super-admin is not
  offered tenant screens whose gated endpoints 403.
  (R-L3) HARD RULE: R20 stands, unchanged. The super-admin is never
  let through tenant gates and never implicitly reads tenant data. The
  fix is the landing/UX, not the gate. No tenant endpoint is widened
  and no platform analytics endpoint is smuggled into the tenant
  dashboard.
  (R-L4) Regression tests (Go side, PR20): (i) keep the existing R20
  403 tests (`analytics_test.go:122-127` + any other
  super-admin-denied tests) — they must still pass; (ii) new tests
  asserting the first-run contract the landing relies on: Setup
  returns a platform-scoped user (`tenant_id` null) AND the
  `/api/admin` surface (plan/tenant CRUD) is reachable by that
  super-admin session — i.e. the landing target the UI will send it
  to actually works. The UI redirect itself is verified by a Lite
  frontend test in the Lite repo + the re-vendor check
  (`rebuild-lite-ui.sh --check`), since the Go backend cannot test
  client-side navigation.
  (R-L5) Ponytail-full: smallest change; reuse the existing
  `/api/admin` endpoints (no new backend routes unless the admin
  screen needs one that does not exist — if so, record it); reuse
  existing helpers; reviewer flags unnecessary code. One PR, gates
  green, CI green, merge when green. No live deploy.
- **D24 — Embedded/local account creatable + listed from the UI
  (owner defect D1, TOP PRIORITY, local test report 2026-12-11 ~22:48
  EET on main @915de0f; PR16, parent rulings R-E1–R-E4).** The bug: in
  embedded mode the Accounts screen stops at "choose connection" and
  the owner cannot add a WhatsApp account from it, although the API
  can create a local slot without linking a number. Accounts counted
  0, Groups counted 1. The mechanism, verified in code [مؤكد]: the
  backend models the embedded manager as the DEFAULT connection —
  connection_id `""`, display name "Embedded"
  (`service/devices.go:33-47,185`, `EmbeddedConnectionID = ""`); the
  UI accounts list subscribes to the shared `['devices',
  connectionId]` query (Lite `accounts.tsx:45`) and the
  device-selector defaults connectionId to `''`, so the screen never
  offers the embedded connection to pick; meanwhile
  `DeviceService.CreateDevice` with an empty connectionID already
  creates an embedded slot (`service/devices.go:979-997`,
  `AddDevice(id, nil)` — no phone number needed) and maps it to the
  owning tenant. The API can; the UI cannot.
  (R-E1) Fix per owner: add AND display the local account from the
  UI — the connection list the Accounts screen reads must include
  the embedded connection as a pickable entry, and the create-account
  flow must offer creating a local slot (no number required at
  creation; linking/QR comes after). That step comes before testing
  linking itself.
  (R-E2) The implementer must trace, from code, the connection-list
  source the Accounts screen reads + the create-device path end to
  end (UI form → POST → `CreateDevice`), and record both in the
  report. Go change only if the investigation proves a backend gap;
  do NOT rebuild the backend to work around a UI gap. If the fix is
  UI-only, it is a Lite change + re-vendor (same mechanism as PR18).
  (R-E3) Groups "1" is an open investigation item in this PR, not an
  assumption: with zero devices the PR11 smoke boot showed
  `groups_count: 0`, so the owner's Groups count of 1 needs an
  explanation from code — expected (e.g. the screen counts the
  embedded connection/device itself) or a symptom of the same
  connection-model gap. Record the answer with citations; if it is a
  symptom, fix it in this PR.
  (R-E4) Tenancy unchanged: creation stays tenant-scoped
  (`tenantForWrite` + `CheckDeviceQuota`); the embedded slot maps to
  the owning tenant (`MapDevice`); cross-tenant visibility stays 404.
  Ponytail-full: smallest change; reviewer flags unnecessary code.
  One PR, gates green, CI green, merge when green. No live deploy.
- **D25 — AuthStatus distinguishes "admin exists" from "passcode
  setup is available" (owner defect D2, local test report 2026-12-11
  ~22:48 EET on main @915de0f; PR17, parent rulings R-P1–R-P4).** The
  bug: with `ADMIN_PASSCODE` set and a virgin DB the UI shows the
  login screen instead of first-admin setup. The mechanism, verified
  in code [مؤكد]: `AuthStatus` reports `initialized = n > 0 ||
  ADMIN_PASSCODE != ""` (`service/auth.go:141`) — with a passcode set
  and a virgin DB it claims initialized, so the UI never offers
  setup; `Setup` itself allows the passcode bootstrap in exactly
  that state (`service/auth.go:157-169`).
  (R-P1) The status endpoint must return TWO signals: `initialized`
  = a super-admin exists (the platform has been bootstrapped), and
  `setup_available` = Setup would accept a bootstrap attempt (no
  super-admin exists AND (`ADMIN_PASSCODE` is set OR zero users
  exist)). Truth table: virgin + passcode → setup offered (fixes
  D2); virgin, no passcode → setup offered; super-admin exists →
  login; users exist but no super-admin and no passcode → login
  (setup correctly refused); users exist, no super-admin, passcode
  set → setup offered (passcode bootstrap still valid).
  (R-P2) Do NOT silently change the meaning of `initialized`: the UI
  and all callers must be updated together with any meaning change.
  Check Lite's `getAuthStatus` response shape first — if Lite
  already distinguishes these, mirror its field; do not invent a
  second vocabulary. If the vendored UI needs to read the new field,
  that is a Lite change + re-vendor.
  (R-P3) `Setup` semantics themselves do NOT change (passcode
  bootstrap while no super-admin exists; virgin-only setup when no
  passcode is set; `ErrAlreadyBootstrapped` once a super-admin
  exists). This PR only fixes what the status reports, so the UI
  offers the setup that already works.
  (R-P4) Ponytail-full: smallest change; reuse the existing status
  endpoint (no new endpoint); reviewer flags unnecessary code. One
  PR, gates green, CI green, merge when green. No live deploy.

## Appendix — Uncomfortable truths (Expert Council)

- **U1 — API parity is the biggest risk.** ~100 endpoints across 19 Lite
  route files plus the WS protocol; each is a chance to differ subtly.
  Mitigation: PR1 produces a full endpoint inventory from
  `server/routes/*.ts` + `src/api/requests/*.ts`; PRs carry contract
  tests; Lite's `src/api/contracts` are the parity oracle. [مؤكد: route
  table sampled 2026-12-11]
- **U2 — Media handling needs Go equivalents.** Lite used `multer`
  (multipart) and `sharp` (thumbnails, `/api/unified/media/thumbnail`).
  The Go backend needs a thumbnail implementation (new image dependency,
  decided in PR5) — not a line-for-line port. [مرجح]
- **U3 — The vendored `dist/` is a build artifact in git.** Accepted
  deliberately (D5) because `go:embed` needs the files at build time;
  the rebuild script + pinned commit keep it reproducible. [مؤكد]
- **U4 — Fork drift is managed, not eliminated.** The surgical rule (D2)
  + per-PR diff surface keeps `git merge upstream/main` possible, but
  every upstream release still needs a merge check. [مؤكد]
- **U5 — The Lite UI expects Node-shaped behavior in places** (WS
  reconnect catch-up, multipart uploads, SSE-style live updates). Where
  the frontend and Go disagree, the Go backend adapts (D5); if a behavior
  cannot be adapted, the PR records a ruling instead of silently
  changing the UI. [مرجح]
- **U6 — Tenancy is cross-cutting: every query must be scoped; a single
  missed scope leaks data across tenants.** Mitigation: tenant-scoped
  repository helpers (D16) + a cross-tenant leak test in EVERY later PR.
  [مؤكد]
