package handler

import (
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// User routes (PR9): the Lite user CRUD surface
// (server/routes/auth.ts + server/services/auth-users-handlers.ts).
// Ratings routes are EXCLUDED (PR12 owns them). All behind
// RequireAuth (the shared authed group); gates per the inventory:
// GET users:read, POST/PATCH users:write, DELETE users:delete.
// Envelopes mirror Lite: {code: "SUCCESS", message, results} — list
// results are a JSON array (never null); create 201s; update/delete
// answer 200 (delete results are {id}).

// RegisterUserRoutes mounts the user routes on the Lite /api group (r).
func RegisterUserRoutes(r fiber.Router, svc *service.UserService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/users", service.RequirePermission("users", "read"), func(c fiber.Ctx) error {
		list, err := svc.ListUsers(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		results := make([]publicUserResponse, 0, len(list))
		for _, su := range list {
			results = append(results, toPublicUserResponse(su))
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": results})
	})

	r.Post("/users", service.RequirePermission("users", "write"), func(c fiber.Ctx) error {
		var body userCreateBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		created, err := svc.CreateUser(c.Context(), service.SessionUserFromLocals(c), service.UserCreateInput{
			Username:         strings.TrimSpace(body.Username),
			DisplayName:      strings.TrimSpace(body.DisplayName),
			Password:         body.Password,
			Role:             body.Role,
			RoleID:           body.RoleID,
			AllowedDeviceIDs: body.AllowedDeviceIDs,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "user created", "results": toPublicUserResponse(created),
		})
	})

	r.Patch("/users/:id", service.RequirePermission("users", "write"), func(c fiber.Ctx) error {
		id, err := parseUserID(c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		var body userUpdateBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		updated, err := svc.UpdateUser(c.Context(), service.SessionUserFromLocals(c), id, service.UserUpdateInput{
			DisplayName:      body.DisplayName,
			Role:             body.Role,
			RoleID:           body.RoleID,
			AllowedDeviceIDs: body.AllowedDeviceIDs,
			IsActive:         body.IsActive,
			Password:         body.Password,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "user updated", "results": toPublicUserResponse(updated),
		})
	})

	r.Delete("/users/:id", service.RequirePermission("users", "delete"), func(c fiber.Ctx) error {
		id, err := parseUserID(c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		if err := svc.DeleteUser(c.Context(), service.SessionUserFromLocals(c), id); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "user deleted", "results": fiber.Map{"id": id},
		})
	})
}

// userCreateBody is the JSON create body (Lite createUserBodySchema);
// role is the legacy "admin" | "agent" enum, role_id is preferred.
type userCreateBody struct {
	Username         string   `json:"username"`
	DisplayName      string   `json:"display_name"`
	Password         string   `json:"password"`
	Role             *string  `json:"role"`
	RoleID           *int64   `json:"role_id"`
	AllowedDeviceIDs []string `json:"allowed_device_ids"`
}

// userUpdateBody is the JSON update body (Lite updateUserBodySchema);
// every field is optional and a missing field keeps its value.
type userUpdateBody struct {
	DisplayName      *string   `json:"display_name"`
	Role             *string   `json:"role"`
	RoleID           *int64    `json:"role_id"`
	AllowedDeviceIDs *[]string `json:"allowed_device_ids"`
	IsActive         *bool     `json:"is_active"`
	Password         *string   `json:"password"`
}

// parseUserID parses the :id param (Lite parsePositiveIntId): a
// positive integer, anything else is a 400.
func parseUserID(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, &service.ValidationError{Msg: "invalid user id"}
	}
	return id, nil
}
