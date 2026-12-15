package service_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// fakeScheduleBackend is an in-memory ScheduleBackend for the lite
// service tests: it records creates and serves list/get/pause/resume/
// cancel out of a map, keyed by device id. No GOWA, no network.
type fakeScheduleBackend struct {
	mu      sync.Mutex
	seq     int
	byDev   map[string]map[string]*domainSend.Schedule
	created []fakeScheduleCreate
	// cancelErr/getErr, when set, make Cancel/Get fail with that
	// error (transient-backend injection for the fire-guard sweep).
	cancelErr error
	getErr    error
	// pauseErrFor injects a Pause failure for one schedule id.
	pauseErrFor map[string]error
}

// setErrors arms (or clears, with nils) the injected Cancel/Get
// failures. Locked: the background grant sweep may call the fake
// concurrently with the test.
func (f *fakeScheduleBackend) setErrors(cancelErr, getErr error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelErr = cancelErr
	f.getErr = getErr
}

type fakeScheduleCreate struct {
	deviceID string
	phone    string
	message  string
	media    *jobs.MediaScheduleInput
	opts     domainSend.ScheduleOptions
}

func newFakeScheduleBackend() *fakeScheduleBackend {
	return &fakeScheduleBackend{byDev: map[string]map[string]*domainSend.Schedule{}}
}

func (f *fakeScheduleBackend) nextID() string {
	f.seq++
	return fmt.Sprintf("sch-%d", f.seq)
}

func (f *fakeScheduleBackend) add(deviceID string, s *domainSend.Schedule) {
	if f.byDev[deviceID] == nil {
		f.byDev[deviceID] = map[string]*domainSend.Schedule{}
	}
	f.byDev[deviceID][s.ID] = s
}

