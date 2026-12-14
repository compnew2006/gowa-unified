package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Daily-reset routes: GET defaults → PUT → GET round-trip (embedded
// + remote pair), Arabic validation 400s, run-now semantics,
// cross-tenant 404, super-admin 403 (R20), missing permission 403.

func seedAssignment(t *testing.T, st *store.Store, tenantID, connID, deviceID, chatJID, status string, assignedUserID any) {
	t.Helper()
	_, err := st.ExecForTest(context.Background(), `
INSERT INTO chat_assignments (tenant_id, connection_id, device_id, chat_jid, status, assigned_user_id, updated_at)
VALUES (?, ?, ?, ?, ?, ?, 1700000000)`,
		tenantID, connID, deviceID, chatJID, status, assignedUserID)
	require.NoError(t, err)
}

func TestDailyResetHTTPFlowEmbedded(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testLifecycleApp(t, st, fake, &handlerFakeChatUsecase{})
	tokenA := mustTenantAdmin(t, app, st, 0, "dr-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "dr-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))
	path := "/api/devices/" + hLifeDevA + "/daily-reset"

	// Unauthenticated → 401 on all three.
	for _, tc := range []struct{ method, path string }{
		{"GET", path}, {"PUT", path}, {"POST", path + "/run"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}

	// GET defaults: disabled, hour 2, timezone "", embedded pair.
	status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])
	require.Equal(t, float64(2), results["reset_hour"])
	require.Equal(t, "", results["timezone"])
	require.Equal(t, "", results["connection_id"])
	require.Equal(t, hLifeDevA, results["device_id"])
	require.Nil(t, results["last_run_at"])
	require.Equal(t, float64(0), results["last_reset_count"])

	// PUT → GET round-trip.
	status, body, _ = doReq(t, app, "PUT", path, map[string]any{
		"enabled": true, "reset_hour": 3, "timezone": "Africa/Cairo",
	}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, float64(3), results["reset_hour"])
	require.Equal(t, "Africa/Cairo", results["timezone"])

	status, body, _ = doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, float64(3), results["reset_hour"])
	require.Equal(t, "Africa/Cairo", results["timezone"])
	require.NotNil(t, results["updated_at"])

	// Validation 400s with Lite's Arabic messages.
	for _, tc := range []struct {
		name string
		body map[string]any
		msg  string
	}{
		{"hour too big", map[string]any{"enabled": true, "reset_hour": 24, "timezone": ""}, "بين 0 و 23"},
		{"hour negative", map[string]any{"enabled": true, "reset_hour": -1, "timezone": ""}, "بين 0 و 23"},
		{"hour fractional", map[string]any{"enabled": true, "reset_hour": 2.5, "timezone": ""}, "رقمًا صحيحًا"},
		{"hour missing", map[string]any{"enabled": true, "timezone": ""}, "ساعة إعادة التعيين مطلوبة"},
		{"enabled missing", map[string]any{"reset_hour": 2, "timezone": ""}, "حالة التفعيل مطلوبة"},
		{"bad timezone", map[string]any{"enabled": true, "reset_hour": 2, "timezone": "Mars/Olympus"}, "المنطقة الزمنية غير صالحة"},
	} {
		status, body, _ = doReq(t, app, "PUT", path, tc.body, tokenA)
		require.Equal(t, http.StatusBadRequest, status, "%s body: %v", tc.name, body)
		require.Equal(t, "VALIDATION_ERROR", body["code"], tc.name)
		require.Contains(t, body["message"], tc.msg, tc.name)
	}

	// Cross-tenant: tenant B → 404 NOT_FOUND on all three, never 403.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", path, nil},
		{"PUT", path, map[string]any{"enabled": true, "reset_hour": 2, "timezone": ""}},
		{"POST", path + "/run", map[string]any{}},
	} {
		status, body, _ = doReq(t, app, tc.method, tc.path, tc.body, tokenB)
		require.Equal(t, http.StatusNotFound, status, "%s body: %v", tc.method, body)
		require.Equal(t, "NOT_FOUND", body["code"], tc.method)
	}

	// Missing permission: accounts:read only → GET ok, PUT/run 403;
	// no accounts keys → GET 403 too.
	readOnly := mustLimitedToken(t, app, st, tokenA, "DR Read", "dr-read", []string{"accounts:read"})
	status, _, _ = doReq(t, app, "GET", path, nil, readOnly)
	require.Equal(t, http.StatusOK, status)
	status, body, _ = doReq(t, app, "PUT", path, map[string]any{
		"enabled": true, "reset_hour": 2, "timezone": "",
	}, readOnly)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	status, _, _ = doReq(t, app, "POST", path+"/run", map[string]any{}, readOnly)
	require.Equal(t, http.StatusForbidden, status)
	noKeys := mustLimitedToken(t, app, st, tokenA, "DR None", "dr-none", []string{"notes:read"})
	status, _, _ = doReq(t, app, "GET", path, nil, noKeys)
	require.Equal(t, http.StatusForbidden, status)

	// Run-now: only open assigned 1:1 chats reset. (last_run_date
	// may already be today from the PUT schedule adjustment — the
	// manual run must not change it either way.)
	status, body, _ = doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	lastRunDateBefore := results["last_run_date"]
	adminSU, err := st.GetSessionUser(ctx, tokenA)
	require.NoError(t, err)
	adminID := adminSU.User.ID
	seedAssignment(t, st, tenantA, "", hLifeDevA, hLifeChatA1, "open", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, hLifeChatA2, "open", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, "120363000000000000@g.us", "open", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, "120363111111111111@newsletter", "open", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, "status@broadcast", "open", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, "5555555555@s.whatsapp.net", "closed", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, "6666666666@s.whatsapp.net", "pending", adminID)
	seedAssignment(t, st, tenantA, "", hLifeDevA, "7777777777@s.whatsapp.net", "open", nil)

	status, body, _ = doReq(t, app, "POST", path+"/run", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(2), results["reset_count"])
	require.Equal(t, "manual", results["trigger"])
	chatJIDs, _ := results["chat_jids"].([]any)
	require.Len(t, chatJIDs, 2)

	for _, jid := range []string{hLifeChatA1, hLifeChatA2} {
		a, err := st.GetChatAssignment(ctx, tenantA, "", hLifeDevA, jid)
		require.NoError(t, err)
		require.Equal(t, "pending", a.Status, jid)
		require.Nil(t, a.AssignedUserID, jid)
		events, err := st.ListLifecycleEvents(ctx, tenantA, "", hLifeDevA, jid, 10)
		require.NoError(t, err)
		require.Len(t, events, 1, jid)
		require.Equal(t, "released", events[0].EventType)
		require.Equal(t, "إعادة تعيين جماعية للمحادثات المسندة", events[0].Note)
		require.NotNil(t, events[0].TargetUserID)
		require.Equal(t, adminID, *events[0].TargetUserID)
	}
	// Excluded rows untouched.
	for jid, want := range map[string]string{
		"120363000000000000@g.us":       "open",
		"120363111111111111@newsletter": "open",
		"status@broadcast":              "open",
		"5555555555@s.whatsapp.net":     "closed",
		"7777777777@s.whatsapp.net":     "open",
	} {
		a, err := st.GetChatAssignment(ctx, tenantA, "", hLifeDevA, jid)
		require.NoError(t, err)
		require.Equal(t, want, a.Status, jid)
	}

	// Second run: nothing left → 0. Settings carry last_run_*.
	status, body, _ = doReq(t, app, "POST", path+"/run", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(0), results["reset_count"])

	status, body, _ = doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(0), results["last_reset_count"])
	require.NotNil(t, results["last_run_at"])
	// Manual run does not consume the scheduled day.
	require.Equal(t, lastRunDateBefore, results["last_run_date"])
}

