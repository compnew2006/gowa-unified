package handler

import (
	"strconv"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Gateway-connection routes (PR4, inventory gateway-connections.ts):
// the tenant-owned gateway registry. All routes are mounted behind
// RequireAuth (see registerLiteAPI); permission checks
// (settings:read/write, PR9) apply per the inventory — GET is
// settings:read, everything else settings:write.
//
// Probing is IMPLICIT on save (Lite's decided rule): POST/PATCH run a
// probe on the effective values and reject a failed probe with 400
// CONNECTION_PROBE_FAILED. POST /:id/test is interactive only (it
// updates the stored status); POST /test probes candidate values
// before a connection exists, without writing anything.
//
// Passwords and webhook secrets never leave the server: every response
// carries the public view (has_password / has_webhook_secret only).

func toGatewayResponse(v *service.GatewayConnectionView) fiber.Map {
	return fiber.Map{
		"id": v.ID, "tenant_id": v.TenantID, "name": v.Name, "url": v.URL,
		"username": v.Username, "has_password": v.HasPassword,
		"has_webhook_secret": v.HasWebhookSecret, "enabled": v.Enabled,
		"status": v.Status, "last_error": v.LastError,
		"last_checked_at": v.LastCheckedAt,
		"created_at":      v.CreatedAt, "updated_at": v.UpdatedAt,
	}
}

func toProbeResponse(probe service.ProbeResult) fiber.Map {
	code := "SUCCESS"
	if !probe.OK {
		code = probe.Code
		if code == "" {
			code = "FAILED"
		}
	}
	message := "connected successfully"
	if probe.OK {
		message = "connected successfully (" + strconv.Itoa(probe.DevicesCount) + " accounts)"
	} else if probe.Error != "" {
		message = probe.Error
	} else {
		message = "connection failed"
	}
	results := fiber.Map{
		"ok": probe.OK, "devicesCount": probe.DevicesCount,
	}
	if probe.Info != nil {
		results["info"] = fiber.Map{
			"version": probe.Info.Version, "os": probe.Info.OS,
			"base_path":      probe.Info.BasePath,
			"max_file_size":  probe.Info.MaxFileSize,
			"max_video_size": probe.Info.MaxVideoSize,
			"max_image_size": probe.Info.MaxImageSize,
		}
	}
	if probe.Error != "" {
		results["error"] = probe.Error
	}
	if probe.Code != "" {
		results["code"] = probe.Code
	}
	return fiber.Map{"code": code, "message": message, "results": results}
}

// RegisterGatewayRoutes mounts the Lite gateway-connection routes on the
// Lite /api group (r).
func RegisterGatewayRoutes(r fiber.Router, svc *service.GatewayService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/settings/gateways", service.RequirePermission("settings", "read"), func(c fiber.Ctx) error {
		connections, err := svc.ListConnections(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		results := make([]fiber.Map, 0, len(connections))
		for _, conn := range connections {
			results = append(results, toGatewayResponse(conn))
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": results})
	})

	r.Post("/settings/gateways", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			Name          string `json:"name"`
			URL           string `json:"url"`
			Username      string `json:"username"`
			Password      string `json:"password"`
			WebhookSecret string `json:"webhook_secret"`
			Enabled       *bool  `json:"enabled"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		enabled := true
		if body.Enabled != nil {
			enabled = *body.Enabled
		}
		created, err := svc.CreateConnection(c.Context(), service.GatewayConnectionInput{
			Name: body.Name, URL: body.URL, Username: body.Username,
			Password: body.Password, WebhookSecret: body.WebhookSecret, Enabled: enabled,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "connection created", "results": toGatewayResponse(created),
		})
	})

	// Interactive probe for a NEW connection (no id yet): candidate
	// values only — never merged with any saved connection, never
	// written to the DB.
	r.Post("/settings/gateways/test", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			URL      string `json:"url"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		probe, err := svc.TestCandidate(c.Context(), service.GatewayConnectionInput{
			URL: body.URL, Username: body.Username, Password: body.Password,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toProbeResponse(probe))
	})

	r.Patch("/settings/gateways/:id", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			Name          *string `json:"name"`
			URL           *string `json:"url"`
			Username      *string `json:"username"`
			Password      *string `json:"password"`
			WebhookSecret *string `json:"webhook_secret"`
			Enabled       *bool   `json:"enabled"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		updated, err := svc.UpdateConnection(c.Context(), c.Params("id"), service.GatewayConnectionPatch{
			Name: body.Name, URL: body.URL, Username: body.Username,
			Password: body.Password, WebhookSecret: body.WebhookSecret, Enabled: body.Enabled,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "connection updated", "results": toGatewayResponse(updated),
		})
	})

	r.Delete("/settings/gateways/:id", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		if err := svc.DeleteConnection(c.Context(), c.Params("id")); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "connection deleted",
			"results": fiber.Map{"id": c.Params("id")},
		})
	})

	r.Post("/settings/gateways/:id/test", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			URL      *string `json:"url"`
			Username *string `json:"username"`
			Password *string `json:"password"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		probe, err := svc.TestConnection(c.Context(), c.Params("id"), body.URL, body.Username, body.Password)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toProbeResponse(probe))
	})

	r.Post("/settings/gateways/:id/enable", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		updated, err := svc.SetConnectionEnabled(c.Context(), c.Params("id"), true)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "connection enabled", "results": toGatewayResponse(updated),
		})
	})

	r.Post("/settings/gateways/:id/disable", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		updated, err := svc.SetConnectionEnabled(c.Context(), c.Params("id"), false)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "connection disabled", "results": toGatewayResponse(updated),
		})
	})
}