func (f *fakeScheduleBackend) CreateText(_ context.Context, deviceID, phone, message string, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, _ := time.Parse(time.RFC3339, opts.ScheduledAt)
	s := &domainSend.Schedule{
		ID: sID(f), MessageType: "text", Phone: phone, Summary: message,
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
	f.add(deviceID, s)
	f.created = append(f.created, fakeScheduleCreate{deviceID: deviceID, phone: phone, message: message, opts: opts})
	return domainSend.GenericResponse{Status: "Message scheduled", ScheduleID: s.ID,
		ScheduledAt: at.Format(time.RFC3339), NextRunAt: at.Format(time.RFC3339)}, nil
}

func sID(f *fakeScheduleBackend) string { return f.nextID() }

func (f *fakeScheduleBackend) CreateMedia(_ context.Context, deviceID, phone string, media jobs.MediaScheduleInput, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, _ := time.Parse(time.RFC3339, opts.ScheduledAt)
	s := &domainSend.Schedule{
		ID: sID(f), MessageType: media.Kind, Phone: phone, Summary: media.Caption,
		Status: "active", ScheduledAt: at, NextRunAt: &at, Timezone: opts.Timezone,
		Recurrence: opts.Recurrence, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	f.add(deviceID, s)
	cp := media
	f.created = append(f.created, fakeScheduleCreate{deviceID: deviceID, phone: phone, message: media.Caption, media: &cp, opts: opts})
	return domainSend.GenericResponse{Status: "Message scheduled", ScheduleID: s.ID,
		ScheduledAt: at.Format(time.RFC3339), NextRunAt: at.Format(time.RFC3339)}, nil
}

func (f *fakeScheduleBackend) List(_ context.Context, deviceID string, filter domainSend.ScheduleFilter) (domainSend.ScheduleListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := domainSend.ScheduleListResponse{Pagination: pagination.Metadata{Limit: filter.Limit, Offset: filter.Offset}}
	for _, s := range f.byDev[deviceID] {
		if filter.Status != "" && s.Status != filter.Status {
			continue
		}
		if filter.MessageType != "" && s.MessageType != filter.MessageType {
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

func (f *fakeScheduleBackend) Get(_ context.Context, deviceID, id string) (*domainSend.Schedule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	if s, ok := f.byDev[deviceID][id]; ok {
		cp := *s
		return &cp, nil
	}
	return nil, store.ErrNotFound
}

func (f *fakeScheduleBackend) Pause(_ context.Context, deviceID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pauseErrFor[id]; err != nil {
		return err
	}
	s, ok := f.byDev[deviceID][id]
	if !ok {
		return store.ErrNotFound
	}
	if s.Status != "active" {
		return fmt.Errorf("cannot pause while %s", s.Status)
	}
	s.Status = "paused"
	return nil
}

func (f *fakeScheduleBackend) Resume(_ context.Context, deviceID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.byDev[deviceID][id]
	if !ok {
		return store.ErrNotFound
	}
	if s.Status != "paused" {
		return fmt.Errorf("cannot resume while %s", s.Status)
	}
	s.Status = "active"
	return nil
}

func (f *fakeScheduleBackend) Cancel(_ context.Context, deviceID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelErr != nil {
		return f.cancelErr
	}
	s, ok := f.byDev[deviceID][id]
	if !ok {
		return store.ErrNotFound
	}
	if s.Status == "cancelled" || s.Status == "completed" {
		return fmt.Errorf("cannot cancel while %s", s.Status)
	}
	s.Status = "cancelled"
	s.NextRunAt = nil
	return nil
}

// fakeScheduleHub records WS broadcasts.
type fakeScheduleHub struct {
	mu     sync.Mutex
	events []ws.WsEvent
	tenant []string
}

func (h *fakeScheduleHub) Broadcast(tenantID string, event ws.WsEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, event)
	h.tenant = append(h.tenant, tenantID)
}

func (h *fakeScheduleHub) BroadcastBridgeStatus() {}

// scheduleTestEnv is one tenant + admin + mapped embedded device.
type scheduleTestEnv struct {
	st      *store.Store
	ctx     context.Context
	tenant  *store.Tenant
	admin   *store.User
	devices *service.DeviceService
	fake    *fakeDeviceUsecase
	backend *fakeScheduleBackend
	hub     *fakeScheduleHub
	svc     *service.ScheduleService
}

func newScheduleTestEnv(t *testing.T, tag string) *scheduleTestEnv {
	t.Helper()
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Sched "+tag, plan.ID, nil, "sched-admin-"+tag, "pw123456", "Sched Admin")
	require.NoError(t, err)
	fake := newFakeDeviceUsecase()
	_, err = fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "dev-" + tag})
	require.NoError(t, err)
	// The fake device is never logged in, so its handle is the slot
	// alias; map the alias to the tenant.
	require.NoError(t, st.MapDevice(ctx, "dev-"+tag, tenant.ID, ""))
	devices := testDeviceService(t, st, fake)
	backend := newFakeScheduleBackend()
	hub := &fakeScheduleHub{}
	svc := service.NewScheduleService(st, devices, backend, hub)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	return &scheduleTestEnv{st: st, ctx: tctx, tenant: tenant, admin: admin,
		devices: devices, fake: fake, backend: backend, hub: hub, svc: svc}
}

// addTenant seeds a SECOND tenant in the SAME store, sharing the
// device service, schedule backend and hub (L-25: cross-tenant tests
// must prove tenant scoping within one DB — two envs from
// newScheduleTestEnv are two separate DBs, where isolation holds
// trivially and proves nothing). Mirrors TestCannedCrossTenantIsolation:
// one openTestStore, two tenants, one service.
func (e *scheduleTestEnv) addTenant(t *testing.T, tag string) *scheduleTestEnv {
	t.Helper()
	ctx := context.Background()
	tenants := service.NewTenantService(e.st)
	plan := mustPlan(t, e.st, 0, 0, 0)
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Sched "+tag, plan.ID, nil, "sched-admin-"+tag, "pw123456", "Sched Admin")
	require.NoError(t, err)
	_, err = e.fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "dev-" + tag})
	require.NoError(t, err)
	require.NoError(t, e.st.MapDevice(ctx, "dev-"+tag, tenant.ID, ""))
	return &scheduleTestEnv{st: e.st, ctx: service.WithTenant(ctx, tenant.ID, false),
		tenant: tenant, admin: admin, devices: e.devices, fake: e.fake,
		backend: e.backend, hub: e.hub, svc: e.svc}
}

