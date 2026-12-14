package handler

import (
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Misc routes (S8, inventory misc.ts/statuses.ts/calls.ts): statuses,
// newsletter list/directory, call reject and the calls list. All
// behind RequireAuth (the shared authed group) + the inventory's
// misc:* permission. Before S8 none of these were registered and a
// tenant user got the admin group's 403 "super-admin only".
//
// Envelopes mirror Lite: {code: "SUCCESS", message, results}.
func RegisterMiscRoutes(r fiber.Router, svc *service.MiscService) {
	statusRead := service.RequirePermission("misc", "status.read")
	channels := service.RequirePermission("misc", "channels.manage")
	callsReject := service.RequirePermission("misc", "calls.reject")
	accountsRead := service.RequirePermission("accounts", "read")

	r.Get("/misc/statuses", statusRead, func(c fiber.Ctx) error {
		res, err := svc.ListStatuses(c.Context(), service.SessionUserFromLocals(c),
			splitComma(c.Query("deviceIds")))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// Account privacy (Lite account.ts): accounts:read, not misc:*.
	// Registered here because MiscService already holds svc.User —
	// zero GOWA-owned file changes.
	r.Get("/devices/:deviceId/user/privacy", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.AccountPrivacy(c.Context(),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/newsletters", channels, func(c fiber.Ctx) error {
		res, err := svc.ListNewsletters(c.Context(),
			decodedParam(c, "deviceId"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/newsletters/directory", channels, func(c fiber.Ctx) error {
		limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
		res, err := svc.NewsletterDirectory(c.Context(),
			decodedParam(c, "deviceId"), requestConnectionID(c),
			service.NewsletterDirectoryQuery{
				View:         c.Query("view"),
				SearchText:   c.Query("search_text"),
				CountryCodes: c.Query("country_codes"),
				Categories:   c.Query("categories"),
				Cursor:       c.Query("cursor"),
				Limit:        limit,
			})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Post("/devices/:deviceId/call/reject", callsReject, func(c fiber.Ctx) error {
		var body struct {
			CallerJID string `json:"caller_jid"`
			CallID    string `json:"call_id"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return err
		}
		if err := svc.RejectCall(c.Context(),
			decodedParam(c, "deviceId"), requestConnectionID(c), body.CallerJID, body.CallID); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم رفض المكالمة"})
	})

	r.Get("/devices/:deviceId/calls", callsReject, func(c fiber.Ctx) error {
		limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
		offset, _ := strconv.Atoi(strings.TrimSpace(c.Query("offset")))
		res, err := svc.ListCalls(c.Context(),
			decodedParam(c, "deviceId"), requestConnectionID(c),
			limit, offset, c.Query("chat_jid"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
}
