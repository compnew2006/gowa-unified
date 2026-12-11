# Task 12 report — PR12: notes / ratings / chat lifecycle

- **Branch:** `feat/lite-pr12-lifecycle` (worktree `~/workspace/gowa-unified-pr12`)
- **Base:** `main @ ed2dfda` ("docs: ledger — PR11 DONE (PR #12, merge 0e5e835)")
- **Commit:** `6bda258` — "PR12: notes / ratings / chat lifecycle (Lite parity)", author `noiemany <51255434+compnew2006@users.noreply.github.com>` (repo-local identity per brief)
- **Status:** DONE, committed. NOT pushed, NO PR created (coordinator handles push/PR/merge after review).
- **Lite oracle:** Gowa-Lite `~/workspace/Gowa-Lite @ 0814ff8` (verified by `scripts/rebuild-lite-ui.sh --check`).
- **License note:** GOWA is MIT; the vendored Gowa-Lite UI is Proprietary (evaluation only — see `NOTICE.md` and `src/internal/lite/ui/LICENSE-GOWA-LITE` on main @ `ec19fd7`). Nothing in this PR describes the UI as MIT. The combined binary must not be distributed without a written commercial license for the UI.
- **Ponytail:** adopted by owner order 11 Dec 2026 (full level, `docs/superpowers/ponytail.md`). A trim pass ran before commit — see §9.

## 1. What was built

`LifecycleService` + 21 HTTP routes + migration 010 (7 tables), closing the PR5 route deferrals (archive/pin/block/clear/delete), the PR7 CHAT_DELETED/redaction deferral, the PR10 DG-1 analytics wiring, and PR3's `GET /api/me/ratings`.

### New files

| File | Lines | Contents |
| --- | --- | --- |
| `src/internal/lite/store/lifecycle.go` | 1262 | Store layer: all 7 tables' CRUD, tombstone + rating-queue helpers, analytics count queries |
| `src/internal/lite/service/lifecycle.go` | 1681 | `LifecycleService`: claim/assign/release/close/reopen, notes, ratings, archive/pin/block/clear/delete, bulk, assignable agents |
| `src/internal/lite/handler/lifecycle.go` | 471 | 21 routes + `lifeTarget` param decoding |
| `src/internal/lite/store/lifecycle_test.go` | 79 | `TestMigration010CreatesLifecycleTables` |
| `src/internal/lite/service/lifecycle_test.go` | 595 | 13 service tests (access matrix, notes, ratings, bulk, state sync, tombstone, cross-tenant) |
| `src/internal/lite/handler/lifecycle_test.go` | 282 | Auth-gate test, full HTTP flow, encoded-JID test, bulk test |

### Modified GOWA-owned files (surgical injection — see §8)

| File | Delta | Change |
| --- | --- | --- |
| `src/cmd/rest.go` | +8 | Mount only: `NewLifecycleService` + `RegisterLifecycleRoutes` after the groups block, before the admin group (stays last) |
| `src/internal/lite/store/migrations.go` | +164/−1 | Migration 010 + inventory comment block |
| `src/internal/lite/service/analytics.go` | +43/−11 | DG-1 wiring (§6) |
| `src/internal/lite/service/events.go` | +70/−0 | Ingest tombstone drop (§5) |
| `src/internal/lite/service/schedules.go` | +83/−8 | Tombstone guards + `ListChatSchedules` redaction |
| `src/internal/lite/service/inbox.go` | +52/−5 | `ListMessagesForUser` redaction (shared `chatContentAccess` helper now lives in `lifecycle.go`) |
| `src/internal/lite/handler/inbox.go` | +4/−2 | Messages route switches to `ListMessagesForUser` |
| `src/internal/lite/handler/tenancy.go` | +39/−0 | `writeError` mappings for the 5 PR12 errors + `decodeRouteParam` (§7) |
| 6 store test files (`auth/canned/gateway/inbox/send/tenancy_test.go`) | 1 line each | Migration-count assertion 9 → 10 |

Total diff: **20 files, +4839/−33**.

No other GOWA-owned file was touched. `RevokeMessage` (`chats:revoke`, PR9) was not re-implemented or modified; the full Lite handler suite passes with it in place.

## 2. Exact signatures implemented

### Service (`service.LifecycleService`, `src/internal/lite/service/lifecycle.go`)

Constructor: `NewLifecycleService(st *store.Store, devices *service.DeviceService, chats LiteChatStateUsecase, deviceCtx DeviceContextFunc, hub *ws.Hub) *LifecycleService` — `chats` is `domainChat.IChatUsecase` (`ArchiveChat`/`PinChat`, `domains/chat/interfaces.go:11,13`); `deviceCtx` returns the ctx unchanged for embedded devices.

