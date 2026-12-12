# README draft review — coordinator review of Instinct's draft (before the README PR)

- **Source:** WhatsApp message `3F6639AC3F5EA4CFC6` (2026-12-12 02:39:13 EET, chat
  `16508702892@s.whatsapp.net`), attachment `README-70ed4379.txt` (13,779 bytes,
  Markdown). Fetched from the message itself via the GOWA gateway:
  `GET /chat/{jid}/messages` then `GET /message/{id}/download?phone=...`
  (OpenAPI `downloadMessageMedia`); saved as `/tmp/README-instinct-draft.md`.
  No GitHub link from those messages was followed; no account was linked
  (a GitHub-connect link in the same chat was left untouched, per the brief).
- **Reviewer:** coordinator (not Instinct — independent check).
- **Reviewed against:** main @ `21e95a0` (HEAD at review time). Instinct's stated
  review basis was the same commit, and main had NOT moved since — the brief's
  "main moved" premise did not hold at review time (HEAD was still `21e95a0`).
- **Verdict:** the draft is accurate against `21e95a0`, with corrections C1–C7
  below. All corrections except C7 arise from PR19 merging first (sequencing
  decision, see below); C7 is a factual qualification found in the code.

## Sequencing decision (coordinator, 2026-12-12 ~02:55 EET)

PR19 (D34, implementer landed 02:49 EET, reviewer dispatched) finishes FIRST
(review → push → PR → CI → merge), THEN the README PR. Reason: the draft's
status lines, pin, and passcode-field limitation all describe the pre-PR19
state; merging the README first would make it stale the moment PR19 merges.
The README implementer applies corrections C1–C6 against the POST-PR19 main
(read the merge commit + pin from the repo at implementation time, do not
guess them). The NOTICE pin fix and the `.env.example` fix follow the README
PR, one PR at a time.

The README PR, the NOTICE fix PR, and the `.env.example` fix PR are
docs/config PRs OUTSIDE the feature-queue numbering — they do NOT consume a
PR19–PR27 number and do NOT renumber the queue (a 7th renumbering for docs
churn is not worth it; the feature queue stays PR19–PR27 + Final Task 28).

## Corrections to apply in the README PR (implementer checklist)

- **C1 — Status line:** "As of 2026-12-12 (main @ `21e95a0`)" → the post-PR19
  main commit (read `git log --oneline -1` at implementation time).
- **C2 — Merged list:** "Merged (PR0-PR18)" → "Merged (PR0-PR19)"; add the
  passcode field ("Setup passcode field when `ADMIN_PASSCODE` is set") to the
  merged list.
- **C3 — In progress:** "In progress: PR19, a passcode field ..." → "Next:
  PR20 v0.0.1 release prep" (PR20 has not started at README-PR time).
- **C4 — Queued:** remove PR20 from the queued list (it is next); PR21–PR27
  stay queued as listed.
- **C5 — Pin:** "currently `758002f`" → `b79c7ee` (PR19's pin; verify in
  `scripts/rebuild-lite-ui.sh` + `.github/workflows/lite-ci.yml` at
  implementation time).
- **C6 — Passcode limitation, two places:** DELETE the Known-limitations
  bullet "With `ADMIN_PASSCODE` set, first-admin bootstrap works only through
  the API ... The setup screen has no passcode field yet (PR19 in progress)"
  (fixed by PR19), AND delete the Quick-start note "Until PR19 merges, use
  the API for that case: `POST /api/auth/setup` with the passcode in the
  body" — replace with one line: the setup screen now shows the «رمز الإعداد»
  field when a passcode is required.
- **C7 — Pairing code (factual, [مؤكد]):** the Lite features bullet "Device
  pairing by QR code or pairing code" is wrong for the Lite flow. The Lite
  layer has NO pairing-code path (grep: no `PairingCode`/`LoginWithCode` in
  `src/internal/lite/`; Lite login is `LoginQR` only). Pairing codes exist
  only in upstream GOWA: REST `GET /app/login-with-code`
  (`src/ui/rest/app.go:128`) and the MCP `login_code` tool
  (`src/ui/mcp/app.go:81`). Reword the bullet to: "Device pairing by QR code
  (pairing codes are available through the GOWA REST/MCP API, not the Lite
  UI)". If the bullet moves, keep the qualification with it.

## What was verified correct (claim → evidence, all [مؤكد] unless noted)

