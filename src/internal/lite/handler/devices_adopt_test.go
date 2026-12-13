package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// Adopting a pre-existing external-gateway device over HTTP: discovery
// (GET /api/devices/unadopted) + adoption (POST /api/devices/adopt).
// The fake gateway already holds remote-1 before any Lite mapping —
// the migration case where GET /api/devices used to show zero accounts.
func TestDeviceHTTPAdoptPreExistingGatewayDevice(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		remote := map[string]any{"id": "remote-1", "phone_number": "966500000001",
			"state": "logged_in", "jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"}
		writeEnv := func(results any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "SUCCESS", "message": "ok", "results": results})
		}
		switch r.URL.Path {
		case "/devices":
			writeEnv(map[string]any{"data": []map[string]any{remote},
				"pagination": map[string]any{"limit": 0, "offset": 0, "total": 1}})
		case "/app/info":
			writeEnv(map[string]any{"version": "1.0.0", "os": "linux"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mock.Close)

	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())
	tokenA := mustTenantAdmin(t, app, st, 0, "adopt-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "adopt-b")

	// The new routes require auth like the rest of the device surface.
	status, _, _ := doReq(t, app, "GET", "/api/devices/unadopted", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
	status, _, _ = doReq(t, app, "POST", "/api/devices/adopt", map[string]any{}, "")
	require.Equal(t, http.StatusUnauthorized, status)

	// Tenant A registers the already-paired gateway: probe sees the
	// device, but the account surfaces are empty until adoption.
	status, body, _ := doReq(t, app, "POST", "/api/settings/gateways",
		map[string]any{"name": "Remote", "url": mock.URL, "enabled": true}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	connA, _ := body["results"].(map[string]any)["id"].(string)
	require.NotEmpty(t, connA)
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, body["results"])

	// Discovery surfaces the unadopted device with its gateway id.
	status, body, _ = doReq(t, app, "GET", "/api/devices/unadopted", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].([]any)
	require.Len(t, results, 1)
	row, _ := results[0].(map[string]any)
	require.Equal(t, "966500000001@s.whatsapp.net", row["id"])
	require.Equal(t, "remote-1", row["gateway_device_id"])
	require.Equal(t, connA, row["connection_id"])

	// Cross-tenant: B cannot discover or adopt through A's connection.
	status, _, _ = doReq(t, app, "GET", "/api/devices/unadopted?connection_id="+connA, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "POST", "/api/devices/adopt",
		map[string]any{"connection_id": connA, "device_id": "remote-1"}, tokenB)
	require.Equal(t, http.StatusNotFound, status)

	// A nonexistent device on A's own connection is a 404, not adopted.
	status, _, _ = doReq(t, app, "POST", "/api/devices/adopt",
		map[string]any{"connection_id": connA, "device_id": "no-such-device"}, tokenA)
	require.Equal(t, http.StatusNotFound, status)

	// Adopt: 201, then the device is in /devices + assignable-accounts
	// and gone from discovery. Re-adopting is a 200, not a duplicate.
	status, body, _ = doReq(t, app, "POST", "/api/devices/adopt",
		map[string]any{"connection_id": connA, "device_id": "remote-1", "display_name": "Sales line"}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	adopted, _ := body["results"].(map[string]any)
	require.Equal(t, "966500000001@s.whatsapp.net", adopted["id"])
	require.Equal(t, "Sales line", adopted["alias"])

	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, body["results"], 1)
	status, body, _ = doReq(t, app, "GET", "/api/users/assignable-accounts", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	accounts, _ := body["results"].(map[string]any)["accounts"].([]any)
	require.Len(t, accounts, 1)
	status, body, _ = doReq(t, app, "GET", "/api/devices/unadopted", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, body["results"])

	status, body, _ = doReq(t, app, "POST", "/api/devices/adopt",
		map[string]any{"connection_id": connA, "device_id": "remote-1"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// B with its own connection to the same gateway: discovery hides
	// A's device and adoption is the generic 409 DEVICE_ID_TAKEN.
	status, body, _ = doReq(t, app, "POST", "/api/settings/gateways",
		map[string]any{"name": "Remote B", "url": mock.URL, "enabled": true}, tokenB)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	connB, _ := body["results"].(map[string]any)["id"].(string)
	status, body, _ = doReq(t, app, "GET", "/api/devices/unadopted", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, body["results"], "another tenant's device must not leak into discovery")
	status, body, _ = doReq(t, app, "POST", "/api/devices/adopt",
		map[string]any{"connection_id": connB, "device_id": "remote-1"}, tokenB)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "DEVICE_ID_TAKEN", body["code"])
}
