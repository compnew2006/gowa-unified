package service_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
)

// Grant parity PR-B: the device grant binds the send family
// (text/media/reaction/revoke/edit/forward), schedules
// (create/list/cancel/fire), and lifecycle close/rating — same
// assertDeviceGrant semantics as PR-A (empty unrestricted, scoped
// exact, bare any connection, nil fail-closed, tenancy 404 before
// grant 403). A restricted send is refused before any idempotency
// claim, so no idempotency row is created.

// grantAgent creates an agent with exactly the given DB grant pairs
// (the send policy loads pairs from the DB by user id).
func grantAgent(t *testing.T, st *store.Store, tenantID, username string, pairs ...store.DeviceAccessPair) *store.SessionUser {
	t.Helper()
	agent := lifeAgent(t, st, tenantID, username)
	if len(pairs) > 0 {
		require.NoError(t, st.SetUserDeviceAccess(context.Background(), tenantID, agent.User.ID, pairs))
	}
	return lifeSessionUser(t, st, agent.User)
}

// sendGrantEnv is newSendEnv plus acct B (grantAcctB) in tenant A
// with a chat + an own message, and the real policy enforcer wired.
func sendGrantEnv(t *testing.T) *sendEnv {
	t.Helper()
	env := newSendEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	dev, err := env.ienv.fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a2"})
	require.NoError(t, err)
	env.ienv.fake.setLoggedIn(dev.ID, grantAcctB, "1212121212")
	require.NoError(t, env.st.MapDevice(ctx, grantAcctB, env.tenantA.ID, "Line B2"))
	require.NoError(t, env.ienv.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: grantAcctB, JID: grantChatB1, Name: "Bravo",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, env.ienv.repo.StoreMessage(&domainChatStorage.Message{
		ID: "gb-own", ChatJID: grantChatB1, DeviceID: grantAcctB, Sender: grantAcctB,
		Content: "own on B", Timestamp: now.Add(-time.Hour), IsFromMe: true,
		CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, env.ienv.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: grantAcctB, JID: grantChatB2, Name: "Bravo Two",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	require.NoError(t, env.ienv.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: grantAcctB, JID: "123123@g.us", Name: "Group B",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	wireRealPolicy(t, env)
	return env
}

func TestSendFamilyGrantForbidden(t *testing.T) {
	env := sendGrantEnv(t)
	restricted := grantAgent(t, env.st, env.tenantA.ID, "send-restricted",
		store.DeviceAccessPair{ConnectionID: "", DeviceID: inboxDevA})
	uid := restricted.User.ID
	media := service.MediaUpload{
		File:     realFileHeader(t, "a.png", "image/png", sizedBytes(10, 5)),
		Filename: "a.png", MIMEType: "image/png",
	}

	// Every send surface on ungranted acct B: 403 DEVICE_FORBIDDEN,
	// gateway untouched.
	_, err := env.svc.SendText(env.ctxA, uid, grantAcctB, grantChatB1, "", "hi", "", "grant-text-b")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "text")
	_, err = env.svc.SendMedia(env.ctxA, uid, grantAcctB, grantChatB1, "", media, "grant-media-b")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "media")
	_, err = env.svc.ReactToMessage(env.ctxA, uid, grantAcctB, grantChatB1, "", "gb-own", "❤️")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "reaction")
	_, err = env.svc.RevokeMessage(env.ctxA, restricted, grantAcctB, grantChatB1, "", "gb-own")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "revoke")
	_, err = env.svc.EditMessage(env.ctxA, restricted, grantAcctB, grantChatB1, "", "gb-own", "edited")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "edit")
	_, err = env.svc.ForwardMessage(env.ctxA, uid, grantAcctB, grantChatB1, "", "gb-own",
		inboxDevA, inboxChatA1, "", "", "", "", "grant-fwd-src-b")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "forward source")
	// Forward INTO the ungranted account is refused too.
	_, err = env.svc.ForwardMessage(env.ctxA, uid, inboxDevA, inboxChatA2, "", "m4",
		grantAcctB, grantChatB1, "", "", "", "", "grant-fwd-dst-b")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "forward target")
	// Group chats are policy-exempt but not grant-exempt.
	_, err = env.svc.SendText(env.ctxA, uid, grantAcctB, "123123@g.us", "", "hi group", "", "grant-group-b")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "group text")

	text, mediaCalls, fwd := env.sender.calls()
	require.Equal(t, 0, text+mediaCalls+fwd, "gateway must not be called for restricted sends")
	require.Equal(t, 0, env.messenger.reactCalls+env.messenger.revokeCalls+env.messenger.updateCalls)

	// Granted acct A: every surface works.
	res, err := env.svc.SendText(env.ctxA, uid, inboxDevA, inboxChatA1, "", "hi A", "", "grant-text-a")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	_, err = env.svc.SendMedia(env.ctxA, uid, inboxDevA, inboxChatA1, "", media, "grant-media-a")
	require.NoError(t, err)
	_, err = env.svc.ReactToMessage(env.ctxA, uid, inboxDevA, inboxChatA1, "", "m2", "👍")
	require.NoError(t, err)
	_, err = env.svc.EditMessage(env.ctxA, restricted, inboxDevA, inboxChatA1, "", "m2", "edited A")
	require.NoError(t, err)
	_, err = env.svc.RevokeMessage(env.ctxA, restricted, inboxDevA, inboxChatA1, "", "m2")
	require.NoError(t, err)
	_, err = env.svc.ForwardMessage(env.ctxA, uid, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "", "", "", "grant-fwd-a")
	require.NoError(t, err)

	// No idempotency row was created by the refused sends: after
	// granting acct B, the same keys dispatch fresh (not replay,
	// not in-progress, not conflict).
	require.NoError(t, env.st.SetUserDeviceAccess(env.ctxA, env.tenantA.ID, uid,
		[]store.DeviceAccessPair{{DeviceID: inboxDevA}, {DeviceID: grantAcctB}}))
	res, err = env.svc.SendText(env.ctxA, uid, grantAcctB, grantChatB1, "", "hi", "", "grant-text-b")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.NotEmpty(t, res.MessageID)
	res, err = env.svc.SendMedia(env.ctxA, uid, grantAcctB, grantChatB1, "", media, "grant-media-b")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	res, err = env.svc.ForwardMessage(env.ctxA, uid, grantAcctB, grantChatB1, "", "gb-own",
		inboxDevA, inboxChatA1, "", "", "", "", "grant-fwd-src-b")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)

	// Empty grant = unrestricted on acct B.
	open := grantAgent(t, env.st, env.tenantA.ID, "send-open")
	_, err = env.svc.SendText(env.ctxA, open.User.ID, grantAcctB, grantChatB2, "", "hi open", "", "grant-open-b")
	require.NoError(t, err)

	// Cross-tenant stays 404, never 403 (tenancy before grant).
	_, err = env.svc.SendText(env.ctxB, env.userB.ID, grantAcctB, grantChatB1, "", "hi", "", "grant-xtenant")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Nil actor fails closed.
	_, err = env.svc.RevokeMessage(env.ctxA, nil, inboxDevA, inboxChatA1, "", "m2")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "revoke nil")
	_, err = env.svc.EditMessage(env.ctxA, nil, inboxDevA, inboxChatA1, "", "m2", "x")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "edit nil")
	lifecycle := wireRealPolicy(t, env)
	err = lifecycle.EnforceInboxPolicyBeforeSend(env.ctxA, nil, inboxDevA, inboxChatA1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "policy nil")
}

