package handler

import (
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Role routes (PR9): the Lite role + permission surface
// (server/routes/roles.ts + server/db/auth-roles.ts). All behind
// RequireAuth (the shared authed group); gates per the inventory:
// GET /api/permissions and GET /api/roles — any of roles:read |
// users:read | users:write; POST/PATCH roles:write; DELETE
// roles:delete. Envelopes mirror Lite: {code: "SUCCESS", message,
// results} — list results are a JSON array (never null); create 201s;
// update/delete answer 200 (delete results are {id}).

// RegisterRoleRoutes mounts the role routes on the Lite /api group (r).
func RegisterRoleRoutes(r fiber.Router, svc *service.RoleService) {
	r = gated(r) // F-14: every route must declare its gate
	// The catalog endpoint and the role list share Lite's
	// requireAnyPermission(['roles:read', 'users:read',
	// 'users:write']) gate.
	anyRoleRead := service.RequireAnyPermission("roles:read", "users:read", "users:write")

	r.Get("/permissions", anyRoleRead, func(c fiber.Ctx) error {
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok", "results": toPermissionGroups(service.PermissionGroups()),
		})
	})

	r.Get("/roles", anyRoleRead, func(c fiber.Ctx) error {
		list, err := svc.ListRoles(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": toRoleRecords(list)})
	})

	r.Post("/roles", service.RequirePermission("roles", "write"), func(c fiber.Ctx) error {
		var body roleCreateBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		created, err := svc.CreateRole(c.Context(), service.SessionUserFromLocals(c), service.RoleInput{
			Name:        strings.TrimSpace(body.Name),
			Description: strings.TrimSpace(body.Description),
			Permissions: body.Permissions,
			IsDefault:   body.IsDefault,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "role created", "results": toRoleRecord(created),
		})
	})

	r.Patch("/roles/:id", service.RequirePermission("roles", "write"), func(c fiber.Ctx) error {
		id, err := parseRoleID(c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		var body roleUpdateBody
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		updated, err := svc.UpdateRole(c.Context(), service.SessionUserFromLocals(c), id, service.RolePatch{
			Name:        body.Name,
			Description: body.Description,
			Permissions: body.Permissions,
			IsDefault:   body.IsDefault,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "role updated", "results": toRoleRecord(updated),
		})
	})

	r.Delete("/roles/:id", service.RequirePermission("roles", "delete"), func(c fiber.Ctx) error {
		id, err := parseRoleID(c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		if err := svc.DeleteRole(c.Context(), service.SessionUserFromLocals(c), id); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "role deleted", "results": fiber.Map{"id": id},
		})
	})
}

// roleCreateBody is the JSON create body (Lite createRoleBodySchema).
type roleCreateBody struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	IsDefault   bool     `json:"is_default"`
}

// roleUpdateBody is the JSON update body (Lite updateRoleBodySchema);
// every field is optional and a missing field keeps its value.
type roleUpdateBody struct {
	Name        *string   `json:"name"`
	Description *string   `json:"description"`
	Permissions *[]string `json:"permissions"`
	IsDefault   *bool     `json:"is_default"`
}

// parseRoleID parses the :id param (Lite parsePositiveIntId): a
// positive integer, anything else is a 400.
func parseRoleID(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, &service.ValidationError{Msg: "invalid role id"}
	}
	return id, nil
}

// --- Wire shapes (Lite's PermissionGroup + RoleRecord) ---

type permissionDefinitionResponse struct {
	Key      string `json:"key"`
	Resource string `json:"resource"`
	Action   string `json:"action"`
}

type permissionGroupResponse struct {
	Resource    string                         `json:"resource"`
	Permissions []permissionDefinitionResponse `json:"permissions"`
}

func toPermissionGroups(groups []service.PermissionGroup) []permissionGroupResponse {
	out := make([]permissionGroupResponse, 0, len(groups))
	for _, g := range groups {
		perms := make([]permissionDefinitionResponse, 0, len(g.Permissions))
		for _, p := range g.Permissions {
			perms = append(perms, permissionDefinitionResponse{Key: p.Key, Resource: p.Resource, Action: p.Action})
		}
		out = append(out, permissionGroupResponse{Resource: g.Resource, Permissions: perms})
	}
	return out
}

type roleResponse struct {
	ID          int64    `json:"id"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	IsSystem    bool     `json:"is_system"`
	IsDefault   bool     `json:"is_default"`
	Permissions []string `json:"permissions"`
	UserCount   int      `json:"user_count"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

func toRoleRecord(rec *store.RoleRecord) roleResponse {
	perms := rec.Permissions
	if perms == nil {
		perms = []string{}
	}
	return roleResponse{
		ID: rec.ID, Slug: rec.Slug, Name: rec.Name, Description: rec.Description,
		IsSystem: rec.IsSystem, IsDefault: rec.IsDefault, Permissions: perms,
		UserCount: rec.UserCount,
		CreatedAt: formatTime(rec.CreatedAt), UpdatedAt: formatTime(rec.UpdatedAt),
	}
}

func toRoleRecords(list []*store.RoleRecord) []roleResponse {
	out := make([]roleResponse, 0, len(list))
	for _, rec := range list {
		out = append(out, toRoleRecord(rec))
	}
	return out
}
