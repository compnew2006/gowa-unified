# PR18 implementer report — Groups unread badge cleanup (R-E3 fix, spec D32, plan Task 18)

- Branch: `feat/lite-pr18-badge-cleanup`, base main @ `d8b2bec`
- Date: 2026-12-12 ~01:10 EET
- Status: implemented, gates green (one known out-of-scope failure, see below). NOT pushed, NO PR opened (coordinator's job).

## What was built

`Store.PruneCachedMessagesForRemovedDevices(ctx, tenantID) (int64, error)` — one
tenant-scoped `DELETE` that removes every `cached_messages` row whose `device_id`
has no `tenant_devices` row for that tenant — plus a hook into
`DeviceService.DeleteDevice` so the prune runs on every device removal. The
Groups unread badge then counts only live devices, because its source rows are
gone. No read-time filter was added (the owner's choice was cleaning, D32 R-B2).

## Step 1 — what counts as "device exists" (verified from code)

**Source: the `tenant_devices` mapping table (PR2), keyed by `device_id` alone.**

- `tenant_devices(device_id PK, tenant_id, alias, created_at)` — migration 001,
  `src/internal/lite/store/migrations.go:250-256`. It has **no `connection_id`
  column**, so existence of a `(tenant_id, connection_id, device_id)` triple
  reduces to existence of `(tenant_id, device_id)`.
- A device belongs to exactly one tenant: `MapDevice` refuses mapping a device
  to another tenant (`src/internal/lite/store/tenancy.go:638-658`).
- `cached_messages.device_id` is the **storage identity**
  (`client.Store.ID.ToNonAD().String()`, spec D7), never the alias: the live
  sink passes exactly that id (`src/cmd/rest.go:568-577`, comment "The device id
  is the storage identity (spec D7), never the alias").
- Ingest itself proves the invariant: `EventIngest.Ingest` resolves the tenant
  via `GetDeviceTenant(ctx, evt.DeviceID)` and silently drops events for
  unknown devices (`src/internal/lite/service/events.go:177-185`). So a cached
  row can only exist while its `tenant_devices` row existed at ingest time —
  and once that row is gone (unmapped on removal), the row is stale by
  definition. A never-paired slot (keyed by alias only) can never have cached
  rows, so the prune can never delete a live device's rows.
- The gap this PR closes: `DeleteDevice` already dropped the mapping
  (`UnmapDevice`, `service/devices.go:1122,1133,1156`) and the
  `connection_devices` cache row (`DeleteConnectionDevice`, which deletes only
  from `connection_devices`, `store/inbox.go:594-599`) — but never touched
  `cached_messages`.
- `cached_messages` lives in the Lite DB only (migration 004,
  `store/migrations.go:407-433`); re-verified: zero non-lite files reference it
  (only the live sink in `cmd/rest.go` passes the device id through — it does
  not read the table). **No GOWA-owned file was touched; no D30 exception was
  needed or used.**

## Trigger choice + why

**Prune on device removal, in `DeviceService.DeleteDevice` (all three success
paths: explicit-connection, embedded, remote fallback).** Recorded reasons:

1. Root cause: removal is what orphans the rows, and `DeleteDevice` is the
   single Lite-owned removal path — grep proves every `UnmapDevice` caller is
   inside `DeleteDevice` (only `service/devices.go:1122,1133,1156`).
2. A periodic `jobs/` sweep was considered and **rejected for this PR**: it
   would need new wiring in `cmd/rest.go` (GOWA-owned, where
   `startLiteDedupJob`/`startLiteBackupJob` live), which under D30/HANDOFF.md
   C8 needs an owner-granted exception — only the PR0–PR15 wiring is
   grandfathered, and PR18 has no exception granted. Doing it silently would
   violate D30; stopping to flag it is what the brief orders instead.
3. The prune is **tenant-wide, not per-device**: each removal also cleans rows
   orphaned before this PR landed, so the owner's current stale "1" is cleaned
   the next time any device is removed in that tenant (see Open items for the
   residual case).
4. Fail-silent + logged: the hook never fails a device delete (same `_ =`
   style as the surrounding `UnmapDevice` calls) and logs the pruned count per
   run (dedup-job precedent).

No new table, no migration (verified: the prune is one `DELETE` against
existing tables).

## Files changed (5 files, +200/−0, all `src/internal/lite/*`)

- `src/internal/lite/store/events.go` (+23): `PruneCachedMessagesForRemovedDevices`
  — single-statement tenant-scoped `DELETE ... WHERE tenant_id = ? AND NOT EXISTS
  (SELECT 1 FROM tenant_devices WHERE tenant_id = ... AND device_id = ...)`,
  returns rows affected.
- `src/internal/lite/service/devices.go` (+22): `pruneRemovedDeviceCache`
  helper (fail-silent, logs count) + one-line call at each of the three
  `DeleteDevice` success paths; `log` import added.
- `src/internal/lite/store/events_test.go` (+69):
  `TestPruneCachedMessagesForRemovedDevices` — stale gone (2 rows), live kept
  (group ref + direct `GetCachedMessage`), tenant B untouched, second run is a
  no-op (0 pruned).
- `src/internal/lite/service/groups_test.go` (+48):
  `TestGroupsUnreadLiveDevicesOnlyAfterPrune` — `GroupsUnread` 3 → 2 after the
  prune (live only); tenant B still 1 (cross-tenant untouched).
- `src/internal/lite/service/devices_test.go` (+38):
  `TestDeviceDeletePrunesCachedMessages` — delete hook end-to-end via the fake
  device usecase: deleted device's group + DM rows gone, another live device's
  rows survive. Log line observed in the run:
  `lite devices: pruned 2 stale cached messages for tenant tnt_...`.

## TDD RED → GREEN evidence

- RED (before implementation): `go test` on the three new tests failed to
  build — `st.PruneCachedMessagesForRemovedDevices undefined` in
  `store/events_test.go:296,319` and `service/groups_test.go:1123`
  (service package failed as a whole, so the devices hook test was RED by the
  same build failure).
- GREEN (after implementation):
  - `TestPruneCachedMessagesForRemovedDevices` — PASS (0.07s)
  - `TestGroupsUnreadLiveDevicesOnlyAfterPrune` — PASS (0.32s)
  - `TestDeviceDeletePrunesCachedMessages` — PASS (0.16s), existing
    `TestDeviceDeleteUnmaps` still PASS (0.14s)

## Gates run + results

- `go vet ./...` (from `src/`): clean, no output.
- `go build -o /tmp/gowa-pr18 .` (from `src/`): clean.
- `go test ./... -count=1` (from `src/`, full suite, run twice — second run to
  capture the per-package summary): **21 packages `ok`, 1 package `FAIL`
  (`usecase`)**. The single failing test is the known out-of-scope sandbox-only
  failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg
  group/world-writable in this sandbox, passes on GitHub runners) — NOT fixed,
  NOT worked around, per the brief. Lite packages all green:
  `internal/lite/{store,service,jobs,handler,ws,ui}` ok (service 98.7s,
  handler 66.8s), `cmd` ok.
- Load flakes: **none observed** — no unrelated test failed once and passed
  standalone; no standalone rerun was needed.

## Smoke boot result

- Binary `/tmp/gowa-pr18` (built from the branch), temp run dir
  `/tmp/pr18-smoke`, `APP_HOST=127.0.0.1 APP_PORT=3101
  LITE_DB_PATH=/tmp/pr18-smoke/gowa-lite.db`, `rest` subcommand, no real
  device paired.
- `/health` → 200, `/` → 200. Lite DB created with 40 tables (backup log);
  `cached_messages` table present, 0 rows; `tenant_devices` 0 rows — clean
  zero-device state, badge 0 as in the PR11 smoke. Log: "auto-connect skipped:
  no devices available". Server stopped afterwards; no process remains; the
  temp dir was left in `/tmp` only (nothing committed, no live deploy).
- Badge before/after in a live boot was not exercised end-to-end (it needs an
  authed session + seeded rows); it is covered by the service test above
  (`GroupsUnread` 3 → 2 after prune).

## Open items

1. **Pre-existing stale rows with no later removal:** if a tenant has stale
   rows but never removes another device, no hook fires and the badge stays
   stale. Fix options for the coordinator/owner: (a) grant a D30 exception to
   wire a periodic sweep in `cmd/rest.go` (dedup-job pattern) in a follow-up
   PR; (b) one-off manual prune via the store method. The tenant-wide prune
   already cleans them on the next removal in that tenant.
2. `MigrateDeviceMapping` deletes the old alias row when a slot pairs — cached
   rows are keyed by storage id, so this cannot orphan cached rows in
   production (ingest requires the storage-id mapping); no action taken.
3. Nothing else: no migration, no secrets, no GOWA-owned touch, no UI change.
