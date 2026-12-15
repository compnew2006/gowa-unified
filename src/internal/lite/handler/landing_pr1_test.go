package handler_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Landing PR1 (spec D-L3/D-L4): plan display fields CRUD through the
// super-admin API, validation, trial settings get/put, and the
// cross-tenant leak checks (tenant admin can neither read nor write
// trial settings or plans; /api/tenancy shows only the caller's own
// plan).

func TestAdminPlanDisplayFieldsCRUD(t *testing.T) {
	app := testApp(openTestStore(t))
	token := setupSuperAdmin(t, app, "bootstrap-passcode")

	status, created := doJSONAs(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Pro", "max_devices": 5, "max_users": 10, "duration_days": 30, "storage_quota_bytes": 0, "disk_quota_bytes": 0,
		"name_ar": "الاحترافية", "name_en": "Pro",
		"features_ar": "٥ أجهزة", "features_en": "5 devices",
		"price_amount": 14900, "price_currency": "sar", "price_period": "Month",
		"visible_on_landing": true, "sort_order": 2,
	}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", created)
	require.Equal(t, "الاحترافية", created["name_ar"])
	require.Equal(t, "Pro", created["name_en"])
	require.Equal(t, "٥ أجهزة", created["features_ar"])
	require.Equal(t, "5 devices", created["features_en"])
	require.Equal(t, float64(14900), created["price_amount"])
	require.Equal(t, "SAR", created["price_currency"], "currency normalized to upper case")
	require.Equal(t, "month", created["price_period"], "period normalized to lower case")
	require.Equal(t, true, created["visible_on_landing"])
	require.Equal(t, float64(2), created["sort_order"])
	require.Equal(t, false, created["is_trial"])
	planID, _ := created["id"].(string)
	require.NotEmpty(t, planID)

	status, updated := doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, map[string]any{
		"name": "Pro", "max_devices": 5, "max_users": 10, "duration_days": 365, "storage_quota_bytes": 0, "disk_quota_bytes": 0,
		"name_ar": "الاحترافية", "name_en": "Pro annual",
		"price_amount": 149000, "price_currency": "SAR", "price_period": "year",
		"visible_on_landing": false, "sort_order": 1, "is_trial": false,
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", updated)
	require.Equal(t, "Pro annual", updated["name_en"])
	require.Equal(t, float64(149000), updated["price_amount"])
	require.Equal(t, "year", updated["price_period"])
	require.Equal(t, false, updated["visible_on_landing"])
	require.Equal(t, float64(1), updated["sort_order"])

	status, got := doJSONAs(t, app, "GET", "/api/admin/plans/"+planID, nil, token)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "year", got["price_period"])
}

func TestAdminPlanDisplayValidation(t *testing.T) {
	app := testApp(openTestStore(t))
	token := setupSuperAdmin(t, app, "bootstrap-passcode")

	for name, body := range map[string]map[string]any{
		"bad period":        {"name": "X1", "price_period": "weekly"},
		"negative price":    {"name": "X2", "price_amount": -1},
		"negative sort":     {"name": "X3", "sort_order": -1},
		"currency too long": {"name": "X4", "price_currency": "ABCDEFGHIJKLMNOPQ"},
	} {
		status, resp := doJSONAs(t, app, "POST", "/api/admin/plans", body, token)
		require.Equal(t, http.StatusBadRequest, status, "%s: %v", name, resp)
	}
}

