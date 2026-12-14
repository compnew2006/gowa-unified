package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustPlan(t *testing.T, st *store.Store, maxDevices, maxUsers int, quota int64) *store.Plan {
	t.Helper()
	plans := service.NewPlanService(st)
	p, err := plans.CreatePlan(context.Background(), &store.Plan{
		Name:              "plan-" + time.Now().Format("150405.000000000"),
		MaxDevices:        maxDevices,
		MaxUsers:          maxUsers,
		StorageQuotaBytes: quota,
		DurationDays:      365,
	})
	require.NoError(t, err)
	return p
}

func TestQuotaZeroMeansUnlimited(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)

	// Coordinator ruling (fix round 1, Finding 2): a 0 limit means
	// UNLIMITED for max_devices, max_users, and storage quota — 0 is
	// also what an omitted JSON field decodes to, so 0-as-deny would
	// silently break every plan created without explicit limits.
	plan := mustPlanZero(t, st)
	tenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Zero Co", plan.ID, nil, "zero-admin", "pw", "Zero Admin")
	require.NoError(t, err)

	// Devices: map several; the check must still pass.
	for _, dev := range []string{"dev-1", "dev-2", "dev-3"} {
		require.NoError(t, st.MapDevice(ctx, dev, tenant.ID, ""))
	}
	require.NoError(t, tenants.CheckDeviceQuota(ctx, tenant.ID))

	// Users: the tenant admin exists, but a 0 max_users never blocks.
	require.NoError(t, tenants.CheckUserQuota(ctx, tenant.ID))

	// Storage: large usage + a large new upload must still pass.
	require.NoError(t, st.AddStorageUsage(ctx, tenant.ID, 1<<40))
	require.NoError(t, tenants.CheckStorageQuota(ctx, tenant.ID, 1<<40))
}

func TestQuotaZeroIsPerField(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)

	// 0 = unlimited applies per field: unlimited devices/storage here,
	// but max_users = 1 is a real limit — and the tenant admin counts
	// toward it (coordinator ruling, fix round 1, Finding 6).
	plans := service.NewPlanService(st)
	plan, err := plans.CreatePlan(ctx, &store.Plan{
		Name: "Mixed", MaxDevices: 0, MaxUsers: 1, StorageQuotaBytes: 0,
	})
	require.NoError(t, err)
	tenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Mixed Co", plan.ID, nil, "mixed-admin", "pw", "Mixed Admin")
	require.NoError(t, err)

	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))
	require.NoError(t, st.MapDevice(ctx, "dev-2", tenant.ID, ""))
	require.NoError(t, tenants.CheckDeviceQuota(ctx, tenant.ID))
	require.NoError(t, tenants.CheckStorageQuota(ctx, tenant.ID, 1<<30))
	err = tenants.CheckUserQuota(ctx, tenant.ID)
	require.Error(t, err, "max_users = 1 is already used by the tenant admin")
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, "users", qErr.Resource)
	require.Equal(t, int64(1), qErr.Limit)
}

func TestInactiveSuperAdminFailsValidation(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)

	t.Setenv("ADMIN_PASSCODE", "correct-horse")
	super, err := tenants.BootstrapSuperAdmin(ctx, "correct-horse", "super", "s3cret-password")
	require.NoError(t, err)
	// An active super-admin passes (platform scope, no tenant).
	require.NoError(t, tenants.ValidateUserSession(ctx, super.ID))

	// Deactivating the super-admin must refuse its sessions too: the
	// IsActive check applies before the super-admin bypass (fix round 1,
	// Finding 3). The deactivation itself goes through a direct SQL
	// write: C1(b) (PR9) refuses deactivating the last active
	// super-admin through SetUserActive, so the inactive state — which
	// no HTTP route can produce — is simulated out-of-band here.
	_, err = st.ExecForTest(ctx, "UPDATE users SET is_active = 0 WHERE id = ?", super.ID)
	require.NoError(t, err)
	require.Error(t, tenants.ValidateUserSession(ctx, super.ID))

	// Re-activating restores access.
	require.NoError(t, st.SetUserActive(ctx, super.ID, true))
	require.NoError(t, tenants.ValidateUserSession(ctx, super.ID))
}

func mustPlanZero(t *testing.T, st *store.Store) *store.Plan {
	t.Helper()
	plans := service.NewPlanService(st)
	p, err := plans.CreatePlan(context.Background(), &store.Plan{
		Name: "zero-" + time.Now().Format("150405.000000000"),
	})
	require.NoError(t, err)
	require.Zero(t, p.MaxDevices)
	require.Zero(t, p.MaxUsers)
	require.Zero(t, p.StorageQuotaBytes)
	return p
}