// Bare grant on a remote device passes the send; a scoped grant for
// another connection is 403; the exact scoped pair passes.
func TestSendGrantBareRemote(t *testing.T) {
	env := sendGrantEnv(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": grantRemote, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	sent := 0
	mux.HandleFunc("/send/message", func(w http.ResponseWriter, r *http.Request) {
		sent++
		writeGowaEnvelope(w, map[string]any{"message_id": "remote-msg-1", "status": "sent"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.ienv.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(env.ctxA, grantRemote, env.tenantA.ID, "Remote 1"))
	_, err = env.devices.ListUnifiedAccounts(env.ctxA, &store.SessionUser{})
	require.NoError(t, err)

	bare := grantAgent(t, env.st, env.tenantA.ID, "send-bare-remote",
		store.DeviceAccessPair{ConnectionID: "", DeviceID: grantRemote})
	res, err := env.svc.SendText(env.ctxA, bare.User.ID, grantRemote, grantRChat, conn.ID, "hi remote", "", "grant-bare-remote")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, 1, sent)

	wrong := grantAgent(t, env.st, env.tenantA.ID, "send-wrong-conn",
		store.DeviceAccessPair{ConnectionID: "some-other-conn", DeviceID: grantRemote})
	_, err = env.svc.SendText(env.ctxA, wrong.User.ID, grantRemote, grantRChat, conn.ID, "hi", "", "grant-wrong-conn")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.Equal(t, 1, sent, "gateway must not be called for scoped-wrong-connection")

	exact := grantAgent(t, env.st, env.tenantA.ID, "send-exact-conn",
		store.DeviceAccessPair{ConnectionID: conn.ID, DeviceID: grantRemote})
	_, err = env.svc.SendText(env.ctxA, exact.User.ID, grantRemote, "7777777778@s.whatsapp.net", conn.ID, "hi", "", "grant-exact-conn")
	require.NoError(t, err)
	require.Equal(t, 2, sent)
}

// Schedules: create/list/reschedule/pause/resume/cancel bind the
// grant on both route families; the fire guard cancels a schedule
// whose creator lost the grant.
func TestScheduleGrantForbidden(t *testing.T) {
	env := newScheduleTestEnv(t, "ga")
	// Second account in the same tenant.
	_, err := env.fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "dev-ga2"})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(context.Background(), "dev-ga2", env.tenant.ID, ""))

	restricted := &store.SessionUser{
		User: env.admin, TenantID: &env.tenant.ID,
		Permissions:        []string{"schedules:read", "schedules:write", "schedules:manage", "chats:view_all"},
		AllowedDevicePairs: []string{"::dev-ga"},
	}
	// Seed a schedule on acct B as the unrestricted admin.
	admin := env.adminUser()
	seeded, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-ga2", "", futureInput("628123456789", "seeded B"), nil)
	require.NoError(t, err)

	// List (device + chat), create (device + chat), reschedule,
	// pause/resume/cancel on acct B: all 403 DEVICE_FORBIDDEN.
	_, err = env.svc.ListDeviceSchedules(env.ctx, restricted, "dev-ga2", "", domainSend.ScheduleFilter{})
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "list device")
	_, err = env.svc.ListChatSchedules(env.ctx, restricted, "dev-ga2", "628123456789@s.whatsapp.net", "", "", false)
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "list chat")
	_, err = env.svc.CreateDeviceSchedule(env.ctx, restricted, "dev-ga2", "", futureInput("628123456789", "nope"), nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "create device")
	_, err = env.svc.CreateChatSchedule(env.ctx, restricted, "dev-ga2", "628123456789@s.whatsapp.net", "", futureInput("", "nope"), nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "create chat")
	_, err = env.svc.RescheduleDeviceSchedule(env.ctx, restricted, "dev-ga2", "", seeded.ScheduleID,
		time.Now().UTC().Add(3*time.Hour).Format(time.RFC3339), "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "reschedule")
	for _, action := range []string{"pause", "resume", "cancel"} {
		err = env.svc.ScheduleAction(env.ctx, restricted, "dev-ga2", "", seeded.ScheduleID, action)
		require.ErrorIs(t, err, service.ErrDeviceForbidden, "action %s", action)
		err = env.svc.ChatScheduleAction(env.ctx, restricted, "dev-ga2", "628123456789@s.whatsapp.net", "", seeded.ScheduleID, action)
		require.ErrorIs(t, err, service.ErrDeviceForbidden, "chat action %s", action)
	}
	// The seeded schedule is untouched (guard-held paused in the
	// backend, presented active in lists).
	cur, err := env.backend.Get(env.ctx, "dev-ga2", seeded.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "paused", cur.Status)
	require.Len(t, env.backend.created, 1, "no restricted create reached the backend")

	// Granted acct A + empty grant + nil + cross-tenant.
	_, err = env.svc.CreateDeviceSchedule(env.ctx, restricted, "dev-ga", "", futureInput("628123456789", "ok A"), nil)
	require.NoError(t, err)
	list, err := env.svc.ListDeviceSchedules(env.ctx, restricted, "dev-ga", "", domainSend.ScheduleFilter{})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	// The all-devices chat scan skips ungranted acct B: only the
	// acct-A schedule for the same phone surfaces.
	scan, err := env.svc.ListChatSchedules(env.ctx, restricted, "dev-ga", "628123456789@s.whatsapp.net", "", "", true)
	require.NoError(t, err)
	require.Len(t, scan.Data, 1)
	require.Equal(t, "dev-ga", scan.Data[0].DeviceID)
	_, err = env.svc.ListDeviceSchedules(env.ctx, admin, "dev-ga2", "", domainSend.ScheduleFilter{})
	require.NoError(t, err, "empty grant unrestricted")
	_, err = env.svc.ListDeviceSchedules(env.ctx, nil, "dev-ga", "", domainSend.ScheduleFilter{})
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "nil actor")
	other := env.addTenant(t, "gb")
	_, err = env.svc.ListDeviceSchedules(other.ctx, restricted, "dev-ga2", "", domainSend.ScheduleFilter{})
	require.ErrorIs(t, err, store.ErrNotFound, "cross-tenant 404 before grant")
}

