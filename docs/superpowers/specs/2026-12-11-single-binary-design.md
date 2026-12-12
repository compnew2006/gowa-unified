# Single Binary: GOWA + Gowa-Lite UI — Design

> **Spec (7-field template, expert-factory-pipeline). Base: upstream GOWA `main @ 586e6ca`
> (2026-12-11). Lite UI source: `~/workspace/Gowa-Lite @ main@0814ff8`. Ledger:
> `~/workspace/gowa-unified/PROGRESS.md`.**

> **Converge note (2026-12-12):** This spec is implemented — the core queue
> PR0-PR27 is merged on main (PR27 = GitHub PR #62, Lite pin `b20154e`), and
> final verification on 2026-12-12 passed the code (documentation and the
> upstream merge were the open FAILs). Where the implementation deviated from
> this spec, the deviation and its rationale are recorded in
> [PROGRESS.md](../../../PROGRESS.md) and [HANDOFF.md](../../../HANDOFF.md)
> (HANDOFF §12 summarizes L-18 → PR27 + final verification); those two files
> win over this spec on any conflict. The plan's task checkboxes
> (`docs/superpowers/plans/2026-12-11-single-binary.md`) were left as-is and
> do not reflect completion — PROGRESS.md is the completion record. The next
> release stays gated on the upstream merge (D31), Instinct retests with no
> open blockers, and owner confirmation of production readiness.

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
11. The Groups unread badge counts only messages from devices that
    still exist for the tenant: after cleanup, stale `cached_messages`
    rows for removed devices are gone and the badge shows the correct
    unread count; messages for existing devices are never deleted.
12. The misc Statuses & Channels tabs never show the backend's English
    permission message to a tenant user: unimplemented sections render
    «غير متاح في الإصدار ده» in Arabic and fire no request to their
    routes; the Calls tab keeps working; no request returns 403 just
    for opening the page.
13. When a device or account is created, its name is English-only: it
    matches `^[A-Za-z][A-Za-z0-9 _-]*$` (starts with an English letter,
    then English letters, digits, space, hyphen or underscore); anything
    else is rejected with 400 and a clear error naming the rule. Existing
    devices/accounts with non-English names are grandfathered — never
    renamed, never blocked.
14. When inbound WhatsApp media is downloaded for a tenant's devices,
    that tenant's real disk footprint is capped: a separate
    `disk_quota_bytes` per plan (0 = unlimited) limits the tenant's
    downloaded media; over-quota downloads are skipped (the message
    itself is still delivered) and one tenant's overage never blocks
    another tenant. Existing tenants are never instantly flagged
    over-quota by the new cap.
15. After Setup (and on login), the platform super-admin lands on the
    platform admin area (tenants/plans) — never on a tenant screen
    whose numbers 403 for it. R20 stands: the super-admin is never let
    through tenant gates and never implicitly reads tenant data; the
    fix is the landing, not the gate.
16. Navigation shows page names (Arabic) with the current item clear,
    and settings are arranged by task/permission — canned replies and
    inbox policy are OUT of "GOWA connection" — under "اتصالات
    الخوادم", "الردود الجاهزة", "ساعات العمل والرد التلقائي",
    "الصندوق" (if available), "الفريق والصلاحيات".
17. The inbox explains why it is empty and what to do next, with a
    distinct state for each case (no linked account / no chats yet /
    no search results), and on mobile the list and the conversation
    are two screens (back returns the filters and list position).
18. The users table shows name, role, and status as primary on mobile
    with named actions (not icon-only), and the roles screen makes
    system roles clearly read-only ("دور نظامي • للقراءة فقط") with
    "نسخ لدور مخصص" as the clear action.

## 3. Out of scope (what we will NOT do)

- The Lite **Node backend is not ported** — its features are reimplemented
  in Go. No Lite server code moves over.
- Admin-assign cross-device (unmerged Lite worktree
  `fix/admin-assign-cross-device`) is out of scope.
- No change to GOWA's REST / MCP / webhook / scheduling contracts; the
  gowa-ui dashboard is not removed (it moves to `/gowa`).
- NO touching the original GOWA project (standing rule, spec D30):
  all UI work in the Gowa-Lite SOURCE only, all new Go code only in
  `src/internal/lite/*`; any GOWA-owned file touch is a flagged
  exception needing the owner's decision, never silent.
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
- [ ] PR15 verification (owner defect D4 + UI item 3, no new PR): a
  tenant admin loads inbox policy without 403; platform admin, tenant
  admin, and agent each see only the sections available to them, and
  no request returns 403 just for opening an ordinary settings page;
  understandable Arabic text on expected errors, with server
  access-denial remaining — verify after PR15 merges (fix round 1
  carries the D4 check); if it still fails, queue a fix then.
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
- [ ] PR18 — Groups unread badge cleanup (owner decision 2026-12-12,
  R-E3 fix): prune `cached_messages` rows for removed devices so the
  nav badge counts only live devices — verify: seeded stale rows are
  pruned, live-device rows are kept, the badge count is correct after
  cleanup, and another tenant's rows are untouched.
- [ ] PR19 — Setup shows a «رمز الإعداد» field when ADMIN_PASSCODE is set (Instinct PR17 evaluation, D34): empty DB + passcode set → the field shows, the correct passcode creates the first super-admin from the browser, a wrong passcode is rejected with a clear Arabic message; passcode unset → no field, setup as before — verify: field present iff the server says a passcode is required; correct passcode → admin created + session; wrong passcode → 403 INVALID_PASSCODE with an Arabic message and no admin created; unset passcode → setup works unchanged.
- [ ] PR20 — GitHub release v0.0.1 prep (owner decision 2026-12-12, D35): `release.yml` publishes to compnew2006/gowa-unified (not upstream), `AppVersion` is v0.0.1, `release-sdks` disabled/skipped — then tag v0.0.1 and verify the release has all 8 artifacts — verify: prep PR merged; `gh release view v0.0.1` shows the release in compnew2006/gowa-unified with 8 files; no tag existed before.
- [ ] PR21 — Misc Statuses & Channels unavailable state (Instinct
  local test 2026-12-12, D33): the Statuses + Channels tabs render
  «غير متاح في الإصدار ده» instead of the English `super-admin only`
  error and fire no request to the unimplemented routes; the Calls tab
  still works — verify: as a tenant admin the page shows the Arabic
  unavailable state, zero requests to `/api/misc/statuses` or
  `/api/devices/*/newsletters*`, and no 403 on opening the page.
- [ ] PR22 — English-only device/account names on creation (owner order
  2026-12-11): name must match `^[A-Za-z][A-Za-z0-9 _-]*$`; anything
  else → 400 naming the rule; existing non-English names
  grandfathered; server-side enforcement only, no UI rebuild — verify:
  Arabic/other-script/symbol/empty/leading-digit names are rejected
  with 400; valid English names create fine; an existing Arabic-named
  device still works untouched.
- [ ] PR23 — real per-tenant storage limit (owner order 2026-12-11):
  separate `disk_quota_bytes` caps downloaded media per tenant;
  over-quota downloads are skipped at download time; usage is
  computed from a per-tenant media inventory reconciled against disk
  (no manual counter); existing tenants never instantly flagged —
  verify: an over-quota tenant's new download is skipped while
  another tenant's download proceeds; deleting a file lowers the
  tenant's usage after reconciliation; a tenant with no quota set
  (0 = unlimited) is unaffected.
- [ ] PR24 — super-admin first-run landing (owner bug report 2026-12-11):
  after Setup/login the super-admin lands on the platform admin area
  (tenants/plans), never on a tenant screen whose numbers 403 for it;
  R20 stands — verify: the super-admin still gets 403 on
  `/api/analytics/overview` and `/api/analytics/agents` (existing
  test kept); the Setup response marks the user platform-scoped
  (`tenant_id` null); the `/api/admin` surface the landing needs is
  reachable by the super-admin session; the Lite redirect is covered
  by a Lite frontend test + the re-vendor check.
- [ ] PR25 — navigation labels + settings by task/permission (UI item
  4, P1): sidebar expandable with Arabic page names and a clear
  current item (name on hover/focus when collapsed; openable menu on
  mobile); canned replies and inbox policy OUT of "GOWA connection",
  arranged by task; one primary button per screen; settings page
  centred on desktop, one column on mobile — verify per the file's
  acceptance (verbatim in D26).
- [ ] PR26 — inbox empty states + mobile two screens (UI item 5, P1):
  distinct states (no linked account / no chats yet / no search
  results), each with its next step; loading vs error distinguished;
  status filters in one clear row; account name clear in list and
  header when more than one number is in the inbox — verify per the
  file's acceptance (verbatim in D27).
- [ ] PR27 — users table + roles screen (UI item 6, P2): name, role,
  status primary on mobile; named actions; delete confirmed with the
  user's name; system roles clearly read-only with "نسخ لدور مخصص"
  as the clear action; Arabic description prominent, permission keys
  secondary — verify per the file's acceptance (verbatim in D28).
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
  2026-12-11 ~22:35 EET; PR22, parent rulings R-N1–R-N5):** (R-N1) Rule:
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
  EET; PR23, parent rulings R-S1–R-S5).** The gap, verified in code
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
  wiring in GOWA-owned code, Lite layer owns the decision).
  **EXCEPTION (D30) — GRANTED by the owner 2026-12-11 ~23:13 EET:**
  the hook requires a call site in GOWA's media-download path, which
  is GOWA-owned code. The owner approved it; implement per R-S3
  (minimal call site, decision logic in Lite) + the mandatory
  end-to-end regression test. See D30 + D31 + plan Task 22. Consulted
  before bytes are written; when the tenant's computed usage +
  incoming size would exceed `disk_quota_bytes`, the download is
  skipped (the message text is still stored/delivered; the media is
  marked unavailable) and logged. Secondary = periodic enforcement: a
  periodic job re-measures per-tenant usage from the inventory and
  logs over-quota tenants (no automatic deletion of existing media).
  One tenant's overage never blocks another: the guard resolves the
  tenant from the device and checks only that tenant's usage/quota;
  the skip applies only to that tenant's devices.
  **REGRESSION TEST (owner order 2026-12-11 ~23:11 EET):** PR23 MUST
  include a regression test proving the download guard is consulted —
  an over-quota download through the REAL download path is skipped.
  The test must exercise the hooked call site end-to-end, not the
  Lite guard function in isolation: if upstream later moves the
  download to a new path that skips the hook, a guard-only unit test
  stays green while the quota is silently dead — this test goes RED,
  and that is what turns a silent bypass into a red CI. A guard-only
  unit test does NOT satisfy this requirement.
  (R-S4) 0 = unlimited preserved (same convention as PR2: 0 =
  unlimited for max_devices, max_users, storage quota). The new field
  defaults to 0.
  (R-S5) No existing tenant is instantly flagged: the new field
  defaults to 0 = unlimited, so no tenant is affected until the
  super-admin sets a quota; the media inventory starts empty at PR23
  and is populated only by downloads after PR23 — pre-existing files
  are grandfathered/uncounted (attribution from disk is impossible
  per PR14's ruling, so backfill-by-scan is not attempted). When a
  quota is first set for a tenant, enforcement applies to new
  downloads only; existing usage is not retroactively counted.
- **D23 — Super-admin first-run landing (owner bug report 2026-12-11
  ~22:47 EET, found in local testing on main @915de0f; PR24, parent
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
  (R-L4) Regression tests (Go side, PR24): (i) keep the existing R20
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
  (R-L6) Instinct screenshot answer (verified from his WhatsApp reply
  2026-12-11 23:01:34 EET, msg 03FED521F02860F1E3): after super-admin
  creation the Setup success message AND the dashboard-numbers load
  error appear on the SAME screen. Acceptance: the landing must not
  show both at once — the platform admin is routed to the admin area
  and the success message is never shown together with a tenant
  dashboard-numbers load error (which 403s by R20 design). The Lite
  frontend test for the redirect must cover this: Setup success →
  admin area, with no tenant dashboard request/error on that screen.
  UI item 1(b) behaviour (owner file, verbatim — authoritative): «من
  غير المتغير، إنشاء المسؤول العام نجح لكن الواجهة بعته للوحة العميل
  اللي رجعت `403`. بعد الإعداد أو الدخول، افتح للمسؤول العام صفحة
  إدارة المنصة (العملاء والباقات)، ولمسؤول العميل لوحة عميله. لو شاشة
  إدارة المنصة مش موجودة في الفرع، اعمل صفحة بداية بسيطة توصل
  للوظائف المتاحة أو توضّح إيه لسه مش متاح، بدل رابط مكسور. استخدم
  «مسؤول المنصة» و«مسؤول العميل» بدل تسمية واحدة مبهمة.» (Item 1
  acceptance is recorded under D25 and applies to this PR too.)
- **D26 — Navigation labels + settings by task/permission (UI item
  4, P1; PR25).** Owner file, verbatim — authoritative: «الشريط
  الجانبي في الصور أيقونات فقط. في العرض الواسع خلّيه قابل للتوسيع
  وفيه اسم كل صفحة بالعربي والعنصر الحالي واضح. لو اتطوى، اظهر الاسم
  عند المرور والتركيز. على الموبايل استخدم قائمة قابلة للفتح بدل ضغط
  الأعمدة.» «ما تحطّش الردود الجاهزة وسياسة الصندوق جوه «اتصال
  gowa». رتّبها حسب المهمة: «اتصالات الخوادم»، «الردود الجاهزة»،
  «ساعات العمل والرد التلقائي»، «الصندوق» لو متاح، و«الفريق
  والصلاحيات». استخدم عنوان قسم واضح وزرًا رئيسيًا واحدًا لكل شاشة.
  وسّط مساحة صفحة الإعدادات على الديسكتوب بدل الفراغ الكبير ناحية
  الشمال، واستخدم عمودًا واحدًا على الموبايل.» Acceptance, verbatim:
  «مسؤول العميل يلاقي إضافة حساب وإضافة رد جاهز من مسارات واضحة من
  غير تجربة الأيقونات. زر الرجوع والتحديث يحافظوا على القسم المفتوح.
  التنقل قابل للاستخدام بالتاتش والكيبورد وله مؤشر تركيز واضح.»
  Ponytail-full; one PR, gates green, CI green, merge when green.
  No live deploy. Baseline rule (D29): verify the item on the target
  branch before modifying.
  Provenance (Instinct screenshot answers, 2026-12-11 23:01:34 EET,
  msg 03FED521F02860F1E3): the mobile two-screens suggestion in this
  item is a PROPOSED improvement, NOT a mobile-tested defect — keep
  it in PR26 as planned; do not treat it as a confirmed bug.
- **D27 — Inbox empty states + mobile two screens (UI item 5, P1;
  PR26).** Owner file, verbatim — authoritative: «في الصورة بيقول
  «لا توجد محادثات مطابقة للبحث الحالي» رغم إن البحث فاضي، وفي اللوح
  التاني «اختر محادثة» مع عدم وجود محادثات. اعمل حالات مختلفة:
  «مفيش حساب مرتبط» مع «ربط واتساب» للمخوّل، «مفيش محادثات لسه» مع
  توضيح الخطوة التالية، و«مفيش نتائج للبحث أو الفلاتر» مع «مسح البحث
  والفلاتر». فرّق كمان بين التحميل والخطأ. عند عدم وجود محادثات، خلي
  اللوح التاني هادي ومفيهوش تعليمات بتتعارض مع حالة القائمة.» «اجمع
  فلاتر الحالة (الكل، لي، المفتوحة، الانتظار، المغلقة) في صف واحد
  واضح. ميّز فلاتر العرض زي «غير مقروءة» و«وسائط فقط» بتسمية منفصلة.
  على الموبايل اعرض القائمة أولًا ثم المحادثة في شاشة كاملة، وزر
  الرجوع يرجّع الفلاتر ومكان القائمة.» Acceptance, verbatim: «اختبر
  الحالات السابقة ببيانات اختبار متحكم فيها. تغيير البحث يغير النص
  المناسب، وزر المسح يمسح الفلاتر والبحث معًا. لما يكون فيه أكتر من
  رقم في الصندوق، يظهر اسم الحساب بوضوح في القائمة ورأس المحادثة،
  ومفيش التباس بين محادثتين للجهة نفسها على رقمين مختلفين. أزرار شريط
  الصندوق ليها أسماء واضحة وقابلة للقراءة بالتقنيات المساعدة.»
  Ponytail-full; one PR, gates green, CI green, merge when green.
  No live deploy. Baseline rule (D29): verify the item on the target
  branch before modifying.
- **D28 — Users table + roles screen (UI item 6, P2; PR27).** Owner
  file, verbatim — authoritative: «جدول المستخدمين في الصورة واسع،
  وإجراءات الحساب أيقونات غير مكتوب عليها. اعرض الاسم والدور والحالة
  أساسيين على الموبايل، وسيب التفاصيل الإضافية في عرض المستخدم. سمِّ
  الإجراءات («تعديل المستخدم»، «حسابات واتساب المسموحة»، «حذف
  المستخدم») بدل الاعتماد على الأيقونة. أكّد الحذف باسم المستخدم،
  واعرض صلاحيات الحساب الحالي زي ما هي من غير إجراءات غير متاحة.»
  «شاشة الأدوار بتعرض الأدوار النظامية للقراءة فقط بالفعل؛ خَلّي
  الفرق أبين باستخدام «دور نظامي • للقراءة فقط»، وخلي «نسخ لدور
  مخصص» الإجراء الواضح. خَلّي الوصف العربي بارز، ومفاتيح زي
  `chats:read` تفاصيل ثانوية. احتفظ بتجميع الصلاحيات والبحث، واعرض
  حالة واضحة للتغييرات اللي لسه ما اتحفظتش.» Acceptance, verbatim:
  «فتح دور نظامي ما يوحيش إنه قابل للتعديل؛ نسخه ينتج دورًا مخصصًا
  بتعديلاته من غير تغيير الأصل. بحث الصلاحيات يعرض النتيجة الصحيحة،
  والرجوع مع تغييرات غير محفوظة ينبه المستخدم. اختبر تعديل مستخدم
  وإسناد حساب له ببيانات محلية، وراجع إن الإجراءات متاحة فقط للأدوار
  المخوّلة.» Ponytail-full; one PR, gates green, CI green, merge
  when green. No live deploy. Baseline rule (D29): verify the item on
  the target branch before modifying.
- **D29 — UI pin/rebuild mechanism + standing UI-work rules (owner
  instruction file 2026-12-11; verified in code 2026-12-11).** The
  pin lives in exactly TWO functional places, verified by grep on
  main: `scripts/rebuild-lite-ui.sh` (`PINNED_COMMIT`) and
  `.github/workflows/lite-ci.yml` (frontend job `ref:`) — both
  `0814ff83fec6672d53534e3bdee403d53b60cfa3` today; all other
  `0814ff8` mentions are comments/docs. The script builds from a
  LOCAL checkout (`$LITE_DIR`, default `~/workspace/Gowa-Lite`) and
  REFUSES unless that checkout's HEAD is exactly the pinned commit
  and its tracked tree is clean (unless `--force`, recorded in
  `REBUILD-OVERRIDES.md` — never use `--force` to bypass the pin for
  UI work; update the pin instead). CI checks out
  `compnew2006/Gowa-Lite` FROM GITHUB at the pinned ref into
  `lite-src` and runs `--check` against the vendored `dist/`. **So
  YES — a Lite source change MUST be pushed to GitHub Gowa-Lite for
  CI to fetch the new pin.** Per UI change the mechanism requires:
  (1) edit the Lite source in `~/workspace/Gowa-Lite` (available
  locally, HEAD `0814ff8`, remote `compnew2006/Gowa-Lite`); (2)
  commit there; (3) PUSH the Lite commit to GitHub (direct push to
  Lite main — the mechanism's requirement, since CI can only fetch
  what exists on GitHub; if the owner prefers Lite PRs instead, the
  pin update waits for the Lite PR to merge); (4) update BOTH the
  script's `PINNED_COMMIT`/`PINNED_SHORT` AND the workflow's `ref:`
  to the new hash; (5) run `scripts/rebuild-lite-ui.sh` (re-vendors
  `dist/` + verifies `LICENSE-GOWA-LITE`) so the gowa-unified PR
  carries the rebuilt output. The vendored `dist/` is NEVER
  hand-edited (file: «عدّل المصدر وحدّث الربط وأعد بناء الحزمة
  بمسار المشروع (`scripts/rebuild-lite-ui.sh`) بدل ترقيع الـJS
  المجمّع. لو المصدر مش متاح، حدّد المطلوب للوصول إليه بدل تعديل
  المخرجات يدويًا»). Standing rules for all UI PRs (file, verbatim
  in substance): keep the current look and dark identity; fix usage
  paths before any beautification; deliver P0 changes separately
  from beautification; baseline is `915de0f` — verify each item on
  the target branch before modifying (newer versions untested);
  testing per batch: Go tests (`go test -p 4 ./internal/lite/...
  ./cmd`) + UI tests for setup/login paths, both modes, inbox
  states, roles; test DB + fake numbers, never real messages;
  before/after screenshots at 390 and 1280px, Arabic RTL + English
  LTR, dark + light; no horizontal scroll; keyboard/focus checks
  (focus enters the dialog and returns to the button when closed);
  isolate display of numbers and account IDs so they do not get
  mixed in Arabic; in each batch report what was done, what was
  verified with tests/screenshots, and what is still untested;
  separate slot creation/display from actual pairing and
  send/receive/sync — the last three were not tested end-to-end.
- **D30 — Standing rule: NO touching the original GOWA project
  (owner restatement 2026-12-11 ~23:04 EET; governs PR16 onward +
  the Instinct review loop fixes; does NOT rewrite PR0–PR14
  history).** (1) All UI work happens in the Gowa-Lite SOURCE only —
  never the vendored dist JS, never GOWA's own UI. (2) All new Go
  code lives only in `src/internal/lite/*` as separate files
  (surgical injection). (3) If any PR needs to touch a GOWA-owned
  file (e.g. wiring in `src/cmd/rest.go`), do NOT do it silently —
  flag it in that PR's spec as an exception needing the owner's
  decision, and record it in the ledger.
  Scope: PR15 (in flight, fix round 1) is grandfathered — its
  `src/cmd/rest.go` wiring (+65, mount/hook/startup) was approved in
  the plan before this rule; it completes under its existing approved
  scope. PR0–PR14 merged history stands (`rest.go` mounts + the PR6
  `client_events.go` hook registry are existing wiring, not to be
  re-litigated). From PR16 on, no NEW GOWA-owned wiring is added
  without a flagged exception.
  Known exception already flagged — now GRANTED (owner 2026-12-11
  ~23:13 EET): PR23 (storage, D22 R-S3) — the download-time guard
  hook requires a call site in GOWA's media-download path
  (GOWA-owned code). The owner approved it; implement per R-S3 with
  the mandatory end-to-end regression test (D22 R-S3 + D31). Any
  OTHER new GOWA-owned touch still needs its own flagged exception +
  the owner's decision.
  Enforcement: every implementer/reviewer brief from PR16 on carries
  this rule; the reviewer flags any GOWA-owned touch that is not a
  recorded exception; the coordinator records each exception in the
  spec + ledger before the PR starts.
- **D31 — Standing workflow: merge upstream regularly
  (owner-confirmed 2026-12-11 ~23:11 EET).** Merge upstream
  (`aldinokemal/go-whatsapp-web-multidevice`) into gowa-unified
  REGULARLY — check weekly AND on each upstream release; merge
  `upstream/main`, resolve any conflicts (the parent/coordinator owns
  conflict resolution), CI must stay green after each merge; never
  let upstream drift far.
  Owner's question, answered and recorded: does merging + resolving
  conflicts solve the hook-breaking problem? YES for conflicts and
  build breaks (loud, visible, fixable) — but NOT by itself for a
  silent bypass (upstream moving the download to a new path that
  skips the hook: merge clean, CI green, quota silently dead).
  Therefore PR23 MUST include the regression test in D22 R-S3 — the
  test is what turns a silent bypass into a red CI.
- **D32 — Groups unread badge: prune `cached_messages` of removed
  devices (owner decision 2026-12-12 00:24 EET, chose «أصلح الشارة —
  نظّف الرسايل القديمة»; PR18, parent rulings R-B1–R-B6).** The defect:
  the "1" beside «المجموعات» in nav is not a group count — [مرجح] an
  unread badge fed by stale `cached_messages` rows for devices that
  were removed, with no device-existence check. Verified in the PR16
  review [مؤكد for the chain]: `GroupsUnread`
  (`service/groups.go:1164-1188`) ← `ListCachedGroupChatRefs`
  (`store/events.go:225-244`, reads `cached_messages` with tenant +
  pairs filter only, no device-existence check) ← nav badge (Lite
  `app-shell.tsx:83,222,374`); `groups_count` is provably 0 with zero
  devices (PR11 smoke).
  (R-B1) Where `cached_messages` lives [مؤكد]: the Lite DB
  (`gowa-lite.db`), created by migration 004 (`004_inbox_read`, PR5)
  — NOT in GOWA's `whatsapp.db`. Writes go through Lite's
  `EventIngest` (`UpsertCachedMessages`, `service/events.go:223`) via
  the Lite store. Zero GOWA-owned files reference `cached_messages`
  (verified by grep). **No D30 exception needed** — the fix is
  Lite-side only (`src/internal/lite/*`); if the implementer finds a
  GOWA-owned touch is needed after all, it stops and flags it as an
  exception — never silent.
  (R-B2) The fix (the owner's choice): DELETE the stale rows — prune
  `cached_messages` rows whose `(tenant_id, connection_id, device_id)`
  no longer corresponds to an existing device for that tenant. The
  badge then shows the correct count because its source rows are
  gone. A read-time filter alone does NOT satisfy the owner's choice
  (he chose cleaning); the implementer may add a read-time guard as
  defense-in-depth only if it is one line in shared code — never as
  a substitute for the cleanup.
  (R-B3) What counts as "device exists": the implementer verifies from
  code (candidates: the `tenant_devices` mapping table from PR2 + the
  live embedded device registry) and records the source with
  citations. Deletion ONLY for rows with no live device for that
  tenant; rows for existing devices are never touched; deletion is
  scoped by `tenant_id` (never another tenant's rows); log the pruned
  count per run (dedup-job precedent).
  (R-B4) Trigger: the implementer picks the minimal trigger — prune
  when a device is removed (hook into the device-delete path) and/or
  a periodic cleanup reusing an existing `jobs/` tick pattern
  (dedup/backup precedent). Record the choice + why. No new table
  expected.
  (R-B5) Acceptance: after cleanup the badge reflects the correct
  count (stale rows gone, badge = unread from live devices only); no
  messages for existing devices are deleted; regression test proves
  it (seed stale rows + live rows → run cleanup → stale gone, live
  kept, badge count correct). Cross-tenant test: tenant B's rows
  untouched by tenant A's cleanup.
  (R-B6) Ponytail-full; one PR; gates green; CI green; merge when
  green. No live deploy. Migration: none expected — verify; if one is
  needed, take the next number and record why.
  (R-B7) Repeat delete is NOT a defect (coordinator adjudication
  2026-12-12 ~02:30 EET, on Instinct's PR18 evaluation of merged
  `8fcd94b`, WhatsApp B811804C9D45240F48): deleting the same device a
  second time returns 404 `NOT_FOUND` — expected, not a failure.
  Mechanism [مؤكد]: after the first delete `UnmapDevice` +
  `DeleteConnectionDevice` remove the mapping, so the second call
  resolves nothing (`resolveEmbedded` → `store.ErrNotFound`;
  `resolveRemote` → not found) and `writeError` maps it to 404
  (`handler/tenancy.go:42-45`); the prune hook sits after successful
  resolution in all three `DeleteDevice` paths
  (`service/devices.go:1125,1138,1162`), so it never runs on the
  second call — but there is nothing left to clean: the first delete
  already ran the tenant-wide prune. Convention [مؤكد]: the project's
  other deletes behave the same — `CannedService.Delete`
  (`service/canned.go:167-169`), `RoleService.DeleteRole`
  (`service/rbac.go:399-401`) and `UserService.DeleteUser`
  (`service/users.go:245-...`) all return `store.ErrNotFound` (→404)
  for an already-deleted row; making `DeleteDevice` alone return
  success would make it the inconsistent one, and changing all
  deletes is a project-wide decision, not a D32 fix. D32 never
  required idempotent delete (the "idempotent" in the PR18
  implementer report is the prune, not `DeleteDevice`). Corrected
  acceptance wording: the FIRST delete succeeds without error and
  cleans the cache; a repeat delete of the same (already-deleted)
  device returns 404 `NOT_FOUND` — expected. No fix PR; no
  renumbering. Queue unchanged: PR19 (D34) in flight, then PR20
  (D35 release prep).
- **D33 — Misc Statuses & Channels section shows English
  `super-admin only` to the tenant admin (Instinct local test
  2026-12-12 00:55 EET; PR21, parent rulings R-M1–R-M5).** The defect:
  the «الحالات والقنوات» section shows the backend's English
  permission message to the tenant admin, and the statuses download
  path is not implemented in this version. Verified in code + live
  smoke [مؤكد]: `GET /api/misc/statuses` and
  `GET /api/devices/:deviceId/newsletters*` have NO Go implementation
  — no misc handler/service exists (`src/internal/lite/handler/` and
  `src/internal/lite/service/` contain no misc file) and the plan never
  assigned the misc routes to any PR (the only misc bits implemented
  are call auto-reject settings, PR15,
  `handler/settings.go:123,135`). The UI calls them anyway:
  `listMiscStatuses` (Lite `src/api/requests/statuses.ts:4-6` →
  `GET /misc/statuses`) and the newsletters calls (Lite
  `src/api/requests/misc.ts:31-141`); the misc page (Lite
  `src/pages/misc.tsx`) gates its tabs client-side on
  `misc:status.read` / `misc:channels.manage`, which the tenant admin
  role HAS — so the tabs show, the queries fire, and each fails. The
  UI displays the backend message verbatim
  (`toast.error(toApiError(err).message)`, `misc.tsx:162,183`, and
  inline at `:356-358`).
  The 403's mechanism [مؤكد behavior; Fiber routing explanation
  مرجح]: `RequireSuperAdmin` (`service/auth.go:424-438`) is the ONLY
  place returning `{"code":"FORBIDDEN","message":"super-admin only"}`.
  It is registered last inside `registerLiteAPI`
  (`src/cmd/rest.go:579`, `api.Group("", auth.RequireAuth,
  auth.RequireSuperAdmin)`) — after all tenant routes. Registered
  tenant routes answer first; ANY unregistered `/api/*` path falls
  through to it — proven live: tenant admin
  `GET /api/__missing__` → 403 with the same message; super-admin on
  the same path → 400 `DEVICE_ID_REQUIRED` (falls to
  DeviceMiddleware); no-auth → 401. So every unimplemented misc route
  403s for tenant users with a message that reads as a permission
  problem.
  (R-M1) The fix (UI-file rule item 3 + Instinct's suggestion): in
  the Lite UI, the Statuses + Channels tabs must NOT fire requests to
  unimplemented routes and must NOT show the backend's English
  permission message. Show «غير متاح في الإصدار ده» for those tabs
  (the tenant admin's role grants the permissions, so they have reason
  to know the feature exists — the rule's "hide" branch does not
  apply; the "unavailable" branch does). Keep the Calls tab working
  (call auto-reject IS implemented). The implementer verifies the exact
  tab components + query gates from `misc.tsx` before changing.
  (R-M2) Do NOT expand permissions to hide the error (UI-file rule,
  verbatim). Do NOT implement the misc backend in this PR — that is a
  separate future PR (note: GOWA already exposes newsletter routes,
  `rest.InitRestNewsletter`, `src/cmd/rest.go:189` — a future backend
  PR can delegate to them; the statuses list would need its own
  design). This PR changes no API behavior.
  (R-M3) Known follow-up, NOT this PR: ANY unregistered `/api/*`
  path 403s "super-admin only" for tenant users (misleading — it reads
  as a permission denial for a route that does not exist). Fixing the
  fall-through would touch `src/cmd/rest.go` (GOWA-owned) — needs its
  own flagged D30 exception + owner decision. Recorded here so the next
  unimplemented-section report doesn't re-litigate it.
  (R-M4) Acceptance: as a tenant admin, the misc page shows Statuses
  + Channels as «غير متاح في الإصدار ده» (Arabic, understandable) and
  fires NO request to `/api/misc/statuses` or
  `/api/devices/*/newsletters*`; the Calls tab still loads and works;
  no request returns 403 just for opening the page; server
  access-denial stays (super-admin-only routes still 403). Regression
  test: Lite UI test (tabs render the unavailable state; queries not
  fired) + Go smoke (the unimplemented routes still 403/400/401 as
  before — behavior unchanged).
  (R-M5) Ponytail-full; one PR; gates green; CI green; merge when
  green. No live deploy. Migration: none (UI-only change). No
  GOWA-owned file touched (Lite source + re-vendor only, PR16/PR17
  mechanism); if the implementer finds a Go change is needed, it stops
  and flags it.
- **D34 — Setup form has no passcode field when ADMIN_PASSCODE is set
  (Instinct PR17 evaluation, case 1 FAILED 2026-12-12 01:08 EET on
  merged 1cf16dc; PR19, parent rulings R-SP1–R-SP5).** The defect:
  empty DB + ADMIN_PASSCODE set → the Setup screen shows with NO field
  for the setup passcode, and saving returns 403 INVALID_PASSCODE — so
  first-admin setup is impossible from the browser in exactly the
  configuration the owner uses. The other 5 of Instinct's 6 cases
  passed (setup offered without a passcode, login with an existing
  super-admin, role routing correct). Verified in code [مؤكد]: the
  server REQUIRES the passcode — `Setup`
  (`service/auth.go:173-189`): env set → the request passcode must
  equal it, else `ErrInvalidPasscode` → handler 403
  `{"code":"INVALID_PASSCODE","message":"invalid admin passcode"}`
  (`handler/auth.go:82-85`); `/auth/setup` already accepts a
  `passcode` field (`handler/auth.go:176-185`). The UI CANNOT supply
  it — Lite @758002f `src/pages/setup.tsx` has fields for display
  name / username / password / confirm + optional GOWA connection and
  NO passcode field; `submitInitialSetup` (`src/api/requests/auth.ts:
  13-25`) sends no `passcode`; the `AuthStatus` contract
  (`src/api/contracts/auth.ts:78-89`) and `/auth/status` carry no
  passcode-required signal (`initialized` / `setup_available` only);
  `App.tsx` `needs_setup` boot state carries no flag; `SetupPage`
  takes no props. Error path: a wrong/missing passcode →
  `toApiError(err).message` rendered verbatim → English "invalid admin
  passcode" on the setup page; no i18n key for it exists in Lite src/.
  (R-SP1) The fix: show a «رمز الإعداد» field on the Setup page WHEN
  required — required exactly when Setup would demand it: no active
  super-admin AND ADMIN_PASSCODE is set. Go: `AuthStatus` gains a
  third signal `passcode_required` (mirrors Setup's own gate exactly);
  `/auth/status` returns it. NO change to server verification — the
  `Setup` logic itself is untouched.
  (R-SP2) Lite: the `AuthStatus` contract gains `passcode_required`;
  `App.tsx` carries it through the `needs_setup` boot state into
  `<SetupPage passcodeRequired={...} />`; the form shows the field
  (password type, required) only when true; `submitInitialSetup`
  payload gains optional `passcode`, sent when the field is shown.
  When ADMIN_PASSCODE is unset the field stays hidden and setup works
  as before. (Note: when the env var is unset, `Setup` ignores any
  supplied passcode — the unset branch only checks the user count — so
  sending it would be harmless; the conditional display is a UX rule
  (parent order), not a security one.)
  (R-SP3) A wrong passcode is rejected with a CLEAR ARABIC message:
  map `INVALID_PASSCODE` to a new i18n key in BOTH ar + en (kept
  aligned per Lite AGENTS.md); do NOT show the backend's English
  message verbatim. The API message itself stays English.
  (R-SP4) Acceptance: (i) empty DB + ADMIN_PASSCODE set → the Setup
  screen shows the «رمز الإعداد» field; submit with the correct
  passcode → the first super-admin is created and a session starts;
  (ii) a wrong passcode → rejected with a clear Arabic message and NO
  admin created; (iii) ADMIN_PASSCODE unset + virgin DB → no field,
  setup works as before (regression); (iv) server verification
  unchanged — Setup still 403s a wrong/missing passcode (test-pinned
  at the Go level). Regression tests: Go — `AuthStatus`
  `passcode_required` true/false rows; Lite — jsdom test, field
  shown/hidden per flag, payload includes `passcode` when shown.
  Screenshots (D29): the setup page with + without the field, 390 +
  1280px, AR RTL + EN LTR, dark + light — pixels change, so
  screenshots are REQUIRED here (not waivable like the no-pixel
  PR16/PR17 cases).
  (R-SP5) Ponytail-full; one PR; gates green; CI green; merge when
  green. No live deploy. Migration: none expected — verify; if one is
  needed, take the next number and record why. No GOWA-owned file
  touched (Lite source + re-vendor + Lite-side Go in
  `src/internal/lite/*`); if the implementer finds a GOWA-owned touch
  is needed, it stops and flags it.
- **D35 — GitHub release v0.0.1 (Mac + Windows + Linux), DEFERRED until
  PR18 + PR19 merge (owner decision 2026-12-12 02:15 EET; PR20,
  parent rulings R-R1–R-R5).** The release is deferred, NOT cancelled:
  PR18 is merged; PR19 is in flight; the release-prep PR runs after
  PR19 merges, then tag v0.0.1. Verified in code [مؤكد] before the
  decision — do NOT tag now: `.github/workflows/release.yml` builds
  all 8 required targets (darwin amd64+arm64, windows amd64+386,
  linux amd64/arm64/armv7/386) BUT both GoReleaser configs publish to
  `release.github.owner: "aldinokemal"`, `name:
  "go-whatsapp-web-multidevice"` (lines 146, 220) — the upstream repo,
  not `compnew2006/gowa-unified` — so tagging now would build and
  then fail at publish. `AppVersion` is still upstream's `v9.12.0`
  (`src/config/settings.go:10`). No tags and no releases exist on
  origin (`git ls-remote --tags` empty, `gh release list` empty).
  The `release-sdks` job (after both builds) calls upstream's
  `.github/workflows/release-sdks.yml` with secret
  `SDK_RELEASE_APP_PRIVATE_KEY`, which we do NOT have (`gh secret
  list` is empty).
  (R-R1) Prep PR (small, one PR): (a) fix the publish target in
  `release.yml` in BOTH GoReleaser configs → owner `compnew2006`,
  name `gowa-unified`; (b) update `AppVersion` → `v0.0.1`; (c)
  disable/skip the `release-sdks` job (upstream-only; do NOT invent a
  replacement SDK flow — e.g. `if: false`, prefer keeping the job
  text so upstream merges stay easy; record the choice).
  (R-R2) D30 EXCEPTION — flagged here, authorized by the owner's
  02:15 EET release decision: the prep PR touches TWO upstream-owned
  files — `.github/workflows/release.yml` (upstream CI config) and
  `src/config/settings.go` (`AppVersion` constant). This is repo-level
  release configuration for OUR repo, not GOWA runtime behavior; no
  runtime code changes. Any OTHER GOWA-owned touch still needs its
  own flagged exception + owner decision.
  (R-R3) After the prep PR merges (coordinator step, NOT part of the
  PR): tag `v0.0.1` on main, push the tag, verify the GitHub release
  exists with all 8 artifacts (`whatsapp_v0.0.1_*` zips + checksums).
  If publish fails, fix forward on main (small fix PR) — do NOT
  re-tag the same version.
  (R-R4) Acceptance: prep PR merged with gates green; `v0.0.1` tag
  pushed; `gh release view v0.0.1` shows the release in
  `compnew2006/gowa-unified` with 8 files; `AppVersion` reports
  v0.0.1. CI cannot verify the release workflow itself on a PR (it
  only runs on tags) — the tag push IS the verification.
  (R-R5) Ponytail-full; one PR; gates green; CI green; merge when
  green. No live deploy (the release artifacts are binaries, not a
  deployment). Migration: none.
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
  UI-only, it is a Lite change + re-vendor (same mechanism as PR1).
  (R-E3) Groups "1" is an open investigation item in this PR, not an
  assumption: with zero devices the PR11 smoke boot showed
  `groups_count: 0`, so the owner's Groups count of 1 needs an
  explanation from code — expected (e.g. the screen counts the
  embedded connection/device itself) or a symptom of the same
  connection-model gap. Record the answer with citations; if it is a
  symptom, fix it in this PR.
  Resolution (owner decision 2026-12-12 00:24 EET): the answer is the
  stale-cache badge ([مرجح], verified in the PR16 review) — a
  different gap, NOT a symptom of the D1 connection-model gap. The
  owner chose «أصلح الشارة — نظّف الرسايل القديمة»; the fix is a
  separate PR — see D32 (PR18).
  (R-E4) Tenancy unchanged: creation stays tenant-scoped
  (`tenantForWrite` + `CheckDeviceQuota`); the embedded slot maps to
  the owning tenant (`MapDevice`); cross-tenant visibility stays 404.
  Ponytail-full: smallest change; reviewer flags unnecessary code.
  One PR, gates green, CI green, merge when green. No live deploy.
  UI item 2 acceptance (owner file, verbatim — authoritative): «من
  الواجهة وعلى خادم مدمج بلا اتصال خارجي، أنشئ حساب اختبار وظهر
  فورًا وبعد التحديث «غير مرتبط» واتحسب ضمن الحسابات المسجّلة. في
  الوضع الخارجي، لا تختار اتصالًا بالنيابة عن المستخدم لو فيه أكتر من
  واحد، وما تخليش النافذة تقف على قائمة فاضية بلا إجراء. عند بلوغ حد
  الباقة تظهر رسالة مفهومة بدل `QUOTA_EXCEEDED`، وتفضل مدخلات النموذج
  موجودة. اختبار الإنشاء والعدادات لا يتطلب QR أو رقمًا حقيقيًا.» Also
  verbatim from the file: in embedded mode the connection is «الخادم
  المدمج» automatic or the choice hidden if unneeded; in external
  mode with no qualified connection, offer «إعداد اتصال خارجي» to the
  authorized user or «اطلب من مسؤولك إعداد الاتصال»; clarify the
  difference between «إنشاء خانة» and «ربط رقم واتساب»; show the
  account after creation as «غير مرتبط» with a clear next step «ربط
  واتساب» when available; unify the data source for account selection
  and its update after creation; name counters clearly if they show
  different groups, e.g. «المسجّلة» and «المتصلة».
  (R-E5) Instinct screenshot answer (verified from his WhatsApp reply
  2026-12-11 23:01:34 EET, msg 03FED521F02860F1E3): the add-account
  screenshot shows the connection list EMPTY and the form stuck there.
  Acceptance: the embedded/local account must be creatable AND listed
  from the UI even with an empty connection list — the form must never
  strand on an empty list with no action (the owner file already says
  so verbatim above: «ما تخليش النافذة تقف على قائمة فاضية بلا
  إجراء» — this is the observed instance of it). The Lite frontend
  test must cover the empty-connection-list case: embedded mode offers
  the local-account creation path and the created slot appears.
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
  UI item 1 acceptance (owner file, verbatim — authoritative, shared
  by D25 + D23): «قاعدة فاضية مع المتغير ومن غيره، ثم قاعدة مهيأة:
  المسار الصحيح في الحالات الثلاث. تسجيل الدخول والتحديث وفتح الرابط
  المباشر يودّوا كل دور للمكان المناسب أو يعرضوا منعًا مفهومًا. الصفحة
  الافتراضية ما تطلبش بيانات دور آخر، وصلاحيات السيرفر تفضل زي ما
  هي.» Item 1(a) behaviour, verbatim: «على قاعدة فاضية مع
  `ADMIN_PASSCODE` ظهرت شاشة الدخول بدل إعداد أول مسؤول. خَلّي
  السيرفر يحدد هل التهيئة اكتملت، مش مجرد وجود متغير إعداد. اظهر
  خطوات الإعداد فقط لو التهيئة لازمة، مع الإبقاء على ضوابط التهيئة
  المطلوبة. لو إعداد التشغيل ناقص، وضّح المطلوب بدل شاشة دخول مالهاش
  حساب.»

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