```go
ClaimChat(ctx, user, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*LifecycleResult, error)
AssignChat(ctx, user, deviceID, chatJID, connectionID string, targetUserID *int64, opts LifecycleActionOptions) (*LifecycleResult, error)
ReleaseChat(ctx, user, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*LifecycleResult, error)
CloseChat(ctx, user, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*CloseResult, error) // CloseResult.RatingQueued
ReopenChat(ctx, user, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*LifecycleResult, error)
GetLifecycle(ctx, user, deviceID, chatJID, connectionID string) (*LifecycleState, error)
ListNotes(ctx, user, deviceID, chatJID, connectionID string) (*NotesResult, error)
ListNoteHistory(ctx, user, deviceID, chatJID, connectionID string, noteID int64) (*NoteHistoryResult, error)
CreateNote(ctx, user, deviceID, chatJID, connectionID, content string, pinned bool) (*store.ConversationNote, error)
UpdateNote(ctx, user, deviceID, chatJID, connectionID string, noteID int64, content *string, pinned *bool) (*store.ConversationNote, error)
DeleteNote(ctx, user, deviceID, chatJID, connectionID string, noteID int64) error
SetArchive(ctx, user, deviceID, chatJID, connectionID string, archived bool) (*ChatDeviceStateResult, error)
SetPin(ctx, user, deviceID, chatJID, connectionID string, pinned bool) (*ChatDeviceStateResult, error)
SetBlock(ctx, user, deviceID, chatJID, connectionID string, blocked bool) (*ChatDeviceStateResult, error)
ClearChat(ctx, user, deviceID, chatJID, connectionID string) (clearedBeforeMs int64, deletedMessages int, err error)
DeleteChat(ctx, user, deviceID, chatJID, connectionID string) (int64, error) // returns deleted_at_ms
BulkLifecycle(ctx, user, items []BulkLifecycleItem, action string, assignedUserID *int64, note, reason string) (*BulkLifecycleResult, error)
ListAssignableAgents(ctx, user, deviceID, connectionID string) ([]AssignableAgent, error)
GetMyRatings(ctx, user) (*UserRatings, error)
GetUserRatings(ctx, userID int64) (*UserRatings, error)
ListUsersRatings(ctx) ([]UserRatingSummary, error)
RecordRating(ctx, deviceID, chatJID, connectionID string, score int, replyMessageID string, now time.Time) (string, error) // "recorded" | "duplicate" | "none"
```

Removed during the Ponytail trim (§9): `ContentAccessState`, `IsChatDeleted`, `GetDeletedChat` (service wrappers — no production caller; the access rule is tested through `ListNotes`/`GetLifecycle` redaction, the tombstone through the 404s on writes after delete).

### Store (`store`, `src/internal/lite/store/lifecycle.go`)

`GetChatAssignment` / `SaveAssignmentEvent` / `GetConversationNote` / `CreateConversationNote` / `UpdateConversationNote` / `DeleteConversationNote` / `ListConversationNotes` / `ListNoteEditHistory` / `GetChatDeviceState` / `SetChatDeviceState` / `GetDeletedChat` / `DeleteChatData` (writes the tombstone) / `QueueCloseRating` / `GetCloseRating` / `RecordCloseRating` / `ExpireCloseRatings` / `GetUserRatingRows` / `GetAccountRatingRows` / `CountOpenChats` / `CountWaitingChats` / `CountClosedChatsToday` / `ListAssignedChatCountsByUser` / `ListClosedChatCountsByActor` / `ListLifecycleEvents`.

### Handler (`handler.RegisterLifecycleRoutes`, `src/internal/lite/handler/lifecycle.go`)

