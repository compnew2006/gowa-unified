// Lifecycle + notes + chat-state + ratings routes (PR12): the Lite
// chat-lifecycle, inbox-notes, inbox-chats (archive/pin/block/clear/
// delete) and auth (ratings) routes, over the lifecycle service.
// Mounted on the shared authed group behind RequireAuth (see
// registerLiteAPI in cmd/rest.go) — every route is tenant-scoped by
// the session, and cross-tenant reads are 404, never 403.
// Permission gates apply per the inventory (Lite routes):
// assignable-agents / assign / claim / release chats:assign;
// close / reopen chats:close; lifecycle GET chats:read; bulk gated
// by action like the single routes (close/reopen chats:close,
// assign/release chats:assign — L-02; Lite had no bulk gate);
// notes read notes:read,
// write notes:write, delete any notes:write|notes:delete;
// archive / pin / block chats:write; clear / delete chats:revoke;
// /me/ratings session only; users ratings users:read.
// The inbox-policy and per-device close-ratings settings routes are
// DEFERRED to PR15 (they need the PR15 settings table).
package handler

import (
	"errors"
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// lifecycleActionBody is Lite's lifecycleActionBodySchema
// (validation/schemas.ts:388): every lifecycle action takes the same
// optional body.
type lifecycleActionBody struct {
	CachedTitle    string `json:"cached_title"`
	Note           string `json:"note"`
	Reason         string `json:"reason"`
	AssignedUserID *int64 `json:"assigned_user_id"`
	AssignToSelf   bool   `json:"assign_to_self"`
}

// bulkLifecycleBody is the bulk-lifecycle request body, decoded by
// the gate handler and handed to the action handler via Locals.
type bulkLifecycleBody struct {
	Items          []service.BulkLifecycleItem `json:"items"`
	Action         string                      `json:"action"`
	AssignedUserID *int64                      `json:"assigned_user_id"`
	Note           string                      `json:"note"`
	Reason         string                      `json:"reason"`
}

const bulkLifecycleBodyKey = "liteBulkLifecycleBody"

// RegisterLifecycleRoutes mounts the 21 PR12 routes.
func RegisterLifecycleRoutes(r fiber.Router, svc *service.LifecycleService) {
	r = gated(r) // F-14: every route must declare its gate
	// GET /api/unified/assignable-agents?deviceId=…&connection_id=…
	// (Lite chat-lifecycle.ts:72 — chats:assign).
	r.Get("/unified/assignable-agents", service.RequirePermission("chats", "assign"), func(c fiber.Ctx) error {
		deviceID := strings.TrimSpace(c.Query("deviceId"))
		if deviceID == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "deviceId is required",
			})
		}
		agents, err := svc.ListAssignableAgents(c.Context(),
			service.SessionUserFromLocals(c), deviceID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": agents})
	})

	// POST /api/unified/chats/bulk-lifecycle (Lite
	// chat-lifecycle.ts:93 had no route gate — L-02 gates it by
	// action with the single routes' permissions: close/reopen
	// chats:close, assign/release chats:assign, via the same
	// RequirePermission middleware, so 401/403 shape and the R20
	// super-admin denial match. The action lives in the body, so
	// the first handler decodes it, stashes the body, and dispatches
	// to the gate; the gate's Next() runs the second handler. An
	// unknown action maps to no permission: it still requires
	// either bulk permission (403 otherwise, like any bulk action
	// the caller may not perform) before the service's 400
	// validation, so unauthorized callers get a uniform 403 and no
	// state changes either way. The unknown-action denial is
	// deliberately NOT RequireAnyPermission: its 403 message
	// ("access this resource") differs from RequirePermission's
	// ("perform this action"), which would leak action validity
	// to unauthorized callers. Instead, a caller holding either
	// bulk permission (and not the R20 super-admin) proceeds to
	// the service's 400, and everyone else falls through the
	// chats:close RequirePermission gate, whose 401 (no session)
	// / 403 (missing permission, R20 super-admin) body is then
	// byte-identical to a valid action's denial. The action is
	// trimmed exactly as the service trims it, so " close "
	// cannot slip past the chats:close gate into the service.)
	r.Post("/unified/chats/bulk-lifecycle", func(c fiber.Ctx) error {
		var body bulkLifecycleBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		c.Locals(bulkLifecycleBodyKey, &body)
		switch strings.TrimSpace(body.Action) {
		case "close", "reopen":
			return service.RequirePermission("chats", "close")(c)
		case "assign", "release":
			return service.RequirePermission("chats", "assign")(c)
		default:
			// Unknown action (see comment above): either bulk
			// permission proceeds to the service's 400; everyone
			// else gets the chats:close gate's identical denial.
			if su := service.SessionUserFromLocals(c); su != nil && !su.IsSuperAdmin &&
				service.HasAnyPermission(su, "chats:close", "chats:assign") {
				return c.Next()
			}
			return service.RequirePermission("chats", "close")(c)
		}
	}, func(c fiber.Ctx) error {
		body := c.Locals(bulkLifecycleBodyKey).(*bulkLifecycleBody)
		res, err := svc.BulkLifecycle(c.Context(), service.SessionUserFromLocals(c),
			body.Items, body.Action, body.AssignedUserID, body.Note, body.Reason)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// GET /api/unified/chats/:deviceId/:jid/lifecycle (Lite
	// chat-lifecycle.ts:154 — chats:read).
	r.Get("/unified/chats/:deviceId/:jid/lifecycle", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.GetLifecycle(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/claim (Lite
	// chat-lifecycle.ts:184 — chats:assign).
	r.Post("/unified/chats/:deviceId/:jid/claim", service.RequirePermission("chats", "assign"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body lifecycleActionBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.ClaimChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c),
			service.LifecycleActionOptions{CachedTitle: body.CachedTitle, Note: body.Note})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/assign (Lite
	// chat-lifecycle.ts:215 — chats:assign; a null assigned_user_id
	// releases, like Lite).
	r.Post("/unified/chats/:deviceId/:jid/assign", service.RequirePermission("chats", "assign"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body lifecycleActionBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.AssignChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), body.AssignedUserID,
			service.LifecycleActionOptions{CachedTitle: body.CachedTitle, Note: body.Note})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/release (Lite
	// chat-lifecycle.ts:257 — chats:assign).
	r.Post("/unified/chats/:deviceId/:jid/release", service.RequirePermission("chats", "assign"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body lifecycleActionBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.ReleaseChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c),
			service.LifecycleActionOptions{CachedTitle: body.CachedTitle, Note: body.Note})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/close (Lite
	// chat-lifecycle.ts:286 — chats:close).
	r.Post("/unified/chats/:deviceId/:jid/close", service.RequirePermission("chats", "close"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body lifecycleActionBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.CloseChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c),
			service.LifecycleActionOptions{Reason: body.Reason, CachedTitle: body.CachedTitle, Note: body.Note})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/reopen (Lite
	// chat-lifecycle.ts:323 — chats:close).
	r.Post("/unified/chats/:deviceId/:jid/reopen", service.RequirePermission("chats", "close"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body lifecycleActionBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.ReopenChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c),
			service.LifecycleActionOptions{AssignToSelf: body.AssignToSelf, CachedTitle: body.CachedTitle, Note: body.Note})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// GET /api/unified/chats/:deviceId/:jid/notes (Lite
	// inbox-notes.ts:39 — notes:read).
	r.Get("/unified/chats/:deviceId/:jid/notes", service.RequirePermission("notes", "read"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.ListNotes(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// GET /api/unified/chats/:deviceId/:jid/notes/:noteId/history
	// (Lite inbox-notes.ts:79 — notes:read).
	r.Get("/unified/chats/:deviceId/:jid/notes/:noteId/history", service.RequirePermission("notes", "read"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		noteID, err := parseNoteID(c)
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.ListNoteHistory(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), noteID)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/notes (Lite
	// inbox-notes.ts:121 — notes:write).
	r.Post("/unified/chats/:deviceId/:jid/notes", service.RequirePermission("notes", "write"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body struct {
			Content  string `json:"content"`
			IsPinned *bool  `json:"is_pinned"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		pinned := body.IsPinned != nil && *body.IsPinned
		note, err := svc.CreateNote(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), body.Content, pinned)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": note})
	})

	// PATCH /api/unified/chats/:deviceId/:jid/notes/:noteId (Lite
	// inbox-notes.ts:172 — notes:write).
	r.Patch("/unified/chats/:deviceId/:jid/notes/:noteId", service.RequirePermission("notes", "write"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		noteID, err := parseNoteID(c)
		if err != nil {
			return writeError(c, err)
		}
		var body struct {
			Content  *string `json:"content"`
			IsPinned *bool   `json:"is_pinned"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		note, err := svc.UpdateNote(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), noteID, body.Content, body.IsPinned)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": note})
	})

	// DELETE /api/unified/chats/:deviceId/:jid/notes/:noteId (Lite
	// inbox-notes.ts:242 — any notes:write|notes:delete; the service
	// enforces author-or-notes:delete).
	r.Delete("/unified/chats/:deviceId/:jid/notes/:noteId", service.RequireAnyPermission("notes:write", "notes:delete"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		noteID, err := parseNoteID(c)
		if err != nil {
			return writeError(c, err)
		}
		if err := svc.DeleteNote(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), noteID); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"note_id": noteID, "deleted": true}})
	})

	// POST /api/unified/chats/:deviceId/:jid/archive (Lite
	// inbox-chats.ts:101 — chats:write).
	r.Post("/unified/chats/:deviceId/:jid/archive", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body struct {
			Archived *bool `json:"archived"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if body.Archived == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "archived is required",
			})
		}
		res, err := svc.SetArchive(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), *body.Archived)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/pin (Lite
	// inbox-chats.ts:143 — chats:write).
	r.Post("/unified/chats/:deviceId/:jid/pin", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body struct {
			Pinned *bool `json:"pinned"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if body.Pinned == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "pinned is required",
			})
		}
		res, err := svc.SetPin(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), *body.Pinned)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/block (Lite
	// inbox-chats.ts:273 — chats:write).
	r.Post("/unified/chats/:deviceId/:jid/block", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		var body struct {
			Blocked *bool `json:"blocked"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if body.Blocked == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "blocked is required",
			})
		}
		res, err := svc.SetBlock(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), *body.Blocked)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/unified/chats/:deviceId/:jid/clear (Lite
	// inbox-chats.ts:303 — chats:revoke).
	r.Post("/unified/chats/:deviceId/:jid/clear", service.RequirePermission("chats", "revoke"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		clearedBeforeMs, deletedMessages, err := svc.ClearChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{
				"chat_jid":          chatJID,
				"cleared_before_ms": clearedBeforeMs,
				"deleted_messages":  deletedMessages,
			}})
	})

	// POST /api/unified/chats/:deviceId/:jid/delete (Lite
	// inbox-chats.ts:336 — chats:revoke).
	r.Post("/unified/chats/:deviceId/:jid/delete", service.RequirePermission("chats", "revoke"), func(c fiber.Ctx) error {
		deviceID, chatJID, err := lifeTarget(c)
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.DeleteChat(c.Context(), service.SessionUserFromLocals(c),
			deviceID, chatJID, requestConnectionID(c), c.Get("Idempotency-Key"))
		results := fiber.Map{
			"chat_jid":       chatJID,
			"deleted_at_ms":  res.DeletedAtMs,
			"local_state":    res.LocalState,
			"whatsapp_state": res.WhatsAppState,
		}
		if errors.Is(err, service.ErrChatDeleteInProgress) {
			return c.Status(fiber.StatusConflict).JSON(fiber.Map{
				"code": "CHAT_DELETE_IN_PROGRESS", "message": "chat delete already in progress",
				"results": results,
			})
		}
		if err != nil {
			// Declared per-side state even on failure: the client
			// must never guess which side deleted.
			if res.LocalState == "not_deleted" && res.WhatsAppState == "failed" {
				return writeError(c, err)
			}
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
				"code": "CHAT_DELETE_PARTIAL", "message": "chat delete partially completed",
				"results": results,
			})
		}
		code := "SUCCESS"
		if res.WhatsAppState == "unconfirmed" {
			code = "CHAT_DELETE_WHATSAPP_UNCONFIRMED"
		}
		return c.JSON(fiber.Map{"code": code, "message": "ok", "results": results})
	})

	// GET /api/me/ratings (Lite auth.ts:36 + auth-session-handlers
	// — session only, no permission gate).
	r.Get("/me/ratings", func(c fiber.Ctx) error {
		res, err := svc.GetMyRatings(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// GET /api/users/ratings (Lite auth.ts:38 — users:read).
	r.Get("/users/ratings", service.RequirePermission("users", "read"), func(c fiber.Ctx) error {
		res, err := svc.ListUsersRatings(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// GET /api/users/:id/ratings (Lite auth.ts:39 — users:read).
	r.Get("/users/:id/ratings", service.RequirePermission("users", "read"), func(c fiber.Ctx) error {
		id, err := strconv.ParseInt(strings.TrimSpace(c.Params("id")), 10, 64)
		if err != nil || id <= 0 {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "invalid user id",
			})
		}
		res, err := svc.GetUserRatings(c.Context(), id)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// Daily reset (Lite account.ts): GET/PUT
	// /devices/:deviceId/daily-reset + POST …/run — see
	// handler/dailyreset.go. Registered here because
	// LifecycleService already holds the store, device resolver
	// and hub; zero GOWA-owned file changes.
	registerDailyResetRoutes(r, svc)
}

// lifeTarget decodes the :deviceId / :jid route params (see
// decodeRouteParam): the UI percent-encodes both.
func lifeTarget(c fiber.Ctx) (deviceID, chatJID string, err error) {
	deviceID, err = decodeRouteParam(c, "deviceId")
	if err != nil {
		return "", "", err
	}
	chatJID, err = decodeRouteParam(c, "jid")
	if err != nil {
		return "", "", err
	}
	return deviceID, chatJID, nil
}

// parseNoteID parses the :noteId route param (Lite
// parsePositiveIntId): a non-positive integer is a 400.
func parseNoteID(c fiber.Ctx) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Params("noteId")), 10, 64)
	if err != nil || id <= 0 {
		return 0, &service.ValidationError{Msg: "invalid note id"}
	}
	return id, nil
}
