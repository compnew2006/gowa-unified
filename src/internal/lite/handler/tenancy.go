// Package handler is the Gowa-Lite HTTP transport (REST handlers under /api).
//
// Error mapping (shared by tenancy.go and admin.go): store.ErrNotFound →
// 404 (spec D16/R-T4 — cross-tenant access is a 404, never a 403);
// *service.QuotaError → 409 QUOTA_EXCEEDED; *service.TenantExpiredError →
// 403 TENANT_EXPIRED; service.ErrNoPlan → 409 NO_PLAN;
// *service.ValidationError → 400 VALIDATION_ERROR;
// service.ErrForbidden → 403 FORBIDDEN (schedule ownership rule, PR7);
// *service.GatewayError → its status + code (gateway registry / remote
// calls); anything else → 500.
package handler

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// writeError renders a service/store error as a stable JSON error body.
func writeError(c fiber.Ctx, err error) error {
	var qErr *service.QuotaError
	var expErr *service.TenantExpiredError
	var valErr *service.ValidationError
	var gwErr *service.GatewayError
	switch {
	case errors.Is(err, store.ErrNotFound):
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"code": "NOT_FOUND", "message": "not found",
		})
	case errors.As(err, &qErr):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "QUOTA_EXCEEDED", "message": qErr.Error(),
		})
	case errors.As(err, &gwErr):
		status := gwErr.Status
		if status == 0 {
			status = fiber.StatusBadGateway
		}
		return c.Status(status).JSON(fiber.Map{
			"code": gwErr.Code, "message": gwErr.Msg,
		})
	case errors.As(err, &expErr):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "TENANT_EXPIRED", "message": expErr.Error(),
		})
	case errors.Is(err, service.ErrNoPlan):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "NO_PLAN", "message": err.Error(),
		})
	case errors.As(err, &valErr):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "VALIDATION_ERROR", "message": valErr.Error(),
		})
	case errors.Is(err, service.ErrForbidden):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "FORBIDDEN", "message": "not allowed to manage this schedule",
		})
	case errors.Is(err, service.ErrSendInProgress):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "SEND_ALREADY_IN_PROGRESS", "message": err.Error(),
		})
	case errors.Is(err, service.ErrIdempotencyConflict):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "IDEMPOTENCY_KEY_CONFLICT", "message": err.Error(),
		})
	default:
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"code": "INTERNAL_ERROR", "message": err.Error(),
		})
	}
}

// decodeJSON parses a request body, or answers 400 when it is not valid JSON.
func decodeJSON(c fiber.Ctx, dst any) error {
	if len(c.Body()) == 0 {
		return nil
	}
	if err := json.Unmarshal(c.Body(), dst); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "VALIDATION_ERROR", "message": "invalid JSON body",
		})
	}
	return nil
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatTime(*t)
	return &s
}

func parseTimePtr(s *string) (*time.Time, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		return nil, &service.ValidationError{Msg: "expires_at must be an RFC3339 timestamp"}
	}
	return &t, nil
}

// --- Response shapes (password hashes are never rendered) ---

type planResponse struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	MaxDevices        int    `json:"max_devices"`
	MaxUsers          int    `json:"max_users"`
	StorageQuotaBytes int64  `json:"storage_quota_bytes"`
	DurationDays      int    `json:"duration_days"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
}

func toPlanResponse(p *store.Plan) planResponse {
	return planResponse{
		ID: p.ID, Name: p.Name, MaxDevices: p.MaxDevices, MaxUsers: p.MaxUsers,
		StorageQuotaBytes: p.StorageQuotaBytes, DurationDays: p.DurationDays,
		CreatedAt: formatTime(p.CreatedAt), UpdatedAt: formatTime(p.UpdatedAt),
	}
}

type tenantResponse struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	PlanID    string  `json:"plan_id"`
	ExpiresAt *string `json:"expires_at"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

func toTenantResponse(t *store.Tenant) tenantResponse {
	return tenantResponse{
		ID: t.ID, Name: t.Name, PlanID: t.PlanID,
		ExpiresAt: formatTimePtr(t.ExpiresAt),
		CreatedAt: formatTime(t.CreatedAt), UpdatedAt: formatTime(t.UpdatedAt),
	}
}

type userResponse struct {
	ID          int64   `json:"id"`
	TenantID    *string `json:"tenant_id"`
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	Role        string  `json:"role"`
	IsActive    bool    `json:"is_active"`
	CreatedAt   string  `json:"created_at"`
}

func toUserResponse(u *store.User) userResponse {
	return userResponse{
		ID: u.ID, TenantID: u.TenantID, Username: u.Username,
		DisplayName: u.DisplayName, Role: u.Role, IsActive: u.IsActive,
		CreatedAt: formatTime(u.CreatedAt),
	}
}

// --- Tenant-scoped tenancy routes ---

// RegisterTenancyRoutes mounts the tenant-scoped tenancy routes on the
// Lite /api group (r): GET /api/tenancy returns the caller's own tenant
// (plan, expiry, quota usage). The route is guarded by RequireTenant: the
// tenant comes from the session (PR3 sets the locals); a request with no
// tenant gets 401.
func RegisterTenancyRoutes(r fiber.Router, tenants *service.TenantService) {
	r.Get("/tenancy", service.RequireTenant, func(c fiber.Ctx) error {
		tenantID, isSuper, err := service.TenantFromSession(c.Context())
		if err != nil {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "authentication required",
			})
		}
		if isSuper {
			// The platform super-admin has no tenant of its own.
			return c.JSON(fiber.Map{"tenant_id": nil, "super_admin": true})
		}
		tenant, err := tenants.GetTenant(c.Context(), tenantID)
		if err != nil {
			return writeError(c, err)
		}
		resp := toTenantResponse(tenant)
		out := fiber.Map{
			"tenant": resp, "super_admin": false,
		}
		if tenant.PlanID != "" {
			if plan, err := tenants.Store().GetPlan(c.Context(), tenant.PlanID); err == nil {
				out["plan"] = toPlanResponse(plan)
			}
		}
		if devices, err := tenants.Store().CountDevicesByTenant(c.Context(), tenantID); err == nil {
			out["devices_used"] = devices
		}
		if users, err := tenants.Store().CountUsersByTenant(c.Context(), tenantID); err == nil {
			out["users_used"] = users
		}
		if used, err := tenants.Store().StorageUsage(c.Context(), tenantID); err == nil {
			out["storage_used_bytes"] = used
		}
		return c.JSON(out)
	})
}
