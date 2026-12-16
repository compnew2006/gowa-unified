package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// handlerFakeScheduleBackend is the in-memory ScheduleBackend for the
// HTTP tests (same shape as the service test fake; handler_test cannot
// import service_test).
type handlerFakeScheduleBackend struct {
	mu    sync.Mutex
	seq   int
	byDev map[string]map[string]*domainSend.Schedule
}

func newHandlerFakeScheduleBackend() *handlerFakeScheduleBackend {
	return &handlerFakeScheduleBackend{byDev: map[string]map[string]*domainSend.Schedule{}}
}

func (f *handlerFakeScheduleBackend) CreateText(_ context.Context, deviceID, phone, message string, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	at, _ := time.Parse(time.RFC3339, opts.ScheduledAt)
	s := &domainSend.Schedule{
		ID: fmt.Sprintf("sch-%d", f.seq), MessageType: "text", Phone: phone, Summary: message,
		Status: "active", ScheduledAt: at, NextRunAt: &at, Timezone: opts.Timezone,
		Recurrence: opts.Recurrence, Weekdays: opts.Weekdays, DayOfMonth: opts.DayOfMonth,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if opts.EndAt != "" {
		if end, err := time.Parse(time.RFC3339, opts.EndAt); err == nil {
			s.EndAt = &end
		}
	}
	s.OccurrenceLimit = opts.OccurrenceLimit
	if f.byDev[deviceID] == nil {
		f.byDev[deviceID] = map[string]*domainSend.Schedule{}
	}
	f.byDev[deviceID][s.ID] = s
	return domainSend.GenericResponse{Status: "Message scheduled", ScheduleID: s.ID,
		ScheduledAt: at.Format(time.RFC3339), NextRunAt: at.Format(time.RFC3339)}, nil
}

func (f *handlerFakeScheduleBackend) CreateMedia(_ context.Context, deviceID, phone string, media jobs.MediaScheduleInput, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	at, _ := time.Parse(time.RFC3339, opts.ScheduledAt)
	s := &domainSend.Schedule{
		ID: fmt.Sprintf("sch-%d", f.seq), MessageType: media.Kind, Phone: phone, Summary: media.Caption,
		Status: "active", ScheduledAt: at, NextRunAt: &at, Timezone: opts.Timezone,
		Recurrence: opts.Recurrence, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if f.byDev[deviceID] == nil {
		f.byDev[deviceID] = map[string]*domainSend.Schedule{}
	}
	f.byDev[deviceID][s.ID] = s
	return domainSend.GenericResponse{Status: "Message scheduled", ScheduleID: s.ID,
		ScheduledAt: at.Format(time.RFC3339), NextRunAt: at.Format(time.RFC3339)}, nil
}

func (f *handlerFakeScheduleBackend) List(_ context.Context, deviceID string, filter domainSend.ScheduleFilter) (domainSend.ScheduleListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := domainSend.ScheduleListResponse{Pagination: pagination.Metadata{Limit: filter.Limit, Offset: filter.Offset}}
	for _, s := range f.byDev[deviceID] {
		if filter.Status != "" && s.Status != filter.Status {
			continue
		}
		if filter.Search != "" && !strings.Contains(s.Phone, filter.Search) && !strings.Contains(s.Summary, filter.Search) {
			continue
		}
		out.Data = append(out.Data, *s)
	}
	out.Pagination.Total = len(out.Data)
	return out, nil
}

func (f *handlerFakeScheduleBackend) Get(_ context.Context, deviceID, id string) (*domainSend.Schedule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.byDev[deviceID][id]; ok {
		cp := *s
		return &cp, nil
	}
	return nil, store.ErrNotFound
}

func (f *handlerFakeScheduleBackend) setStatus(deviceID, id, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.byDev[deviceID][id]
	if !ok {
		return store.ErrNotFound
	}
	s.Status = status
	if status == "cancelled" {
		s.NextRunAt = nil
	}
	return nil
}

func (f *handlerFakeScheduleBackend) Pause(_ context.Context, deviceID, id string) error {
	return f.setStatus(deviceID, id, "paused")
}

func (f *handlerFakeScheduleBackend) Resume(_ context.Context, deviceID, id string) error {
	return f.setStatus(deviceID, id, "active")
}

func (f *handlerFakeScheduleBackend) Cancel(_ context.Context, deviceID, id string) error {
	return f.setStatus(deviceID, id, "cancelled")
}

// testSchedulesApp mirrors the registerLiteAPI mount: auth public,
// schedules behind RequireAuth on the shared authed group.
func testSchedulesApp(st *store.Store, fakeDevices *handlerFakeDevices, backend *handlerFakeScheduleBackend) *fiber.App {
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fakeDevices, gateways)
	schedules := service.NewScheduleService(st, devices, backend, nil)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterGatewayRoutes(authed, gateways)
	handler.RegisterScheduleRoutes(authed, schedules)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

// mustScheduleTenant seeds one tenant + admin + one mapped fake device
// and returns the admin token and tenant id.
func mustScheduleTenant(t *testing.T, app *fiber.App, st *store.Store, fake *handlerFakeDevices, tag, deviceID string) (string, string) {
	t.Helper()
	token := mustTenantAdmin(t, app, st, 0, tag)
	user, err := st.GetUserByUsername(context.Background(), "admin-"+tag)
	require.NoError(t, err)
	require.NotNil(t, user.TenantID)
	_, err = fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: deviceID})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), deviceID, *user.TenantID, ""))
	return token, *user.TenantID
}

