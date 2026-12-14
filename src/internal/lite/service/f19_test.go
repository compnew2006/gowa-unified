package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// F-19: a store outage during session validation is 503 and does
// NOT clear the session cookie; an unknown session stays 401.
func TestRequireAuthStoreOutageIs503(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	mustTenantAdmin(t, st, "Outage Co", "outage-admin", nil)
	token, _, err := auth.Login(ctx, "outage-admin", "password123", "")
	require.NoError(t, err)

	app := fiber.New()
	app.Get("/api/auth/me", auth.RequireAuth, func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	get := func(tok string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: tok})
		resp, err := app.Test(req)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header.Get("Set-Cookie")
	}
	status, _ := get("no-such-token")
	require.Equal(t, http.StatusUnauthorized, status)
	status, _ = get(token)
	require.Equal(t, http.StatusOK, status)

	require.NoError(t, st.Close())
	status, setCookie := get(token)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.NotContains(t, setCookie, service.SessionCookieName+"=;",
		"a store outage must not clear the session cookie")
}

// F-19: env GOWA credentials are operator-only — visible in a
// sole-tenant deployment, withheld from every tenant once a
// second tenant exists.
func TestEnvGowaConfigSoleTenantOnly(t *testing.T) {
	t.Setenv("GOWA_URL", "https://operator.example")
	t.Setenv("GOWA_USERNAME", "operator")
	t.Setenv("GOWA_PASSWORD", "operator-secret")
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenantA, _, err := tenants.CreateTenantWithAdmin(ctx, "Env A", plan.ID, nil, "env-admin-a", "pw123456", "A")
	require.NoError(t, err)
	settings := service.NewSettingsService(st, service.NewGatewayService(st), nil)

	got, err := settings.GetGowaSettings(service.WithTenant(ctx, tenantA.ID, false))
	require.NoError(t, err)
	require.Equal(t, "https://operator.example", got.URL)
	require.Equal(t, "operator", got.Username)
	require.True(t, got.HasPassword)

	tenantB, _, err := tenants.CreateTenantWithAdmin(ctx, "Env B", plan.ID, nil, "env-admin-b", "pw123456", "B")
	require.NoError(t, err)
	for _, tenant := range []*store.Tenant{tenantA, tenantB} {
		got, err := settings.GetGowaSettings(service.WithTenant(ctx, tenant.ID, false))
		require.NoError(t, err)
		require.Empty(t, got.URL, "env URL must not leak in multi-tenant")
		require.Empty(t, got.Username)
		require.False(t, got.HasPassword)
	}
}

// F-19: a delegated caller cannot strip/delete a role stronger
// than itself; cross-tenant role id stays 404.
func TestRoleStrongerThanCallerProtected(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenantA, adminA, err := tenants.CreateTenantWithAdmin(ctx, "Role A", plan.ID, nil, "role-admin-a", "pw123456", "A")
	require.NoError(t, err)
	tenantB, _, err := tenants.CreateTenantWithAdmin(ctx, "Role B", plan.ID, nil, "role-admin-b", "pw123456", "B")
	require.NoError(t, err)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	adminSU := mustSessionUser(t, st, adminA)

	strong, err := roles.CreateRole(ctxA, adminSU, service.RoleInput{
		Name: "Strong", Permissions: []string{"users:write", "chats:write"},
	})
	require.NoError(t, err)

	weak := &store.SessionUser{User: adminA, TenantID: &tenantA.ID,
		Permissions: []string{"roles:write", "chats:read"}}
	stripped := []string{"chats:read"}
	_, err = roles.UpdateRole(ctxA, weak, strong.ID, service.RolePatch{Permissions: &stripped})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)
	require.ErrorIs(t, roles.DeleteRole(ctxA, weak, strong.ID), service.ErrPrivilegeEscalation)

	// Cross-tenant: B's admin cannot see A's role at all.
	ctxB := service.WithTenant(ctx, tenantB.ID, false)
	_, err = roles.UpdateRole(ctxB, adminSU, strong.ID, service.RolePatch{Permissions: &stripped})
	require.ErrorIs(t, err, store.ErrNotFound)

	// The full admin still can.
	_, err = roles.UpdateRole(ctxA, adminSU, strong.ID, service.RolePatch{Permissions: &stripped})
	require.NoError(t, err)
}

// F-19: schedule create rolls the gateway schedule back when
// ownership cannot be recorded — no unowned schedule left firing.
func TestScheduleCreateOwnershipFailureRollsBack(t *testing.T) {
	env := newScheduleTestEnv(t, "ownfail")
	_, err := env.st.ExecForTest(context.Background(), "DROP TABLE schedule_ownership")
	require.NoError(t, err)
	_, err = env.svc.CreateDeviceSchedule(env.ctx, env.adminUser(), "dev-ownfail", "",
		futureInput("628123456789", "hello"), nil)
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "SCHEDULE_OWNERSHIP_FAILED", gwErr.Code)
	// The created schedule was cancelled by the rollback.
	env.backend.mu.Lock()
	defer env.backend.mu.Unlock()
	require.Len(t, env.backend.byDev["dev-ownfail"], 1)
	for _, s := range env.backend.byDev["dev-ownfail"] {
		require.Equal(t, "cancelled", s.Status)
	}
}
