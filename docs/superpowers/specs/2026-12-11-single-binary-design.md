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

## 3. Out of scope (what we will NOT do)

- The Lite **Node backend is not ported** — its features are reimplemented
  in Go. No Lite server code moves over.
- Admin-assign cross-device (unmerged Lite worktree
  `fix/admin-assign-cross-device`) is out of scope.
- No change to GOWA's REST / MCP / webhook / scheduling contracts; the
  gowa-ui dashboard is not removed (it moves to `/gowa`).
- No multi-tenancy inside one process (silo model: one binary per tenant).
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

## 5. Tasks (checklist)

- [ ] PR0 — repo layout + CI gates (lite package skeleton, embed stub,
  CI runs Go + frontend checks) — verify: `go build` + `go test ./...`
  green on an empty skeleton.
- [ ] PR1 — embed Lite frontend + serve at `/` (vendored `dist/` from
  Lite@0814ff8, rebuild script, gowa-ui moved to `/gowa`) — verify: binary
  boots, `/` returns the Lite `index.html`, `/gowa` returns gowa-ui,
  `/health` OK.
- [ ] PR2 — auth (admin login/sessions, passcode bootstrap, session
  store in `gowa-lite.db`) — verify: login/logout/me/status flow works
  against the Go backend; passcode works only with no admin; production
  boot refuses `ADMIN_PASSCODE` with an active admin.
- [ ] PR3 — devices/accounts + gateway connections (embedded device
  manager as default connection, remote-GOWA HTTP client for extra
  connections) — verify: device list/pair/status/QR flows work in the UI.
- [ ] PR4 — unified inbox (read): chats, messages, media, thumbnail,
  search, lists — verify: seeded device data renders in the UI with
  correct device scope.
- [ ] PR5 — send/receive + webhooks + live WebSocket (Lite WS protocol:
  ticket auth, batch frames, catch-up) — verify: send text/media from the
  UI delivers; inbound messages arrive live without refresh.
- [ ] PR6 — schedules (create/list/pause/resume/cancel, durable worker) —
  verify: a scheduled send fires at its time and survives a restart.
- [ ] PR7 — canned responses (CRUD) — verify: full CRUD from the UI.
- [ ] PR8 — roles/permissions (users, roles, permission checks on every
  route) — verify: a plain agent gets 403 on admin-only routes.
- [ ] PR9 — analytics — verify: UI analytics match the Go-computed
  figures on seeded data.
- [ ] PR10 — groups (list/create/manage/participants/requests) — verify:
  group flows work in the UI against a paired device.
- [ ] PR11 — notes / ratings / chat lifecycle (close/reopen/release,
  archive) — verify: lifecycle transitions work and access revokes on
  close/release as Lite specified.
- [ ] PR12 — business hours — verify: CRUD + enforcement matches Lite
  semantics.
- [ ] PR13 — dedup job (SHA-256 sweep, hardlink, same semantics as Lite)
  — verify: duplicate media links to one copy, last copy never deleted,
  dry-run reports without linking.
- [ ] PR14 — backups + settings (6h scheduled backup of `gowa-lite.db`,
  settings API) — verify: backup file appears on schedule and restores.
- [ ] Final — whole-branch verify + converge + archive: full gates,
  upstream-merge dry run, smoke boot, spec archive.

## 6. Done when

All PRs merged with green gates; smoke boot passes (login page + API
health, no pairing); `git merge upstream/main` dry-run is clean; no GOWA
feature removed; no Lite UI feature broken against the Go backend; the
spec delta is archived.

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
- **D7 — Device scope:** storage uses
  `client.Store.ID.ToNonAD().String()`, never the user-facing alias
  (per `src/infrastructure/whatsapp/AGENTS.md` and
  `src/infrastructure/chatstorage/AGENTS.md`).
- **D8 — Gateways:** the embedded device manager is the default
  connection; extra (remote) GOWA connections are served by a Go HTTP
  client mirroring Lite's `gowa-client.ts` semantics (PR3; split PR3a/3b
  if it proves too big).
- **D9 — Dedup:** reimplemented in Go against GOWA's media directory
  (exact path verified in PR13); same semantics as Lite: exact SHA-256,
  hardlink, never delete the last copy, skip files modified < 60s,
  15-minute sweep, first run 5 min after boot, dry-run flag.
- **D10 — Backups:** scheduled backup of `gowa-lite.db` every 6h and
  before migrations, reimplemented in Go (PR14); GOWA's own backup
  behavior untouched.
- **D11 — No removals:** GOWA REST/MCP/webhooks/scheduling stay; every
  Lite UI feature stays functional. Any API contract that cannot be kept
  needs a recorded ruling in PROGRESS.md, not a silent drop.
- **D12 — Gates per PR:** `go build`, `go vet`, `go test ./...` (from
  `src/`), frontend `npm run build` + `tsc --noEmit`, smoke boot
  (binary starts, `/` + `/health` answer, no pairing).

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
  decided in PR4) — not a line-for-line port. [مرجح]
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
