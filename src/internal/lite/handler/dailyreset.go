// Daily-reset routes (Lite server/routes/account.ts): the accounts
// tab's «إعادة المسندة يومياً» panel. Registered from
// RegisterLifecycleRoutes on the shared authed group (the reset
// writes lifecycle events and LifecycleService holds the hub) —
// zero GOWA-owned file changes, the PR #117 pattern. Permission
// gates per Lite: GET accounts:read, PUT + run accounts:write;
// RequirePermission also denies the platform super-admin (R20). The
// session actor is passed through so the service can assert the
// per-user device allow-list (Lite assertDeviceAccess) on all three
// routes — permission alone is not device access.
package handler

import (
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// registerDailyResetRoutes mounts the 3 daily-reset routes.
func registerDailyResetRoutes(r fiber.Router, svc *service.LifecycleService) {
	accountsRead := service.RequirePermission("accounts", "read")
	accountsWrite := service.RequirePermission("accounts", "write")

	// GET /api/devices/:deviceId/daily-reset (accounts:read).
	// Defaults (disabled, hour 2, timezone "") when no row exists.
	r.Get("/devices/:deviceId/daily-reset", accountsRead, func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.GetDailyResetSettings(c.Context(),
			service.SessionUserFromLocals(c), deviceID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// PUT /api/devices/:deviceId/daily-reset (accounts:write).
	r.Put("/devices/:deviceId/daily-reset", accountsWrite, func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		var body service.DailyResetInput
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.UpdateDailyResetSettings(c.Context(),
			service.SessionUserFromLocals(c), deviceID, requestConnectionID(c), body)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// POST /api/devices/:deviceId/daily-reset/run (accounts:write):
	// reset now, regardless of the schedule.
	r.Post("/devices/:deviceId/daily-reset/run", accountsWrite, func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		res, err := svc.RunDailyResetNow(c.Context(),
			service.SessionUserFromLocals(c), deviceID, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
}