// Fire guard: a schedule whose creator's grant is revoked (or who
// is deactivated) is cancelled by the sweep before it can fire;
// granted and unowned schedules are left alone.
func TestScheduleFireGuardCancelsAfterGrantRevoked(t *testing.T) {
	env := newScheduleTestEnv(t, "fire")
	agent := env.addAgent(t, "fire-agent")
	agentSU := env.agentUser(t, agent.ID)

	// Created while unrestricted (empty grant).
	created, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-fire", "", futureInput("628123456789", "fire me"), nil)
	require.NoError(t, err)
	// An unowned schedule on the same device (no ownership row).
	env.backend.add("dev-fire", &domainSend.Schedule{
		ID: "sch-unowned", MessageType: "text", Phone: "628123456789",
		Status: "active", ScheduledAt: time.Now().UTC().Add(time.Hour),
	})

	// Sweep with the grant intact: nothing cancelled.
	n, err := env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, n)

	// Revoke: restrict the creator to another account. The sweep
	// cancels their schedule; the unowned one stays.
	require.NoError(t, env.st.SetUserDeviceAccess(context.Background(), env.tenant.ID, agent.ID,
		[]store.DeviceAccessPair{{DeviceID: "9999999999@s.whatsapp.net"}}))
	n, err = env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
	require.NoError(t, err)
	// The constructor's background 15s sweep may cancel first; the
	// status + ownership assertions below are the proof either way.
	require.Contains(t, []int{0, 1}, n)
	cur, err := env.backend.Get(env.ctx, "dev-fire", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cur.Status)
	cur, err = env.backend.Get(env.ctx, "dev-fire", "sch-unowned")
	require.NoError(t, err)
	require.Equal(t, "active", cur.Status)
	_, err = env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, "dev-fire")
	require.ErrorIs(t, err, store.ErrNotFound, "ownership row dropped after cancel")
}