func TestDailyResetSuperAdminDenied(t *testing.T) {
	st := openTestStore(t)
	app := testLifecycleApp(t, st, newHandlerFakeDevices(), &handlerFakeChatUsecase{})
	superToken := setupSuperAdmin(t, app, "dr-super-passcode")
	path := "/api/devices/" + hLifeDevA + "/daily-reset"
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", path, nil},
		{"PUT", path, map[string]any{"enabled": true, "reset_hour": 2, "timezone": ""}},
		{"POST", path + "/run", map[string]any{}},
	} {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, superToken)
		require.Equal(t, http.StatusForbidden, status, "%s body: %v", tc.method, body)
		require.Equal(t, "FORBIDDEN", body["code"], tc.method)
	}
}

func TestDailyResetHTTPFlowRemote(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Stub remote GOWA: one logged-in device.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/devices" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "SUCCESS", "message": "ok",
				"results": map[string]any{
					"data": []map[string]any{{
						"id": "remote-1", "jid": "2222222222@s.whatsapp.net",
						"display_name": "Remote One", "state": "logged_in",
					}},
					"pagination": map[string]any{"limit": 0, "offset": 0, "total": 1},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(mock.Close)

	app := testLifecycleApp(t, st, newHandlerFakeDevices(), &handlerFakeChatUsecase{})
	tokenA := mustTenantAdmin(t, app, st, 0, "dr-remote")
	tenantA := tenantIDForToken(t, app, tokenA)
	created, err := st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantA, Name: "gw-dr", URL: mock.URL, Enabled: true, Status: "unknown",
	})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "remote-1", tenantA, ""))
	require.NoError(t, st.MapDevice(ctx, "2222222222@s.whatsapp.net", tenantA, ""))

	path := "/api/devices/2222222222@s.whatsapp.net/daily-reset?connection_id=" + created.ID

	// GET defaults keyed by the remote pair.
	status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])
	require.Equal(t, float64(2), results["reset_hour"])
	require.Equal(t, created.ID, results["connection_id"])

	// PUT (connection_id in body, as the UI sends) → GET round-trip.
	status, body, _ = doReq(t, app, "PUT", "/api/devices/2222222222@s.whatsapp.net/daily-reset",
		map[string]any{
			"enabled": true, "reset_hour": 4, "timezone": "Asia/Riyadh",
			"connection_id": created.ID,
		}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, float64(4), results["reset_hour"])
	require.Equal(t, "Asia/Riyadh", results["timezone"])
	require.Equal(t, created.ID, results["connection_id"])

	status, body, _ = doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, float64(4), results["reset_hour"])
}

