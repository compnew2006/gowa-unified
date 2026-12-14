// Inbox routes (PR5): the unified inbox (read) for the Lite UI.
// Mounted on the shared authed group behind RequireAuth (see
// registerLiteAPI in cmd/rest.go) — every route is tenant-scoped by
// the session, and cross-tenant reads are 404, never 403.
// Permission gates (PR9) apply per the inventory: the chat/list
// routes are chats:read, except the messages route, which is
// any-permission chats:read | groups:read (Lite inbox-messages.ts:77
// — fix round 1, I5); the media/avatar routes are any-permission
// (they serve the chat view, groups, and status surfaces).
package handler

import (
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// RegisterInboxRoutes mounts the 14 unified-inbox routes.
func RegisterInboxRoutes(r fiber.Router, svc *service.InboxService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/unified/chats", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		// The Lite UI sends assignedTo (camelCase, api/requests/
		// chats.ts); assigned_to is the snake_case alias the scenario
		// harness uses. Accept both, UI spelling first (S1).
		assignedTo := strings.TrimSpace(c.Query("assignedTo"))
		if assignedTo == "" {
			assignedTo = strings.TrimSpace(c.Query("assigned_to"))
		}
		q := service.ChatListQuery{
			Limit:      queryInt(c, "limit", 100),
			Offset:     queryInt(c, "offset", 0),
			Search:     strings.TrimSpace(c.Query("search")),
			Tab:        strings.TrimSpace(c.Query("tab")),
			AssignedTo: assignedTo,
			ListID:     int64(queryInt(c, "list_id", 0)),
			HasMedia:   c.Query("has_media") == "true" || c.Query("has_media") == "1",
			UnreadOnly: c.Query("unread_only") == "true" || c.Query("unread_only") == "1",
			FavouritesOnly: c.Query("favourites_only") == "true" || c.Query("favourites_only") == "1" ||
				c.Query("favorites_only") == "true" || c.Query("favorites_only") == "1",
			Archived: c.Query("archived"),
		}
		// Full session user: snippet redaction needs the
		// supervisor/view-all half of the content-access rule.
		res, err := svc.ListChats(c.Context(), service.SessionUserFromLocals(c), q)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/unified/chats/:deviceId/:jid/messages", service.RequireAnyPermission("chats:read", "groups:read"), func(c fiber.Ctx) error {
		// PR12: the redacting variant (Lite inbox-message-fetch.ts) —
		// a caller without chat-content access gets an empty page
		// with content_redacted, never the messages.
		res, err := svc.ListMessagesForUser(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			queryInt(c, "limit", 50), queryInt(c, "offset", 0),
			strings.TrimSpace(c.Query("search")),
			c.Query("media_only") == "true" || c.Query("media_only") == "1")
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Post("/unified/chats/:deviceId/:jid/read", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		seq, err := svc.MarkChatRead(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"last_read_seq": seq}})
	})

	r.Post("/unified/chats/:deviceId/:jid/unread", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Unread *bool `json:"unread"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return err
		}
		deviceID, jid, connID := decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c)
		if body.Unread != nil && !*body.Unread {
			seq, err := svc.MarkChatRead(c.Context(), userID, deviceID, jid, connID)
			if err != nil {
				return writeError(c, err)
			}
			return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
				"results": fiber.Map{"last_read_seq": seq}})
		}
		if err := svc.MarkChatUnread(c.Context(), userID, deviceID, jid, connID); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok"})
	})

	r.Post("/unified/chats/:deviceId/:jid/favourite", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Favourite *bool `json:"favourite"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return err
		}
		fav := true
		if body.Favourite != nil {
			fav = *body.Favourite
		}
		if err := svc.SetChatFavourite(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), fav); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"favourite": fav}})
	})

	r.Post("/unified/chats/:deviceId/:jid/mute", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Duration string `json:"duration"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return err
		}
		mutedUntilMs, err := svc.SetChatMute(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), body.Duration)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"muted_until_ms": mutedUntilMs}})
	})

	r.Put("/unified/chats/:deviceId/:jid/lists", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		var body struct {
			ListIDs []int64 `json:"list_ids"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return err
		}
		saved, err := svc.SetChatListMembership(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), body.ListIDs)
		if err != nil {
			return writeError(c, err)
		}
		if saved == nil {
			saved = []int64{}
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"list_ids": saved}})
	})

	r.Get("/unified/chat-lists", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		lists, err := svc.ListChatLists(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"data": toChatListResponses(lists)}})
	})

	r.Post("/unified/chat-lists", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Name string `json:"name"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return err
		}
		created, err := svc.CreateChatList(c.Context(), userID, body.Name)
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{"code": "SUCCESS",
			"message": "chat list created", "results": toChatListResponse(*created)})
	})

	r.Delete("/unified/chat-lists/:id", service.RequirePermission("chats", "read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		id, err := strconv.ParseInt(c.Params("id"), 10, 64)
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "invalid chat list id",
			})
		}
		deleted, err := svc.DeleteChatList(c.Context(), userID, id)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"deleted": deleted}})
	})

	r.Get("/unified/media/download", service.RequireAnyPermission("chats:read", "misc:status.read", "groups:read"), func(c fiber.Ctx) error {
		deviceID, messageID, phone := mediaDownloadParams(c)
		if deviceID == "" || messageID == "" || phone == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code":    "VALIDATION_ERROR",
				"message": "deviceId, messageId and phone are required",
			})
		}
		dl, err := svc.DownloadMedia(c.Context(), service.SessionUserFromLocals(c), deviceID, phone, messageID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": dl})
	})

	r.Get("/unified/media/thumbnail", service.RequireAnyPermission("chats:read", "misc:status.read", "groups:read"), func(c fiber.Ctx) error {
		deviceID, messageID, phone := mediaDownloadParams(c)
		if deviceID == "" || messageID == "" || phone == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code":    "VALIDATION_ERROR",
				"message": "deviceId, messageId and phone are required",
			})
		}
		thumb, err := svc.MediaThumbnail(c.Context(), service.SessionUserFromLocals(c), deviceID, phone, messageID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		c.Set("Content-Type", thumb.ContentType)
		c.Set("Cache-Control", "public, max-age=600")
		c.Set("X-Thumbnail-Width", strconv.Itoa(thumb.Width))
		c.Set("X-Thumbnail-Height", strconv.Itoa(thumb.Height))
		return c.Send(thumb.Data)
	})

	r.Get("/unified/media/file", service.RequireAnyPermission("chats:read", "misc:status.read", "misc:channels.manage", "groups:read"), func(c fiber.Ctx) error {
		deviceID := strings.TrimSpace(c.Query("deviceId"))
		chatJID := strings.TrimSpace(c.Query("chatJid"))
		messageID := strings.TrimSpace(c.Query("messageId"))
		if deviceID == "" || chatJID == "" || messageID == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code":    "VALIDATION_ERROR",
				"message": "deviceId, chatJid and messageId are required",
			})
		}
		ct, filename, data, err := svc.MediaFile(c.Context(), service.SessionUserFromLocals(c), deviceID, chatJID, messageID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		c.Set("Content-Type", ct)
		c.Set("Content-Disposition", "inline; filename=\""+sanitizeFilename(filename)+"\"")
		c.Set("Cache-Control", "public, max-age=600")
		return c.Send(data)
	})

	r.Get("/unified/avatar", service.RequireAnyPermission("chats:read", "groups:read", "accounts:read", "misc:status.read"), func(c fiber.Ctx) error {
		deviceID := strings.TrimSpace(c.Query("deviceId"))
		jid := strings.TrimSpace(c.Query("jid"))
		if deviceID == "" || jid == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code":    "VALIDATION_ERROR",
				"message": "deviceId and jid are required",
			})
		}
		ct, data, found, err := svc.Avatar(c.Context(), service.SessionUserFromLocals(c), deviceID, jid, requestConnectionID(c),
			c.Query("force") == "true" || c.Query("force") == "1")
		if err != nil {
			return writeError(c, err)
		}
		if !found {
			return c.SendStatus(fiber.StatusNoContent)
		}
		c.Set("Content-Type", ct)
		c.Set("Cache-Control", "public, max-age=86400")
		return c.Send(data)
	})
}

// queryInt reads an integer query param, defaulting when absent or
// unparsable (Fiber v3 has no QueryInt).
func queryInt(c fiber.Ctx, name string, def int) int {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

// mediaDownloadParams reads the download/thumbnail query: deviceId,
// messageId and phone (the chat JID — Lite's download route names the
// chat "phone", as in the GOWA download endpoint).
func mediaDownloadParams(c fiber.Ctx) (deviceID, messageID, phone string) {
	return strings.TrimSpace(c.Query("deviceId")),
		strings.TrimSpace(c.Query("messageId")),
		strings.TrimSpace(c.Query("phone"))
}

// toChatListResponse renders one list with the UI's field names
// (store.ChatList has no JSON tags).
func toChatListResponse(l store.ChatList) fiber.Map {
	return fiber.Map{
		"id": l.ID, "name": l.Name, "chat_count": l.ChatCount,
		"created_at": l.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		"updated_at": l.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
	}
}

func toChatListResponses(lists []store.ChatList) []fiber.Map {
	out := make([]fiber.Map, 0, len(lists))
	for _, l := range lists {
		out = append(out, toChatListResponse(l))
	}
	return out
}

// sanitizeFilename strips path separators and quotes from a filename
// used in Content-Disposition.
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "\"", "_")
	name = strings.ReplaceAll(name, "\r", "_")
	name = strings.ReplaceAll(name, "\n", "_")
	if name == "" {
		name = "file"
	}
	return name
}