func TestSuperAdminBootstrapViaPasscode(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	svc := service.NewTenantService(st)

	// The bootstrap passcode is the ADMIN_PASSCODE env value; a wrong
	// passcode must not create anything.
	t.Setenv("ADMIN_PASSCODE", "correct-horse")
	_, err := svc.BootstrapSuperAdmin(ctx, "wrong-passcode", "super", "s3cret-password")
	require.ErrorIs(t, err, service.ErrInvalidPasscode)

	// Correct passcode, no admin yet → platform super-admin is created
	// with a NULL tenant_id (platform scope, spec D13/R-T1).
	super, err := svc.BootstrapSuperAdmin(ctx, "correct-horse", "super", "s3cret-password")
	require.NoError(t, err)
	require.Equal(t, "super_admin", super.Role)
	require.Nil(t, super.TenantID)
	require.NoError(t, bcrypt.CompareHashAndPassword(
		[]byte(super.PasswordHash), []byte("s3cret-password")))

	// A second bootstrap is refused: the passcode only works while NO
	// admin exists (spec D6; the HTTP setup route lands in PR3).
	_, err = svc.BootstrapSuperAdmin(ctx, "correct-horse", "super2", "s3cret-password")
	require.ErrorIs(t, err, service.ErrAlreadyBootstrapped)
}

func TestSuperAdminBootstrapRefusesEmptyPasscodeEnv(t *testing.T) {
	st := openTestStore(t)
	svc := service.NewTenantService(st)
	t.Setenv("ADMIN_PASSCODE", "")
	_, err := svc.BootstrapSuperAdmin(context.Background(), "anything", "super", "s3cret-password")
	require.ErrorIs(t, err, service.ErrSetupDisabled)
}

func TestCreateTenantWithAdmin(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 2, 5, 1<<30)

	expires := time.Now().Add(30 * 24 * time.Hour)
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Acme", plan.ID, &expires, "acme-admin", "admin-password", "Acme Admin")
	require.NoError(t, err)
	require.Equal(t, "Acme", tenant.Name)
	require.Equal(t, plan.ID, tenant.PlanID)
	require.NotNil(t, tenant.ExpiresAt)

	// The tenant admin belongs to the tenant it administers.
	require.NotNil(t, admin.TenantID)
	require.Equal(t, tenant.ID, *admin.TenantID)
	require.Equal(t, "admin", admin.Role)
	require.NoError(t, bcrypt.CompareHashAndPassword(
		[]byte(admin.PasswordHash), []byte("admin-password")))
}

func TestExpiredTenantLoginBlock(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 2, 5, 1<<30)

	// Expired tenant: session validation must fail with TENANT_EXPIRED
	// and a renewal notice; the data is retained (the tenant still
	// exists and can be renewed).
	past := time.Now().Add(-24 * time.Hour)
	expired, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Expired Co", plan.ID, &past, "expired-admin", "pw", "Expired Admin")
	require.NoError(t, err)
	err = tenants.ValidateTenantSession(ctx, expired.ID)
	require.ErrorIs(t, err, service.ErrTenantExpired)
	var expiredErr *service.TenantExpiredError
	require.ErrorAs(t, err, &expiredErr)
	require.Contains(t, expiredErr.Error(), "TENANT_EXPIRED")
	require.Contains(t, expiredErr.Error(), "renew")

	// The same check through the user (what PR3's login will do) also blocks.
	// (Verified below via ValidateUserSession on the expired admin.)
	// A live tenant validates fine, and so does a tenant with no expiry.
	future := time.Now().Add(24 * time.Hour)
	live, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Live Co", plan.ID, &future, "live-admin", "pw", "Live Admin")
	require.NoError(t, err)
	require.NoError(t, tenants.ValidateTenantSession(ctx, live.ID))

	noExpiry, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Forever Co", plan.ID, nil, "forever-admin", "pw", "Forever Admin")
	require.NoError(t, err)
	require.NoError(t, tenants.ValidateTenantSession(ctx, noExpiry.ID))

	// The super-admin is platform-scoped: no tenant, no expiry check.
	t.Setenv("ADMIN_PASSCODE", "correct-horse")
	super, err := tenants.BootstrapSuperAdmin(ctx, "correct-horse", "super", "s3cret-password")
	require.NoError(t, err)
	require.NoError(t, tenants.ValidateUserSession(ctx, super.ID))

	// The expired tenant's admin is blocked through the user path too,
	// while the live tenant's admin passes.
	expiredAdmin, err := st.GetUserByUsername(ctx, "expired-admin")
	require.NoError(t, err)
	require.ErrorIs(t, tenants.ValidateUserSession(ctx, expiredAdmin.ID), service.ErrTenantExpired)
	liveAdmin, err := st.GetUserByUsername(ctx, "live-admin")
	require.NoError(t, err)
	require.NoError(t, tenants.ValidateUserSession(ctx, liveAdmin.ID))
}

