package service

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"
)

// Tenant resolution from the request (spec D15/D16/D20).
//
// In PR2 there is no session store yet (PR3 owns login/sessions): the
// tenant travels as Fiber request locals set by the authentication
// middleware — "lite_tenant_id" (string) for a tenant user, and
// "lite_super_admin" (bool) for the platform super-admin — and is copied
// into the request context by RequireTenant so services can read it with
// TenantFromSession. PR3's auth middleware will call SetTenantLocals
// after validating the session token; nothing else sets these locals.

// ErrNoTenant is returned by TenantFromSession when the context carries
// no tenant and no super-admin flag (unauthenticated caller).
var ErrNoTenant = errors.New("lite service: no tenant in session")

type tenantContextKey string

const (
	tenantIDKey        tenantContextKey = "lite_tenant_id"
	superAdminKey      tenantContextKey = "lite_super_admin"
	tenantLocalKey     string           = "lite_tenant_id"
	superAdminLocalKey string           = "lite_super_admin"
)

// WithTenant returns a context carrying a tenant (or platform scope when
// isSuperAdmin is true and tenantID is empty).
func WithTenant(ctx context.Context, tenantID string, isSuperAdmin bool) context.Context {
	ctx = context.WithValue(ctx, tenantIDKey, tenantID)
	return context.WithValue(ctx, superAdminKey, isSuperAdmin)
}

// TenantFromSession resolves the tenant from a request context. It
// returns ("", true, nil) for the platform super-admin (tenant_id NULL,
// spec D13/D20 — the super-admin bypasses tenant scoping), (tenantID,
// false, nil) for a tenant user, and ErrNoTenant when nothing was set.
func TenantFromSession(ctx context.Context) (tenantID string, isSuperAdmin bool, err error) {
	if ctx == nil {
		return "", false, ErrNoTenant
	}
	if v, ok := ctx.Value(superAdminKey).(bool); ok && v {
		return "", true, nil
	}
	if v, ok := ctx.Value(tenantIDKey).(string); ok && v != "" {
		return v, false, nil
	}
	return "", false, ErrNoTenant
}

// SetTenantLocals records the resolved tenant on the Fiber request. This
// is what PR3's auth middleware calls after validating a session; the
// locals are request-scoped and never leave the request.
func SetTenantLocals(c fiber.Ctx, tenantID string, isSuperAdmin bool) {
	c.Locals(tenantLocalKey, tenantID)
	c.Locals(superAdminLocalKey, isSuperAdmin)
}

// RequireTenant is the tenant-resolution middleware. It reads the tenant
// from the request locals (set by the auth middleware), copies it into
// the request context for TenantFromSession, and passes through. A
// super-admin request passes with platform scope (empty tenant_id). A
// request with no tenant anywhere is unauthenticated → 401.
func RequireTenant(c fiber.Ctx) error {
	isSuper, _ := c.Locals(superAdminLocalKey).(bool)
	tenantID, _ := c.Locals(tenantLocalKey).(string)
	if !isSuper && tenantID == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code":    "UNAUTHORIZED",
			"message": "authentication required",
		})
	}
	c.SetContext(WithTenant(c.Context(), tenantID, isSuper))
	return c.Next()
}
