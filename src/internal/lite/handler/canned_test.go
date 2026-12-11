package handler_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// itoaID renders a JSON-decoded numeric id (float64) as a path segment.
func itoaID(id float64) string { return fmt.Sprintf("%d", int64(id)) }

// testCannedApp mirrors the registerLiteAPI mount for the canned
// routes: auth public, canned behind RequireAuth on the shared authed
// group (PR9 adds the settings:write checks — until then any
// authenticated user may call them, the same interim PR4–PR7 used).
func testCannedApp(st *store.Store) *fiber.App {
	auth := service.NewAuthService(st, service.NewTenantService(st))
	canned := service.NewCannedService(st)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterCannedRoutes(authed, canned)
	return app
}

func TestCannedRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testCannedApp(st)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/canned-responses"},
		{"POST", "/api/canned-responses"},
		{"PUT", "/api/canned-responses/1"},
		{"DELETE", "/api/canned-responses/1"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestCannedRoutesCRUD(t *testing.T) {
	st := openTestStore(t)
	app := testCannedApp(st)
	mustTenantAdminHTTP(t, st, "Canned HTTP Co", "canned-http-admin", nil)
	token := loginAs(t, app, "canned-http-admin", "password123")

	// Create → 201, Lite envelope, author recorded.
	status, body, _ := doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": "Welcome", "body": "Welcome to our store!"}, token)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "Welcome", results["title"])
	require.Equal(t, "Welcome to our store!", results["body"])
	require.Equal(t, "canned-http-admin", results["created_by_name"])
	require.NotNil(t, results["created_by"])
	require.NotEmpty(t, results["created_at"])
	require.NotEmpty(t, results["updated_at"])
	id, _ := results["id"].(float64)
	require.NotZero(t, id)
	path := "/api/canned-responses/" + itoaID(id)

	// List → 200, one row, same shape as the contract
	// (src/api/contracts/canned-responses.ts).
	status, body, _ = doReq(t, app, "GET", "/api/canned-responses", nil, token)
	require.Equal(t, http.StatusOK, status, "list body: %v", body)
	list, _ := body["results"].([]any)
	require.Len(t, list, 1)
	row, _ := list[0].(map[string]any)
	require.Equal(t, "Welcome", row["title"])
	require.Equal(t, "Welcome to our store!", row["body"])

	// Partial update → 200, title kept, body replaced.
	status, body, _ = doReq(t, app, "PUT", path,
		map[string]any{"body": "Welcome — how can we help?"}, token)
	require.Equal(t, http.StatusOK, status, "update body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "Welcome", results["title"])
	require.Equal(t, "Welcome — how can we help?", results["body"])

	// Validation → 400 (empty title; title > 100 chars).
	status, body, _ = doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": " ", "body": "x"}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])

	// Unknown id → 404; bad id → 400.
	status, body, _ = doReq(t, app, "PUT", "/api/canned-responses/999999",
		map[string]any{"title": "Nope"}, token)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
	status, body, _ = doReq(t, app, "PUT", "/api/canned-responses/abc",
		map[string]any{"title": "Nope"}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	status, _, _ = doReq(t, app, "DELETE", "/api/canned-responses/xyz", nil, token)
	require.Equal(t, http.StatusBadRequest, status)

	// Delete → 200 with {id}; list is empty afterwards.
	status, body, _ = doReq(t, app, "DELETE", path, nil, token)
	require.Equal(t, http.StatusOK, status, "delete body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, id, results["id"])
	status, body, _ = doReq(t, app, "GET", "/api/canned-responses", nil, token)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].([]any)
	require.Empty(t, list)

	// Deleting again → 404.
	status, _, _ = doReq(t, app, "DELETE", path, nil, token)
	require.Equal(t, http.StatusNotFound, status)
}

func TestCannedRoutesCrossTenant(t *testing.T) {
	st := openTestStore(t)
	app := testCannedApp(st)
	mustTenantAdminHTTP(t, st, "Canned A Co", "canned-a-admin", nil)
	mustTenantAdminHTTP(t, st, "Canned B Co", "canned-b-admin", nil)
	tokenA := loginAs(t, app, "canned-a-admin", "password123")
	tokenB := loginAs(t, app, "canned-b-admin", "password123")

	status, body, _ := doReq(t, app, "POST", "/api/canned-responses",
		map[string]any{"title": "Team A only", "body": "Secret A"}, tokenA)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	results, _ := body["results"].(map[string]any)
	id, _ := results["id"].(float64)
	require.NotZero(t, id)

	// Tenant B's list is empty and A's row 404s for B on both
	// write routes (spec D16/R-T4).
	status, body, _ = doReq(t, app, "GET", "/api/canned-responses", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].([]any)
	require.Empty(t, list)
	path := "/api/canned-responses/" + itoaID(id)
	status, _, _ = doReq(t, app, "PUT", path, map[string]any{"title": "hijack"}, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "DELETE", path, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)

	// A's row survives B's attempts.
	status, body, _ = doReq(t, app, "GET", "/api/canned-responses", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].([]any)
	require.Len(t, list, 1)
}