// restrictTokenToDevices sets the token user's device allow-list
// (empty pairs = unrestricted, the Lite rule).
func restrictTokenToDevices(t *testing.T, st *store.Store, token string, pairs ...store.DeviceAccessPair) {
	t.Helper()
	su, err := st.GetSessionUser(context.Background(), token)
	require.NoError(t, err)
	require.NotNil(t, su.TenantID)
	require.NoError(t, st.SetUserDeviceAccess(context.Background(), *su.TenantID, su.User.ID, pairs))
}

// Device-grant parity (Lite assertDeviceAccess on all three
// daily-reset routes): accounts:read/write alone is not device
// access. A restricted user outside the grant gets 403
// DEVICE_FORBIDDEN (Lite's Arabic message) on GET/PUT/run and
// nothing is saved or reset; inside the grant and with an empty
// allow-list (unrestricted) all three succeed. Cross-tenant stays
// 404 NOT_FOUND even for a restricted user — tenancy resolves
// before the grant check (claim pattern), so the 403/404 split
// never probes another tenant's devices.
func TestDailyResetDeviceGrant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testLifecycleApp(t, st, fake, &handlerFakeChatUsecase{})
	tokenA := mustTenantAdmin(t, app, st, 0, "dr-grant-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "dr-grant-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))
	path := "/api/devices/" + hLifeDevA + "/daily-reset"
	putBody := map[string]any{"enabled": true, "reset_hour": 5, "timezone": "Africa/Cairo"}

	// Seed an open assigned chat: a forbidden run must not reset it.
	adminSU, err := st.GetSessionUser(ctx, tokenA)
	require.NoError(t, err)
	seedAssignment(t, st, tenantA, "", hLifeDevA, hLifeChatA1, "open", adminSU.User.ID)

	// Restricted to another device, holding accounts:read+write.
	restricted := mustLimitedToken(t, app, st, tokenA, "DR Restricted", "dr-restricted",
		[]string{"accounts:read", "accounts:write"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "9999999999@s.whatsapp.net"})
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", path, nil},
		{"PUT", path, putBody},
		{"POST", path + "/run", map[string]any{}},
	} {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, restricted)
		require.Equal(t, http.StatusForbidden, status, "%s body: %v", tc.method, body)
		require.Equal(t, "DEVICE_FORBIDDEN", body["code"], tc.method)
		require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", body["message"], tc.method)
	}
	// Nothing saved, nothing reset.
	status, body, _ := doReq(t, app, "GET", path, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])
	a, err := st.GetChatAssignment(ctx, tenantA, "", hLifeDevA, hLifeChatA1)
	require.NoError(t, err)
	require.Equal(t, "open", a.Status)

	// Granted this device: all three succeed.
	granted := mustLimitedToken(t, app, st, tokenA, "DR Granted", "dr-granted",
		[]string{"accounts:read", "accounts:write"})
	restrictTokenToDevices(t, st, granted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: hLifeDevA})
	status, _, _ = doReq(t, app, "GET", path, nil, granted)
	require.Equal(t, http.StatusOK, status)
	status, body, _ = doReq(t, app, "PUT", path, putBody, granted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", path+"/run", map[string]any{}, granted)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(1), results["reset_count"])

	// Empty allow-list = unrestricted: all three succeed.
	unrestricted := mustLimitedToken(t, app, st, tokenA, "DR Unrestricted", "dr-unrestricted",
		[]string{"accounts:read", "accounts:write"})
	status, _, _ = doReq(t, app, "GET", path, nil, unrestricted)
	require.Equal(t, http.StatusOK, status)
	status, _, _ = doReq(t, app, "PUT", path, putBody, unrestricted)
	require.Equal(t, http.StatusOK, status)
	status, _, _ = doReq(t, app, "POST", path+"/run", map[string]any{}, unrestricted)
	require.Equal(t, http.StatusOK, status)

	// Cross-tenant restricted user: 404 NOT_FOUND on all three,
	// never 403 (tenancy before grant).
	restrictTokenToDevices(t, st, tokenB,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "9999999999@s.whatsapp.net"})
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", path, nil},
		{"PUT", path, putBody},
		{"POST", path + "/run", map[string]any{}},
	} {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, tokenB)
		require.Equal(t, http.StatusNotFound, status, "%s body: %v", tc.method, body)
		require.Equal(t, "NOT_FOUND", body["code"], tc.method)
	}
}