- **Current `readme.md` is the upstream GOWA readme** (65 KB, "Go WhatsApp —
  Built for Efficient Memory Use", Sponsor links) — the draft replaces it
  entirely. Only lowercase `readme.md` exists; no `README.md` (verified `ls`).
- **No original-GOWA product description, no download links:** the draft's
  Quick start clones `gowa-unified` only and builds the unified binary; the
  upstream links it keeps are reference/attribution only (repo link in the
  intro, upstream README `#configuration` for the full variable list,
  "Upstream engine" + GOWA docs in Links). No release/download URLs, no
  "install GOWA" instructions.
- **Merged (PR0–PR18) list** matches PROGRESS.md (layout+CI, UI embed,
  tenancy, auth, devices, inbox, send/webhooks/WS, schedules, canned, RBAC,
  analytics, groups, lifecycle, hours, dedup, backups+settings, embedded
  onboarding, AuthStatus gating, badge prune).
- **Queued PR20–PR27** matches the queue (release prep, misc unavailable,
  English-only names, real disk quota, landing, nav/inbox states, users/roles).
- **"No releases or tags"** — `git ls-remote --tags` empty; `release.yml`
  publishes to upstream (D35, PR20 fixes it).
- **"Not deployed live" + local-QA-vs-real-linking distinction** — matches the
  owner's scope caveat (no real number linked; send/receive/sync/schedules/
  away-reply/groups/statuses not tested end-to-end; final verification pending).
- **Merged-vs-planned split** is explicit (Merged / In progress / Queued /
  Not yet).
- **License split** — GOWA MIT (`LICENCE.txt`, Copyright 2022 Aldino Kemal)
  vs Lite UI Proprietary (Copyright 2026 Noiemany Mostafa Mohamed), exactly
  the owner's decision; "GitHub's MIT label ... does not cover the UI" is
  correct; `LICENSE-GOWA-LITE` path exists.
- **Plan/storage limits:** `max_devices`, `max_users` (admin counts —
  `service/tenancy.go:110-113,235-249`), `storage_quota_bytes`, 0 = unlimited
  (`CheckStorageQuota`, `service/tenancy.go:259-271`), overflow → 409
  `QUOTA_EXCEEDED` (`handler/tenancy.go:71`), expired → 403 `TENANT_EXPIRED`
  (`handler/tenancy.go:83`), data retained, no billing (super-admin assigns
  manually).
- **Storage counting, exactly as stated:** counts only media successfully sent
  from Lite (`send.go:297` `AddStorageUsage`, after a successful send) and
  NEVER decrements (no decrement exists anywhere in the service code —
  re-verified); inbound media uncounted; separate 20 MiB per-file send cap
  (`MaxMediaUploadBytes = 20 * 1024 * 1024`, `service/send.go:47-48`).
- **Backups:** at boot, then every 6h (`DefaultBackupInterval = 6 * time.Hour`,
  `jobs/backup.go:60`; "a backup at boot then every 6h", `src/cmd/rest.go:424-428`),
  before migrations (`BackupBeforeMigration`, `jobs/backup.go:355-360`),
  to `<dbDir>/backups` (`jobs/backup.go:338-340`); WAL mode (`store/store.go:71`).
- **First-admin setup:** `AuthStatus` reports `initialized` and
  `setup_available` separately (PR17/D25); post-PR19 also `passcode_required`;
  super-admin limited to `/api/admin` (`handler/admin.go:21`), tenant routes
  reject it by design (R20).
- **Config table — all 8 Lite vars verified used in code, complete set:**
  `ADMIN_PASSCODE`, `LITE_DB_PATH` (default `storages/gowa-lite.db`,
  `store/store.go:28`), `LITE_DEDUP_DIR` + `LITE_DEDUP_DRY_RUN`
  (`src/cmd/rest.go:597,601`), `GOWA_URL`/`GOWA_USERNAME`/`GOWA_PASSWORD`,
  `GOWA_SETTINGS_SECRET` (env secret or auto-generated `<dbPath>.key`, mode
  0600, `service/gateway.go:45,223`), `BLOCK_PRIVATE_GOWA_URL` (blocks unless
  `=="false"`, loopback excepted, `service/gateway.go:199`),
  `GOWA_URL_ALLOWLIST`. Defaults in the table are correct. **None of the 8 is
  in `src/.env.example`** (verified by grep) — so the table's parenthetical
  "(they are not in `src/.env.example`)" is TRUE at README-merge time.
  **Dependency:** the later `.env.example` fix PR MUST update that sentence
  when it adds the vars (it changes the fact the README states).
