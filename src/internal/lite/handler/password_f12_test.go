package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// F-12: self-service change-password + super-admin tenant-admin reset.

func f12Tenant(t *testing.T, st *store.Store, name, adminUsername string) (*store.Tenant, *store.User) {
	t.Helper()
	plans := service.NewPlanService(st)
	plan, err := plans.CreatePlan(context.Background(), &store.Plan{Name: "plan-" + name})
	require.NoError(t, err)
	tenant, admin, err := service.NewTenantService(st).CreateTenantWithAdmin(
		context.Background(), name, plan.ID, nil, adminUsername, "password123", adminUsername)
	require.NoError(t, err)
	return tenant, admin
}

func TestF12ChangePasswordRevokesAndRotates(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	f12Tenant(t, st, "Change Co", "change-admin")
	token := loginAs(t, app, "change-admin", "password123")
	otherToken := loginAs(t, app, "change-admin", "password123")

	// Wrong current → 401; same/short new → 400. Nothing revoked.
	status, body, _ := doReq(t, app, "POST", "/api/auth/change-password",
		map[string]any{"current_password": "wrong-password", "new_password": "newpassword123"}, token)
	require.Equal(t, http.StatusUnauthorized, status, "body: %v", body)
	require.Equal(t, "INVALID_CREDENTIALS", body["code"])
	for _, bad := range []string{"password123", "short"} {
		status, body, _ = doReq(t, app, "POST", "/api/auth/change-password",
			map[string]any{"current_password": "password123", "new_password": bad}, token)
		require.Equal(t, http.StatusBadRequest, status, "new=%q body: %v", bad, body)
		require.Equal(t, "VALIDATION_ERROR", body["code"])
	}
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, token)
	require.Equal(t, http.StatusOK, status, "failed changes revoke nothing")

	// No session → 401.
	status, _, _ = doReq(t, app, "POST", "/api/auth/change-password",
		map[string]any{"current_password": "password123", "new_password": "newpassword123"}, "")
	require.Equal(t, http.StatusUnauthorized, status)

	// Success: fresh token + cookie, every old session revoked.
	status, body, headers := doReq(t, app, "POST", "/api/auth/change-password",
		map[string]any{"current_password": "password123", "new_password": "newpassword123"}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	newToken, _ := results["token"].(string)
	require.NotEmpty(t, newToken)
	require.NotEqual(t, token, newToken)
	require.Equal(t, float64(2), results["revokedCount"])
	require.Contains(t, headers.Get("Set-Cookie"), "gowa_session="+newToken)

	for _, dead := range []string{token, otherToken} {
		status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, dead)
		require.Equal(t, http.StatusUnauthorized, status, "old sessions are revoked")
	}
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, newToken)
	require.Equal(t, http.StatusOK, status, "rotated session works")

	status, _, _ = doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "change-admin", "password": "password123"}, "")
	require.Equal(t, http.StatusUnauthorized, status, "old password is dead")
	_ = loginAs(t, app, "change-admin", "newpassword123")
}

func TestF12ChangePasswordSuperAdminAndRateLimit(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	rootToken := setupSuperAdmin(t, app, "passcode-123")

	// Guessing the current password caps at the login limit (10).
	for i := 0; i < 10; i++ {
		status, _, _ := doReq(t, app, "POST", "/api/auth/change-password",
			map[string]any{"current_password": fmt.Sprintf("guess-%d-password", i), "new_password": "newpassword123"}, rootToken)
		require.Equal(t, http.StatusUnauthorized, status, "attempt %d", i)
	}
	status, body, headers := doReq(t, app, "POST", "/api/auth/change-password",
		map[string]any{"current_password": "password123", "new_password": "newpassword123"}, rootToken)
	require.Equal(t, http.StatusTooManyRequests, status, "body: %v", body)
	require.Equal(t, "RATE_LIMITED", body["code"])
	require.NotEmpty(t, headers.Get("Retry-After"))
}