func TestAdminTrialSettingsGetPutAndValidation(t *testing.T) {
	st := openTestStore(t)
	app := testApp(st)
	token := setupSuperAdmin(t, app, "bootstrap-passcode")

	// Defaults: disabled, 14 days, 1 device, 3 users, quotas 0.
	status, got := doJSONAs(t, app, "GET", "/api/admin/trial-settings", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", got)
	require.Equal(t, false, got["enabled"])
	require.Equal(t, float64(14), got["duration_days"])
	require.Equal(t, float64(1), got["max_devices"])
	require.Equal(t, float64(3), got["max_users"])
	require.Equal(t, float64(0), got["storage_quota_bytes"])
	require.Equal(t, float64(0), got["disk_quota_bytes"])

	status, put := doJSONAs(t, app, "PUT", "/api/admin/trial-settings", map[string]any{
		"enabled": true, "duration_days": 7, "max_devices": 2, "max_users": 5,
		"storage_quota_bytes": 1073741824, "disk_quota_bytes": 2147483648,
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", put)
	require.Equal(t, true, put["enabled"])
	require.Equal(t, float64(7), put["duration_days"])

	status, got = doJSONAs(t, app, "GET", "/api/admin/trial-settings", nil, token)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, float64(2), got["max_devices"])
	require.Equal(t, float64(1073741824), got["storage_quota_bytes"])

	for name, body := range map[string]map[string]any{
		"negative duration": {"enabled": true, "duration_days": -1},
		"negative devices":  {"enabled": true, "duration_days": 7, "max_devices": -1},
		"negative storage":  {"enabled": true, "duration_days": 7, "storage_quota_bytes": -1},
		"enabled zero days": {"enabled": true, "duration_days": 0},
	} {
		status, resp := doJSONAs(t, app, "PUT", "/api/admin/trial-settings", body, token)
		require.Equal(t, http.StatusBadRequest, status, "%s: %v", name, resp)
	}

	// Snapshot materialization follows the saved settings; disabling
	// trials refuses materialization (spec D-L8).
	plans := service.NewPlanService(st)
	snap, err := plans.SnapshotTrialPlan(context.Background())
	require.NoError(t, err)
	require.True(t, snap.IsTrial)
	require.False(t, snap.VisibleOnLanding)
	require.Equal(t, 2, snap.MaxDevices)
	require.Equal(t, 7, snap.DurationDays)

	status, _ = doJSONAs(t, app, "PUT", "/api/admin/trial-settings", map[string]any{
		"enabled": false, "duration_days": 7,
	}, token)
	require.Equal(t, http.StatusOK, status)
	_, err = plans.SnapshotTrialPlan(context.Background())
	require.ErrorIs(t, err, service.ErrTrialDisabled)
}

// TestTrialSettingsAndPlansCrossTenantLeak: a tenant admin gets 403
// on every new/changed admin surface (existing /api/admin
// semantics), an anonymous caller 401, and /api/tenancy exposes
// only the caller's own plan — never another tenant's plan display
// fields or the platform trial settings.
func TestTrialSettingsAndPlansCrossTenantLeak(t *testing.T) {
	st := openTestStore(t)
	app := testApp(st)
	token := setupSuperAdmin(t, app, "bootstrap-passcode")
	ctx := context.Background()

	// Two tenants on two differently-named plans.
	plans := service.NewPlanService(st)
	planA, err := plans.CreatePlan(ctx, &store.Plan{
		Name: "A-plan", NameEN: "A public", VisibleOnLanding: true,
	})
	require.NoError(t, err)
	planB, err := plans.CreatePlan(ctx, &store.Plan{
		Name: "B-plan", NameEN: "B secret offer", PriceAmount: 9900,
		PriceCurrency: "SAR", PricePeriod: "month",
	})
	require.NoError(t, err)
	tenants := service.NewTenantService(st)
	_, _, err = tenants.CreateTenantWithAdmin(ctx, "Tenant A", planA.ID, nil,
		"a-admin", "password123", "A Admin")
	require.NoError(t, err)
	_, _, err = tenants.CreateTenantWithAdmin(ctx, "Tenant B", planB.ID, nil,
		"b-admin", "password123", "B Admin")
	require.NoError(t, err)

	// Enable trials so there is something worth leaking.
	status, _ := doJSONAs(t, app, "PUT", "/api/admin/trial-settings", map[string]any{
		"enabled": true, "duration_days": 14, "max_devices": 1, "max_users": 3,
	}, token)
	require.Equal(t, http.StatusOK, status)

	tenantToken := loginAs(t, app, "a-admin", "password123")

	// Tenant admin: no read/write on trial settings or plans.
	for _, tc := range []struct {
		method, path string
		body         map[string]any
	}{
		{"GET", "/api/admin/trial-settings", nil},
		{"PUT", "/api/admin/trial-settings", map[string]any{"enabled": false, "duration_days": 1}},
		{"GET", "/api/admin/plans", nil},
		{"GET", "/api/admin/plans/" + planB.ID, nil},
		{"PUT", "/api/admin/plans/" + planB.ID, map[string]any{"name": "hacked"}},
		{"POST", "/api/admin/plans", map[string]any{"name": "hacked"}},
	} {
		status, _ := doJSONAs(t, app, tc.method, tc.path, tc.body, tenantToken)
		require.Equal(t, http.StatusForbidden, status, "%s %s", tc.method, tc.path)
	}

	// Anonymous: 401.
	status, _ = doJSONAs(t, app, "GET", "/api/admin/trial-settings", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)

	// The tenant's attempted writes changed nothing.
	ts, err := plans.GetTrialSettings(ctx)
	require.NoError(t, err)
	require.True(t, ts.Enabled)
	require.Equal(t, 14, ts.DurationDays)
	stillB, err := plans.GetPlan(ctx, planB.ID)
	require.NoError(t, err)
	require.Equal(t, "B-plan", stillB.Name)

	// Own tenancy view: own plan only, no trial settings, no B data.
	status, mine := doJSONAs(t, app, "GET", "/api/tenancy", nil, tenantToken)
	require.Equal(t, http.StatusOK, status, "body: %v", mine)
	myPlan, _ := mine["plan"].(map[string]any)
	require.NotNil(t, myPlan)
	require.Equal(t, planA.ID, myPlan["id"])
	require.Equal(t, "A public", myPlan["name_en"])
	_, leaked := mine["trial_settings"]
	require.False(t, leaked)
}

// TestAdminPlanPutOldClientPreservesDisplayFields: the shipped admin
// UI sends only name+limits on PUT; absent display fields must
// preserve stored landing data instead of wiping it. Explicit zero
// values still clear.
func TestAdminPlanPutOldClientPreservesDisplayFields(t *testing.T) {
	app := testApp(openTestStore(t))
	token := setupSuperAdmin(t, app, "bootstrap-passcode")

	status, created := doJSONAs(t, app, "POST", "/api/admin/plans", map[string]any{
		"name": "Pro", "max_devices": 5, "max_users": 10, "duration_days": 30, "storage_quota_bytes": 0, "disk_quota_bytes": 0,
		"name_ar": "الاحترافية", "name_en": "Pro", "features_en": "5 devices",
		"price_amount": 14900, "price_currency": "SAR", "price_period": "month",
		"visible_on_landing": true, "sort_order": 2,
	}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", created)
	planID, _ := created["id"].(string)
	require.NotEmpty(t, planID)

	// Old-client PUT: name + limits only.
	status, updated := doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, map[string]any{
		"name": "Pro", "max_devices": 6, "max_users": 10, "duration_days": 30, "storage_quota_bytes": 0, "disk_quota_bytes": 0,
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", updated)
	require.Equal(t, float64(6), updated["max_devices"])
	require.Equal(t, "الاحترافية", updated["name_ar"], "absent display fields must be preserved")
	require.Equal(t, float64(14900), updated["price_amount"])
	require.Equal(t, true, updated["visible_on_landing"])
	require.Equal(t, float64(2), updated["sort_order"])

	// Explicit zero values clear.
	status, cleared := doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, map[string]any{
		"name": "Pro", "max_devices": 6, "max_users": 10, "duration_days": 30, "storage_quota_bytes": 0, "disk_quota_bytes": 0,
		"name_ar": "", "price_amount": 0, "visible_on_landing": false, "sort_order": 0,
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", cleared)
	require.Equal(t, "", cleared["name_ar"])
	require.Equal(t, float64(0), cleared["price_amount"])
	require.Equal(t, false, cleared["visible_on_landing"])
}

// TestAdminTrialSettingsPartialPutPreservesQuotas: a partial PUT
// must not zero omitted quotas (0 = unlimited trial).
func TestAdminTrialSettingsPartialPutPreservesQuotas(t *testing.T) {
	app := testApp(openTestStore(t))
	token := setupSuperAdmin(t, app, "bootstrap-passcode")

	status, resp := doJSONAs(t, app, "PUT", "/api/admin/trial-settings", map[string]any{
		"enabled": true, "duration_days": 7,
	}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", resp)
	require.Equal(t, true, resp["enabled"])
	require.Equal(t, float64(7), resp["duration_days"])
	require.Equal(t, float64(1), resp["max_devices"], "omitted quota preserved, not unlimited")
	require.Equal(t, float64(3), resp["max_users"], "omitted quota preserved, not unlimited")
}
