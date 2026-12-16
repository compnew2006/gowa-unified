package handler

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Group routes (PR11, inventory groups.ts): Lite's group surface
// (server/routes/groups.ts + server/services/group-device-handlers.ts
// + server/services/group-directory-handlers.ts). All behind
// RequireAuth (the shared authed group) + the inventory's
// groups:read/write/manage permission (PR9 middleware).
//
// Envelopes mirror Lite: {code: "SUCCESS", message, results}.
// Results are the GOWA shapes Lite forwarded: MyGroup is whatsmeow's
// GroupInfo (PascalCase JID/Name/Topic/...), participants/requests/
// invite-link/info-from-link are the domain structs (snake_case).
// Write routes that GOWA answers without results (leave, name, topic,
// locked, announce) carry no results key, like Lite.
//
// One Lite rule the route guard cannot express: GET invite-link is
// groups:read, but reset=true requires groups:manage (Lite
// getGroupInviteLink) — enforced in the handler below (403 otherwise).

// RegisterGroupRoutes mounts the 20 group routes on the Lite /api
// group (r): 17 per-device routes under /devices/:deviceId/groups
// and 3 unified routes under /unified/groups.
func RegisterGroupRoutes(r fiber.Router, svc *service.GroupService) {
	r = gated(r) // F-14: every route must declare its gate
	read := service.RequirePermission("groups", "read")
	write := service.RequirePermission("groups", "write")
	manage := service.RequirePermission("groups", "manage")

	// Unified directory (registered before the per-device routes so
	// /unified/groups/unread never collides with a :deviceId param).
	r.Get("/unified/groups", read, func(c fiber.Ctx) error {
		deviceIDs := splitComma(c.Query("deviceIds"))
		res, err := svc.ListUnifiedGroups(c.Context(), service.SessionUserFromLocals(c), deviceIDs)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
	r.Get("/unified/groups/unread", read, func(c fiber.Ctx) error {
		total, err := svc.GroupsUnread(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{"total_unread": total}})
	})
	r.Post("/unified/groups/:deviceId/:jid/read", read, func(c fiber.Ctx) error {
		seq, err := svc.MarkGroupRead(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"chat_jid": decodedParam(c, "jid"), "last_read_seq": seq,
		}})
	})

	// Per-device groups.
	r.Get("/devices/:deviceId/groups", read, func(c fiber.Ctx) error {
		groups, err := svc.ListGroups(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": groups})
	})
	r.Post("/devices/:deviceId/groups", write, func(c fiber.Ctx) error {
		var body struct {
			Title        string   `json:"title"`
			Participants []string `json:"participants"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		id, err := svc.CreateGroup(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.Title, body.Participants)
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "تم إنشاء المجموعة",
			"results": fiber.Map{"group_id": id},
		})
	})
	r.Post("/devices/:deviceId/groups/join-with-link", write, func(c fiber.Ctx) error {
		var body struct {
			Link string `json:"link"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		id, err := svc.JoinGroupWithLink(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.Link)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "تم الانضمام للمجموعة",
			"results": fiber.Map{"group_id": id},
		})
	})
	r.Get("/devices/:deviceId/groups/info-from-link", read, func(c fiber.Ctx) error {
		res, err := svc.GroupInfoFromLink(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), strings.TrimSpace(c.Query("link")))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
	r.Get("/devices/:deviceId/groups/info", read, func(c fiber.Ctx) error {
		res, err := svc.GroupInfo(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), strings.TrimSpace(c.Query("group_id")))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
	r.Post("/devices/:deviceId/groups/leave", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID string `json:"group_id"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if err := svc.LeaveGroup(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تمت مغادرة المجموعة"})
	})
	r.Get("/devices/:deviceId/groups/participants", read, func(c fiber.Ctx) error {
		res, err := svc.ListParticipants(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), strings.TrimSpace(c.Query("group_id")))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
	r.Get("/devices/:deviceId/groups/participants/export", read, func(c fiber.Ctx) error {
		filename, data, err := svc.ExportParticipants(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), strings.TrimSpace(c.Query("group_id")))
		if err != nil {
			return writeError(c, err)
		}
		_ = filename
		c.Set(fiber.HeaderContentType, "text/csv; charset=utf-8")
		c.Set(fiber.HeaderContentDisposition, `attachment; filename="participants.csv"`)
		return c.Send(data)
	})
	r.Post("/devices/:deviceId/groups/participants/:action", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID      string   `json:"group_id"`
			Participants []string `json:"participants"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.ManageParticipants(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c),
			body.GroupID, decodedParam(c, "action"), body.Participants)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تنفيذ الإجراء", "results": res})
	})
	r.Get("/devices/:deviceId/groups/participant-requests", read, func(c fiber.Ctx) error {
		res, err := svc.ListParticipantRequests(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), strings.TrimSpace(c.Query("group_id")))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
	r.Post("/devices/:deviceId/groups/participant-requests/:decision", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID      string   `json:"group_id"`
			Participants []string `json:"participants"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.DecideParticipantRequests(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c),
			body.GroupID, decodedParam(c, "decision"), body.Participants)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تنفيذ الطلب", "results": res})
	})
	r.Post("/devices/:deviceId/groups/name", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID string `json:"group_id"`
			Name    string `json:"name"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if err := svc.SetGroupName(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID, body.Name); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث اسم المجموعة"})
	})
	r.Post("/devices/:deviceId/groups/topic", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID string `json:"group_id"`
			Topic   string `json:"topic"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if err := svc.SetGroupTopic(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID, body.Topic); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث وصف المجموعة"})
	})
	r.Post("/devices/:deviceId/groups/locked", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID string `json:"group_id"`
			Locked  *bool  `json:"locked"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if body.Locked == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "locked is required",
			})
		}
		if err := svc.SetGroupLocked(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID, *body.Locked); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث إعداد القفل"})
	})
	r.Post("/devices/:deviceId/groups/announce", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID  string `json:"group_id"`
			Announce *bool  `json:"announce"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if body.Announce == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "announce is required",
			})
		}
		if err := svc.SetGroupAnnounce(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID, *body.Announce); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث وضع الإعلانات"})
	})
	r.Post("/devices/:deviceId/groups/member-add-mode", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID       string `json:"group_id"`
			MemberAddMode string `json:"member_add_mode"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if err := svc.SetGroupMemberAddMode(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID, body.MemberAddMode); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث إعداد إضافة الأعضاء"})
	})
	r.Post("/devices/:deviceId/groups/join-approval", manage, func(c fiber.Ctx) error {
		var body struct {
			GroupID      string `json:"group_id"`
			JoinApproval *bool  `json:"join_approval"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if body.JoinApproval == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "join_approval is required",
			})
		}
		if err := svc.SetGroupJoinApproval(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), body.GroupID, *body.JoinApproval); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث إعداد موافقة الانضمام"})
	})
	r.Get("/devices/:deviceId/groups/invite-link", read, func(c fiber.Ctx) error {
		reset := c.Query("reset") == "true"
		if reset && !service.HasPermission(service.SessionUserFromLocals(c), "groups:manage") {
			// Lite getGroupInviteLink: reset needs groups:manage even
			// though the route itself is groups:read.
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"code": "FORBIDDEN", "message": "you do not have permission to perform this action",
			})
		}
		res, err := svc.GetGroupInviteLink(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c),
			strings.TrimSpace(c.Query("group_id")), reset)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
	r.Post("/devices/:deviceId/groups/photo", manage, func(c fiber.Ctx) error {
		upload, groupID, err := decodeGroupPhoto(c)
		if err != nil {
			return writeError(c, err)
		}
		picID, err := svc.SetGroupPhoto(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "deviceId"), requestConnectionID(c), groupID, upload)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "تم تحديث صورة المجموعة",
			"results": fiber.Map{"picture_id": picID, "message": "Success update group photo"},
		})
	})
}

// splitComma splits a comma-separated query value, dropping blanks.
func splitComma(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// groupPhotoMimes are Lite decodeImageUpload's allowed mime types.
var groupPhotoMimes = map[string]bool{
	"image/jpeg": true, "image/jpg": true, "image/png": true,
	"image/webp": true, "image/gif": true,
}

// maxGroupPhotoBytes is Lite decodeImageUpload's 5 MiB cap.
const maxGroupPhotoBytes = 5 * 1024 * 1024

// decodeGroupPhoto reads the photo route's input: a multipart "photo"
// file when present (group_id from the form), else Lite's JSON base64
// payload ({group_id, filename, mimeType, dataBase64}), else no upload
// (the call removes the photo). A JSON payload with an unsupported
// mime, bad base64, or a decoded size outside 1..5 MiB is a
// ValidationError (400 VALIDATION_ERROR via writeError).
func decodeGroupPhoto(c fiber.Ctx) (*service.GroupPhotoUpload, string, error) {
	// Validation errors surface through writeError, NOT by writing
	// the response here: c.Status().JSON() returns nil on success,
	// so a "written" error would read as success to the caller and
	// the handler would proceed with an empty group_id.
	bad := func(msg string) error { return &service.ValidationError{Msg: msg} }
	if strings.HasPrefix(c.Get(fiber.HeaderContentType), "multipart/form-data") {
		fh, err := c.FormFile("photo")
		if err != nil {
			// Multipart without a file: remove the photo.
			return nil, c.FormValue("group_id"), nil
		}
		f, err := fh.Open()
		if err != nil {
			return nil, "", bad("could not read the uploaded photo")
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(io.LimitReader(f, maxGroupPhotoBytes+1))
		if err != nil {
			return nil, "", bad("could not read the uploaded photo")
		}
		if len(data) == 0 || len(data) > maxGroupPhotoBytes {
			return nil, "", bad("photo must be between 1 byte and 5 MiB")
		}
		return &service.GroupPhotoUpload{Filename: fh.Filename, Data: data}, c.FormValue("group_id"), nil
	}
	if len(c.Body()) == 0 {
		return nil, "", nil
	}
	var body struct {
		GroupID    string `json:"group_id"`
		Filename   string `json:"filename"`
		MIMEType   string `json:"mimeType"`
		DataBase64 string `json:"dataBase64"`
	}
	// Decode directly: decodeJSON writes a 400 but returns nil (the
	// JSON() call's nil success value), so an invalid body would
	// silently reach the service as an empty group_id.
	if err := json.Unmarshal(c.Body(), &body); err != nil {
		return nil, "", bad("invalid JSON body")
	}
	if body.DataBase64 == "" && body.Filename == "" && body.MIMEType == "" {
		// No photo payload at all: remove the photo.
		return nil, body.GroupID, nil
	}
	mime := strings.TrimSpace(strings.ToLower(body.MIMEType))
	if !groupPhotoMimes[mime] || strings.TrimSpace(body.DataBase64) == "" {
		return nil, "", bad("unsupported image format (PNG / JPG / WEBP only)")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body.DataBase64))
	if err != nil {
		return nil, "", bad("invalid base64 photo data")
	}
	if len(data) == 0 || len(data) > maxGroupPhotoBytes {
		return nil, "", bad("photo must be between 1 byte and 5 MiB")
	}
	filename := strings.TrimSpace(body.Filename)
	if filename == "" {
		filename = "upload.png"
	}
	return &service.GroupPhotoUpload{Filename: filename, Data: data}, body.GroupID, nil
}
