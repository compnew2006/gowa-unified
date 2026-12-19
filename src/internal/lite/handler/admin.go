package handler

import (
	"strconv"
	"strings"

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

// planRequest is the super-admin plan create/update payload: limits
// plus the landing display fields (migration 016, spec D-L3).
// price_amount is integer minor units (14900 = 149.00).
type planRequest struct {
	Name string `json:"name"`
	// Limit fields are pointers and REQUIRED (Instinct item 9): an
	// absent limit used to read as 0 = unlimited, so a partial
	// payload silently un-limited a plan. Explicit 0 still means
	// unlimited (soft-limit decision); absent is a 400.
	MaxDevices        *int   `json:"max_devices"`
	MaxUsers          *int   `json:"max_users"`
	StorageQuotaBytes *int64 `json:"storage_quota_bytes"`
	DiskQuotaBytes    *int64 `json:"disk_quota_bytes"`
	DurationDays      *int   `json:"duration_days"`
	// Display fields are pointers: on PUT, an absent field preserves
	// the stored value, so older clients (the shipped admin UI sends
	// only name+limits) cannot silently wipe landing data. Explicit
	// zero values still clear/set.
	NameAR           *string `json:"name_ar"`
	NameEN           *string `json:"name_en"`
	FeaturesAR       *string `json:"features_ar"`
	FeaturesEN       *string `json:"features_en"`
	PriceAmount      *int64  `json:"price_amount"`
	PriceCurrency    *string `json:"price_currency"`
	PricePeriod      *string `json:"price_period"`
	VisibleOnLanding *bool   `json:"visible_on_landing"`
	SortOrder        *int    `json:"sort_order"`
	IsTrial          *bool   `json:"is_trial"`
	// Restricted-Blast knobs (migration 021) are OPTIONAL pointers:
	// absent means closed (create) / preserved (PUT), so older admin
	// clients cannot silently open or close Blast. Explicit invalid
	// values are rejected by plan validation. A blast cap of 0 means
	// FORBIDDEN, never unlimited (opposite of the quota fields).
	BlastEnabled                  *bool `json:"blast_enabled"`
	BlastDailyCapPerDevice        *int  `json:"blast_daily_cap_per_device"`
	BlastDailyCapTenant           *int  `json:"blast_daily_cap_tenant"`
	BlastMaxRecipientsPerCampaign *int  `json:"blast_max_recipients_per_campaign"`
}

// toPlan builds the plan to store. existing (PUT only, nil on
// create) supplies display-field values the payload omitted.
// validateLimits rejects absent limit fields (see planRequest).
func (req *planRequest) validateLimits() error {
	missing := []string{}
	if req.MaxDevices == nil {
		missing = append(missing, "max_devices")
	}
	if req.MaxUsers == nil {
		missing = append(missing, "max_users")
	}
	if req.StorageQuotaBytes == nil {
		missing = append(missing, "storage_quota_bytes")
	}
	if req.DiskQuotaBytes == nil {
		missing = append(missing, "disk_quota_bytes")
	}
	if req.DurationDays == nil {
		missing = append(missing, "duration_days")
	}
	if len(missing) > 0 {
		return &service.ValidationError{Msg: "plan limit fields are required (explicit 0 = unlimited): " + strings.Join(missing, ", ")}
	}
	return nil
}

func (req *planRequest) toPlan(existing *store.Plan) *store.Plan {
	p := &store.Plan{
		Name: req.Name, MaxDevices: *req.MaxDevices, MaxUsers: *req.MaxUsers,
		StorageQuotaBytes: *req.StorageQuotaBytes, DiskQuotaBytes: *req.DiskQuotaBytes,
		DurationDays: *req.DurationDays,
	}
	if existing != nil {
		p.NameAR, p.NameEN = existing.NameAR, existing.NameEN
		p.FeaturesAR, p.FeaturesEN = existing.FeaturesAR, existing.FeaturesEN
		p.PriceAmount, p.PriceCurrency, p.PricePeriod = existing.PriceAmount, existing.PriceCurrency, existing.PricePeriod
		p.VisibleOnLanding, p.SortOrder, p.IsTrial = existing.VisibleOnLanding, existing.SortOrder, existing.IsTrial
		p.BlastEnabled = existing.BlastEnabled
		p.BlastDailyCapPerDevice = existing.BlastDailyCapPerDevice
		p.BlastDailyCapTenant = existing.BlastDailyCapTenant
		p.BlastMaxRecipientsPerCampaign = existing.BlastMaxRecipientsPerCampaign
	}
	if req.NameAR != nil {
		p.NameAR = *req.NameAR
	}
	if req.NameEN != nil {
		p.NameEN = *req.NameEN
	}
	if req.FeaturesAR != nil {
		p.FeaturesAR = *req.FeaturesAR
	}
	if req.FeaturesEN != nil {
		p.FeaturesEN = *req.FeaturesEN
	}
	if req.PriceAmount != nil {
		p.PriceAmount = *req.PriceAmount
	}
	if req.PriceCurrency != nil {
		p.PriceCurrency = *req.PriceCurrency
	}
	if req.PricePeriod != nil {
		p.PricePeriod = *req.PricePeriod
	}
	if req.VisibleOnLanding != nil {
		p.VisibleOnLanding = *req.VisibleOnLanding
	}
	if req.SortOrder != nil {
		p.SortOrder = *req.SortOrder
	}
	if req.IsTrial != nil {
		p.IsTrial = *req.IsTrial
	}
	if req.BlastEnabled != nil {
		p.BlastEnabled = *req.BlastEnabled
	}
	if req.BlastDailyCapPerDevice != nil {
		p.BlastDailyCapPerDevice = *req.BlastDailyCapPerDevice
	}
	if req.BlastDailyCapTenant != nil {
		p.BlastDailyCapTenant = *req.BlastDailyCapTenant
	}
	if req.BlastMaxRecipientsPerCampaign != nil {
		p.BlastMaxRecipientsPerCampaign = *req.BlastMaxRecipientsPerCampaign
	}
	return p
}

// RegisterAdminRoutes mounts the super-admin routes on the Lite /api
// group (r): tenant CRUD, plan CRUD, trial settings, plan assignment
// and expiry — all under /api/admin/*.
func RegisterAdminRoutes(r fiber.Router, tenants *service.TenantService, plans *service.PlanService) {
	r = gated(r) // F-14: every route must declare its gate
	admin := r.Group("/admin")

	// --- Plans ---
	admin.Post("/plans", func(c fiber.Ctx) error {
		var req planRequest
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		if err := req.validateLimits(); err != nil {
			return writeError(c, err)
		}
		created, err := plans.CreatePlan(c.Context(), req.toPlan(nil))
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
		// gate_locked at the response level (the
		// LITE_BLAST_FEATURE_GATE activation lock) so the admin UI
		// can fail closed without inspecting a plan row; each plan
		// also carries it.
		return c.JSON(fiber.Map{"plans": out, "gate_locked": !service.BlastFeatureGateOpen()})
	})
	admin.Get("/plans/:id", func(c fiber.Ctx) error {
		p, err := plans.GetPlan(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toPlanResponse(p))
	})
	admin.Put("/plans/:id", func(c fiber.Ctx) error {
		var req planRequest
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		if err := req.validateLimits(); err != nil {
			return writeError(c, err)
		}
		existing, err := plans.GetPlan(c.Context(), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		updated, err := plans.UpdatePlan(c.Context(), c.Params("id"), req.toPlan(existing))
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

	// --- Trial settings (platform, spec D-L4) ---
	// Super-admin only via this group's guard: a tenant admin gets
	// 403, no session 401 (existing /api/admin semantics). Changes
	// affect new trials only — existing trial tenants keep their
	// snapshot plan row (spec D-L8).
	admin.Get("/trial-settings", func(c fiber.Ctx) error {
		ts, err := plans.GetTrialSettings(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toTrialSettingsResponse(ts))
	})
	admin.Put("/trial-settings", func(c fiber.Ctx) error {
		// Pointer fields: a partial PUT preserves omitted values —
		// full-replace would zero quotas to 0 = unlimited.
		var req struct {
			Enabled           *bool  `json:"enabled"`
			DurationDays      *int   `json:"duration_days"`
			MaxDevices        *int   `json:"max_devices"`
			MaxUsers          *int   `json:"max_users"`
			StorageQuotaBytes *int64 `json:"storage_quota_bytes"`
			DiskQuotaBytes    *int64 `json:"disk_quota_bytes"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		ts, err := plans.GetTrialSettings(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		if req.Enabled != nil {
			ts.Enabled = *req.Enabled
		}
		if req.DurationDays != nil {
			ts.DurationDays = *req.DurationDays
		}
		if req.MaxDevices != nil {
			ts.MaxDevices = *req.MaxDevices
		}
		if req.MaxUsers != nil {
			ts.MaxUsers = *req.MaxUsers
		}
		if req.StorageQuotaBytes != nil {
			ts.StorageQuotaBytes = *req.StorageQuotaBytes
		}
		if req.DiskQuotaBytes != nil {
			ts.DiskQuotaBytes = *req.DiskQuotaBytes
		}
		updated, err := plans.UpdateTrialSettings(c.Context(), ts)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toTrialSettingsResponse(updated))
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
			return writeError(c, err)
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
			return writeError(c, err)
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
			return writeError(c, err)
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

	// Super-admin recovery (F-12): reset a tenant ADMIN's password.
	// All of that admin's sessions are revoked in the same
	// transaction; a non-admin or another tenant's user is a 404.
	// Rate-limited per actor + IP (429 RATE_LIMITED).
	admin.Post("/tenants/:id/users/:userId/reset-password", func(c fiber.Ctx) error {
		var req struct {
			NewPassword string `json:"new_password"`
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		userID, err := strconv.ParseInt(c.Params("userId"), 10, 64)
		if err != nil {
			return writeError(c, store.ErrNotFound)
		}
		actor := service.SessionUserFromLocals(c)
		revoked, err := tenants.ResetTenantAdminPassword(c.Context(), actor.User.ID,
			c.Params("id"), userID, req.NewPassword, c.IP())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{
			"code": "SUCCESS", "message": "password reset",
			"results": fiber.Map{"revokedCount": revoked},
		})
	})
}