// Fire guard vs grant-load failure (F-5): when the creator's grant
// cannot be loaded at all, authorization is unproven — the sweep
// must fail closed and cancel, never read the error as the empty
// (unrestricted) grant and let the schedule fire.
func TestScheduleFireGuardCancelsOnGrantLoadFailure(t *testing.T) {
	env := newScheduleTestEnv(t, "fire-grantload")
	agent := env.addAgent(t, "fire-grantload-agent")
	agentSU := env.agentUser(t, agent.ID)

	created, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-fire-grantload", "", futureInput("628123456789", "fire me"), nil)
	require.NoError(t, err)

	// Break the grant table: SessionUserForUser now errors.
	_, err = env.st.ExecForTest(context.Background(),
		"ALTER TABLE user_device_access RENAME TO user_device_access_bak")
	require.NoError(t, err)
	defer func() {
		_, _ = env.st.ExecForTest(context.Background(),
			"ALTER TABLE user_device_access_bak RENAME TO user_device_access")
	}()

	n, err := env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
	require.NoError(t, err)
	// The constructor's background 15s sweep may cancel first
	// (CI flake on PR #145: log showed it cancelling, manual sweep
	// then counted 0). Either way the schedule must end cancelled
	// with its ownership row dropped — under the old fail-open code
	// nothing ever cancels it.
	require.Contains(t, []int{0, 1}, n)
	cur, err := env.backend.Get(env.ctx, "dev-fire-grantload", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cur.Status, "unreadable grant fails closed: schedule cancelled")
	_, err = env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, "dev-fire-grantload")
	require.ErrorIs(t, err, store.ErrNotFound, "ownership row dropped after cancel")
}

