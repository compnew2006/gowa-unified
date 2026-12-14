package handler_test

// F-9 expiry surface: the 403 carries expires_at and no raw tenant
// UUID (the UI renders its translated expiry screen from the code),
// /auth/me exposes tenant_expires_at for the 7-day countdown,
// /auth/status reports tenant_expired for a live-but-expired
// session (boot shows the expiry screen, not landing), and logout
// still works for an expired tenant (the screen's exit path).

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func TestExpirySurfaceF9(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan, err := service.NewPlanService(st).CreatePlan(ctx, &store.Plan{Name: "plan-f9"})
	require.NoError(t, err)
	// Expires in 3 days: inside the UI's 7-day countdown window.
	soon := time.Now().Add(3 * 24 * time.Hour).UTC().Truncate(time.Second)
	tenant, _, err := tenants.CreateTenantWithAdmin(ctx, "F9 Co", plan.ID, &soon,
		"f9-admin", "password123", "F9 Admin")
	require.NoError(t, err)

	token := loginAs(t, app, "f9-admin", "password123")

	// Countdown data on /auth/me.
	status, body, _ := doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusOK, status)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, soon.Format(time.RFC3339), results["tenant_expires_at"])

	// Expire the tenant under the live session.
	past := time.Now().Add(-time.Hour)
	require.NoError(t, tenants.ExtendExpiry(ctx, tenant.ID, &past))

	// API calls 403 with code + expires_at, never the tenant UUID.
	status, body, _ = doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "TENANT_EXPIRED", body["code"])
	require.NotEmpty(t, body["expires_at"])
	require.NotContains(t, body["message"], tenant.ID)

	// Boot status distinguishes "expired session" from "no session".
	status, body, _ = doReq(t, app, "GET", "/api/auth/status", nil, token)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, false, results["authenticated"])
	require.Equal(t, true, results["tenant_expired"])
	require.NotEmpty(t, results["tenant_expires_at"])

	// Logout path: the expiry screen can revoke the session.
	status, body, _ = doReq(t, app, "POST", "/api/auth/logout", nil, token)
	require.Equal(t, http.StatusOK, status, "logout body: %v", body)

	// After logout the token is gone: no longer tenant_expired.
	status, body, _ = doReq(t, app, "GET", "/api/auth/status", nil, token)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, false, results["tenant_expired"])

	// Fresh login refuses with the same clean shape.
	status, body, _ = doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "f9-admin", "password": "password123"}, "")
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "TENANT_EXPIRED", body["code"])
	require.NotEmpty(t, body["expires_at"])
	require.NotContains(t, body["message"], tenant.ID)
}
