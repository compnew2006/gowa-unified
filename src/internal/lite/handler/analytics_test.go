package handler_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// Analytics routes (PR10, inventory analytics.ts): both behind
// RequireAuth + RequirePermission("analytics", "read"); Lite envelope
// {code: "SUCCESS", message, results}. Empty tenant → figures are
// zeros, not an error. The platform super-admin is denied at the gate
// (R20, 403) like every other tenant route.

// testAnalyticsApp mirrors the registerLiteAPI mount for the analytics
// routes: auth public, analytics behind RequireAuth on the shared
// authed group, before the admin group (which stays last).
func testAnalyticsApp(st *store.Store) *fiber.App {
	auth := service.NewAuthService(st, service.NewTenantService(st))
	analytics := service.NewAnalyticsService(st)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterAnalyticsRoutes(authed, analytics)
	return app
}

func TestAnalyticsRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testAnalyticsApp(st)

	for _, path := range []string{"/api/analytics/overview", "/api/analytics/agents"} {
		status, _, _ := doReq(t, app, "GET", path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, path)
	}
}

func TestAnalyticsOverviewHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testAnalyticsApp(st)
	mustTenantAdminHTTP(t, st, "Analytics HTTP Co", "analytics-http-admin", nil)
	token := loginAs(t, app, "analytics-http-admin", "password123")

	// Empty tenant: 200 with zeros, not an error.
	status, body, _ := doReq(t, app, "GET", "/api/analytics/overview", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.NotEmpty(t, results["day"])
	require.Equal(t, float64(0), results["openChats"])
	require.Equal(t, float64(0), results["waitingChats"])
	require.Equal(t, float64(0), results["closedToday"])
	require.Equal(t, float64(0), results["messagesReceivedToday"])
	require.Equal(t, float64(0), results["messagesSentToday"])

	// Seeded messages flow through: seed one inbound + one outbound
	// message inside the current Riyadh day and re-read.
	admin, err := st.GetUserByUsername(context.Background(), "analytics-http-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	now := time.Now()
	_, err = st.UpsertCachedMessages(context.Background(), *admin.TenantID, []store.CachedMessage{
		{ConnectionID: "", DeviceID: "dev-a", ChatJID: "111@s.whatsapp.net", ID: "h1",
			Content: "hi", Timestamp: now.Format(time.RFC3339), TimestampMs: now.UnixMilli()},
		{ConnectionID: "", DeviceID: "dev-a", ChatJID: "111@s.whatsapp.net", ID: "h2",
			Content: "hello", Timestamp: now.Format(time.RFC3339), TimestampMs: now.UnixMilli(), IsFromMe: true},
	}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	status, body, _ = doReq(t, app, "GET", "/api/analytics/overview", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(1), results["messagesReceivedToday"])
	require.Equal(t, float64(1), results["messagesSentToday"])
}

func TestAnalyticsAgentsHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testAnalyticsApp(st)
	mustTenantAdminHTTP(t, st, "Analytics Agents Co", "analytics-agents-admin", nil)
	token := loginAs(t, app, "analytics-agents-admin", "password123")

	// Only the admin exists: the admin never appears in the table.
	status, body, _ := doReq(t, app, "GET", "/api/analytics/agents", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	list, _ := body["results"].([]any)
	require.Empty(t, list)
}

func TestAnalyticsForbiddenWithoutPermission(t *testing.T) {
	st := openTestStore(t)
	app := testAnalyticsApp(st)
	mustTenantAdminHTTP(t, st, "Analytics 403 Co", "analytics-403-admin", nil)
	adminToken := loginAs(t, app, "analytics-403-admin", "password123")

	// Limited role holding only chats:read — no analytics:read.
	agentToken := mustLimitedToken(t, app, st, adminToken, "no-analytics", "analytics-403-agent", []string{"chats:read"})
	for _, path := range []string{"/api/analytics/overview", "/api/analytics/agents"} {
		status, body, _ := doReq(t, app, "GET", path, nil, agentToken)
		require.Equal(t, http.StatusForbidden, status, "%s body: %v", path, body)
	}
	// The admin still passes both.
	for _, path := range []string{"/api/analytics/overview", "/api/analytics/agents"} {
		status, _, _ := doReq(t, app, "GET", path, nil, adminToken)
		require.Equal(t, http.StatusOK, status, path)
	}
}

func TestAnalyticsSuperAdminDeniedAtGate(t *testing.T) {
	st := openTestStore(t)
	app := testAnalyticsApp(st)
	rootToken := setupSuperAdmin(t, app, "analytics-root-passcode")
	// R20: the super-admin holds every key but tenant routes deny it
	// at the RequirePermission gate — its authority is /api/admin only.
	for _, path := range []string{"/api/analytics/overview", "/api/analytics/agents"} {
		status, _, _ := doReq(t, app, "GET", path, nil, rootToken)
		require.Equal(t, http.StatusForbidden, status, path)
	}
}