// Fire guard vs transient backend failure: when Cancel fails and
// the confirming Get also fails transiently, the ownership row must
// survive so the next sweep retries — deleting it would disarm the
// guard while the schedule is still active. Once the backend
// recovers, the sweep cancels and drops the row.
func TestScheduleFireGuardKeepsRowOnTransientCancelGetFailure(t *testing.T) {
	env := newScheduleTestEnv(t, "fire-transient")
	agent := env.addAgent(t, "fire-transient-agent")
	agentSU := env.agentUser(t, agent.ID)

	created, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, "dev-fire-transient", "", futureInput("628123456789", "fire me later"), nil)
	require.NoError(t, err)
	require.NoError(t, env.st.SetUserDeviceAccess(context.Background(), env.tenant.ID, agent.ID,
		[]store.DeviceAccessPair{{DeviceID: "9999999999@s.whatsapp.net"}}))

	// Backend down: Cancel and Get both fail transiently. The sweep
	// cancels nothing and keeps the ownership row.
	env.backend.setErrors(errors.New("gateway unreachable"), errors.New("gateway unreachable"))
	n, err := env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, n)
	owner, err := env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, "dev-fire-transient")
	require.NoError(t, err, "ownership row kept on transient Cancel+Get failure")
	require.Equal(t, agent.ID, owner.CreatedByUserID)

	// Backend recovers: still active, so the next sweep cancels it
	// and only then drops the row.
	env.backend.setErrors(nil, nil)
	cur, err := env.backend.Get(env.ctx, "dev-fire-transient", created.ScheduleID)
	require.NoError(t, err)
	// The constructor's background 15s sweep may cancel first once
	// the backend recovers (CI flake on PR #147: manual sweep then
	// counted 0); the cancelled + row-dropped assertions below are
	// the proof either way.
	require.Contains(t, []string{"paused", "cancelled"}, cur.Status) // held-paused until sweep cancels
	n, err = env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
	require.NoError(t, err)
	require.Contains(t, []int{0, 1}, n)
	cur, err = env.backend.Get(env.ctx, "dev-fire-transient", created.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cur.Status)
	_, err = env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, "dev-fire-transient")
	require.ErrorIs(t, err, store.ErrNotFound, "ownership row dropped after recovered sweep cancels")
}

// Fire guard definitive not-found: Cancel fails but Get proves the
// schedule is gone (embedded ErrScheduledSendNotFound / remote
// 404), so the row is dropped instead of retried forever.
func TestScheduleFireGuardDropsRowOnDefinitiveNotFound(t *testing.T) {
	for _, tc := range []struct {
		tag    string
		getErr error
	}{
		{"fire-gone-embedded", pkgError.ErrScheduledSendNotFound},
		{"fire-gone-remote", &service.GatewayError{Status: http.StatusNotFound, Code: "NOT_FOUND", Msg: "scheduled send not found"}},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			env := newScheduleTestEnv(t, tc.tag)
			agent := env.addAgent(t, tc.tag+"-agent")
			agentSU := env.agentUser(t, agent.ID)
			deviceID := "dev-" + tc.tag

			created, err := env.svc.CreateDeviceSchedule(env.ctx, agentSU, deviceID, "", futureInput("628123456789", "already gone"), nil)
			require.NoError(t, err)
			require.NoError(t, env.st.SetUserDeviceAccess(context.Background(), env.tenant.ID, agent.ID,
				[]store.DeviceAccessPair{{DeviceID: "9999999999@s.whatsapp.net"}}))

			env.backend.setErrors(errors.New("cancel failed"), tc.getErr)
			n, err := env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
			require.NoError(t, err)
			require.Equal(t, 0, n)
			_, err = env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", created.ScheduleID, deviceID)
			require.ErrorIs(t, err, store.ErrNotFound, "ownership row dropped on definitive not-found")
		})
	}
}