- **Upstream vars named in the Configuration section** (`APP_PORT`, `APP_HOST`,
  `APP_DEBUG`, `APP_BASIC_AUTH`, `APP_BASE_PATH`, `APP_TRUSTED_ORIGINS`,
  `DB_URI`, `WHATSAPP_WEBHOOK`, `WHATSAPP_WEBHOOK_SECRET`,
  `WHATSAPP_AUTO_DOWNLOAD_MEDIA`, `MCP_ENABLED`, `CHATWOOT_*`, `APP_UI_*`)
  all exist in `src/.env.example` (verified).
- **Routing:** Lite UI `/`, GOWA dashboard `/gowa` (`src/cmd/rest.go:247,792`),
  Lite API `/api` (`:446`), super-admin `/api/admin`, WS `/ws` (`:242`),
  `/health` (`:107`), `/mcp` served (upstream mount, `:768`).
- **Two DBs + separation:** GOWA `whatsapp.db` (`DB_URI`) vs Lite
  `gowa-lite.db`; Lite references `whatsapp.db` only in comments stating the
  separation (`store/store.go:3,5,28`) — it never opens it. `go:embed dist/*`
  (`ui/embed.go:42`). Module path `github.com/aldinokemal/go-whatsapp-web-multidevice`,
  Go 1.26.0 (`src/go.mod`). Lite subdirs exactly
  `{store,service,handler,ws,jobs,ui}`. `AppVersion` `v9.12.0`
  (`src/config/settings.go:10`).
- **Bind defaults:** `APP_HOST` `0.0.0.0`, `APP_PORT` `3000`
  (`src/config/settings.go:11-12`); non-loopback bind requires
  `APP_BASIC_AUTH` (confirmed live by the PR19 smoke boot fatal).
- **CI:** `lite-ci.yml` jobs `go` + `frontend`, Go 1.26.0; frontend checks out
  Gowa-Lite at the pin and fails if `dist/` differs. Known sandbox-only
  failure `usecase/TestStickerGIFConversionFailureCleansUp` (CI is the
  arbiter). Upstream workflows present but unused (`release.yml`,
  `release-sdks.yml`, `build-docker-image.yaml`, `set-latest-tag.yaml`).
- **Docker:** compose builds `./docker/golang.Dockerfile` from root context;
  volumes `./storages:/app/storages` + `./statics:/app/statics`; the runtime
  image installs `ffmpeg libwebp-tools` — so the draft's "FFmpeg and libwebp
  tools" requirement matches the project's own image (not a finding).
- **Other feature bullets:** rating 1–5 within 48h (`service/lifecycle.go:54,93,699`),
  dedup SHA-256 (`jobs/dedup.go:6,38`), embedded connection "Embedded"
  (PR16), QR login (Lite `LoginQR`).
- **All 17 internal doc links in the draft resolve** (HANDOFF.md, PROGRESS.md,
  spec, plan, UI file, AGENTS.md, openapi.yaml, webhook-payload, chatwoot,
  mcp-oauth, media-storage, interactive-messages, `.env.example`,
  `LICENSE-GOWA-LITE`, NOTICE.md, LICENCE.txt, `rebuild-lite-ui.sh`).

## The two separate notes (verified from the repo; each its own PR, NOT in the README PR)

- **(a) NOTICE.md pin stale — CONFIRMED.** `NOTICE.md:20` says commit
  `0814ff8`; the build pin is `758002f` on main @ `21e95a0` (both pin spots)
  and will be `b79c7ee` after PR19 merges. Fix PR (after the README PR):
  update the pin mention to the CURRENT pin at that time (read it from the
  repo then; expected `b79c7ee`).
- **(b) `src/.env.example` missing Lite vars — CONFIRMED.** None of the 8
  verified Lite vars above is in `src/.env.example`. Fix PR (after the
  README PR, after the NOTICE fix): add ONLY those 8, with the defaults
  verified from code (see the config-table verification above); do NOT invent
  variables. That PR MUST also update the README's "(they are not in
  `src/.env.example`)" parenthetical, since it changes that fact.