func (e *scheduleTestEnv) adminUser() *store.SessionUser {
	return &store.SessionUser{
		User: e.admin, TenantID: &e.tenant.ID,
		Permissions: []string{"schedules:read", "schedules:write", "schedules:manage"},
	}
}

func (e *scheduleTestEnv) agentUser(t *testing.T, id int64) *store.SessionUser {
	t.Helper()
	u, err := e.st.GetUserByID(context.Background(), id)
	require.NoError(t, err)
	return &store.SessionUser{
		User: u, TenantID: &e.tenant.ID,
		Permissions: []string{"schedules:read", "schedules:write", "schedules:manage"},
	}
}

func (e *scheduleTestEnv) addAgent(t *testing.T, username string) *store.User {
	t.Helper()
	u, err := e.st.CreateUser(context.Background(), &store.User{
		TenantID: &e.tenant.ID, Username: username, DisplayName: username,
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	return u
}

func futureInput(phone, message string) service.CreateScheduleInput {
	return service.CreateScheduleInput{
		Phone:       phone,
		Message:     message,
		ScheduledAt: time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
		Timezone:    "UTC",
		Recurrence:  "once",
	}
}

func TestScheduleCreateStampsOwnership(t *testing.T) {
	env := newScheduleTestEnv(t, "a")
	user := env.adminUser()

	resp, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-a", "", futureInput("628123456789", "hello"), nil)
	require.NoError(t, err)
	require.NotEmpty(t, resp.ScheduleID)

	owner, err := env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", resp.ScheduleID, "dev-a")
	require.NoError(t, err)
	require.Equal(t, env.admin.ID, owner.CreatedByUserID)
	require.Equal(t, "628123456789@s.whatsapp.net", env.st.GetScheduleChatJID(context.Background(), env.tenant.ID, "", resp.ScheduleID, "dev-a"))

	// The create broadcasts SCHEDULE_UPDATED only for chat routes; the
	// page route has no chat, so no broadcast (Lite parity).
	require.Empty(t, env.hub.events)
}

func TestScheduleCreateValidation(t *testing.T) {
	env := newScheduleTestEnv(t, "b")
	user := env.adminUser()

	past := futureInput("62812", "hi")
	past.ScheduledAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	_, err := env.svc.CreateDeviceSchedule(env.ctx, user, "dev-b", "", past, nil)
	require.Error(t, err, "past scheduled_at must be rejected")

	soon := futureInput("62812", "hi")
	soon.ScheduledAt = time.Now().UTC().Add(10 * time.Second).Format(time.RFC3339)
	_, err = env.svc.CreateDeviceSchedule(env.ctx, user, "dev-b", "", soon, nil)
	require.Error(t, err, "Lite requires scheduled_at more than 30s out")

	recurring := futureInput("62812", "hi")
	recurring.Recurrence = "daily"
	_, err = env.svc.CreateDeviceSchedule(env.ctx, user, "dev-b", "", recurring, nil)
	require.Error(t, err, "a recurrence must end (Lite P1-21)")

	recurring.EndAt = time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	_, err = env.svc.CreateDeviceSchedule(env.ctx, user, "dev-b", "", recurring, nil)
	require.NoError(t, err)

	noMsg := futureInput("62812", "")
	_, err = env.svc.CreateDeviceSchedule(env.ctx, user, "dev-b", "", noMsg, nil)
	require.Error(t, err, "text schedules require a message")

	noPhone := futureInput("", "hi")
	_, err = env.svc.CreateDeviceSchedule(env.ctx, user, "dev-b", "", noPhone, nil)
	require.Error(t, err, "page creates require a phone")
}

func TestScheduleListAnnotatesCanManage(t *testing.T) {
	env := newScheduleTestEnv(t, "c")
	admin := env.adminUser()
	agent := env.addAgent(t, "agent-c")
	agentUser := env.agentUser(t, agent.ID)

	resp, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-c", "", futureInput("628123456789", "hello"), nil)
	require.NoError(t, err)

	list, err := env.svc.ListDeviceSchedules(env.ctx, admin, "dev-c", "", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	require.True(t, list.Data[0].CanManage, "admin manages all")

	// F-14: the admin's schedule targets a pending chat the agent
	// has no content access to, so the device list redacts it
	// entirely (unified with the chat-scoped list) instead of
	// showing it with can_manage=false.
	list, err = env.svc.ListDeviceSchedules(env.ctx, agentUser, "dev-c", "", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Empty(t, list.Data)
	require.True(t, list.ContentRedacted)

	// The agent creates their own: visible (creator exception),
	// can_manage is true for it; the admin's stays redacted.
	own, err := env.svc.CreateDeviceSchedule(env.ctx, agentUser, "dev-c", "", futureInput("628999999999", "mine"), nil)
	require.NoError(t, err)
	_ = resp
	list, err = env.svc.ListDeviceSchedules(env.ctx, agentUser, "dev-c", "", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	require.Equal(t, own.ScheduleID, list.Data[0].ID)
	require.True(t, list.Data[0].CanManage)
}

// TestScheduleCrossTenantIs404 (L-25): both tenants live in ONE DB
// behind ONE schedule service/backend — the previous version built
// two newScheduleTestEnv envs, i.e. two separate DBs, where isolation
// holds trivially. Tenant B must not read, update (reschedule) or
// delete (cancel) tenant A's real schedule, whether B names A's
// device or guesses A's schedule id on B's own device (spec R-T4:
// 404/ErrNotFound, never 403, never a leak).
func TestScheduleCrossTenantIs404(t *testing.T) {
	envA := newScheduleTestEnv(t, "d1")
	envB := envA.addTenant(t, "d2")
	require.Same(t, envA.st, envB.st, "one DB for both tenants (L-25)")
	require.Same(t, envA.backend, envB.backend, "one schedule backend for both tenants (L-25)")
	require.NotEqual(t, envA.tenant.ID, envB.tenant.ID)

	// A real schedule owned by A, and one owned by B.
	respA, err := envA.svc.CreateDeviceSchedule(envA.ctx, envA.adminUser(), "dev-d1", "", futureInput("628123456789", "tenant A secret"), nil)
	require.NoError(t, err)
	require.NotEmpty(t, respA.ScheduleID)
	respB, err := envB.svc.CreateDeviceSchedule(envB.ctx, envB.adminUser(), "dev-d2", "", futureInput("628999999999", "tenant B own"), nil)
	require.NoError(t, err)
	require.NotEqual(t, respA.ScheduleID, respB.ScheduleID)

	// List isolation: each tenant sees only its own schedule.
	listB, err := envB.svc.ListDeviceSchedules(envB.ctx, envB.adminUser(), "dev-d2", "", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, listB.Data, 1)
	require.Equal(t, respB.ScheduleID, listB.Data[0].ID)

	// B naming A's device: list, create, reschedule and every action
	// 404 — including with A's real schedule id.
	_, err = envB.svc.ListDeviceSchedules(envB.ctx, envB.adminUser(), "dev-d1", "", domainSend.ScheduleFilter{Limit: 25})
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = envB.svc.CreateDeviceSchedule(envB.ctx, envB.adminUser(), "dev-d1", "", futureInput("62812", "hi"), nil)
	require.ErrorIs(t, err, store.ErrNotFound)
	newAt := time.Now().UTC().Add(5 * time.Hour).Format(time.RFC3339)
	_, err = envB.svc.RescheduleDeviceSchedule(envB.ctx, envB.adminUser(), "dev-d1", "", respA.ScheduleID, newAt, "hijack")
	require.ErrorIs(t, err, store.ErrNotFound)
	for _, action := range []string{"pause", "resume", "cancel"} {
		err = envB.svc.ScheduleAction(envB.ctx, envB.adminUser(), "dev-d1", "", respA.ScheduleID, action)
		require.ErrorIs(t, err, store.ErrNotFound, "action %s on A's device", action)
	}

	// B guessing A's schedule id on B's OWN device: still 404.
	_, err = envB.svc.RescheduleDeviceSchedule(envB.ctx, envB.adminUser(), "dev-d2", "", respA.ScheduleID, newAt, "hijack")
	require.ErrorIs(t, err, store.ErrNotFound)
	for _, action := range []string{"pause", "cancel"} {
		err = envB.svc.ScheduleAction(envB.ctx, envB.adminUser(), "dev-d2", "", respA.ScheduleID, action)
		require.ErrorIs(t, err, store.ErrNotFound, "action %s with A's id on B's device", action)
	}

	// The ownership row is tenant-scoped in the shared DB too.
	_, err = envB.st.GetScheduleOwnership(context.Background(), envB.tenant.ID, "", respA.ScheduleID, "dev-d1")
	require.ErrorIs(t, err, store.ErrNotFound)

	// A's schedule is untouched and A still sees it.
	listA, err := envA.svc.ListDeviceSchedules(envA.ctx, envA.adminUser(), "dev-d1", "", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, listA.Data, 1)
	require.Equal(t, respA.ScheduleID, listA.Data[0].ID)
	require.Equal(t, "active", listA.Data[0].Status)
	require.Equal(t, "tenant A secret", listA.Data[0].Summary)
	owner, err := envA.st.GetScheduleOwnership(context.Background(), envA.tenant.ID, "", respA.ScheduleID, "dev-d1")
	require.NoError(t, err)
	require.Equal(t, envA.admin.ID, owner.CreatedByUserID)
}

func TestScheduleActionManageRule(t *testing.T) {
	env := newScheduleTestEnv(t, "e")
	admin := env.adminUser()
	agent := env.addAgent(t, "agent-e")
	agentUser := env.agentUser(t, agent.ID)

	resp, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-e", "", futureInput("628123456789", "hello"), nil)
	require.NoError(t, err)

	// Another agent may not pause the admin's schedule.
	err = env.svc.ScheduleAction(env.ctx, agentUser, "dev-e", "", resp.ScheduleID, "pause")
	require.ErrorIs(t, err, service.ErrForbidden)

	// The owner pauses, resumes, cancels; cancel deletes ownership.
	require.NoError(t, env.svc.ScheduleAction(env.ctx, admin, "dev-e", "", resp.ScheduleID, "pause"))
	got, err := env.backend.Get(context.Background(), "dev-e", resp.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)
	require.NoError(t, env.svc.ScheduleAction(env.ctx, admin, "dev-e", "", resp.ScheduleID, "resume"))
	require.NoError(t, env.svc.ScheduleAction(env.ctx, admin, "dev-e", "", resp.ScheduleID, "cancel"))
	_, err = env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", resp.ScheduleID, "dev-e")
	require.ErrorIs(t, err, store.ErrNotFound, "cancel deletes the ownership row (Lite)")

	// Unknown action + unknown schedule.
	require.Error(t, env.svc.ScheduleAction(env.ctx, admin, "dev-e", "", resp.ScheduleID, "explode"))
	_, err = env.svc.ListDeviceSchedules(env.ctx, admin, "dev-e", "", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.ErrorIs(t, env.svc.ScheduleAction(env.ctx, admin, "dev-e", "", "sch-nope", "pause"), store.ErrNotFound)
}

func TestScheduleRescheduleRecreatesText(t *testing.T) {
	env := newScheduleTestEnv(t, "f")
	admin := env.adminUser()

	resp, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-f", "", futureInput("628123456789", "first"), nil)
	require.NoError(t, err)

	// Time-only reschedule: new id, old cancelled, ownership moved.
	newAt := time.Now().UTC().Add(5 * time.Hour).Format(time.RFC3339)
	created, err := env.svc.RescheduleDeviceSchedule(env.ctx, admin, "dev-f", "", resp.ScheduleID, newAt, "")
	require.NoError(t, err)
	require.NotEmpty(t, created.ScheduleID)
	require.NotEqual(t, resp.ScheduleID, created.ScheduleID)
	old, err := env.backend.Get(context.Background(), "dev-f", resp.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", old.Status)
	owner, err := env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, "dev-f")
	require.NoError(t, err)
	require.Equal(t, env.admin.ID, owner.CreatedByUserID)
	_, err = env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", resp.ScheduleID, "dev-f")
	require.ErrorIs(t, err, store.ErrNotFound, "ownership follows the recreate")

	// Text edit via reschedule carries the new text.
	newAt2 := time.Now().UTC().Add(6 * time.Hour).Format(time.RFC3339)
	created2, err := env.svc.RescheduleDeviceSchedule(env.ctx, admin, "dev-f", "", created.ScheduleID, newAt2, "second")
	require.NoError(t, err)
	got, err := env.backend.Get(context.Background(), "dev-f", created2.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "second", got.Summary)
}

func TestScheduleRescheduleRejectsNonText(t *testing.T) {
	env := newScheduleTestEnv(t, "g")
	admin := env.adminUser()

	// A media schedule (created directly on the fake backend).
	at := time.Now().UTC().Add(2 * time.Hour)
	media := &domainSend.Schedule{
		ID: "sch-media", MessageType: "image", Phone: "62812", Summary: "pic",
		Status: "active", ScheduledAt: at, NextRunAt: &at, Timezone: "UTC", Recurrence: "once",
	}
	env.backend.mu.Lock()
	env.backend.add("dev-g", media)
	env.backend.mu.Unlock()
	require.NoError(t, env.st.RecordScheduleOwnership(context.Background(), env.tenant.ID, "", "sch-media", "dev-g", env.admin.ID, "Sched Admin", "62812@s.whatsapp.net"))

	_, err := env.svc.RescheduleDeviceSchedule(env.ctx, admin, "dev-g", "", "sch-media", time.Now().UTC().Add(5*time.Hour).Format(time.RFC3339), "")
	require.Error(t, err, "non-text schedules cannot be recreated without the asset (Lite RESCHEDULE_NOT_SUPPORTED)")
}

func TestScheduleChatListFiltersByJID(t *testing.T) {
	env := newScheduleTestEnv(t, "h")
	admin := env.adminUser()

	_, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-h", "", futureInput("628123456789", "for chat"), nil)
	require.NoError(t, err)
	_, err = env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-h", "", futureInput("628999999999", "other chat"), nil)
	require.NoError(t, err)

	// Chat drawer lists only this chat's schedules (recipient match).
	list, err := env.svc.ListChatSchedules(env.ctx, admin, "dev-h", "628123456789@s.whatsapp.net", "", "", false)
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	require.Equal(t, "628123456789", list.Data[0].Phone)
	require.Equal(t, "dev-h", list.Data[0].DeviceID)

	// Chat create fixes the phone to the chat JID and broadcasts.
	resp, err := env.svc.CreateChatSchedule(env.ctx, admin, "dev-h", "628123456789@s.whatsapp.net", "", futureInput("", "chat msg"), nil)
	require.NoError(t, err)
	require.NotEmpty(t, resp.ScheduleID)
	require.Len(t, env.backend.created, 3)
	require.Equal(t, "628123456789@s.whatsapp.net", env.backend.created[2].phone)
	require.Len(t, env.hub.events, 1)
	require.Equal(t, "SCHEDULE_UPDATED", env.hub.events[0].Code)
	require.Equal(t, "created", env.hub.events[0].Message)
}