func mustScheduleAgent(t *testing.T, app *fiber.App, st *store.Store, tenantID, username string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("agentpass"), bcrypt.MinCost)
	require.NoError(t, err)
	_, err = st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: username, DisplayName: username,
		Role: "agent", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return loginAs(t, app, username, "agentpass")
}

func scheduleReqBody(futureHours int, phone, message string) map[string]any {
	return map[string]any{
		"phone": phone, "message": message,
		"scheduled_at": time.Now().UTC().Add(time.Duration(futureHours) * time.Hour).Format(time.RFC3339),
		"timezone":     "UTC",
		"recurrence":   "once",
	}
}

func TestScheduleRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/devices/dev-1/schedules"},
		{"POST", "/api/devices/dev-1/schedules"},
		{"PATCH", "/api/devices/dev-1/schedules/sch-1"},
		{"POST", "/api/devices/dev-1/schedules/sch-1/pause"},
		{"GET", "/api/unified/chats/dev-1/62812@s.whatsapp.net/schedules"},
		{"POST", "/api/unified/chats/dev-1/62812@s.whatsapp.net/schedules"},
		{"PATCH", "/api/unified/chats/dev-1/62812@s.whatsapp.net/schedules/sch-1"},
		{"POST", "/api/unified/chats/dev-1/62812@s.whatsapp.net/schedules/sch-1/cancel"},
	} {
		status, _, _ := doReqRaw(t, app, tc.method, tc.path, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestSchedulePageRoutes(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	token, _ := mustScheduleTenant(t, app, st, fake, "pg", "dev-pg")

	// Create → 201 with the schedule id.
	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-pg/schedules", scheduleReqBody(2, "628123456789", "hello"), token)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	results, _ := body["results"].(map[string]any)
	scheduleID, _ := results["schedule_id"].(string)
	require.NotEmpty(t, scheduleID)

	// List → 200, one row, manageable by its creator.
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-pg/schedules", nil, token)
	require.Equal(t, http.StatusOK, status, "list body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)
	row, _ := data[0].(map[string]any)
	require.Equal(t, true, row["can_manage"])

	// Pause / resume / cancel → 200.
	for _, action := range []string{"pause", "resume", "cancel"} {
		status, body, _ = doReq(t, app, "POST", "/api/devices/dev-pg/schedules/"+scheduleID+"/"+action, nil, token)
		require.Equal(t, http.StatusOK, status, "%s body: %v", action, body)
	}

	// Unknown action → 400.
	status, _, _ = doReq(t, app, "POST", "/api/devices/dev-pg/schedules/"+scheduleID+"/explode", nil, token)
	require.Equal(t, http.StatusBadRequest, status)

	// PATCH reschedules: new id, old cancelled.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-pg/schedules", scheduleReqBody(2, "628123456789", "first"), token)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	results, _ = body["results"].(map[string]any)
	oldID, _ := results["schedule_id"].(string)
	newAt := time.Now().UTC().Add(5 * time.Hour).Format(time.RFC3339)
	status, body, _ = doReq(t, app, "PATCH", "/api/devices/dev-pg/schedules/"+oldID,
		map[string]any{"scheduled_at": newAt, "message": "second"}, token)
	require.Equal(t, http.StatusOK, status, "patch body: %v", body)
	results, _ = body["results"].(map[string]any)
	newID, _ := results["schedule_id"].(string)
	require.NotEmpty(t, newID)
	require.NotEqual(t, oldID, newID)
}

// TestScheduleCrossTenantIs404 (L-25): both tenants share ONE store,
// app and schedule backend (this test already did — but it never
// created a real schedule, so it only proved an unknown device 404s).
// Tenant B must not read, update (PATCH) or delete (cancel) tenant A's
// real schedule, whether B names A's device or guesses A's schedule
// id on B's own device (spec R-T4: 404, never 403, never a leak).
func TestScheduleCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	tokenA, tenantA := mustScheduleTenant(t, app, st, fake, "xa", "dev-xa")
	tokenB, tenantB := mustScheduleTenant(t, app, st, fake, "xb", "dev-xb")
	require.NotEqual(t, tenantA, tenantB)

	// A real schedule owned by A, and one owned by B.
	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-xa/schedules", scheduleReqBody(2, "628123456789", "tenant A secret"), tokenA)
	require.Equal(t, http.StatusCreated, status, "create A body: %v", body)
	results, _ := body["results"].(map[string]any)
	scheduleA, _ := results["schedule_id"].(string)
	require.NotEmpty(t, scheduleA)
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-xb/schedules", scheduleReqBody(2, "628999999999", "tenant B own"), tokenB)
	require.Equal(t, http.StatusCreated, status, "create B body: %v", body)
	results, _ = body["results"].(map[string]any)
	scheduleB, _ := results["schedule_id"].(string)
	require.NotEmpty(t, scheduleB)
	require.NotEqual(t, scheduleA, scheduleB)

	listIDs := func(token, device string) []string {
		t.Helper()
		status, body, _ := doReq(t, app, "GET", "/api/devices/"+device+"/schedules", nil, token)
		require.Equal(t, http.StatusOK, status, "list %s body: %v", device, body)
		results, _ := body["results"].(map[string]any)
		data, _ := results["data"].([]any)
		ids := make([]string, 0, len(data))
		for _, row := range data {
			m, _ := row.(map[string]any)
			id, _ := m["id"].(string)
			ids = append(ids, id)
		}
		return ids
	}

	// List isolation: B sees only its own schedule, never A's.
	require.Equal(t, []string{scheduleB}, listIDs(tokenB, "dev-xb"))

	// B naming A's device: list, create, PATCH and every action 404 —
	// including with A's real schedule id.
	status, _, _ = doReq(t, app, "GET", "/api/devices/dev-xa/schedules", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "POST", "/api/devices/dev-xa/schedules", scheduleReqBody(2, "62812", "hi"), tokenB)
	require.Equal(t, http.StatusNotFound, status)
	newAt := time.Now().UTC().Add(5 * time.Hour).Format(time.RFC3339)
	status, _, _ = doReq(t, app, "PATCH", "/api/devices/dev-xa/schedules/"+scheduleA,
		map[string]any{"scheduled_at": newAt, "message": "hijack"}, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	for _, action := range []string{"pause", "resume", "cancel"} {
		status, _, _ = doReq(t, app, "POST", "/api/devices/dev-xa/schedules/"+scheduleA+"/"+action, nil, tokenB)
		require.Equal(t, http.StatusNotFound, status, "action %s on A's device", action)
	}

	// B guessing A's schedule id on B's OWN device: still 404.
	status, _, _ = doReq(t, app, "PATCH", "/api/devices/dev-xb/schedules/"+scheduleA,
		map[string]any{"scheduled_at": newAt, "message": "hijack"}, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	for _, action := range []string{"pause", "cancel"} {
		status, _, _ = doReq(t, app, "POST", "/api/devices/dev-xb/schedules/"+scheduleA+"/"+action, nil, tokenB)
		require.Equal(t, http.StatusNotFound, status, "action %s with A's id on B's device", action)
	}

	// A's schedule is untouched and A still sees it, still active.
	require.Equal(t, []string{scheduleA}, listIDs(tokenA, "dev-xa"))
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-xa/schedules", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "list A body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)
	row, _ := data[0].(map[string]any)
	require.Equal(t, "active", row["status"])
	require.Equal(t, "tenant A secret", row["summary"])
}

func TestScheduleNonOwnerActionIs403(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	adminToken, tenantID := mustScheduleTenant(t, app, st, fake, "ow", "dev-ow")
	agentToken := mustScheduleAgent(t, app, st, tenantID, "agent-ow")

	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-ow/schedules", scheduleReqBody(2, "628123456789", "hello"), adminToken)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	results, _ := body["results"].(map[string]any)
	scheduleID, _ := results["schedule_id"].(string)

	// Another agent in the same tenant cannot pause the admin's schedule.
	status, _, _ = doReq(t, app, "POST", "/api/devices/dev-ow/schedules/"+scheduleID+"/pause", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status)
}

func TestScheduleInboxRoutes(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	token, _ := mustScheduleTenant(t, app, st, fake, "ib", "dev-ib")
	chat := "628123456789@s.whatsapp.net"

	// Create in the chat drawer → 201.
	status, body, _ := doReq(t, app, "POST", "/api/unified/chats/dev-ib/"+chat+"/schedules",
		scheduleReqBody(2, "", "drawer msg"), token)
	require.Equal(t, http.StatusCreated, status, "create body: %v", body)
	results, _ := body["results"].(map[string]any)
	scheduleID, _ := results["schedule_id"].(string)
	require.NotEmpty(t, scheduleID)

	// A page-level create for another chat must not leak into this drawer.
	status, _, _ = doReq(t, app, "POST", "/api/devices/dev-ib/schedules", scheduleReqBody(2, "628999999999", "other"), token)
	require.Equal(t, http.StatusCreated, status)

	// Drawer list shows only this chat's schedules.
	status, body, _ = doReq(t, app, "GET", "/api/unified/chats/dev-ib/"+chat+"/schedules", nil, token)
	require.Equal(t, http.StatusOK, status, "list body: %v", body)
	results, _ = body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)

	// Drawer PATCH + action.
	newAt := time.Now().UTC().Add(5 * time.Hour).Format(time.RFC3339)
	status, body, _ = doReq(t, app, "PATCH", "/api/unified/chats/dev-ib/"+chat+"/schedules/"+scheduleID,
		map[string]any{"scheduled_at": newAt}, token)
	require.Equal(t, http.StatusOK, status, "patch body: %v", body)
	results, _ = body["results"].(map[string]any)
	newID, _ := results["schedule_id"].(string)
	require.NotEmpty(t, newID)
	status, _, _ = doReq(t, app, "POST", "/api/unified/chats/dev-ib/"+chat+"/schedules/"+newID+"/cancel", nil, token)
	require.Equal(t, http.StatusOK, status)
}

// Fix round 1 (concern 5): limited-role HTTP probes for the schedules
// gates — read (schedules:read), write (schedules:write), manage
// (schedules:manage, PATCH + :action).
func TestScheduleGatesLimitedRole(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	adminToken, _ := mustScheduleTenant(t, app, st, fake, "gate", "dev-gate")
	list := "/api/devices/dev-gate/schedules"

	// schedules:read only: list 200; create/patch/action 403.
	readToken := mustLimitedToken(t, app, st, adminToken, "Sched Reader", "sched-reader", []string{"schedules:read"})
	status, _, _ := doReq(t, app, "GET", list, nil, readToken)
	require.Equal(t, http.StatusOK, status)
	status, _, _ = doReq(t, app, "POST", list, scheduleReqBody(2, "628123456789", "hello"), readToken)
	require.Equal(t, http.StatusForbidden, status)

	// An admin-created schedule to PATCH/act on.
	status, body, _ := doReq(t, app, "POST", list, scheduleReqBody(2, "628123456789", "hello"), adminToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	scheduleID, _ := results["schedule_id"].(string)
	require.NotEmpty(t, scheduleID)
	newAt := time.Now().UTC().Add(5 * time.Hour).Format(time.RFC3339)
	status, _, _ = doReq(t, app, "PATCH", list+"/"+scheduleID,
		map[string]any{"scheduled_at": newAt, "message": "second"}, readToken)
	require.Equal(t, http.StatusForbidden, status)
	status, _, _ = doReq(t, app, "POST", list+"/"+scheduleID+"/pause", nil, readToken)
	require.Equal(t, http.StatusForbidden, status)

	// No schedules keys at all: list 403.
	noneToken := mustLimitedToken(t, app, st, adminToken, "Sched None", "sched-none", []string{"notes:read"})
	status, _, _ = doReq(t, app, "GET", list, nil, noneToken)
	require.Equal(t, http.StatusForbidden, status)
}

// S3: percent-encoded :deviceId/:jid (%40) must resolve on the
// schedule routes like literal-@ paths (the handler read them raw).
func TestScheduleEncodedDeviceAndChatHTTP(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	deviceID := "628123456789@s.whatsapp.net"
	token, _ := mustScheduleTenant(t, app, st, fake, "enc", deviceID)
	encDevice := "628123456789%40s.whatsapp.net"
	encChat := "628999999999%40s.whatsapp.net"

	status, body, _ := doReq(t, app, "POST",
		"/api/unified/chats/"+encDevice+"/"+encChat+"/schedules",
		scheduleReqBody(2, "", "encoded drawer msg"), token)
	require.Equal(t, http.StatusCreated, status, "encoded create body: %v", body)

	status, body, _ = doReq(t, app, "GET",
		"/api/unified/chats/"+encDevice+"/"+encChat+"/schedules", nil, token)
	require.Equal(t, http.StatusOK, status, "encoded list body: %v", body)
	results, _ := body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)

	status, body, _ = doReq(t, app, "GET", "/api/devices/"+encDevice+"/schedules", nil, token)
	require.Equal(t, http.StatusOK, status, "encoded device list body: %v", body)
}

// Instinct #226 caveat: schedule decode helper paths return
// 400 VALIDATION_ERROR on malformed JSON, never raw 500.
func TestScheduleInvalidJSON400(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	backend := newHandlerFakeScheduleBackend()
	app := testSchedulesApp(st, fake, backend)
	token, _ := mustScheduleTenant(t, app, st, fake, "badjson", "dev-badjson")
	for _, path := range []string{
		"/api/devices/dev-badjson/schedules",
		"/api/unified/chats/dev-badjson/62812@s.whatsapp.net/schedules",
	} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"phone":`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, path)
	}
}
