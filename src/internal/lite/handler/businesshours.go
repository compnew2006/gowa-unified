// Business-hours routes (PR13): the Lite business-hours routes, over
// the business-hours service. Mounted on the shared authed group behind
// RequireAuth (see registerLiteAPI in cmd/rest.go) — every route is
// tenant-scoped by the session, and cross-tenant reads are 404, never
// 403. Permission gates per the inventory (Lite
// server/routes/business-hours.ts): GET accounts:read, PUT
// accounts:write.
package handler

import (
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// RegisterBusinessHoursRoutes mounts the 2 PR13 routes.
func RegisterBusinessHoursRoutes(r fiber.Router, svc *service.BusinessHoursService) {
	r = gated(r) // F-14: every route must declare its gate
	// GET /api/accounts/:deviceId/business-hours (Lite
	// business-hours.ts — accounts:read). Returns the library
	// defaults for a device with no saved row.
	r.Get("/accounts/:deviceId/business-hours", service.RequirePermission("accounts", "read"), func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.GetSettings(c.Context(), service.SessionUserFromLocals(c), deviceID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// PUT /api/accounts/:deviceId/business-hours (Lite
	// business-hours.ts — accounts:write).
	r.Put("/accounts/:deviceId/business-hours", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		var body store.BusinessHoursSettingsInput
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.UpdateSettings(c.Context(), service.SessionUserFromLocals(c), deviceID, requestConnectionID(c), body)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS",
			"message": "تم حفظ إعدادات ساعات العمل والرد التلقائي", "results": res})
	})
}
