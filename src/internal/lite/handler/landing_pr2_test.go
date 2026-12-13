package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// Landing PR2 (spec D-L5/D-L6): public plans/trial/signup — no auth,
// visible plans only (trial snapshots never listed), signup creates
// snapshot+tenant+admin atomically with auto-login, trial-disabled
// 403, duplicate/weak validation, rate limit 429, isolation, and no
// super-admin creation.

// testPublicApp mirrors the registerLiteAPI mount order for the
// surfaces these tests touch: auth + public first (no session),
// tenancy/users behind RequireAuth, /api/admin last behind
// RequireAuth + RequireSuperAdmin.
func testPublicApp(st *store.Store) *fiber.App {
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	handler.RegisterPublicRoutes(api, service.NewPublicService(st))
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterUserRoutes(authed, service.NewUserService(st, tenants))
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func enableTrial(t *testing.T, st *store.Store, days int) {
	t.Helper()
	require.NoError(t, st.UpdateTrialSettings(context.Background(), &store.TrialSettings{
		Enabled: true, DurationDays: days, MaxDevices: 2, MaxUsers: 5,
		StorageQuotaBytes: 1 << 30, DiskQuotaBytes: 2 << 30,
	}))
}

func signupBody(username string) map[string]any {
	return map[string]any{
		"tenant_name": "Acme " + username, "username": username,
		"password": "password123", "display_name": "Acme Admin",
		"email": username + "@example.com",
	}
}

func TestPublicPlansVisibilitySortNoLeak(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)
	ctx := context.Background()
	plans := service.NewPlanService(st)

	_, err := plans.CreatePlan(ctx, &store.Plan{
		Name: "internal-pro-note", NameEN: "Pro", NameAR: "الاحترافية",
		FeaturesEN: "5 devices", PriceAmount: 14900, PriceCurrency: "SAR",
		PricePeriod: "month", VisibleOnLanding: true, SortOrder: 2,
		MaxDevices: 5, MaxUsers: 10, StorageQuotaBytes: 5 << 30,
		DiskQuotaBytes: 6 << 30, DurationDays: 30,
	})
	require.NoError(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{
		Name: "internal-starter", NameEN: "Starter",
		VisibleOnLanding: true, SortOrder: 1, MaxDevices: 1,
	})
	require.NoError(t, err)
	// Hidden plan and a trial snapshot with the visible flag flipped
	// on: neither may ever be listed.
	_, err = plans.CreatePlan(ctx, &store.Plan{
		Name: "secret-hidden", NameEN: "Secret Hidden Offer",
		VisibleOnLanding: false, SortOrder: 0,
	})
	require.NoError(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{
		Name: "Trial plan_snapshotleak", NameEN: "Snapshot Leak",
		VisibleOnLanding: true, IsTrial: true, SortOrder: 0,
	})
	require.NoError(t, err)
	// A tenant whose name must not leak either.
	tenants := service.NewTenantService(st)
	_, _, err = tenants.CreateTenantWithAdmin(ctx, "Hidden Tenant Co", "", nil,
		"hidden-admin", "password123", "Hidden")
	require.NoError(t, err)

	// No auth at all.
	status, body, _ := doReq(t, app, "GET", "/api/public/plans", nil, "")
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	list, _ := body["plans"].([]any)
	require.Len(t, list, 2)
	first, _ := list[0].(map[string]any)
	second, _ := list[1].(map[string]any)
	require.Equal(t, "Starter", first["name_en"], "sort_order 1 first")
	require.Equal(t, "Pro", second["name_en"], "sort_order 2 second")
	require.Equal(t, "الاحترافية", second["name_ar"])
	require.Equal(t, float64(14900), second["price_amount"])
	require.Equal(t, float64(5), second["max_devices"])
	require.Equal(t, float64(10), second["max_users"])
	require.Equal(t, float64(5<<30), second["storage_quota_bytes"])
	require.Equal(t, float64(6<<30), second["disk_quota_bytes"])
	require.Equal(t, float64(30), second["duration_days"])
	// No internal fields on the wire.
	for _, row := range []map[string]any{first, second} {
		for _, key := range []string{"name", "is_trial", "visible_on_landing", "created_at", "updated_at"} {
			_, present := row[key]
			require.False(t, present, "public plan must not carry %q", key)
		}
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	for _, leak := range []string{
		"internal-pro-note", "internal-starter", "secret-hidden",
		"Secret Hidden Offer", "Snapshot Leak", "plan_snapshotleak",
		"Hidden Tenant Co", "hidden-admin",
	} {
		require.NotContains(t, string(raw), leak)
	}
}

func TestPublicTrialEndpoint(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)

	// Defaults: disabled, 14d, 1 device, 3 users, quotas 0.
	status, body, _ := doReq(t, app, "GET", "/api/public/trial", nil, "")
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, false, body["enabled"])
	require.Equal(t, float64(14), body["duration_days"])
	require.Equal(t, float64(1), body["max_devices"])
	require.Equal(t, float64(3), body["max_users"])
	require.Equal(t, float64(0), body["storage_quota_bytes"])
	require.Equal(t, float64(0), body["disk_quota_bytes"])
	_, hasUpdated := body["updated_at"]
	require.False(t, hasUpdated, "public trial terms carry no admin metadata")

	enableTrial(t, st, 7)
	status, body, _ = doReq(t, app, "GET", "/api/public/trial", nil, "")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, true, body["enabled"])
	require.Equal(t, float64(7), body["duration_days"])
	require.Equal(t, float64(2), body["max_devices"])
	require.Equal(t, float64(5), body["max_users"])
	require.Equal(t, float64(1<<30), body["storage_quota_bytes"])
	require.Equal(t, float64(2<<30), body["disk_quota_bytes"])
}

