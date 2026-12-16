package handler

import (
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Canned response routes (PR8): the Lite canned-responses surface
// (server/routes/canned-responses.ts). All behind RequireAuth (the
// shared authed group); the write routes carry the settings:write
// gate (PR9). GET is open to any logged-in user in Lite (R19: no
// permission gate — the inventory column is "auth: session" only);
// responses are team-global within the tenant (no owner filter — see
// service/canned.go).
//
// Envelopes mirror Lite: {code: "SUCCESS", message, results} — list
// results are a JSON array (never null); create 201s; update/delete
// answer 200 (delete results are {id}).

// RegisterCannedRoutes mounts the 4 canned-response routes on the Lite
// /api group (r): GET + POST /canned-responses, PUT + DELETE
// /canned-responses/:id.
func RegisterCannedRoutes(r fiber.Router, svc *service.CannedService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/canned-responses", func(c fiber.Ctx) error {
		list, err := svc.List(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": toCannedResponses(list)})
	})

	r.Post("/canned-responses", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body cannedBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		title, bodyText := "", ""
		if body.Title != nil {
			title = *body.Title
		}
		if body.Body != nil {
			bodyText = *body.Body
		}
		created, err := svc.Create(c.Context(), service.SessionUserFromLocals(c), title, bodyText)
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "تم إنشاء الرد الجاهز", "results": toCannedResponse(created),
		})
	})

	r.Put("/canned-responses/:id", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		id, err := parseCannedID(c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		var body cannedBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		updated, err := svc.Update(c.Context(), id, body.Title, body.Body)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "تم تحديث الرد الجاهز", "results": toCannedResponse(updated),
		})
	})

	r.Delete("/canned-responses/:id", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		id, err := parseCannedID(c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		if err := svc.Delete(c.Context(), id); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "تم حذف الرد الجاهز", "results": fiber.Map{"id": id},
		})
	})
}

// cannedBody is the JSON create/update body (Lite CannedResponseInput;
// update is Partial — a missing field keeps its value, which is why
// the fields are pointers here).
type cannedBody struct {
	Title *string `json:"title"`
	Body  *string `json:"body"`
}

// parseCannedID parses the :id param (Lite parsePositiveIntId): a
// positive integer, anything else is a 400.
func parseCannedID(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, &service.ValidationError{Msg: "invalid canned response id"}
	}
	return id, nil
}

// cannedResponse is the wire shape (Lite
// src/api/contracts/canned-responses.ts): timestamps are RFC3339
// strings, created_by is null when the author is gone.
type cannedResponse struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	CreatedBy     *int64 `json:"created_by"`
	CreatedByName string `json:"created_by_name"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

func toCannedResponse(r *store.CannedResponse) cannedResponse {
	if r == nil {
		return cannedResponse{}
	}
	return cannedResponse{
		ID: r.ID, Title: r.Title, Body: r.Body,
		CreatedBy: r.CreatedBy, CreatedByName: r.CreatedByName,
		CreatedAt: formatTime(r.CreatedAt), UpdatedAt: formatTime(r.UpdatedAt),
	}
}

func toCannedResponses(list []*store.CannedResponse) []cannedResponse {
	out := make([]cannedResponse, 0, len(list))
	for _, r := range list {
		out = append(out, toCannedResponse(r))
	}
	return out
}