// Lifecycle close/rating: a restricted closer gets 403, the chat
// stays open/pending, and no rating is queued or prompt sent.
func TestCloseChatGrantForbidden(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enableCloseRating(t, env)
	prompts := 0
	svc.SetRatingPromptSender(func(_ context.Context, _ int64, _, _, _, _, _, _ string) (string, error) {
		prompts++
		return "prompt-1", nil
	})
	restricted := restrictedAgent(t, env, env.tenantA.ID, "close-restricted", lifeDevOther)

	_, err := svc.CloseChat(env.ctxA, restricted, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	state, err := svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.NotEqual(t, "closed", state.Assignment.Status)
	require.Equal(t, 0, prompts, "no rating prompt for a refused close")
	pending, err := env.st.HasPendingCloseRating(env.ctxA, env.tenantA.ID, "", lifeDevA, lifeChat1, time.Now().UnixMilli())
	require.NoError(t, err)
	require.False(t, pending, "no rating queued for a refused close")

	// Bulk close reports the per-item DEVICE_FORBIDDEN failure.
	bulk, err := svc.BulkLifecycle(env.ctxA, restricted,
		[]service.BulkLifecycleItem{{DeviceID: lifeDevA, ChatJID: lifeChat1}}, "close", nil, "", "")
	require.NoError(t, err)
	require.Len(t, bulk.Failed, 1)
	require.Equal(t, "DEVICE_FORBIDDEN", bulk.Failed[0].Code)
	require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", bulk.Failed[0].Message)

	// Nil actor fails closed; cross-tenant stays 404.
	_, err = svc.CloseChat(env.ctxA, nil, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrDeviceForbidden, "nil closer")
	restrictedB := restrictedAgent(t, env, env.tenantB.ID, "close-restricted-b", lifeDevB)
	_, err = svc.CloseChat(env.ctxB, restrictedB, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, store.ErrNotFound, "cross-tenant close")

	// Granted closer closes and queues/sends the rating prompt.
	granted := restrictedAgent(t, env, env.tenantA.ID, "close-granted", lifeDevA)
	closed, err := svc.CloseChat(env.ctxA, granted, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.Equal(t, "closed", closed.Assignment.Status)
	require.True(t, closed.RatingQueued)
	require.Equal(t, 1, prompts)

	// Empty grant (admin) still closes.
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
}

// Unconfirmed outcome: an ambiguous embedded error is 'unknown',
// never auto-resent; reconciliation is the only way back.
func TestSendAmbiguousErrorIsUnknownNotResent(t *testing.T) {
	env := newSendEnv(t)
	env.sender.err = errors.New("whatsmeow: connection reset mid-send")

	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-ambig")
	require.NoError(t, err)
	require.Equal(t, "unknown", res.Status)

	// Retry with the same key replays unknown; no second dispatch.
	env.sender.err = nil
	res, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-ambig")
	require.NoError(t, err)
	require.Equal(t, "unknown", res.Status)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text, "unknown outcome must never auto-resend")

	// Reconciliation: history shows it never arrived → failed →
	// the same key may re-attempt.
	require.NoError(t, env.st.ResolveUnknownIdempotencyKey(context.Background(), env.tenantA.ID, "key-ambig", false, ""))
	res, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-ambig")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	text, _, _ = env.sender.calls()
	require.Equal(t, 2, text)
}

// Media replay returns the stored result even when the tenant is
// now over quota (claim before quota check); a fresh send over
// quota is refused and its key stays retryable.
func TestSendMediaReplayBeforeQuota(t *testing.T) {
	env := newSendEnv(t)
	plan := mustPlan(t, env.st, 0, 0, 100)
	require.NoError(t, env.st.UpdateTenant(context.Background(), &store.Tenant{
		ID: env.tenantB.ID, Name: env.tenantB.Name, PlanID: plan.ID,
	}))
	file := realFileHeader(t, "a.png", "image/png", sizedBytes(60, 6))
	upload := service.MediaUpload{File: file, Filename: "a.png", MIMEType: "image/png", Caption: "hi"}

	res, err := env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", upload, "key-quota-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	sentID := res.MessageID

	// 60/100 used: another 60 would exceed quota, but the replay
	// of the first send returns its stored id, not a 409.
	res, err = env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", upload, "key-quota-1")
	require.NoError(t, err)
	require.Equal(t, sentID, res.MessageID)
	_, media, _ := env.sender.calls()
	require.Equal(t, 1, media)

	// A fresh key over quota: quota error, no dispatch, and the
	// claim completes 'failed' so the key can retry later.
	_, err = env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", upload, "key-quota-2")
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	_, media, _ = env.sender.calls()
	require.Equal(t, 1, media)
	small := service.MediaUpload{
		File:     realFileHeader(t, "b.png", "image/png", sizedBytes(10, 7)),
		Filename: "b.png", MIMEType: "image/png",
	}
	res, err = env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", small, "key-quota-2")
	require.NoError(t, err, "quota-refused key must stay retryable, not stranded pending")
	require.Equal(t, "sent", res.Status)
}

// Rating prompt with an unconfirmed outcome is never re-queued for
// an automatic resend; it goes pending (rating capture still
// works) instead of duplicating the prompt.
func TestRatingPromptUnknownNotResent(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	enableCloseRating(t, env)
	calls := 0
	svc.SetRatingPromptSender(func(_ context.Context, _ int64, _, _, _, _, _, _ string) (string, error) {
		calls++
		return "", service.ErrSendOutcomeUnknown
	})
	closed, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	require.Equal(t, 1, calls)

	// The resume tick must not resend it.
	svc.ResumeQueuedRatings(env.ctxA, env.tenantA.ID)
	require.Equal(t, 1, calls, "unknown prompt outcome must not auto-resend")

	// A customer rating reply still records against the pending row.
	outcome, err := svc.RecordRating(env.ctxA, lifeDevA, lifeChat1, "", 5, "reply-1", time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, "recorded", outcome)
}

// Away reply with an unconfirmed outcome surfaces
// ErrSendOutcomeUnknown so the fire path drops the pending row
// instead of resending.
func TestAwayReplyUnknownNotResent(t *testing.T) {
	env := newSendEnv(t)
	env.sender.timeout = true
	adapter := service.SendServiceAwayReplySender{Send: env.svc}
	_, err := adapter.SendAwayReply(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, "away", "away-reply-1")
	require.ErrorIs(t, err, service.ErrSendOutcomeUnknown)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text)
}

