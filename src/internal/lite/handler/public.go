package handler

import (
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Public landing routes (landing PR2, spec D-L5): NO auth — these
// are the pricing table, trial terms, and self-service signup the
// logged-out landing page consumes. They register on the /api
// group BEFORE the shared authed group and the admin group (see
// registerLiteAPI in cmd/rest.go): Fiber group middleware leaks
// onto routes registered after the group, so a public route
// mounted later would silently require a session (L-12/L-28).
//
// Responses carry only what the owner published: visible plans'
// display fields + the limits that are the offer, the trial terms,
// and — for signup — the caller's own new tenant/session. Internal
// plan names, tenant data, and other users never appear.

// publicPlanResponse is one landing pricing card: display fields
// (AR/EN, whichever the owner filled) + price + the limits the
// owner offers. The internal plan Name, is_trial, visible flag, and
// timestamps are deliberately absent.
type publicPlanResponse struct {
	ID                string `json:"id"`
	NameAR            string `json:"name_ar"`
	NameEN            string `json:"name_en"`
	FeaturesAR        string `json:"features_ar"`
	FeaturesEN        string `json:"features_en"`
	PriceAmount       int64  `json:"price_amount"` // integer minor units
	PriceCurrency     string `json:"price_currency"`
	PricePeriod       string `json:"price_period"`
	SortOrder         int    `json:"sort_order"`
	MaxDevices        int    `json:"max_devices"`
	MaxUsers          int    `json:"max_users"`
	StorageQuotaBytes int64  `json:"storage_quota_bytes"`
	DiskQuotaBytes    int64  `json:"disk_quota_bytes"`
	DurationDays      int    `json:"duration_days"`
}

func toPublicPlanResponse(p *store.Plan) publicPlanResponse {
	return publicPlanResponse{
		ID: p.ID, NameAR: p.NameAR, NameEN: p.NameEN,
		FeaturesAR: p.FeaturesAR, FeaturesEN: p.FeaturesEN,
		PriceAmount: p.PriceAmount, PriceCurrency: p.PriceCurrency,
		PricePeriod: p.PricePeriod, SortOrder: p.SortOrder,
		MaxDevices: p.MaxDevices, MaxUsers: p.MaxUsers,
		StorageQuotaBytes: p.StorageQuotaBytes,
		DiskQuotaBytes:    p.DiskQuotaBytes,
		DurationDays:      p.DurationDays,
	}
}

// publicTrialResponse is the trial offer for the landing CTA
// (spec D-L4/D-L5). Quota 0 = unlimited, the plan convention.
type publicTrialResponse struct {
	Enabled           bool  `json:"enabled"`
	DurationDays      int   `json:"duration_days"`
	MaxDevices        int   `json:"max_devices"`
	MaxUsers          int   `json:"max_users"`
	StorageQuotaBytes int64 `json:"storage_quota_bytes"`
	DiskQuotaBytes    int64 `json:"disk_quota_bytes"`
}

func toPublicTrialResponse(ts *store.TrialSettings) publicTrialResponse {
	return publicTrialResponse{
		Enabled: ts.Enabled, DurationDays: ts.DurationDays,
		MaxDevices: ts.MaxDevices, MaxUsers: ts.MaxUsers,
		StorageQuotaBytes: ts.StorageQuotaBytes,
		DiskQuotaBytes:    ts.DiskQuotaBytes,
	}
}

// RegisterPublicRoutes mounts GET /api/public/plans,
// GET /api/public/trial, and POST /api/public/signup on the Lite
// /api group (r). Signup auto-logs the new tenant admin in: the
// response mirrors login/setup ({code, message, results:{token,
// user}}) plus the new tenant and its trial terms, and sets the
// gowa_session cookie. Errors: 400 VALIDATION_ERROR, 403
// TRIAL_DISABLED, 409 USERNAME_TAKEN, 429 RATE_LIMITED with
// Retry-After (all via writeError).
func RegisterPublicRoutes(r fiber.Router, svc *service.PublicService) {
	r = gated(r) // F-14: every route must declare its gate
	public := r.Group("/public")

	public.Get("/plans", func(c fiber.Ctx) error {
		list, err := svc.ListLandingPlans(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		out := make([]publicPlanResponse, 0, len(list))
		for _, p := range list {
			out = append(out, toPublicPlanResponse(p))
		}
		return c.JSON(fiber.Map{"plans": out})
	})

	public.Get("/trial", func(c fiber.Ctx) error {
		ts, err := svc.TrialTerms(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(toPublicTrialResponse(ts))
	})

	public.Post("/signup", func(c fiber.Ctx) error {
		// Only the spec fields decode; anything else a client sends
		// (role, plan_id, tenant_id, is_super_admin, ...) is ignored
		// — signup always creates a fresh tenant + its admin.
		var req struct {
			TenantName  string `json:"tenant_name"`
			Username    string `json:"username"`
			Password    string `json:"password"`
			DisplayName string `json:"display_name"`
			// F-12: no email field — signup no longer collects one
			// (it was stored unverified and never used; there is no
			// mail sender). A client still sending email is ignored
			// like any other extra field.
		}
		if err := decodeJSON(c, &req); err != nil {
			return writeError(c, err)
		}
		res, err := svc.Signup(c.Context(), service.SignupInput{
			TenantName: req.TenantName, Username: req.Username,
			Password: req.Password, DisplayName: req.DisplayName,
		}, c.IP())
		if err != nil {
			return writeError(c, err)
		}
		service.SetSessionCookie(c, res.Token)
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "trial account created",
			"results": fiber.Map{
				"token": res.Token,
				"user":  toPublicUserResponse(res.SessionUser),
				"tenant": fiber.Map{
					"id":         res.Tenant.ID,
					"name":       res.Tenant.Name,
					"expires_at": formatTimePtr(res.Tenant.ExpiresAt),
				},
				"trial": fiber.Map{
					"duration_days":       res.Plan.DurationDays,
					"max_devices":         res.Plan.MaxDevices,
					"max_users":           res.Plan.MaxUsers,
					"storage_quota_bytes": res.Plan.StorageQuotaBytes,
					"disk_quota_bytes":    res.Plan.DiskQuotaBytes,
					"expires_at":          formatTimePtr(res.Tenant.ExpiresAt),
				},
			},
		})
	})
}