21 routes, all under `/api/unified` unless noted (gates verified against Lite's route files):

| Route | Gate | Behaviour |
| --- | --- | --- |
| `GET /unified/assignable-agents?deviceId=` | `chats:assign` | List assignable agents for a device (`deviceId` query required) |
| `POST /unified/chats/bulk-lifecycle` | none at route; service checks per item | close/release/assign/reopen, max 100, deduped |
| `GET /unified/chats/:deviceId/:jid/lifecycle` | `chats:read` | Assignment + events (notes blanked when redacted) |
| `POST /unified/chats/:deviceId/:jid/claim` | `chats:assign` | Claim for caller |
| `POST /unified/chats/:deviceId/:jid/assign` | `chats:assign` | Assign to `assigned_user_id`; null = release |
| `POST /unified/chats/:deviceId/:jid/release` | `chats:assign` | Release to pending |
| `POST /unified/chats/:deviceId/:jid/close` | `chats:close` | Close (+ `rating_queued`) |
| `POST /unified/chats/:deviceId/:jid/reopen` | `chats:close` | Reopen; `assign_to_self` re-claims |
| `GET /unified/chats/:deviceId/:jid/notes` | `notes:read` | Notes list (redacted empty + reason when denied; 200 empty on a deleted chat — see §4) |
| `GET /unified/chats/:deviceId/:jid/notes/:noteId/history` | `notes:read` | Edit history |
| `POST /unified/chats/:deviceId/:jid/notes` | `notes:write` | Create |
| `PATCH /unified/chats/:deviceId/:jid/notes/:noteId` | `notes:write` | Edit content / pin toggle |
| `DELETE /unified/chats/:deviceId/:jid/notes/:noteId` | any of `notes:write` / `notes:delete` | Delete |
| `POST /unified/chats/:deviceId/:jid/archive` | `chats:write` | Bool `archived` required |
| `POST /unified/chats/:deviceId/:jid/pin` | `chats:write` | Bool `pinned` required |
| `POST /unified/chats/:deviceId/:jid/block` | `chats:write` | Bool `blocked` required; local-only |
| `POST /unified/chats/:deviceId/:jid/clear` | `chats:revoke` | Local-only |
| `POST /unified/chats/:deviceId/:jid/delete` | `chats:revoke` | Tombstone + purge Lite rows; local-only |
| `GET /api/me/ratings` | session only | Caller's own ratings (count, avg) |
| `GET /api/users/ratings` | `users:read` | All users' rating summaries |
| `GET /api/users/:id/ratings` | `users:read` | One user's ratings |

Body type `lifecycleActionBody` mirrors Lite `lifecycleActionBodySchema` (`cached_title`, `note`, `reason`, `assigned_user_id`, `assign_to_self`). `parseNoteID` = Lite `parsePositiveIntId` (non-positive → 400).

`writeError` mappings added in `handler/tenancy.go`: `ErrChatDeleted` → 404 `CHAT_DELETED`; `ErrChatClosed` → 409 `CHAT_CLOSED`; `ErrAlreadyClaimed` → 409 `ALREADY_CLAIMED`; `ErrUnsupportedChatType` → 400 `UNSUPPORTED_CHAT_TYPE`; `ErrContentRedacted` → 403 `CHAT_CONTENT_REDACTED`.

## 3. Migration 010 contents

In `src/internal/lite/store/migrations.go`, after version 9. Seven tables, all `tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE`:

- `conversation_notes` — id, tenant, connection/device/chat, `created_by_id REFERENCES users(id)`, content (1–4000 runes), `is_pinned`, timestamps.
- `note_edit_history` — id, `note_id`, `edited_by_id` (no FK — Lite Task 3.2/D5), previous content, edited_at.
- `chat_assignments` — one row per (tenant, connection, device, chat): status `pending|open|closed`, `assigned_user_id`, `closed_by_id`, `close_reason`, `cached_title`, `last_activity_ms`.
- `chat_lifecycle_events` — shared AUTOINCREMENT id sequence (also feeds `closed_event_id`); event types `claimed|assigned|transferred|released|closed|reopened|note_added|note_edited|note_deleted`.
- `chat_device_states` — per-chat archive/pin/block overrides + `cleared_before_ms` / `deleted_before_ms`.
- `deleted_chats` — the tombstone: `deleted_at_ms`, `deleted_by_id`.
- `chat_close_ratings` — PK `closed_event_id` alone (event ids are globally unique across the shared sequence); `queued|pending|rated` states, `expires_at` (48h), partial indexes as in Lite.

Deliberate deviations (documented in SQL comments): no FK on `connection_id` (embedded `""` has no `gowa_connections` row — same reason as PR7's `schedule_ownership`); no FK on `note_edit_history.edited_by_id` (Lite Task 3.2/D5); `chat_close_ratings` PK stays `closed_event_id` alone (see above).

Timestamps: Go INTEGER unix seconds for `created_at`/`updated_at`/`assigned_at`/`claimed_at`/`closed_at`/`rated_at`; INTEGER milliseconds for `*_ms` columns (`last_activity_ms`, `created_at_ms`, `expires_at`, `sent_at`, `pinned_at_ms`, `blocked_at_ms`, `cleared_before_ms`, `deleted_before_ms`, `deleted_at_ms`) because Lite compares them in ms.

Rows are keyed by the RESOLVED connection (`target.ConnectionID` from `DeviceService.ResolveDevice`, embedded `""`), never the raw request value — avoids Lite's Stage 6/F3 shadow-`''`-row fork. `EmbeddedConnectionID = ""` (`service/devices.go:44`).

## 4. Behaviour decisions + Lite citations

### Access model (Lite `getChatContentAccessState`)

- Supervisor → allowed; open + assigned to caller → allowed; else denied with reason `pending` / `closed` / `assigned_other`. Close/release/reassign revoke access because access derives from the open assignment; reopen restores only via re-assign (`assign_to_self`) or supervisor; delete never restores old access.
- **Supervisor correction [مؤكد] (supersedes the earlier design reading):** the earlier reading ("hasSupervisorView = permission-only, no role names, R21") was WRONG. Lite's actual code: `hasSupervisorView = isAdminSubject(user) || hasPermission(user, 'chats', 'view_all')` (`server/services/chat-lifecycle-shared.ts:36`; `isAdminSubject` = `role_slug === 'admin' || (!role_slug && role === 'admin')`, `server/rbac.ts:291-293`). Go: `hasSupervisorView(user) = <chats:view_all OR all 31 keys> || isScheduleSupervisor(user)` (the schedules service's existing role-based supervisor definition, matching `canManage`). A real tenant admin holds the seeded 32-key set incl. `chats:view_all` (migration 002), so production behaviour is identical either way; the correction only matters for synthetic fixtures with stripped permission sets.
- Notes on a pending chat: Lite denies (`requireInboxChatAccess` → redacted; verified in Lite `tests/chat-content-blur.test.ts:781,892` — Sara sees 0 notes on pending, full notes after claiming). Tests claim first.
- GET notes on a deleted chat returns **200 empty**, not 404 — Lite guards only POST/PATCH/DELETE notes (`inbox-notes.ts:133,186,255`); GET has no tombstone check. Test asserts that.

### Claim / assign / release (Lite `chat-lifecycle-assign.ts`)

- Claim closed → `ErrChatClosed` (409); claim open+assigned → `ErrAlreadyClaimed` (409); assign nil target = release; assign target must exist in tenant, be active, hold `chats:read` or `chats:write`, and (if it has a non-empty device allow-list) include the device; supervisor bypasses closed/other-agent rules; event types `transferred` / `claimed` / `assigned` / `released` as in Lite.
- Assignable agents include admins (Lite `listAssignableAgents` filters only by `chats:read`/`chats:write` + active + device access) — test expects 3 rows, admin first at 0 open chats.

### Close / reopen (Lite `chat-lifecycle-close.ts`)

- Close by non-owner non-supervisor → `ErrForbidden`; second close of closed chat = no-op (no event, no rating); rated user = assignee if open+assigned else actor; reason trimmed to 500 runes; reopen of non-closed = no-op; reopen expires ratings (`ExpireCloseRatings`).
- Ratings after reopen: rated user is `assignedUserId ?? closedById`, so after reopen (no assignee) the second rating belongs to the closer (adminA), not agentA1. Test asserts agentA1 stays 1, adminA gets 1, `ListUsersRatings` has 2 rows.
- Close queues a rating row (48h window, `RatingWindow = 48h`, Lite `RATING_WINDOW_MS`) unless chat blocked.

### Notes (Lite `chat-notes.ts`, `inbox-notes.ts`, zod schemas `validation/schemas.ts:365-402`)

- Content 1–4000 runes trimmed; only author may edit content or delete, unless holder of `notes:delete`; pin-only toggle needs no authorship and records no history; content change records history + `note_edited` system line; create/delete record `note_added`/`note_deleted` system lines with 200-char excerpt.

### Ratings (Lite `chat-close-rating.ts`)

- `RecordRating` accepts `queued` OR `pending` rows — documented deviation from Lite's `recordPendingRating` (matches only `pending`), justified because the prompt-send step is deferred to PR15; guards kept: live row, unexpired, chat still closed. Idempotency: second rating for same close → `"duplicate"`, no second row; no live row and no prior rating → `"none"`.

### Archive / pin / block / clear / delete (Lite `chat-state-sync.ts`, `gowa-guards.ts:53-92` `trySyncRemoteChatState`, `inbox-chats.ts`)

- Remote call first, local write after regardless of reachability; non-transient gateway error throws before local write; transient (`GOWA_NOT_CONFIGURED` / 502 / 503) → `synced_remote=false`, local still applies; **not-logged-in → `synced_remote=false`** (see §7, smoke bug 1). Embedded: GOWA chat usecase (`ArchiveChat`/`PinChat`, `usecase/chat.go:334,431`); remote: gateway `POST /chat/:jid/archive` or `/pin` via `FetchForDevice` (GOWA core REST has these at `src/ui/rest/chat.go:23,25`). Block/clear/delete are local-only in Lite and stay local-only. PR6 R15: the remote call is itself the verification.
- **Deadlock found and fixed:** store opens with `MaxOpenConns(1)` (`store/store.go:81`), so any `s.db` query inside `withTx` deadlocks. `UpdateConversationNote` called `GetConversationNote` inside the tx — rewrote it to read via the tx and build the updated struct in-memory.

### Bulk lifecycle (Lite `chat-lifecycle-bulk.ts`)

- Actions close/release/assign/reopen, max 100 items, deduped, per-item failures collected with codes (`CHAT_DELETED`, `CHAT_CLOSED`, `ALREADY_CLAIMED`, `UNSUPPORTED_CHAT_TYPE`, `FORBIDDEN`, `NOT_FOUND`, `VALIDATION_ERROR`, `INTERNAL_ERROR`).

### JID validation

- Groups (`@g.us`), newsletters (`@newsletter`), `status@broadcast` rejected with `ErrUnsupportedChatType` (400) for lifecycle/notes mutations; `normalizeWhatsAppJID` reused from `service/schedules.go`; content-access reads return allowed for non-lifecycle JIDs (Lite behaviour).

### Redaction surfaces

- Notes list/history (redacted empty + reason) and lifecycle GET (events listed, notes blanked) in the service; messages list via `ListMessagesForUser` (Lite `inbox-message-fetch.ts:57-95` — empty data + `content_redacted` + `redaction_reason`; Lite also returns safe `chat_info`, Go omits it — identity already visible via chat list); `ListChatSchedules` via `chatContentAccess` (Lite `inbox-schedules.ts:193`).
- **Deferred:** `MarkChatRead` redacted reply (Lite `inbox-chats.ts:78` returns `last_read_seq: 0` + redacted flags) — needs signature/plumbing changes in PR5 code; owner TBD by coordinator (§10).

### Analytics DG-1 — see §6.

### Other Lite citations

- Routes: `server/routes/chat-lifecycle.ts` (10 routes; inbox-policy GET any-permission `chats:read|settings:read|settings:write`, PUT `settings:write`; assign/claim/release `chats:assign`; close/reopen `chats:close`; lifecycle GET `chats:read`; bulk no permission gate, service checks), `inbox-notes.ts` (5 routes; `notes:read/write`, delete any `notes:write|notes:delete`, `requireInboxChatAccess`), `inbox-chats.ts` (archive/pin `chats:write`, block `chats:write`, clear/delete `chats:revoke`), `auth.ts:36,38,39` (ratings routes).
- Services: `chat-lifecycle-close.ts`, `chat-lifecycle-assign.ts`, `chat-lifecycle-access.ts`, `chat-lifecycle-shared.ts:36,46-56` (`hasSupervisorView`, tombstone guard; reopen/release deliberately unguarded), `chat-lifecycle-policy.ts` (policy defaults `auto_claim`/`block`, settings key `inbox_policy`), `chat-lifecycle-bulk.ts` (max 100, dedupe, per-item SAVEPOINT), `chat-close-rating.ts`, `analytics-service.ts` + `db/analytics-repo.ts`, `auth-session-handlers.ts:307` (`getMyRatings`), `security.ts:86` (`decodeRouteParam`).
- DB: `db/schema.ts:184-224` (`chat_close_ratings` + partial indexes), `:311-349` (notes + history), `:378-416` (assignments + events), `:418-444` (`chat_device_states`), `:445-` (`deleted_chats`); `db/chat-notes.ts`, `db/chat-device-states.ts` (`deleteChatInDb`, `clearChatHistoryInDb`, setters), `db/close-rating-repo.ts`, `db/lifecycle-assignments.ts`, `middleware/inbox-guard.ts` (`canModerateNotes` = admin or `notes:delete`; `assertCanEditNote`/`assertCanDeleteNote`; `requireInboxChatAccess`).
- Send path does NOT block sends to deleted chats (only the local revoke-event recording is dropped, `inbox-message-send.ts:439`).

## 5. CHAT_DELETED ruling — KEEP (no cancel-on-delete)

Lite's `deleteChatInDb` deletes only Lite-side rows and writes the tombstone; it does NOT cancel gateway schedules (schedules live in GOWA).

- New writes 404 `CHAT_DELETED` before any write (lifecycle claim/assign/close, notes create/patch/delete, schedule create/action); reopen/release deliberately unguarded (they return early with no row). Citations: `chat-lifecycle-shared.ts:53` (`assertChatNotDeleted`); `schedules.ts:100` (create guard), `:183` (action guard). **The brief extends Lite's guard to reschedule; Lite itself guards only create + action.**
- Delete purges Lite caches only — GOWA chat storage untouched. Late WS events dropped when timestamp ≤ `deleted_at_ms`; a genuinely new message after deletion may bring the chat back as an empty shell (Lite schema comment). Ingest drop in `service/events.go`: `MESSAGE_RECEIVED`/`MESSAGE_EDITED` dropped when `messageTimestampMs <= deleted_at_ms`; `MESSAGE_REVOKED` dropped when `RevokedAt.UnixMilli() <= deleted_at_ms` (broadcast skipped too). Unparseable/zero timestamp → dropped (Lite treats as late). Citations: `server/services/chat-sync.ts:375,423,508` (decision D6). Helper `messageTimestampMs` prefers `TimestampMs`, else parses RFC3339 or integer-ms string, else 0. `evt.DeviceID` is the storage identity (spec D7, `cmd/rest.go` — "never the alias"), matching the tombstone key.
- Schedules tombstone guards (`service/schedules.go`): `createSchedule` — phone → `normalizeWhatsAppJID` → tombstone check before any gateway call (Lite `schedules.ts:100`); `scheduleAction` — chat JID resolved (param or ownership) and tombstone-checked BEFORE `canManage` (Lite `schedules.ts:183`); `rescheduleSchedule` — param/ownership JID checked before `canManage`, plus `current.Phone`'s JID after loading (covers legacy ownership rows with no chat). `GetDeletedChat` returns `store.ErrNotFound` when no tombstone — callers treat that as "not deleted".
- `chatContentAccess` uses `hasSupervisorView` (so a role-admin is never manage-but-blind, matching `canManage`); skips check for super-admin and non-lifecycle JIDs.

## 6. DG-1 analytics wiring — outcome per field

`service/analytics.go`: `Overview` now uses `CountOpenChats` / `CountWaitingChats` / `CountClosedChatsToday` from the new store methods; `Agents` uses `ListAssignedChatCountsByUser` / `ListClosedChatCountsByActor` (Riyadh day bounds). DG-1 placeholder comments replaced with a "CLOSED by PR12" note. `TestAnalyticsDG1Wiring` passes. No field kept at 0; no figure invented.

| Field | Wired to | Definition (Lite `analytics-service.ts` + `db/analytics-repo.ts`) |
| --- | --- | --- |
| `openChats` | `CountOpenChats` | status `open` |
| `waitingChats` | `CountWaitingChats` | `pending` + `assigned_user_id IS NULL` |
| `closedToday` | `CountClosedChatsToday` | distinct `(connection, device, chat)` with `closed` events in the Riyadh day |
| per-agent `assignedNow` | `ListAssignedChatCountsByUser` | open chats per assignee |
| per-agent `closedToday` | `ListClosedChatCountsByActor` | distinct closed chats per actor in the day |

## 7. Gates run + results

All commands run from `src/` with `export PATH=$HOME/go/bin:$PATH` (Go is not on PATH; binary at `~/go/bin/go`, toolchain go1.26.0).

| Gate | Result |
| --- | --- |
| TDD RED | Failing build (undefined service symbols) with the 12 lifecycle service tests written first — RED confirmed before any implementation |
| `go build ./...` | OK (final run after the Ponytail trim) |
| `go vet ./...` | OK |
| `go test ./internal/lite/... -count=1` | All 6 packages OK (handler, jobs, service, store, ui, ws) — final run after the trim |
| `go test ./... -count=1` | Only failure is the known out-of-scope sandbox failure `usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg group/world-writable, `usecase/sticker_gif_test.go:237`) — GitHub-runner CI is arbiter; `lite-ci.yml` untouched |
| Load flake (full suite) | First full run after the trim failed `internal/lite/handler` once under parallel load; **standalone re-run passed** (`ok …/internal/lite/handler 24.742s`) — the known flake pattern from the brief (cf. `TestMcpDocumentUpload`, `TestScheduleInboxRoutes`); not treated as real |
| `bash scripts/rebuild-lite-ui.sh --check` (worktree root) | OK — vendored dist/ matches a fresh build of Lite@0814ff8 |
| Smoke boot (live) | Green after the two fixes (§7.1) — see below |
| `gofmt -l internal/lite/ cmd/` | Clean |

### 7.1 Smoke boot

Binary `/tmp/gowa-pr12-smoke/gowa`, run dir `/tmp/gowa-pr12-smoke-run`, port 3134, script `/tmp/gowa-pr12-smoke-run/smoke.sh`, log `/tmp/gowa-pr12-smoke-run/smoke.log`. Command: `APP_HOST=127.0.0.1 APP_PORT=3134 APP_UI_AUTO_UPDATE=false LITE_DB_PATH=/tmp/gowa-pr12-smoke-run/gowa-lite.db ADMIN_PASSCODE=smoke-pr12-pass /tmp/gowa-pr12-smoke/gowa rest`. Final run 11 Dec 2026 ~18:02 UTC (after both fixes + rebuild). Server terminated cleanly via trap; no `gowa` process left; port 3134 free.

Results: `GET /health` 200; `GET /` 200 Lite HTML (`<title>gowa-lite — صندوق واتساب الموحد</title>`); `GET /api` (no session) 401; lifecycle routes 401 without session; root setup 201; plan created; tenants A+B 201; logins OK; `POST /api/devices` 201 disconnected; claim 200 (open); note create 200 (id 1); lifecycle GET 200 (open, 2 events); close 200 (`rating_queued: true`); `GET /api/me/ratings` 200 (count 0, avg 0); `GET /api/users/ratings` 200 (`[]`); cross-tenant lifecycle GET 404 `NOT_FOUND`; reopen 200; **archive 200 (`archived: true`, `synced_remote: false`)**; block 200 (`is_blocked: true`); delete 200; claim-after-delete 404 `CHAT_DELETED`.

Smoke caveats (script-level, not product bugs): first run failed at setup because admin plan/tenant responses are bare objects (no `results` wrapper — `toPlanResponse` in `handler/tenancy.go:200`); script fixed to parse top-level `id`. Second run failed on a stale device registry from the first run (`storages/` in the run dir) — cleaned the run dir and re-ran.

### 7.2 Two smoke-found bugs (both fixed, both regression-tested)

**Bug 1 — Archive on a disconnected device → 401 `AUTHENTICATION_ERROR` instead of 200 with `synced_remote: false`.** Mechanism [مؤكد] in code: GOWA chat usecase `ArchiveChat` → `ValidateJidWithLogin` → `MustLogin` **panics** with `pkgError.ErrNotConnected` when the client isn't connected (`pkg/utils/whatsapp.go:1461-1462`); Fiber's Recovery middleware renders the panic as 401 via the error's `ErrCode()`/`StatusCode()` (`pkg/error/app_error.go:30,36,88`). Lite's rule (`trySyncRemoteChatState`, `server/services/gowa-guards.ts`): status check says not-logged-in → return `false`, local write still applies. Fix: `syncChatStateWithRemote` delegates the embedded branch to new `callEmbeddedChatState(devCtx, kind, chatJID, value)`, which recovers ONLY `pkgError.AuthError` panics equal to `ErrNotConnected`/`ErrNotLoggedIn` and returns `(false, nil)`; any other panic re-panics. Also corrected the `isTransientGatewayError` comment: only a `GatewayError` with code `GOWA_NOT_CONFIGURED` or status 502/503 is transient (Lite rethrows non-GowaError errors, including raw transport errors); removed the wrong "(and unreachable)" claim. Code unchanged. Regression test: `TestChatStateArchiveNotConnectedAppliesLocally` (fake chat usecase panicking with `pkgError.ErrNotConnected` → `SetArchive`/`SetPin` succeed with `SyncedRemote: false` and the local override applied). Verified live in the final smoke run.

**Bug 2 — `%40` JID mangling:** smoke used `3333333333%40s.whatsapp.net` in the path; stored `chat_jid` was `333333333340@s.whatsapp.net` (Fiber leaves route params encoded; `normalizeWhatsAppJID` found no `@`, took `digitsOf` → `333333333340`, appended `@s.whatsapp.net`). The real Lite UI DOES encode JIDs (`src/api/requests/notes.ts:25` uses `enc(chatJid)`), so this is a real bug. Fix: `decodeRouteParam(c, name)` helper added to `handler/tenancy.go` (`url.PathUnescape(c.Params(name))`, invalid encoding → `*service.ValidationError` (400); mirrors Lite `security.ts:86` — `decodeURIComponent`, 400 on failure), and a `lifeTarget(c)` helper in `handler/lifecycle.go` decodes `:deviceId`/`:jid` in all 16 chat routes (`:noteId`/`:id` are numeric and already 400 on junk via `ParseInt`). Regression test: `TestLifecycleEncodedJIDDecodes` (claim with `3333333333%40s.whatsapp.net` in the path → 200, assignment `chat_jid == "3333333333@s.whatsapp.net"`). Verified live in the final smoke run (all JIDs correct throughout).

**Coordinator flag (pre-existing, out of PR12 scope):** the same `%40` gap exists in the inbox/schedules/groups handlers (they read `c.Params("jid")` raw). PR12 fixed only its own routes. Recommend a follow-up PR to wire `decodeRouteParam` into those handlers.

## 8. Diff surface vs upstream (surgical injection)

- Only GOWA-owned file modified outside `src/internal/lite/*`: `src/cmd/rest.go` (+8, mount only). All other changes are inside `src/internal/lite/*`.
- `git merge upstream/main` stays possible: no upstream GOWA behaviour changed (no feature removed; `RevokeMessage` untouched; chat usecase untouched — the panic recovery wraps the call, it does not change `usecase/chat.go`).
- Total: 20 files, +4839/−33 (commit `6bda258`).

## 9. Ponytail trim (owner order, full level, applied before commit)

Reviewed the written code against the reuse-first ladder; trimmed what could go without losing required behaviour:

| Trimmed | Lines saved | Why safe |
| --- | --- | --- |
| `ContentAccessState` service method (+ `ContentAccess` kept — still needed by `accessFor`) | ~30 | Dead API: zero production callers; the access rule stays tested through `ListNotes`/`GetLifecycle` redaction |
| `IsChatDeleted` + `GetDeletedChat` service wrappers | ~40 | Dead API: zero production callers — schedules + ingest read `store.GetDeletedChat` directly (the wrappers' comment claiming otherwise was wrong and is gone with them) |
| Two `chatContentAccess` methods (schedules + inbox) | ~50 → 1 shared helper (~15) | Near-identical bodies; merged into one package-level `chatContentAccess` in `lifecycle.go`, both call sites rewired; behaviour preserved exactly (supervisor / super-admin / non-lifecycle-JID early-returns kept) |
| `isSupervisor` helper | ~8 | Single use; inlined into `hasSupervisorView` |
| Access-matrix tests rewritten | — | `TestLifecycleCloseRevokesAccess`, `TestLifecycleReopenRestoresAccess`, `TestLifecycleAssignReleaseAccess` now assert via `ListNotes` redaction instead of the deleted accessor; cross-tenant line removed (already covered by the `ListNotes` 404 two lines above); tombstone `IsChatDeleted` probe removed (tombstone proven by the 404s on writes after delete) |

Full gates re-run after the trim (build, vet, all 6 Lite packages, full suite, UI check) — all green except the known sticker sandbox failure and one handler load flake with clean standalone re-run (§7).

**Kept, with reason (trimming would risk the brief's requirements):**

- `RecordRating` — no production caller yet (the prompt-send trigger is PR15's), but it IS the specified close-rating record rule (Lite `recordPendingRating` guards: live row, unexpired, chat still closed; idempotency `"duplicate"`), tested. Deleting it would make PR15 re-implement the rule from scratch.
- JSON tags on all PR12 types — the API contract: without them Go emits `ChatJID` etc. and the Lite UI (which reads snake_case) breaks. First tagging pass used a naive snake splitter that broke acronyms (`ID` → `i_d`); fixed with an acronym-aware converter and re-verified (`connection_id`, `chat_jid`, `created_by_id`, `closed_event_id`).
- `callEmbeddedChatState` (panic recovery) and `decodeRouteParam`/`lifeTarget` — root-cause fixes for the two smoke bugs (§7.2), each with a regression test.
- `isIndividualChat`, `evaluateContentAccess`, `accessFor`, `readAssignment`, `toChatDeviceStateResult`, `messageTimestampMs` — small named rules/helpers with multiple call sites or a Lite rule behind them.
- All tests for non-trivial logic (access matrix, notes, ratings idempotency, bulk, tombstone, cross-tenant, both smoke regressions).

**What was skipped / not checked:** nothing else in the PR12 surface was found trimmable without losing required behaviour. The `%40` fix was deliberately NOT extended to inbox/schedules/groups handlers (out of PR12 scope — see §7.2 flag).

## 10. Deferred (with reason + owning PR)

| Item | Reason | Owner |
| --- | --- | --- |
| GET/PUT `/api/settings/inbox-policy` | Needs the PR15 `settings` table (Lite stores policy under settings key `inbox_policy`); send-path policy enforcement (`enforceInboxPolicyBeforeSend`) deferred with it | PR15 |
| GET/PUT `/api/devices/:deviceId/close-ratings` | Needs PR15 settings keys `close_rating_enabled:` / `close_rating_prompt:` | PR15 |
| Close-rating prompt send | Lite queues a rating only when the close-rating setting is enabled, but that setting lives in the PR15 settings table — this PR queues a dormant row (no WhatsApp prompt goes out; row expires after 48h). `RecordRating` exists for the later wiring; wiring `captureChatCloseRating` into ingest is deferred with the prompt send | PR15 |
| `MarkChatRead` redacted reply (Lite `inbox-chats.ts:78` — `last_read_seq: 0` + redacted flags) | Needs signature/plumbing changes in PR5 code | TBD by coordinator |
| `%40` decoding in inbox/schedules/groups handlers | Pre-existing gap, out of PR12 scope (§7.2) | Coordinator to assign |
| Inbox-policy + close-ratings settings routes | See above | PR15 |

## 11. Coordinator-level flags

1. **Pre-existing `%40` param-decoding gap** in inbox/schedules/groups handlers (see §7.2) — recommend a follow-up PR wiring `decodeRouteParam` into those handlers.
2. **Deferred `MarkChatRead` redacted reply** — needs a coordinator decision on owner (§10).
3. **Supervisor correction recorded** (§4): `hasSupervisorView` includes the admin role, not permission-only. Any other PR that re-implemented the permission-only reading should be checked against `chat-lifecycle-shared.ts:36` / `rbac.ts:291-293`.