func TestF12SuperAdminResetsTenantAdminPassword(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	ctx := context.Background()
	rootToken := setupSuperAdmin(t, app, "passcode-123")
	tenant, admin := f12Tenant(t, st, "Reset Co", "reset-admin")
	otherTenant, otherAdmin := f12Tenant(t, st, "Other Co", "other-admin")
	_ = otherTenant

	// A non-admin agent in the same tenant: out of reset scope.
	hash, err := bcrypt.GenerateFromPassword([]byte("agentpassword123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	agent, err := st.CreateUser(ctx, &store.User{
		TenantID: &tenant.ID, Username: "reset-agent", DisplayName: "Agent",
		Role: "agent", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	adminToken := loginAs(t, app, "reset-admin", "password123")
	agentToken := loginAs(t, app, "reset-agent", "agentpassword123")

	resetPath := fmt.Sprintf("/api/admin/tenants/%s/users/%d/reset-password", tenant.ID, admin.ID)

	// Tenant admin and anonymous callers are refused.
	status, _, _ := doReq(t, app, "POST", resetPath,
		map[string]any{"new_password": "resetpassword123"}, adminToken)
	require.Equal(t, http.StatusForbidden, status)
	status, _, _ = doReq(t, app, "POST", resetPath,
		map[string]any{"new_password": "resetpassword123"}, "")
	require.Equal(t, http.StatusUnauthorized, status)

	// Short password → 400, nothing revoked.
	status, body, _ := doReq(t, app, "POST", resetPath,
		map[string]any{"new_password": "short"}, rootToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	// Non-admin target and cross-tenant admin id → 404, sessions intact.
	status, _, _ = doReq(t, app, "POST",
		fmt.Sprintf("/api/admin/tenants/%s/users/%d/reset-password", tenant.ID, agent.ID),
		map[string]any{"new_password": "resetpassword123"}, rootToken)
	require.Equal(t, http.StatusNotFound, status, "agents are reset by their tenant admin, not the super-admin")
	status, _, _ = doReq(t, app, "POST",
		fmt.Sprintf("/api/admin/tenants/%s/users/%d/reset-password", tenant.ID, otherAdmin.ID),
		map[string]any{"new_password": "resetpassword123"}, rootToken)
	require.Equal(t, http.StatusNotFound, status, "cross-tenant id is a 404")
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, agentToken)
	require.Equal(t, http.StatusOK, status)

	// The reset itself: admin sessions revoked, new password logs in.
	status, body, _ = doReq(t, app, "POST", resetPath,
		map[string]any{"new_password": "resetpassword123"}, rootToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, float64(1), results["revokedCount"])

	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, adminToken)
	require.Equal(t, http.StatusUnauthorized, status, "reset revokes the admin's sessions")
	status, _, _ = doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "reset-admin", "password": "password123"}, "")
	require.Equal(t, http.StatusUnauthorized, status)
	_ = loginAs(t, app, "reset-admin", "resetpassword123")
	// The agent was never touched.
	status, _, _ = doReq(t, app, "GET", "/api/auth/me", nil, agentToken)
	require.Equal(t, http.StatusOK, status)
}

func TestF12ResetRateLimit(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	rootToken := setupSuperAdmin(t, app, "passcode-123")
	tenant, admin := f12Tenant(t, st, "Limit Co", "limit-admin")
	resetPath := fmt.Sprintf("/api/admin/tenants/%s/users/%d/reset-password", tenant.ID, admin.ID)

	// Every attempt counts (successes included): 10 pass, 11th caps.
	for i := 0; i < 10; i++ {
		status, body, _ := doReq(t, app, "POST", resetPath,
			map[string]any{"new_password": fmt.Sprintf("resetpassword%d", i)}, rootToken)
		require.Equal(t, http.StatusOK, status, "attempt %d body: %v", i, body)
	}
	status, body, headers := doReq(t, app, "POST", resetPath,
		map[string]any{"new_password": "resetpassword-final"}, rootToken)
	require.Equal(t, http.StatusTooManyRequests, status, "body: %v", body)
	require.Equal(t, "RATE_LIMITED", body["code"])
	require.NotEmpty(t, headers.Get("Retry-After"))
}