func TestAssignPlanAndExtendExpiry(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	planA := mustPlan(t, st, 1, 1, 1000)
	planB := mustPlan(t, st, 5, 10, 5000)

	tenant, err := tenants.CreateTenant(ctx, "Co", planA.ID, nil)
	require.NoError(t, err)
	require.Equal(t, planA.ID, tenant.PlanID)

	require.NoError(t, tenants.AssignPlan(ctx, tenant.ID, planB.ID))
	got, err := tenants.GetTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, planB.ID, got.PlanID)

	// Assigning an unknown plan fails and leaves the old plan in place.
	require.Error(t, tenants.AssignPlan(ctx, tenant.ID, "no-such-plan"))
	got, err = tenants.GetTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, planB.ID, got.PlanID)

	expires := time.Now().Add(90 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, tenants.ExtendExpiry(ctx, tenant.ID, &expires))
	got, err = tenants.GetTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.NotNil(t, got.ExpiresAt)
	require.True(t, got.ExpiresAt.Equal(expires))
}

func TestQuotaChecksEnforcePlanLimits(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 1, 1, 1000)

	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Quota Co", plan.ID, nil, "quota-admin", "pw", "Quota Admin")
	require.NoError(t, err)
	_ = admin // the tenant's first admin is provisioning, not a counted user creation

	// Device quota: max_devices = 1. Zero devices → OK; one mapped → full.
	require.NoError(t, tenants.CheckDeviceQuota(ctx, tenant.ID))
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))
	err = tenants.CheckDeviceQuota(ctx, tenant.ID)
	require.Error(t, err)
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, "devices", qErr.Resource)
	require.Equal(t, int64(1), qErr.Limit)
	require.Contains(t, err.Error(), "1")

	// User quota: max_users = 1 and the tenant admin already counts as
	// one user, so a second user creation must be refused.
	err = tenants.CheckUserQuota(ctx, tenant.ID)
	require.Error(t, err)
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, "users", qErr.Resource)

	// Storage quota: 1000 bytes. 600 more bytes fit; 1001 do not.
	require.NoError(t, tenants.CheckStorageQuota(ctx, tenant.ID, 600))
	require.NoError(t, st.AddStorageUsage(ctx, tenant.ID, 600))
	require.Error(t, tenants.CheckStorageQuota(ctx, tenant.ID, 401))
	require.NoError(t, tenants.CheckStorageQuota(ctx, tenant.ID, 400))

	// A tenant with no plan cannot create quota-controlled resources.
	planless, err := tenants.CreateTenant(ctx, "Planless", "", nil)
	require.NoError(t, err)
	require.Error(t, tenants.CheckDeviceQuota(ctx, planless.ID))
	require.Error(t, tenants.CheckUserQuota(ctx, planless.ID))
	require.Error(t, tenants.CheckStorageQuota(ctx, planless.ID, 1))
}

func TestTenantFromSession(t *testing.T) {
	// No tenant in the context → error (an unauthenticated caller).
	_, _, err := service.TenantFromSession(context.Background())
	require.Error(t, err)

	// A tenant context resolves to its tenant.
	ctx := service.WithTenant(context.Background(), "tnt-123", false)
	tenantID, isSuper, err := service.TenantFromSession(ctx)
	require.NoError(t, err)
	require.Equal(t, "tnt-123", tenantID)
	require.False(t, isSuper)

	// A super-admin context resolves to platform scope: empty tenant_id.
	ctx = service.WithTenant(context.Background(), "", true)
	tenantID, isSuper, err = service.TenantFromSession(ctx)
	require.NoError(t, err)
	require.Equal(t, "", tenantID)
	require.True(t, isSuper)
}

func TestRequireTenantMiddleware(t *testing.T) {
	app := fiber.New()
	// The middleware under test reads the tenant from request locals —
	// in PR3 the auth middleware sets those locals from the session.
	app.Use(func(c fiber.Ctx) error {
		if v := c.Get("X-Test-Tenant"); v != "" {
			service.SetTenantLocals(c, v, false)
		}
		if c.Get("X-Test-SuperAdmin") == "1" {
			service.SetTenantLocals(c, "", true)
		}
		return c.Next()
	})
	app.Use(service.RequireTenant)
	app.Get("/me", func(c fiber.Ctx) error {
		tenantID, isSuper, err := service.TenantFromSession(c.Context())
		if err != nil {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"code": "UNAUTHORIZED"})
		}
		return c.JSON(fiber.Map{"tenant_id": tenantID, "super_admin": isSuper})
	})

	// No tenant anywhere → 401.
	resp, err := app.Test(newRequest("GET", "/me", "", false))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusUnauthorized, resp.StatusCode)

	// Tenant locals → 200 with the tenant resolved.
	resp, err = app.Test(newRequest("GET", "/me", "tnt-abc", false))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	// Super-admin locals → 200, platform scope (empty tenant_id).
	resp, err = app.Test(newRequest("GET", "/me", "", true))
	require.NoError(t, err)
	require.Equal(t, fiber.StatusOK, resp.StatusCode)
}

func newRequest(method, path, tenant string, superAdmin bool) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	if tenant != "" {
		req.Header.Set("X-Test-Tenant", tenant)
	}
	if superAdmin {
		req.Header.Set("X-Test-SuperAdmin", "1")
	}
	return req
}
