# gowa-unified

GOWA + Gowa-Lite in a single Go binary: a multi-tenant WhatsApp gateway with an
Arabic-first unified-inbox web UI.

This repository combines two projects:

- **GOWA** ([aldinokemal/go-whatsapp-web-multidevice](https://github.com/aldinokemal/go-whatsapp-web-multidevice)),
  a WhatsApp REST API gateway built in Go on
  [whatsmeow](https://github.com/tulir/whatsmeow) (multi-device). It provides the
  WhatsApp engine, the REST API, webhooks, the MCP server, and the Chatwoot
  integration.
- **Gowa-Lite** ([compnew2006/Gowa-Lite](https://github.com/compnew2006/Gowa-Lite)),
  a unified-inbox web interface (React, Arabic RTL and English LTR). Only the UI is
  taken from it; all backend code is new Go code in this repository.

One process serves the Gowa-Lite dashboard at `/`, the Lite JSON API under `/api`,
a live WebSocket at `/ws`, the full GOWA REST API, the MCP endpoint at `/mcp`, and
the original GOWA dashboard at `/gowa`.

## Project status

As of 2026-12-12 (main @ `cee6f90`, Lite UI pin `b20154e`), the core queue
PR0-PR27 is complete and merged. The live ledger is [HANDOFF.md](./HANDOFF.md)
(Arabic) and the full history is [PROGRESS.md](./PROGRESS.md).

**Merged (PR0-PR27):** repository layout + CI gates, embedded Lite UI at `/`,
tenant/plan model + super-admin, authentication and sessions, devices and gateway
connections, unified inbox (read), send/receive + webhooks + live WebSocket,
message scheduling, canned responses, RBAC, analytics, groups, notes/ratings/chat
lifecycle, business hours, media dedup job, backups + settings, embedded-account
onboarding from the UI, AuthStatus setup gating, the Groups unread-badge prune
for removed devices, the Setup passcode field when `ADMIN_PASSCODE` is set,
the v0.0.1 release prep, the Statuses/Channels "not available in this
version" notice, English-only device/account names, the real per-tenant disk
quota for inbound media, the super-admin landing page, navigation labels and
settings by task, inbox empty states with mobile two-screen layout, and the
users table + roles screen. The external-audit fixes through L-33 (including
CI hardening, per-recipient WebSocket content filtering, and role-edit session
revocation) are merged on top.

**Final verification (2026-12-12):** code PASS (build/vet/test, smoke,
backup-restore drill, audit acceptance); documentation and the upstream merge
were FAIL — this documentation converge addresses the former.

**Next:** the upstream merge (D31; upstream is 5 commits ahead with a breaking
v10 change), Instinct retests of the latest fixes (PR27/L-31/L-33/L-18 caveats/
snippet redaction), then the release gate below.

**Release:** [v0.0.1](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.1)
is published on GitHub (8 platform artifacts plus checksum files). The next
release is gated: no new tag until final verification is fully closed
(including the upstream merge), the latest Instinct evaluation has no open
blockers, and the owner confirms production readiness. The unified
binary has not been deployed live (project rule: no live deploy without a
separate explicit owner decision). Verification so far is GitHub CI plus local QA with synthetic data.
Real WhatsApp protocol behavior (pairing, sync, send/receive) runs on the upstream
GOWA/whatsmeow engine; end-to-end pairing of a real number through the unified
Lite flow is part of the remaining final verification, not something earlier QA
already covered.

## Features

### Unified inbox (Lite layer, `src/internal/lite/`)

- Unified inbox across all linked WhatsApp accounts, with a per-account filter.
- Chat lifecycle: Pending / Mine / Closed / All tabs, assign, claim, close, reopen.
- Roles and permissions: super-admin, tenant admin, manager, agent, plus custom
  roles with a permission matrix and per-user restriction to specific accounts.
- Per-user read tracking, internal notes on chats, post-close customer rating
  (a 1-5 request on WhatsApp; first numeric reply within 48 hours is recorded).
- Scheduled messages, canned responses, business hours with delayed away reply.
- Groups management with a per-group unread badge.
- Analytics dashboard.
- Multi-tenant plans: `max_devices`, `max_users` (the tenant admin counts),
  `storage_quota_bytes` (media sent from Lite) and `disk_quota_bytes`
  (inbound downloaded media, enforced at download time); `0` means unlimited;
  device/user overflow is rejected with `409 QUOTA_EXCEEDED`, and an
  over-quota inbound download is skipped while the message itself is still
  delivered. Expired tenants are locked out with `TENANT_EXPIRED`
  and their data is kept. There is no billing: the super-admin assigns plans
  and expiry manually.
- Backups (automatic, see below) and settings.
- Per-tenant media dedup job (SHA-256).
- Arabic RTL and English LTR interface.
- Device pairing by QR code (pairing codes are available through the GOWA
  REST/MCP API, not the Lite UI). The embedded device manager is the
  default connection (display name "Embedded"); external GOWA gateways can also
  be connected.

### WhatsApp gateway (upstream GOWA)

- HTTP REST API for sending and receiving (see [docs/openapi.yaml](./docs/openapi.yaml)).
- Multi-account, multi-device via whatsmeow; SQLite or Postgres storage (`DB_URI`).
- Webhooks with HMAC signing, per-device and global URLs.
- MCP server at `/mcp` with optional OAuth 2.1.
- Chatwoot integration, scheduled sends, media storage.
- The original gowa-ui dashboard, moved from `/` to `/gowa`.

The embedded gateway tracks upstream GOWA v10 (see the
[v10 migration guide](./docs/migrasi-v10.md) and the upstream
[documentation](https://docs.gowaoss.dev/)). For direct GOWA API consumers
this changes behavior; the Lite dashboard and `/api` are unaffected except
where noted:

- Device lifecycle lives only under `/devices/:device_id/...`. The old
  `/app/login`, `/app/login-with-code`, `/app/logout`, `/app/reconnect`,
  `/app/status`, and `/app/devices` routes are removed (`/app` keeps
  `/app/info` and `/app/metrics`); passkey pairing moved to
  `/devices/:device_id/passkey`. If you pin the gowa-ui dashboard served at
  `/gowa`, use gowa-ui v1.14.0 or later.
- List endpoints return `{data, pagination: {limit, offset, total}}`.
  Chats, chat messages, schedules, and call logs return 25 items by
  default and reject `limit=0` or `limit>100`; lists v9 returned whole
  (groups, participants, contacts, blocklist, followed channels, devices,
  Chatwoot configs) still return every item unless `limit` is set.
  Malformed `limit`/`offset` values are rejected instead of ignored.
- Webhook `device_id` is now the device ID REST uses (`X-Device-Id`,
  `/devices/:device_id`); the account JID moved to `device_jid` and
  `session_id` is removed. Consumers that read `device_id` as a JID must
  switch to `device_jid` — nothing fails loudly. Every webhook carries a
  top-level `timestamp`. New `device.paired`, `device.connected`,
  `device.disconnected`, `call.accept`, `call.reject`, and
  `call.terminate` events reach webhooks whose event list is empty (all
  events), and `group.info` reports every group setting change in
  `changes`. Delivery is per-URL parallel with configurable retries
  (`WHATSAPP_WEBHOOK_MAX_ATTEMPTS`, `_RETRY_DELAY`, `_TIMEOUT`,
  `_HEADERS`); a device `webhook_url` may list several comma-separated
  `http(s)` URLs, its credentials are write-only, and `PATCH` preserves
  omitted fields. `WHATSAPP_WEBHOOK_INCLUDE_OUTGOING=true` also sends
  API-sent messages as `message` events with `source: "api"` (default
  off; leave it off on any gateway connected to Lite — Lite already
  records its own sends, so the echo would double-report them).
- `WHATSAPP_CHAT_STORAGE` is removed: chat storage is always on. The
  variable is no longer read; delete it from existing `.env` files.
- A remote gateway connected to Lite should run v10: group operations
  require it, and a v9 remote gateway's groups are unsupported.
  Devices, chats, and webhooks still decode both the v9 and v10
  shapes, so a v9 gateway connects and chats normally — only its
  groups do not work.
- MCP OAuth tokens carry explicit permissions (`whatsapp:read`,
  `whatsapp:send`, `whatsapp:manage`, `whatsapp:delete`,
  `whatsapp:session`) and an optional device allow-list, chosen on a
  consent page after sign-in. Pre-v10 grants are revoked, so OAuth
  clients authorize again. Basic Auth keeps full access.
- `GET /group/info` returns a snake_case summary (`participant_count`,
  `admin_count`, `is_locked`, ...) without the member roster; use
  `/group/participants` for members. `GET /user/info` device entries use
  lowercase keys.
- New in v10: per-device proxy (`PUT/GET /devices/:device_id/proxy`,
  `POST /devices/:device_id/proxy/check`, `proxy_url` on device create),
  Prometheus metrics at `GET /metrics` (Basic Auth), and idempotent
  sends via the `Idempotency-Key` header. An unavailable device returns
  `409 DEVICE_NOT_READY`, and a duplicate device ID returns `409`.

### Known limitations at this revision

- The Statuses and Channels tabs are not implemented in the Go backend; since
  PR21 they show a clear "not available in this version" notice.
- `APP_BASE_PATH` must stay empty in any deployment that includes the Lite UI
  (see Configuration below; L-21). This is a Lite-layer defect, not a design
  choice: the embedded UI is built for the absolute root, so any non-empty
  base path breaks Lite completely. The constraint lifts once the UI becomes
  base-path aware.
- `storage_quota_bytes` counts only media successfully sent from Lite and
  never decrements; inbound media is capped separately by
  `disk_quota_bytes` (PR23). A separate 20 MiB per-file cap applies to media
  sent from Lite (`MaxMediaUploadBytes`).

## Architecture

- One Go module (upstream module path
  `github.com/aldinokemal/go-whatsapp-web-multidevice`). All new code lives under
  `src/internal/lite/{store,service,handler,ws,jobs,ui}`. Upstream GOWA files are
  not modified (rule D30; the one approved exception is the small
  media-download quota hook implemented in PR23 for `disk_quota_bytes`).
- Routing: Gowa-Lite UI at `/`, original GOWA dashboard at `/gowa`, Lite API
  under `/api` (super-admin routes under `/api/admin`), Lite WebSocket at `/ws`,
  public health check at `/health`, GOWA REST API and `/mcp` unchanged.
- Two databases: GOWA's `whatsapp.db` (`DB_URI`, SQLite by default, Postgres
  supported) and the Lite `gowa-lite.db` (SQLite, default
  `storages/gowa-lite.db`, override with `LITE_DB_PATH`). Lite never writes to
  `whatsapp.db`.
- Tenancy: `tenant_id` on every Lite table, every query tenant-scoped, and
  cross-tenant access returns 404 (not 403).
- Authentication: session login; first-run bootstrap creates the super-admin,
  gated by `ADMIN_PASSCODE` when set. `GET /api/auth/status` reports
  `initialized` and `setup_available` separately. The super-admin is limited to
  `/api/admin`; tenant routes reject it by design (R20).
- The Lite UI is vendored into `src/internal/lite/ui/dist/` with `go:embed`,
  built from the Gowa-Lite commit pinned in `scripts/rebuild-lite-ui.sh`
  (currently `3226c39`). Edit the Gowa-Lite source and re-vendor with the script;
  never patch the built assets.
- `AppVersion` is `v0.0.1` (PR20). Release v0.0.1 is published on GitHub
  with binaries for macOS, Windows, and Linux.

## Requirements

- Go 1.26 or later (source builds).
- FFmpeg and libwebp tools (media processing). Debian/Ubuntu:
  `sudo apt install ffmpeg webp`.
- Node.js and npm only when rebuilding the vendored Lite UI from its source.
- Docker and Docker Compose for the container path.

## Quick start

From a release (Linux amd64 shown; pick your platform's
`whatsapp_0.0.1_<os>_<arch>.zip` from the
[v0.0.1 release](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.1)):

```bash
curl -LO https://github.com/compnew2006/gowa-unified/releases/download/v0.0.1/whatsapp_0.0.1_linux_amd64.zip
curl -LO https://github.com/compnew2006/gowa-unified/releases/download/v0.0.1/checksums.txt
sha256sum --check --ignore-missing checksums.txt
unzip whatsapp_0.0.1_linux_amd64.zip
./linux-amd64 rest
```

The binary inside each zip is named `<os>-<arch>` (`linux-amd64`,
`darwin-arm64`, `windows-amd64.exe`, ...). macOS artifacts are verified
against `checksums-macos.txt` instead of `checksums.txt`. Then open http://localhost:3000; the setup screen
creates the first super-admin.

From source:

```bash
git clone https://github.com/compnew2006/gowa-unified.git
cd gowa-unified/src
go build -o whatsapp .
./whatsapp rest
```

Then open http://localhost:3000. The setup screen creates the first super-admin.

With Docker:

```bash
git clone https://github.com/compnew2006/gowa-unified.git
cd gowa-unified
cp src/.env.example src/.env   # edit as needed
docker compose up -d --build
```

The image builds the same unified binary from `src/` (the vendored Lite UI is
compiled in) and persists `storages/` and `statics/` as volumes.

Notes:

- The server binds `0.0.0.0:3000` by default (`APP_PORT`, `APP_HOST`, or
  `--host`/`--port`). A non-loopback bind requires `APP_BASIC_AUTH`
  (`user:pass`, comma-separated) or `APP_ALLOW_UNAUTHENTICATED=true` behind an
  authenticating reverse proxy.
- Behind a reverse proxy, leave `APP_TRUSTED_PROXIES` empty (the safe
  default: no forwarded header is trusted) unless the proxy must pass
  the public host and client IP: then set only the proxy's own range
  (e.g. `172.16.0.0/12`). From a trusted range, `X-Forwarded-For`
  becomes the client IP (the login/setup identity) and
  `X-Forwarded-Host` becomes the request host the CSRF origin guards
  check, so the proxy MUST overwrite any client-supplied copies of
  both headers. Never `0.0.0.0/0` or `::/0` unless the proxy strips
  the client headers.
- Set `ADMIN_PASSCODE` to gate the first-run bootstrap with a passcode; the
  setup screen shows the «رمز الإعداد» field when a passcode is required.
- `./whatsapp --help` lists all flags.

## Configuration

Lite-specific environment variables (documented in
[src/.env.example](./src/.env.example), but read from the process
environment only — the `.env` file is loaded through Viper and does not
populate the process environment, so set these in the shell or the
container environment, e.g. Docker `env_file`):

| Variable | Default | Purpose |
| --- | --- | --- |
| `ADMIN_PASSCODE` | (empty) | Passcode required by first-run bootstrap when set. |
| `LITE_DB_PATH` | `storages/gowa-lite.db` | Path of the Lite SQLite database. |
| `LITE_DEDUP_DIR` | media storage dir | Directory the media dedup job scans. |
| `LITE_DEDUP_DRY_RUN` | `false` | `true` makes the dedup job report instead of change. |
| `GOWA_URL` / `GOWA_USERNAME` / `GOWA_PASSWORD` | (empty) | Default external GOWA gateway connection (the embedded connection needs none). |
| `GOWA_SETTINGS_SECRET` | (auto-generated key file) | Secret for encrypting stored gateway credentials. When set it is never copied into backups — restoring encrypted credentials needs the same secret. Changing it does not re-encrypt stored credentials: Lite still starts, but decrypting credentials stored under the old secret fails with an explicit error until the original secret is restored. |
| `BLOCK_PRIVATE_GOWA_URL` | `true` | Blocks private-network gateway URLs (loopback excepted); set `false` to allow. |
| `GOWA_URL_ALLOWLIST` | (empty) | Comma-separated literal IPs to admit as gateway URLs. |

**`APP_BASE_PATH` must stay empty** in any deployment that includes the Lite
UI (L-21): the embedded Lite UI is built for the absolute root (`/assets/*`,
`/api`, `/ws`), so a non-empty base path breaks Lite completely (every API
call 404s). This is a defect in the Lite layer, not a permanent design
decision; the constraint lifts once the UI becomes base-path aware.

Everything else uses the upstream GOWA variables in
[src/.env.example](./src/.env.example): `APP_PORT`, `APP_HOST`, `APP_DEBUG`,
`APP_BASIC_AUTH`, `APP_BASE_PATH` (must stay empty, see above),
`APP_TRUSTED_ORIGINS`,
`APP_TRUSTED_PROXIES`, `DB_URI`,
`WHATSAPP_WEBHOOK`, `WHATSAPP_WEBHOOK_SECRET`, `WHATSAPP_AUTO_DOWNLOAD_MEDIA`,
`MCP_ENABLED`, `CHATWOOT_*`, and the `APP_UI_*` dashboard settings (these now
control the dashboard at `/gowa`). The full documented list is in the
[upstream README](https://github.com/aldinokemal/go-whatsapp-web-multidevice#configuration).

## Data and backups

- GOWA data lives in `storages/` (`whatsapp.db`, chat storage, downloaded media);
  Lite data in `storages/gowa-lite.db`. Under Docker both are on the
  `./storages` volume.
- The Lite backup job (PR15) writes integrity-checked backups to
  `<db dir>/backups/` at boot, then every 6 hours, and before migrations, and
  prunes old files. SQLite runs in WAL mode; use the backup files, not a raw
  copy of a live database. The DB directory and `backups/` are mode 0700 and
  the DB, its `-wal`/`-shm` sidecars and backup files are 0600. The
  tightening applies to whatever directory holds the DB — by default the
  shared `storages/` (which also holds GOWA's `whatsapp.db`) — so do not
  point `LITE_DB_PATH` into a directory other users or services need to
  traverse (the home directory, filesystem root and shared temp dir are
  never tightened). On Windows these modes are not enforced (Go's chmod
  does not set ACLs); restrict the directory with NTFS ACLs instead.
- Stored gateway credentials are encrypted with `<db path>.key` (when
  `GOWA_SETTINGS_SECRET` is unset) or with `GOWA_SETTINGS_SECRET`. In
  key-file mode a backup carries a copy of the key beside it as
  `<backup>.bak.db.key` (pruned together with its database) when a key
  already existed or the snapshot holds encrypted credentials; a
  secret-free snapshot with no pre-existing key has no `.key` sibling.
  Backups taken with `GOWA_SETTINGS_SECRET` set carry no key — restoring
  encrypted credentials from one needs the same secret. To restore: stop
  the server, replace `gowa-lite.db` with the `.bak.db` file (delete any
  stale `-wal`/`-shm`), restore the sibling `.bak.db.key` as
  `gowa-lite.db.key` (0600) if one is present — or, for a backup holding
  encrypted credentials, set the original `GOWA_SETTINGS_SECRET` — then
  start.
  A missing key while encrypted credentials exist (or a corrupt key
  file) fails Lite initialization rather than generating a replacement
  key that would orphan the stored credentials: the host GOWA server
  stays up and logs `Lite API disabled: failed to initialize Lite
  store: ...`, but the Lite `/api` group is not mounted until the
  original key is restored and the server restarted. A wrong but
  well-formed key (or a changed `GOWA_SETTINGS_SECRET`) lets Lite
  start; decrypting the stored credentials then fails explicitly.

## Development and CI

Gates for every change (run from `src/`):

```bash
go build ./...
go vet ./...
go test ./...
```

When the UI changes, also rebuild from the Gowa-Lite source and verify the pin:

```bash
scripts/rebuild-lite-ui.sh --check
```

CI (`.github/workflows/lite-ci.yml`) runs on every pull request: a Go job
(build, vet, test with Go 1.26) and a frontend job that checks out Gowa-Lite at
the pinned commit, rebuilds the UI, and fails if `dist/` differs. One known
sandbox-only failure, `usecase/TestStickerGIFConversionFailureCleansUp`
(ffmpeg permissions), passes on GitHub; CI is the arbiter. The upstream
release workflow (`.github/workflows/release.yml`) runs on version tags and
published v0.0.1; the upstream Docker workflow is present but is not part of
the release.

Upstream sync policy: merge `upstream/main`
(`aldinokemal/go-whatsapp-web-multidevice`) weekly and on every upstream
release, keeping CI green.

Working documents:

- [HANDOFF.md](./HANDOFF.md): owner decisions and the live PR ledger (Arabic).
- [PROGRESS.md](./PROGRESS.md): full build ledger.
- [docs/superpowers/specs/2026-12-11-single-binary-design.md](./docs/superpowers/specs/2026-12-11-single-binary-design.md): the spec (decisions D1-D35).
- [docs/superpowers/plans/2026-12-11-single-binary.md](./docs/superpowers/plans/2026-12-11-single-binary.md): the per-PR plan.
- [docs/superpowers/specs/2026-12-11-ui-improvements.md](./docs/superpowers/specs/2026-12-11-ui-improvements.md): prioritized UI fixes (P0/P1/P2).
- [AGENTS.md](./AGENTS.md): repository working rules.
- [docs/openapi.yaml](./docs/openapi.yaml): REST contract; also
  [docs/webhook-payload.md](./docs/webhook-payload.md),
  [docs/chatwoot.md](./docs/chatwoot.md), [docs/mcp-oauth.md](./docs/mcp-oauth.md),
  [docs/media-storage.md](./docs/media-storage.md),
  [docs/interactive-messages.md](./docs/interactive-messages.md).

## Repository layout

| Path | Contents |
| --- | --- |
| `src/` | Go module: GOWA (`cmd`, `config`, `domains`, `infrastructure`, `ui`, `usecase`, `pkg`) plus the Lite layer under `src/internal/lite/` |
| `src/internal/lite/ui/dist/` | Vendored Gowa-Lite UI build (generated, not source) |
| `scripts/rebuild-lite-ui.sh` | Rebuilds and re-vendors the Lite UI from the pinned commit |
| `docker/`, `docker-compose.yml` | Container build and compose service |
| `docs/` | API, integration, and spec documents |
| `.github/workflows/lite-ci.yml` | PR gates |
| `HANDOFF.md`, `PROGRESS.md` | Live ledger and build history |
| `NOTICE.md`, `LICENCE.txt`, `src/internal/lite/ui/LICENSE-GOWA-LITE` | License texts |

## Licensing

This repository has **two licenses**. See [NOTICE.md](./NOTICE.md):

- **GOWA-derived code: MIT** ([LICENCE.txt](./LICENCE.txt), Copyright (c) 2022
  Aldino Kemal). This covers the gateway and the `src/` tree outside the
  vendored UI.
- **Gowa-Lite user interface (served at `/`): Proprietary** (Copyright (c) 2026
  Noiemany Mostafa Mohamed, all rights reserved). Evaluation only; no production,
  commercial, distribution, or hosted use without a separate written commercial
  license from the copyright holder. Full text:
  [src/internal/lite/ui/LICENSE-GOWA-LITE](./src/internal/lite/ui/LICENSE-GOWA-LITE).

The combined binary contains both parts. Do not distribute the binary, or the
vendored UI, without that commercial license. GitHub's "MIT" label comes from
the GOWA license file alone and does not cover the UI.

Downloading and running the official GitHub release binaries is permitted for evaluation; production, commercial, or hosted use, redistribution, and sublicensing require a written commercial license from Noiemany Mostafa Mohamed.

This project is unofficial and not affiliated with WhatsApp. Use the official
WhatsApp Business Platform when you need a supported, production-grade
integration.

## Links

- Upstream engine: https://github.com/aldinokemal/go-whatsapp-web-multidevice
  ([GOWA documentation](https://gowa-docs.mintlify.site/))
- UI source: https://github.com/compnew2006/Gowa-Lite
