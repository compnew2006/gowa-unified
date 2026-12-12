package handler

import (
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Super-admin routes (spec D20/R-T8) — platform scope, under /api/admin.
//
// SECURITY (PR3): this group is guarded by RequireAuth +
// RequireSuperAdmin, wired in registerLiteAPI (src/cmd/rest.go) — the
// single seam that closed the PR2 interim where /api/admin was
// unauthenticated. A request with no session gets 401; a tenant user
// gets 403; only the platform super-admin reaches these handlers.

// RegisterAdminRoutes mounts the super-admin routes on the Lite /api
// group (r): tenant CRUD, plan CRUD, plan assignment and expiry — all
// under /api/admin/*.
func RegisterAdminRoutes(r fiber.Router, tenants *service.TenantService, plans *service.PlanService) {
	admin := r.Group("/admin")

	// --- Plans ---
	admin.Post("/plans", func(c fiber.Ctx) error {
		var req struct {
			Name              string `json:"name"`
			MaxDevices        int    `json:"max_devices"`
			MaxUsers          int    `json:"max_users"`
			StorageQuotaBytes int64  `json:"storage_quota_bytes"`
			DiskQuotaBytes    int64  `json:"disk_quota_bytes"`
			DurationDays      int    `json:"duration_days"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return err
		}
		created, err := plans.CreatePlan(c.Context(), &store.Plan{
			Name: req.Name, MaxDevices: req.MaxDevices, MaxUsers: req.MaxUsers,
			StorageQuotaBytes: req.StorageQuotaBytes, DiskQuotaBytes: req.DiskQuotaBytes, DurationDays: req.DurationDays,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(toPlanResponse(created))
	})
	admin.Get("/plans", func(c fiber.Ctx) error {
		list, err := plans.ListPlans(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		out := make([]planResponse, 0, len(list))
		for _, p := range list {
			out = append(out, toPlanResponse(p))
		}
		return c.JSON(fiber.Map{"plans": out})
	})
	admin.Get("/plans/:id", func(c fiber.Ctx) error {
		p, err := plans.GetPlan(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toPlanResponse(p))
	})
	admin.Put("/plans/:id", func(c fiber.Ctx) error {
		var req struct {
			Name              string `json:"name"`
			MaxDevices        int    `json:"max_devices"`
			MaxUsers          int    `json:"max_users"`
			StorageQuotaBytes int64  `json:"storage_quota_bytes"`
			DiskQuotaBytes    int64  `json:"disk_quota_bytes"`
			DurationDays      int    `json:"duration_days"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return err
		}
		updated, err := plans.UpdatePlan(c.Context(), c.Params("id"), &store.Plan{
			Name: req.Name, MaxDevices: req.MaxDevices, MaxUsers: req.MaxUsers,
			StorageQuotaBytes: req.StorageQuotaBytes, DiskQuotaBytes: req.DiskQuotaBytes, DurationDays: req.DurationDays,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toPlanResponse(updated))
	})
	admin.Delete("/plans/:id", func(c fiber.Ctx) error {
		if err := plans.DeletePlan(c.Context(), c.Params("id")); err != nil {
			return writeError(c, err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	})

	// --- Tenants ---
	admin.Post("/tenants", func(c fiber.Ctx) error {
		var req struct {
			Name             string  `json:"name"`
			PlanID           string  `json:"plan_id"`
			ExpiresAt        *string `json:"expires_at"`
			AdminUsername    string  `json:"admin_username"`
			AdminPassword    string  `json:"admin_password"`
			AdminDisplayName string  `json:"admin_display_name"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return err
		}
		expires, err := parseTimePtr(req.ExpiresAt)
		if err != nil {
			return writeError(c, err)
		}
		// With admin credentials this creates the tenant AND its first
		// admin atomically; without them it creates a bare tenant (the
		// admin can be added by PR9's user routes).
		if req.AdminUsername != "" {
			tenant, admin, err := tenants.CreateTenantWithAdmin(
				c.Context(), req.Name, req.PlanID, expires,
				req.AdminUsername, req.AdminPassword, req.AdminDisplayName)
			if err != nil {
				return writeError(c, err)
			}
			return c.Status(fiber.StatusCreated).JSON(fiber.Map{
				"tenant": toTenantResponse(tenant),
				"admin":  toUserResponse(admin),
			})
		}
		tenant, err := tenants.CreateTenant(c.Context(), req.Name, req.PlanID, expires)
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(toTenantResponse(tenant))
	})
	admin.Get("/tenants", func(c fiber.Ctx) error {
		list, err := tenants.ListTenants(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		out := make([]tenantResponse, 0, len(list))
		for _, t := range list {
			out = append(out, toTenantResponse(t))
		}
		return c.JSON(fiber.Map{"tenants": out})
	})
	admin.Get("/tenants/:id", func(c fiber.Ctx) error {
		t, err := tenants.GetTenant(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toTenantResponse(t))
	})
	admin.Delete("/tenants/:id", func(c fiber.Ctx) error {
		if err := tenants.DeleteTenant(c.Context(), c.Params("id")); err != nil {
			return writeError(c, err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	})
	admin.Put("/tenants/:id/plan", func(c fiber.Ctx) error {
		var req struct {
			PlanID string `json:"plan_id"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return err
		}
		if err := tenants.AssignPlan(c.Context(), c.Params("id"), req.PlanID); err != nil {
			return writeError(c, err)
		}
		t, err := tenants.GetTenant(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toTenantResponse(t))
	})
	admin.Put("/tenants/:id/expiry", func(c fiber.Ctx) error {
		var req struct {
			ExpiresAt *string `json:"expires_at"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return err
		}
		expires, err := parseTimePtr(req.ExpiresAt)
		if err != nil {
			return writeError(c, err)
		}
		if err := tenants.ExtendExpiry(c.Context(), c.Params("id"), expires); err != nil {
			return writeError(c, err)
		}
		t, err := tenants.GetTenant(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toTenantResponse(t))
	})
	admin.Get("/tenants/:id/users", func(c fiber.Ctx) error {
		users, err := tenants.ListTenantUsers(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		out := make([]userResponse, 0, len(users))
		for _, u := range users {
			out = append(out, toUserResponse(u))
		}
		return c.JSON(fiber.Map{"users": out})
	})
}