func TestPublicSignupHappyIsolationAndNoSuperAdmin(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)
	ctx := context.Background()
	superToken := setupSuperAdmin(t, app, "boot-pass")
	enableTrial(t, st, 14)

	// An existing tenant B whose data the new tenant must never see.
	tenants := service.NewTenantService(st)
	tenantB, adminB, err := tenants.CreateTenantWithAdmin(ctx, "Tenant B", "", nil,
		"b-admin", "password123", "B Admin")
	require.NoError(t, err)

	before := time.Now().UTC()
	body := signupBody("acme-admin")
	// Junk privilege fields must be ignored, never honored.
	body["role"] = "super_admin"
	body["is_super_admin"] = true
	body["tenant_id"] = tenantB.ID
	body["plan_id"] = "whatever"
	status, resp, headers := doReq(t, app, "POST", "/api/public/signup", body, "")
	require.Equal(t, http.StatusCreated, status, "body: %v", resp)
	require.Contains(t, headers.Get("Set-Cookie"), "gowa_session=",
		"auto-login sets the session cookie like login/setup")

	results, _ := resp["results"].(map[string]any)
	token, _ := results["token"].(string)
	require.NotEmpty(t, token, "auto-login token returned")
	user, _ := results["user"].(map[string]any)
	require.Equal(t, "acme-admin", user["username"])
	require.Equal(t, "admin", user["role"], "signup can never create a super-admin")
	tenantID, _ := user["tenant_id"].(string)
	require.NotEmpty(t, tenantID)
	require.NotEqual(t, tenantB.ID, tenantID, "signup always creates a fresh tenant")
	tenant, _ := results["tenant"].(map[string]any)
	require.Equal(t, tenantID, tenant["id"])
	expiresRaw, _ := tenant["expires_at"].(string)
	expires, err := time.Parse(time.RFC3339, expiresRaw)
	require.NoError(t, err)
	require.WithinDuration(t, before.Add(14*24*time.Hour), expires, 2*time.Minute,
		"expiry = now + snapshot duration_days")

	// Store truth: snapshot plan frozen from trial settings, admin
	// tenant-scoped with unverified email, super-admin count unmoved.
	tenantRow, err := st.GetTenant(ctx, tenantID)
	require.NoError(t, err)
	snap, err := st.GetPlan(ctx, tenantRow.PlanID)
	require.NoError(t, err)
	require.True(t, snap.IsTrial)
	require.False(t, snap.VisibleOnLanding)
	require.Equal(t, 14, snap.DurationDays)
	require.Equal(t, 2, snap.MaxDevices)
	require.Equal(t, 5, snap.MaxUsers)
	require.Equal(t, int64(1<<30), snap.StorageQuotaBytes)
	adminRow, err := st.GetUserByUsername(ctx, "acme-admin")
	require.NoError(t, err)
	require.Equal(t, "acme-admin@example.com", adminRow.Email)
	require.False(t, adminRow.EmailVerified, "email stored unverified (D-L6)")
	require.NotNil(t, adminRow.TenantID)
	require.Equal(t, tenantID, *adminRow.TenantID)
	nSuper, err := st.CountSuperAdmins(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, nSuper, "only the bootstrapped super-admin exists")

	// Settings changes after signup do not move the snapshot.
	enableTrial(t, st, 30)
	snapAfter, err := st.GetPlan(ctx, tenantRow.PlanID)
	require.NoError(t, err)
	require.Equal(t, 14, snapAfter.DurationDays)

	// The auto-login session works and sees only its own tenant.
	status, me, _ := doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", me)
	status, mine, _ := doReq(t, app, "GET", "/api/tenancy", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", mine)
	myTenant, _ := mine["tenant"].(map[string]any)
	require.Equal(t, tenantID, myTenant["id"])
	raw, err := json.Marshal(mine)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "Tenant B")

	// Cross-tenant user read is a 404, exactly like a missing user.
	status, _, _ = doReq(t, app, "GET", "/api/users/"+itoa(adminB.ID), nil, token)
	require.Equal(t, http.StatusNotFound, status)
	// And the admin surface stays super-admin only.
	status, _, _ = doReq(t, app, "GET", "/api/admin/tenants/"+tenantB.ID, nil, token)
	require.Equal(t, http.StatusForbidden, status)
	_ = superToken
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

