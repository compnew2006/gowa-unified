package handler

import (
	"encoding/json"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Device routes (PR4, inventory devices.ts): the Lite devices/accounts
// surface. All routes are mounted behind RequireAuth (see
// registerLiteAPI); permission checks (accounts:read/write, PR9) apply
// per the inventory — GET /unified/accounts is Lite's ten-key any-of
// gate (fix round 1, I4, NOT R19 auth-only),
// GET /users/assignable-accounts is any-permission users:read |
// users:write | accounts:assign.
//
// Connection routing mirrors Lite's readRequestConnectionId: an
// explicit ?connection_id= (or body connection_id) routes a call to a
// remote gateway; without one the embedded device manager (the default
// connection, spec D8) answers first and the service resolves a remote
// device's connection server-side (fix round 1, I2) — the vendored UI
// never sends connection_id.

// requestConnectionID returns the routed connection for a call: the
// ?connection_id= query param first, then a connection_id field in a
// JSON body (Lite middleware/auth.ts readRequestConnectionId).
func requestConnectionID(c fiber.Ctx) string {
	if q := strings.TrimSpace(c.Query("connection_id")); q != "" {
		return q
	}
	if len(c.Body()) > 0 {
		var body struct {
			ConnectionID string `json:"connection_id"`
		}
		if err := json.Unmarshal(c.Body(), &body); err == nil {
			return strings.TrimSpace(body.ConnectionID)
		}
	}
	return ""
}

func toDeviceResponse(d service.DeviceInfo) fiber.Map {
	return fiber.Map{
		"id": d.ID, "gateway_device_id": d.GatewayDeviceID,
		"phone_number": d.PhoneNumber, "display_name": d.DisplayName,
		"alias": d.Alias, "resolved_name": d.ResolvedName, "state": d.State,
		"jid": d.JID, "created_at": formatTime(d.CreatedAt),
		"connection_id": d.ConnectionID, "connection_name": d.ConnectionName,
		"source": d.Source, "connection_status": d.ConnectionStatus,
	}
}

func toAccountResponse(a service.AccountSummary) fiber.Map {
	var phone, jid any
	if a.PhoneNumber != nil {
		phone = *a.PhoneNumber
	}
	if a.JID != nil {
		jid = *a.JID
	}
	return fiber.Map{
		"id": a.ID, "display_name": a.DisplayName, "phone_number": phone,
		"state": a.State, "jid": jid,
		"connection_id": a.ConnectionID, "connection_name": a.ConnectionName,
		"source": a.Source, "connection_status": a.ConnectionStatus,
	}
}

// RegisterDeviceRoutes mounts the Lite device/account routes on the
// Lite /api group (r).
func RegisterDeviceRoutes(r fiber.Router, svc *service.DeviceService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/devices", service.RequirePermission("accounts", "read"), func(c fiber.Ctx) error {
		devices, connErrs, err := svc.ListDevices(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		results := make([]fiber.Map, 0, len(devices))
		for _, d := range devices {
			results = append(results, toDeviceResponse(d))
		}
		if connErrs == nil {
			connErrs = []service.ConnectionError{}
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok", "results": results,
			"connection_errors": connErrs,
		})
	})

	r.Post("/devices", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		var body struct {
			DeviceID    string `json:"device_id"`
			DisplayName string `json:"display_name"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		created, err := svc.CreateDevice(c.Context(), service.SessionUserFromLocals(c), body.DeviceID, body.DisplayName, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "device added", "results": toDeviceResponse(*created),
		})
	})

	// Adoption of a pre-existing external-gateway device: discovery
	// lists the caller's own connections' unmapped live devices
	// (?connection_id= scopes it), adopt maps one to the tenant.
	// accounts:write for both — it is the tenant-admin migration flow,
	// and discovery exposes unadopted numbers/JIDs. Registered before
	// the /devices/:id routes so "unadopted"/"adopt" are never read
	// as a device id here.
	r.Get("/devices/unadopted", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		devices, connErrs, err := svc.ListUnadoptedDevices(c.Context(), service.SessionUserFromLocals(c), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		results := make([]fiber.Map, 0, len(devices))
		for _, d := range devices {
			results = append(results, toDeviceResponse(d))
		}
		if connErrs == nil {
			connErrs = []service.ConnectionError{}
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok", "results": results,
			"connection_errors": connErrs,
		})
	})

	r.Post("/devices/adopt", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		var body struct {
			DeviceID    string `json:"device_id"`
			DisplayName string `json:"display_name"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		adopted, already, err := svc.AdoptDevice(c.Context(), service.SessionUserFromLocals(c), requestConnectionID(c), body.DeviceID, body.DisplayName)
		if err != nil {
			return writeError(c, err)
		}
		status := fiber.StatusCreated
		message := "device adopted"
		if already {
			status = fiber.StatusOK
			message = "device already adopted"
		}
		return c.Status(status).JSON(fiber.Map{
			"code": "SUCCESS", "message": message, "results": toDeviceResponse(*adopted),
		})
	})

	r.Patch("/devices/:id/alias", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		var body struct {
			Alias string `json:"alias"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		deviceID, alias, err := svc.SetAlias(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), body.Alias, requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "device alias updated",
			"results": fiber.Map{"device_id": deviceID, "alias": alias},
		})
	})

	r.Delete("/devices/:id", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		if err := svc.DeleteDevice(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), requestConnectionID(c)); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "device deleted"})
	})

	r.Get("/devices/:id/login", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		id := decodedParam(c, "id")
		connectionID := requestConnectionID(c)
		qr, err := svc.LoginQR(c.Context(), service.SessionUserFromLocals(c), id, connectionID)
		if err != nil {
			return writeError(c, err)
		}
		// The qr_link points at our own qr-image route (the browser
		// fetches it with the session, like Lite's signed link): the
		// login path with "/login" swapped for "/qr-image", keeping
		// the ?connection_id= for remote logins.
		qrLink := strings.TrimSuffix(c.Path(), "/login") + "/qr-image"
		if connectionID != "" {
			qrLink += "?connection_id=" + connectionID
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{
				"device_id": qr.DeviceID, "qr_link": qrLink, "qr_duration": qr.QRDuration,
			},
		})
	})

	r.Post("/devices/:id/login/code", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		var body struct {
			Phone string `json:"phone"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		code, err := svc.LoginCode(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), requestConnectionID(c), body.Phone)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"device_id": code.DeviceID, "pair_code": code.PairCode},
		})
	})

	r.Post("/devices/:id/logout", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		if err := svc.Logout(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), requestConnectionID(c)); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "device logged out"})
	})

	r.Post("/devices/:id/reconnect", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		if err := svc.Reconnect(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), requestConnectionID(c)); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "reconnect requested"})
	})

	r.Get("/devices/:id/status", service.RequirePermission("accounts", "read"), func(c fiber.Ctx) error {
		status, err := svc.Status(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{
				"device_id": status.DeviceID, "is_connected": status.IsConnected,
				"is_logged_in": status.IsLoggedIn, "is_business": status.IsBusiness,
			},
		})
	})

	r.Get("/devices/:id/qr-image", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		contentType, data, err := svc.QRImage(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "id"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		c.Set(fiber.HeaderContentType, contentType)
		return c.Send(data)
	})

	// Lite devices.ts:37-50 — the ten-key any-of gate (fix round 1,
	// I4). A user holding none of the ten keys gets 403; any one
	// passes.
	r.Get("/unified/accounts", service.RequireAnyPermission(
		"accounts:read", "accounts:assign", "chats:read", "schedules:read", "groups:read",
		"misc:status.read", "misc:channels.manage", "misc:calls.reject", "users:read", "users:write",
	), func(c fiber.Ctx) error {
		accounts, err := svc.ListUnifiedAccounts(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		results := make([]fiber.Map, 0, len(accounts))
		for _, a := range accounts {
			results = append(results, toAccountResponse(a))
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": results})
	})

	r.Get("/users/assignable-accounts", service.RequireAnyPermission("users:read", "users:write", "accounts:assign"), func(c fiber.Ctx) error {
		catalog, err := svc.ListAssignableAccounts(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		accounts := make([]fiber.Map, 0, len(catalog.Accounts))
		for _, a := range catalog.Accounts {
			accounts = append(accounts, toAccountResponse(a))
		}
		results := fiber.Map{
			"gowa_reachable":    catalog.GowaReachable,
			"connection_errors": catalog.ConnectionErrors,
			"accounts":          accounts,
		}
		if catalog.ErrorMessage != "" {
			results["error_message"] = catalog.ErrorMessage
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": results})
	})
}
