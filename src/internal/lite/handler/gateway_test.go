package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// TestMain operator-allowlists loopback for the whole package: the
// mock gateways are httptest servers on 127.0.0.1, which since the
// F-3 SSRF fix is a private target admitted only via
// GOWA_URL_ALLOWLIST — exactly how an operator admits a same-host
// gateway in production.
func TestMain(m *testing.M) {
	_ = os.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1,::1")
	service.BcryptCost = bcrypt.MinCost // F-18: race-gate speed; prod stays DefaultCost
	os.Exit(m.Run())
}

func TestGatewayHTTPFlow(t *testing.T) {
	// Mock remote GOWA for the probe/test paths.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "SUCCESS", "message": "ok",
				"results": map[string]any{"data": []map[string]any{{"id": "remote-1", "state": "logged_in"}}, "pagination": map[string]any{"limit": 0, "offset": 0, "total": 1}},
			})
		case "/app/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "SUCCESS", "message": "ok",
				"results": map[string]any{"version": "1.0.0", "os": "linux"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mock.Close)

	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())
	token := mustTenantAdmin(t, app, st, 0, "gw")

	// Create disabled (no probe) — 201, public view only.
	status, body, _ := doReq(t, app, "POST", "/api/settings/gateways",
		map[string]any{
			"name": "Remote", "url": mock.URL, "username": "u", "password": "secret",
			"webhook_secret": "hook", "enabled": false,
		}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	created, _ := body["results"].(map[string]any)
	id, _ := created["id"].(string)
	require.NotEmpty(t, id)
	require.Equal(t, true, created["has_password"])
	require.Equal(t, true, created["has_webhook_secret"])
	require.Nil(t, created["password"], "passwords never leave the server")
	require.Nil(t, created["webhook_secret"], "webhook secrets never leave the server")

	// Duplicate name in the same tenant → 400.
	status, body, _ = doReq(t, app, "POST", "/api/settings/gateways",
		map[string]any{"name": "Remote", "url": mock.URL, "enabled": false}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "CONNECTION_NAME_TAKEN", body["code"])

	// List, then probe the saved connection (updates status to connected).
	status, body, _ = doReq(t, app, "GET", "/api/settings/gateways", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	list, _ := body["results"].([]any)
	require.Len(t, list, 1)

	status, body, _ = doReq(t, app, "POST", "/api/settings/gateways/"+id+"/test",
		map[string]any{}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	probe, _ := body["results"].(map[string]any)
	require.Equal(t, true, probe["ok"])
	require.Equal(t, float64(1), probe["devicesCount"])

	// Candidate probe without saving anything.
	status, body, _ = doReq(t, app, "POST", "/api/settings/gateways/test",
		map[string]any{"url": mock.URL}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	probe, _ = body["results"].(map[string]any)
	require.Equal(t, true, probe["ok"])

	// Enable / disable round-trip.
	status, body, _ = doReq(t, app, "POST", "/api/settings/gateways/"+id+"/enable",
		map[string]any{}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	enabled, _ := body["results"].(map[string]any)
	require.Equal(t, true, enabled["enabled"])
	status, body, _ = doReq(t, app, "POST", "/api/settings/gateways/"+id+"/disable",
		map[string]any{}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	disabled, _ := body["results"].(map[string]any)
	require.Equal(t, false, disabled["enabled"])
	require.Equal(t, "disabled", disabled["status"])

	// Rename via PATCH.
	status, body, _ = doReq(t, app, "PATCH", "/api/settings/gateways/"+id,
		map[string]any{"name": "Renamed"}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	renamed, _ := body["results"].(map[string]any)
	require.Equal(t, "Renamed", renamed["name"])

	// Delete, then it is gone.
	status, body, _ = doReq(t, app, "DELETE", "/api/settings/gateways/"+id, nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "GET", "/api/settings/gateways", nil, token)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].([]any)
	require.Empty(t, list)
}

func TestGatewayHTTPCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())
	tokenA := mustTenantAdmin(t, app, st, 0, "gw-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "gw-b")

	status, body, _ := doReq(t, app, "POST", "/api/settings/gateways",
		map[string]any{"name": "Remote", "url": "http://127.0.0.1:9/", "enabled": false}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	created, _ := body["results"].(map[string]any)
	id, _ := created["id"].(string)

	// Tenant B cannot see, probe, patch, or delete tenant A's connection.
	status, _, _ = doReq(t, app, "PATCH", "/api/settings/gateways/"+id,
		map[string]any{"name": "Hijack"}, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "POST", "/api/settings/gateways/"+id+"/test",
		map[string]any{}, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "DELETE", "/api/settings/gateways/"+id, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "GET", "/api/settings/gateways", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].([]any)
	require.Empty(t, list)
}