func TestPublicSignupTrialDisabled(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)
	ctx := context.Background()
	// Trial defaults to disabled.

	status, resp, _ := doReq(t, app, "POST", "/api/public/signup", signupBody("nope-admin"), "")
	require.Equal(t, http.StatusForbidden, status, "body: %v", resp)
	require.Equal(t, "TRIAL_DISABLED", resp["code"])

	plans, err := st.ListPlans(ctx)
	require.NoError(t, err)
	require.Empty(t, plans, "disabled signup writes no snapshot")
	tenants, err := st.ListTenants(ctx)
	require.NoError(t, err)
	require.Empty(t, tenants)
	_, err = st.GetUserByUsername(ctx, "nope-admin")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestPublicSignupValidationAndDuplicateAtomicity(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)
	ctx := context.Background()
	enableTrial(t, st, 14)

	for name, mutate := range map[string]func(map[string]any){
		"weak password":  func(b map[string]any) { b["password"] = "short" },
		"bad username":   func(b map[string]any) { b["username"] = "x!" },
		"short tenant":   func(b map[string]any) { b["tenant_name"] = "x" },
		"missing tenant": func(b map[string]any) { b["tenant_name"] = "" },
		"bad email":      func(b map[string]any) { b["email"] = "not-an-email" },
	} {
		body := signupBody("valid-admin")
		mutate(body)
		status, resp, _ := doReq(t, app, "POST", "/api/public/signup", body, "")
		require.Equal(t, http.StatusBadRequest, status, "%s: %v", name, resp)
		require.Equal(t, "VALIDATION_ERROR", resp["code"], name)
	}

	// One good signup, then a duplicate username: 409 and the failed
	// attempt leaves NO orphan snapshot plan or tenant behind.
	status, _, _ := doReq(t, app, "POST", "/api/public/signup", signupBody("dup-admin"), "")
	require.Equal(t, http.StatusCreated, status)
	plansBefore, err := st.ListPlans(ctx)
	require.NoError(t, err)
	tenantsBefore, err := st.ListTenants(ctx)
	require.NoError(t, err)

	dup := signupBody("DUP-ADMIN") // case-insensitive uniqueness
	dup["tenant_name"] = "Copycat Co"
	status, resp, _ := doReq(t, app, "POST", "/api/public/signup", dup, "")
	require.Equal(t, http.StatusConflict, status, "body: %v", resp)
	require.Equal(t, "USERNAME_TAKEN", resp["code"])

	plansAfter, err := st.ListPlans(ctx)
	require.NoError(t, err)
	require.Len(t, plansAfter, len(plansBefore), "no orphan snapshot on failed signup")
	tenantsAfter, err := st.ListTenants(ctx)
	require.NoError(t, err)
	require.Len(t, tenantsAfter, len(tenantsBefore), "no orphan tenant on failed signup")
}

func TestPublicSignupRateLimit(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)
	enableTrial(t, st, 14)

	// Per-IP cap is 5/hour: attempts 1-5 reach the service (first
	// creates, the rest duplicate-409), the 6th is 429 + Retry-After.
	for i := 1; i <= 5; i++ {
		status, resp, _ := doReq(t, app, "POST", "/api/public/signup", signupBody("spam-admin"), "")
		require.NotEqual(t, http.StatusTooManyRequests, status, "attempt %d: %v", i, resp)
	}
	status, resp, headers := doReq(t, app, "POST", "/api/public/signup", signupBody("spam-admin"), "")
	require.Equal(t, http.StatusTooManyRequests, status, "body: %v", resp)
	require.Equal(t, "RATE_LIMITED", resp["code"])
	require.NotEmpty(t, headers.Get("Retry-After"))
}

func TestPublicSignupDurationBoundedAndAdminCap(t *testing.T) {
	st := openTestStore(t)
	app := testPublicApp(st)
	ctx := context.Background()
	superToken := setupSuperAdmin(t, app, "boot-pass")

	// Admin API refuses an absurd duration up front.
	status, resp, _ := doReq(t, app, "PUT", "/api/admin/trial-settings",
		map[string]any{"enabled": true, "duration_days": 3651}, superToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", resp)

	// Even a hand-edited settings row cannot grant more than the
	// bound: signup expiry and the snapshot both clamp to 3650 days.
	require.NoError(t, st.UpdateTrialSettings(ctx, &store.TrialSettings{
		Enabled: true, DurationDays: 99999, MaxDevices: 1, MaxUsers: 3,
	}))
	before := time.Now().UTC()
	status, resp, _ = doReq(t, app, "POST", "/api/public/signup", signupBody("long-admin"), "")
	require.Equal(t, http.StatusCreated, status, "body: %v", resp)
	results, _ := resp["results"].(map[string]any)
	tenant, _ := results["tenant"].(map[string]any)
	expires, err := time.Parse(time.RFC3339, tenant["expires_at"].(string))
	require.NoError(t, err)
	require.WithinDuration(t, before.Add(3650*24*time.Hour), expires, 2*time.Minute)
	trial, _ := results["trial"].(map[string]any)
	require.Equal(t, float64(3650), trial["duration_days"])
}