// Instinct #234: replay after grant revocation returns nothing.
func TestSendReplayAfterGrantRevocation(t *testing.T) {
	env := sendGrantEnv(t)
	agent := grantAgent(t, env.st, env.tenantA.ID, "send-replay-revoke",
		store.DeviceAccessPair{ConnectionID: "", DeviceID: inboxDevA})
	uid := agent.User.ID
	_, err := env.svc.SendText(env.ctxA, uid, inboxDevA, inboxChatA1, "", "hi", "", "key-revoke")
	require.NoError(t, err)
	media := service.MediaUpload{
		File:     realFileHeader(t, "a.png", "image/png", sizedBytes(10, 9)),
		Filename: "a.png", MIMEType: "image/png",
	}
	_, err = env.svc.SendMedia(env.ctxA, uid, inboxDevA, inboxChatA1, "", media, "key-revoke-m")
	require.NoError(t, err)

	// Revoke: grant now covers only the other account.
	require.NoError(t, env.st.SetUserDeviceAccess(context.Background(), env.tenantA.ID, uid,
		[]store.DeviceAccessPair{{ConnectionID: "", DeviceID: grantAcctB}}))
	_, err = env.svc.SendText(env.ctxA, uid, inboxDevA, inboxChatA1, "", "hi", "", "key-revoke")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.SendMedia(env.ctxA, uid, inboxDevA, inboxChatA1, "", media, "key-revoke-m")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	text, mediaCalls, _ := env.sender.calls()
	require.Equal(t, 1, text)
	require.Equal(t, 1, mediaCalls)
}
