<div align="center">

# gowa-unified

### One binary. Every WhatsApp number. One team inbox.

**A multi-tenant WhatsApp gateway + Arabic-first unified team inbox,
in a single Go binary — no separate frontend server, no Node runtime in production.**

صندوق واتساب موحّد للفرق — حسابات متعددة، توزيع محادثات، صلاحيات، وخطط
للمستأجرين، كل ده في ملف واحد يشتغل على جهازك أو سيرفرك.

[![Release](https://img.shields.io/github/v/release/compnew2006/gowa-unified?label=release&color=25D366)](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.2)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Platforms](https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux-blue)](#download)
[![Licence](https://img.shields.io/badge/licence-MIT%20(gateway)%20%2B%20Proprietary%20(UI)-orange)](#licensing)
[![Stars](https://img.shields.io/github/stars/compnew2006/gowa-unified?style=social)](https://github.com/compnew2006/gowa-unified/stargazers)

**[⬇ Download](#download) · [✨ Features](#features) · [🚀 Quick start](#quick-start) ·
[📚 Docs](#documentation) · [🗂 HANDOFF](./HANDOFF.md)**

⭐ **If this saves your team from juggling phones, give it a star — it genuinely helps.**

<img src="./docs/assets/inbox-dark-ar.png" alt="gowa-unified unified inbox — Arabic RTL, dark theme, synthetic demo data" width="100%">

<sub>The unified inbox (Arabic RTL, dark). Screenshot uses synthetic demo data only —
invented names and numbers, no real chats.</sub>

</div>

---

## Why one binary?

Running a WhatsApp team inbox usually means stitching together a gateway,
a frontend, a backend, a database, and a process manager — then keeping
all of them alive. gowa-unified collapses that into **one process**:

- 🧩 **Gateway + inbox together** — the [GOWA](https://github.com/aldinokemal/go-whatsapp-web-multidevice)
  WhatsApp engine (REST API, webhooks, MCP, Chatwoot) and the
  [Gowa-Lite](https://github.com/compnew2006/Gowa-Lite) team-inbox UI ship
  in the same executable. The UI is embedded with `go:embed`; there is
  nothing else to deploy.
- 🖥️ **Runs anywhere Go runs** — Windows, macOS, and Linux release zips.
  Download, unzip, run, open `http://localhost:3000`.
- 🏢 **Multi-tenant from day one** — plans, quotas, and expiry per tenant,
  so one installation can serve several teams or customers with hard
  isolation between them.
- 🌍 **Arabic-first, English included** — full RTL Arabic interface with an
  English LTR mode, dark and light themes.
- 🔌 **Still a real API** — everything the gateway exposes (REST, webhooks,
  MCP, Chatwoot) keeps working next to the inbox, for your own automation.
- 💾 **Your data stays yours** — SQLite files on your disk, automatic
  integrity-checked backups, no cloud account required.

> [!IMPORTANT]
> **Licence split, up front:** the GOWA-derived gateway code is MIT, but
> the Gowa-Lite user interface is **proprietary — evaluation only** without
> a written commercial licence. Read [Licensing](#licensing) before you
> plan a production or commercial deployment.

## Features

| Capability | What you get |
| --- | --- |
| 📥 **Unified inbox** | Every linked WhatsApp account in one inbox, with a per-account filter and live updates over WebSocket. Each contact-on-account is its own conversation, so replies always leave from the right number. |
| 🙋 **Assignment & lifecycle** | Pending / Mine / Open / Closed tabs, claim, assign, close, reopen. Message snippets are hidden from agents a chat isn't assigned to. Forwarding into a still-pending chat is allowed unless your tenant policy requires claiming first. |
| 🔐 **RBAC & custom roles** | Super-admin, tenant admin, manager, and agent roles, plus custom roles with a permission matrix and per-user restriction to specific accounts. Role edits revoke live sessions. |
| 🏢 **Multi-tenancy, plans, quotas, expiry** | `max_devices`, `max_users` (tenant admin counts), `storage_quota_bytes` (media sent from Lite), and `disk_quota_bytes` (inbound downloaded media); `0` = unlimited. Overflow is rejected with `409 QUOTA_EXCEEDED`; an over-quota inbound download is skipped while the message is still delivered. Expired tenants are locked out (`TENANT_EXPIRED`) with data kept. No billing — the super-admin assigns plans and expiry manually. Cross-tenant access returns 404, never 403. |
| ⏰ **Scheduled messages** | Schedule sends for later, with ownership tracking per tenant. |
| ⚡ **Canned responses** | Saved replies your team can drop into any chat. |
| 🕘 **Business hours & away replies** | Per-device business-hour windows with a delayed away reply outside them. |
| 📊 **Analytics** | A dashboard over your team's messaging activity. |
| 👥 **Groups** | Group management with a per-group unread badge. |
| 📝 **Notes & ratings** | Internal notes on chats (with edit history), per-user read tracking, and a post-close customer rating: a 1–5 request on WhatsApp, first numeric reply within 48 hours recorded. |
| 🗜️ **Media dedup** | Per-tenant SHA-256 media deduplication job (with a dry-run mode). |
| 💾 **Backups** | Automatic integrity-checked backups at boot, every 6 hours, and before migrations, with pruning. See [Data and backups](#data-and-backups). |
| 📱 **Embedded + external gateways** | Pair numbers by QR on the built-in ("Embedded") gateway, or connect external GOWA gateways. Adopt a device that already exists on an external gateway, and recover an orphaned device slot after a restore. (Pairing codes are available via the GOWA REST/MCP API, not the Lite UI.) |
| 🔌 **GOWA REST / webhooks / MCP / Chatwoot** | The full upstream gateway surface: HTTP REST API ([OpenAPI](./docs/openapi.yaml)), HMAC-signed webhooks (per-device and global), an MCP server at `/mcp` with optional OAuth 2.1, and the Chatwoot integration. The original GOWA dashboard lives at `/gowa`. |
| 🌍 **Arabic RTL / English** | Arabic-first RTL interface, English LTR, dark and light themes. Device/account names are English-only, enforced server-side. |
| 🚧 **Landing page + trial signup** | **In progress.** Plan display fields and trial settings are merged; the public plans/trial/signup API and landing UI are still being built. Not something you can use yet. |

**Known limitations at this revision**

- The Statuses and Channels tabs are not implemented in the Go backend;
  they show a clear "not available in this version" notice.
- `APP_BASE_PATH` must stay empty in any deployment that includes the Lite
  UI (see [Configuration](#configuration); L-21). This is a Lite-layer
  defect, not a design choice: the embedded UI is built for the absolute
  root, so any non-empty base path breaks Lite completely. The constraint
  lifts once the UI becomes base-path aware.
- `storage_quota_bytes` counts only media successfully sent from Lite and
  never decrements; inbound media is capped separately by
  `disk_quota_bytes`. A separate 20 MiB per-file cap applies to media sent
  from Lite (`MaxMediaUploadBytes`).

## Download

Latest release: **[v0.0.2](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.2)**
— 8 platform zips (Windows, macOS, Linux × amd64/arm64 and more) plus
checksum files. Downloading and running the official release binaries is
permitted **for evaluation** (see [Licensing](#licensing)).

## Quick start

**1. Download and unzip** the zip for your OS from the
[v0.0.2 release](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.2)
(Linux amd64 shown):

```bash
curl -LO https://github.com/compnew2006/gowa-unified/releases/download/v0.0.2/whatsapp_0.0.2_linux_amd64.zip
curl -LO https://github.com/compnew2006/gowa-unified/releases/download/v0.0.2/checksums.txt
sha256sum --check --ignore-missing checksums.txt
unzip whatsapp_0.0.2_linux_amd64.zip
```

The binary inside each zip is named `<os>-<arch>` (`linux-amd64`,
`darwin-arm64`, `windows-amd64.exe`, …). macOS artifacts are verified
against `checksums-macos.txt` instead of `checksums.txt`.

**2. Run it:**

```bash
./linux-amd64 rest
```

**3. Open [http://localhost:3000](http://localhost:3000)** and do the
first-run setup:

1. If you set `ADMIN_PASSCODE`, enter the setup passcode («رمز الإعداد»).
2. Create the first **super-admin** (platform owner — it manages plans and
   tenants, and by design cannot open tenant inboxes).
3. As super-admin, create a **plan**, then a **tenant** with its first
   tenant admin.
4. Log in as the tenant admin, add an account, and **scan the QR code**
   with WhatsApp on the phone you want to link.

That's it — the inbox at `/`, the Lite API under `/api`, the live
WebSocket at `/ws`, the GOWA REST API, MCP at `/mcp`, and the original
GOWA dashboard at `/gowa` are all served by that one process.

### From source

Requires Go 1.26+. FFmpeg and libwebp tools are used for media processing
(Debian/Ubuntu: `sudo apt install ffmpeg webp`). Node.js/npm are only
needed when rebuilding the vendored Lite UI from its source.

```bash
git clone https://github.com/compnew2006/gowa-unified.git
cd gowa-unified/src
go build -o whatsapp .
./whatsapp rest
```

### With Docker

```bash
git clone https://github.com/compnew2006/gowa-unified.git
cd gowa-unified
cp src/.env.example src/.env   # edit as needed
docker compose up -d --build
```

The image builds the same unified binary from `src/` (the vendored Lite UI
is compiled in) and persists `storages/` and `statics/` as volumes.

### Before you expose it

- The server binds `0.0.0.0:3000` by default (`APP_PORT`, `APP_HOST`, or
  `--host`/`--port`). A non-loopback bind requires `APP_BASIC_AUTH`
  (`user:pass`, comma-separated) or `APP_ALLOW_UNAUTHENTICATED=true`
  behind an authenticating reverse proxy.
- Behind a reverse proxy, leave `APP_TRUSTED_PROXIES` empty (the safe
  default: no forwarded header is trusted) unless the proxy must pass the
  public host and client IP: then set only the proxy's own range
  (e.g. `172.16.0.0/12`). From a trusted range, `X-Forwarded-For` becomes
  the client IP (the login/setup identity) and `X-Forwarded-Host` becomes
  the request host the CSRF origin guards check, so the proxy **must**
  overwrite any client-supplied copies of both headers. Never `0.0.0.0/0`
  or `::/0` unless the proxy strips the client headers.
- Set `ADMIN_PASSCODE` to gate the first-run bootstrap with a passcode;
  the setup screen shows the «رمز الإعداد» field when a passcode is
  required.
- `./whatsapp --help` lists all flags.

## Architecture

```text
┌──────────────────────────────────────────────────────────────┐
│                     gowa-unified (one Go binary)             │
│                                                              │
│  /            Gowa-Lite inbox UI (embedded, go:embed)        │
│  /api         Lite JSON API   (/api/admin = super-admin)     │
│  /ws          Lite live WebSocket                            │
│  /gowa        Original GOWA dashboard                        │
│  /mcp         MCP server (optional OAuth 2.1)                │
│  REST routes  GOWA WhatsApp API (devices, chats, sends, …)   │
│  /health      Public health check                            │
│                                                              │
│  Lite layer   src/internal/lite/{store,service,handler,ws,   │
│               jobs,ui} — all new code lives here             │
│  Gateway      upstream GOWA on whatsmeow (multi-device)      │
└───────────────┬──────────────────────────┬───────────────────┘
                │                          │
     storages/gowa-lite.db        storages/whatsapp.db
     (tenants, users, chats       (GOWA sessions + chat
      metadata, plans, …)          storage; Postgres via
                                   DB_URI also supported)
```

- One Go module (upstream module path
  `github.com/aldinokemal/go-whatsapp-web-multidevice`). Upstream GOWA
  files are not modified (rule D30; the one approved exception is the
  small media-download quota hook for `disk_quota_bytes`), which keeps
  upstream merges possible.
- Two databases: GOWA's `whatsapp.db` (`DB_URI`, SQLite by default,
  Postgres supported) and the Lite `gowa-lite.db` (SQLite, default
  `storages/gowa-lite.db`, override with `LITE_DB_PATH`). Lite never
  writes to `whatsapp.db`.
- Tenancy: `tenant_id` on every Lite table, every query tenant-scoped,
  cross-tenant access returns 404 (not 403).
- Authentication: session login; first-run bootstrap creates the
  super-admin, gated by `ADMIN_PASSCODE` when set.
  `GET /api/auth/status` reports `initialized` and `setup_available`
  separately. The super-admin is limited to `/api/admin`; tenant routes
  reject it by design.
- The Lite UI is vendored into `src/internal/lite/ui/dist/` with
  `go:embed`, built from the Gowa-Lite commit pinned in
  `scripts/rebuild-lite-ui.sh` (currently `3226c39`). Edit the Gowa-Lite
  source and re-vendor with the script; never patch the built assets.
- `AppVersion` is `v0.0.2`.

This repository combines two projects:

- **GOWA** ([aldinokemal/go-whatsapp-web-multidevice](https://github.com/aldinokemal/go-whatsapp-web-multidevice)),
  a WhatsApp REST API gateway built in Go on
  [whatsmeow](https://github.com/tulir/whatsmeow) (multi-device): the
  WhatsApp engine, REST API, webhooks, MCP server, and Chatwoot
  integration.
- **Gowa-Lite** ([compnew2006/Gowa-Lite](https://github.com/compnew2006/Gowa-Lite)),
  a unified-inbox web interface (React, Arabic RTL and English LTR). Only
  the UI is taken from it; all backend code is new Go code in this
  repository.

## Project status

Verified against the repository and GitHub on 2026-12-13:

- ✅ **[v0.0.2](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.2)
  is published** (8 platform zips + 2 checksum files; the UI licence file
  is inside the release archives).
- ✅ **Upstream GOWA v10 is merged** (PR #64) — see the
  [v10 notes](#upstream-gowa-v10-notes) below before upgrading API
  consumers.
- ✅ Core build queue (PR0–PR27) and external-audit fixes through L-33 are
  merged. An internal scenario-testing round scored **593/602**; the
  remaining cases are documented limits, not hidden surprises.
- ✅ Restore-orphan device recovery (PR #72), adopting a pre-existing
  device on an external gateway (PR #74, backend/API — no UI yet), and
  the forward-into-pending policy pin (PR #75) are merged. Adopt ships in
  the next release, not in v0.0.2.
- 🚧 **Landing page + trial signup: in progress** (plan display fields and
  trial settings merged in PR #76; public signup API and landing UI
  still in flight).
- ⚠️ Honest limits: verification so far is GitHub CI plus local QA with
  synthetic data. Real WhatsApp protocol behavior (pairing, sync,
  send/receive) runs on the upstream GOWA/whatsmeow engine; end-to-end
  pairing of a real number through the unified Lite flow is still part of
  final verification. The unified binary has not been deployed live by
  the project (project rule: no live deploy without a separate explicit
  owner decision).

The live ledger is [HANDOFF.md](./HANDOFF.md) (Arabic) and the full build
history is [PROGRESS.md](./PROGRESS.md).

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

> [!WARNING]
> **`APP_BASE_PATH` must stay empty** in any deployment that includes the
> Lite UI (L-21): the embedded Lite UI is built for the absolute root
> (`/assets/*`, `/api`, `/ws`), so a non-empty base path breaks Lite
> completely (every API call 404s). This is a defect in the Lite layer,
> not a permanent design decision; the constraint lifts once the UI
> becomes base-path aware.

Everything else uses the upstream GOWA variables in
[src/.env.example](./src/.env.example): `APP_PORT`, `APP_HOST`,
`APP_DEBUG`, `APP_BASIC_AUTH`, `APP_BASE_PATH` (must stay empty, see
above), `APP_TRUSTED_ORIGINS`, `APP_TRUSTED_PROXIES`, `DB_URI`,
`WHATSAPP_WEBHOOK`, `WHATSAPP_WEBHOOK_SECRET`,
`WHATSAPP_AUTO_DOWNLOAD_MEDIA`, `MCP_ENABLED`, `CHATWOOT_*`, and the
`APP_UI_*` dashboard settings (these now control the dashboard at
`/gowa`). The full documented list is in the
[upstream README](https://github.com/aldinokemal/go-whatsapp-web-multidevice#configuration).

### Upstream GOWA v10 notes

The embedded gateway tracks upstream GOWA v10 (see the
[v10 migration guide](./docs/migrasi-v10.md) and the upstream
[documentation](https://docs.gowaoss.dev/)). For direct GOWA API consumers
this changes behavior; the Lite dashboard and `/api` are unaffected except
where noted:

- Device lifecycle lives only under `/devices/:device_id/...`. The old
  `/app/login`, `/app/login-with-code`, `/app/logout`, `/app/reconnect`,
  `/app/status`, and `/app/devices` routes are removed (`/app` keeps
  `/app/info` and `/app/metrics`); passkey pairing moved to
  `/devices/:device_id/passkey`. If you pin the gowa-ui dashboard served
  at `/gowa`, use gowa-ui v1.14.0 or later.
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
  require it, and a v9 remote gateway's groups are unsupported. Devices,
  chats, and webhooks still decode both the v9 and v10 shapes, so a v9
  gateway connects and chats normally — only its groups do not work.
- MCP OAuth tokens carry explicit permissions (`whatsapp:read`,
  `whatsapp:send`, `whatsapp:manage`, `whatsapp:delete`,
  `whatsapp:session`) and an optional device allow-list, chosen on a
  consent page after sign-in. Pre-v10 grants are revoked, so OAuth
  clients authorize again. Basic Auth keeps full access.
- `GET /group/info` returns a snake_case summary (`participant_count`,
  `admin_count`, `is_locked`, …) without the member roster; use
  `/group/participants` for members. `GET /user/info` device entries use
  lowercase keys.
- New in v10: per-device proxy (`PUT/GET /devices/:device_id/proxy`,
  `POST /devices/:device_id/proxy/check`, `proxy_url` on device create),
  Prometheus metrics at `GET /metrics` (Basic Auth), and idempotent sends
  via the `Idempotency-Key` header. An unavailable device returns
  `409 DEVICE_NOT_READY`, and a duplicate device ID returns `409`.

## Data and backups

- GOWA data lives in `storages/` (`whatsapp.db`, chat storage, downloaded
  media); Lite data in `storages/gowa-lite.db`. Under Docker both are on
  the `./storages` volume.
- The Lite backup job writes integrity-checked backups to
  `<db dir>/backups/` at boot, then every 6 hours, and before migrations,
  and prunes old files. SQLite runs in WAL mode; use the backup files,
  not a raw copy of a live database. The DB directory and `backups/` are
  mode 0700 and the DB, its `-wal`/`-shm` sidecars and backup files are
  0600. The tightening applies to whatever directory holds the DB — by
  default the shared `storages/` (which also holds GOWA's
  `whatsapp.db`) — so do not point `LITE_DB_PATH` into a directory other
  users or services need to traverse (the home directory, filesystem root
  and shared temp dir are never tightened). On Windows these modes are
  not enforced (Go's chmod does not set ACLs); restrict the directory with
  NTFS ACLs instead.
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
  start. A missing key while encrypted credentials exist (or a corrupt
  key file) fails Lite initialization rather than generating a
  replacement key that would orphan the stored credentials: the host GOWA
  server stays up and logs `Lite API disabled: failed to initialize Lite
  store: …`, but the Lite `/api` group is not mounted until the original
  key is restored and the server restarted. A wrong but well-formed key
  (or a changed `GOWA_SETTINGS_SECRET`) lets Lite start; decrypting the
  stored credentials then fails explicitly.

## FAQ

**Is it free?**
Downloading and running the official release binaries is free **for
evaluation**. The gateway code is MIT-licensed. The inbox UI is not free
for production or commercial use — see the next answer.

**What's the licence split, in plain words?**
Two licences in one repo (full text in [NOTICE.md](./NOTICE.md)):

- **GOWA-derived code: MIT** ([LICENCE.txt](./LICENCE.txt),
  Copyright © 2022 Aldino Kemal) — the gateway and the `src/` tree
  outside the vendored UI.
- **Gowa-Lite user interface (served at `/`): Proprietary**
  (Copyright © 2026 Noiemany Mostafa Mohamed, all rights reserved) —
  evaluation only; no production, commercial, distribution, or hosted
  use without a separate written commercial licence from the copyright
  holder. Full text:
  [src/internal/lite/ui/LICENSE-GOWA-LITE](./src/internal/lite/ui/LICENSE-GOWA-LITE).

The combined binary contains both parts, so don't distribute the binary
or the vendored UI without that commercial licence. GitHub's "MIT" label
comes from the GOWA licence file alone and does not cover the UI. For a
commercial licence, contact the repository owner,
[@compnew2006](https://github.com/compnew2006).

**Can I run it in production?**
Only with a written commercial licence for the UI (above) — and with your
eyes open: this is young software (v0.0.2), verified by CI and synthetic
QA, not yet battle-tested with a real number through the full Lite flow
by the project itself. Evaluate first, back up your `storages/`, and pin
the version you tested.

**Will my WhatsApp number get banned?**
Honest answer: it's possible. This project is **unofficial and not
affiliated with WhatsApp**; it speaks the WhatsApp Web multi-device
protocol via whatsmeow, which WhatsApp does not support for third-party
automation. Numbers used for bulk, unsolicited, or spam-like messaging
are at real risk of restriction or ban, and no tool can promise
otherwise. Use a dedicated number, message people who expect to hear from
you, keep volumes human, and use the official WhatsApp Business Platform
when you need a supported, production-grade integration.

**Where does my data live?**
On your machine. Lite data in `storages/gowa-lite.db`, gateway sessions
and chat storage in `storages/whatsapp.db` (or your Postgres via
`DB_URI`), media under `storages/`/`statics/`, backups in
`<db dir>/backups/`. Nothing is sent to a cloud service by this software;
messages of course travel through WhatsApp itself, and webhooks go only
to URLs you configure.

**Do I need Docker, Node, or a database server?**
No. The release binary is self-contained (SQLite built in). Docker
Compose is offered as an alternative, and Node is only needed to rebuild
the vendored UI from source.

## Documentation

- [HANDOFF.md](./HANDOFF.md) — owner decisions and the live PR ledger (Arabic).
- [PROGRESS.md](./PROGRESS.md) — full build ledger.
- [docs/openapi.yaml](./docs/openapi.yaml) — REST contract; also
  [docs/webhook-payload.md](./docs/webhook-payload.md),
  [docs/chatwoot.md](./docs/chatwoot.md),
  [docs/mcp-oauth.md](./docs/mcp-oauth.md),
  [docs/media-storage.md](./docs/media-storage.md),
  [docs/interactive-messages.md](./docs/interactive-messages.md),
  [docs/migrasi-v10.md](./docs/migrasi-v10.md).
- [Design spec](./docs/superpowers/specs/2026-12-11-single-binary-design.md)
  (decisions D1–D35) ·
  [per-PR plan](./docs/superpowers/plans/2026-12-11-single-binary.md) ·
  [UI improvements spec](./docs/superpowers/specs/2026-12-11-ui-improvements.md)
- [AGENTS.md](./AGENTS.md) — repository working rules.
- Upstream engine:
  [aldinokemal/go-whatsapp-web-multidevice](https://github.com/aldinokemal/go-whatsapp-web-multidevice)
  ([GOWA documentation](https://docs.gowaoss.dev/)) · UI source:
  [compnew2006/Gowa-Lite](https://github.com/compnew2006/Gowa-Lite)

## Development and CI

Gates for every change (run from `src/`):

```bash
go build ./...
go vet ./...
go test ./...
```

When the UI changes, also rebuild from the Gowa-Lite source and verify
the pin:

```bash
scripts/rebuild-lite-ui.sh --check
```

CI (`.github/workflows/lite-ci.yml`) runs on every pull request: a Go job
(build, vet, test with Go 1.26) and a frontend job that checks out
Gowa-Lite at the pinned commit, rebuilds the UI, and fails if `dist/`
differs. One known sandbox-only failure,
`usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg permissions),
passes on GitHub; CI is the arbiter. The release workflow runs on version
tags and published v0.0.1 and v0.0.2.

Upstream sync policy: merge `upstream/main`
(`aldinokemal/go-whatsapp-web-multidevice`) weekly and on every upstream
release, keeping CI green.

### Repository layout

| Path | Contents |
| --- | --- |
| `src/` | Go module: GOWA (`cmd`, `config`, `domains`, `infrastructure`, `ui`, `usecase`, `pkg`) plus the Lite layer under `src/internal/lite/` |
| `src/internal/lite/ui/dist/` | Vendored Gowa-Lite UI build (generated, not source) |
| `scripts/rebuild-lite-ui.sh` | Rebuilds and re-vendors the Lite UI from the pinned commit |
| `docker/`, `docker-compose.yml` | Container build and compose service |
| `docs/` | API, integration, and spec documents |
| `docs/assets/` | README images (synthetic demo data only) |
| `.github/workflows/lite-ci.yml` | PR gates |
| `HANDOFF.md`, `PROGRESS.md` | Live ledger and build history |
| `NOTICE.md`, `LICENCE.txt`, `src/internal/lite/ui/LICENSE-GOWA-LITE` | Licence texts |

## Licensing

See [NOTICE.md](./NOTICE.md) and the [FAQ](#faq) above for the plain-words
version. In short: **GOWA-derived code is MIT** (© 2022 Aldino Kemal);
the **Gowa-Lite UI is proprietary** (© 2026 Noiemany Mostafa Mohamed) —
evaluation only, with production, commercial, hosted use, redistribution,
and sublicensing requiring a written commercial licence from the
copyright holder. Downloading and running the official GitHub release
binaries is permitted for evaluation.

This project is unofficial and not affiliated with WhatsApp. Use the
official WhatsApp Business Platform when you need a supported,
production-grade integration.

---

<div align="center">

**gowa-unified** — one binary, every number, one inbox.

⭐ [Star the repo](https://github.com/compnew2006/gowa-unified) ·
[Download v0.0.2](https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.2) ·
[HANDOFF](./HANDOFF.md)

</div>
