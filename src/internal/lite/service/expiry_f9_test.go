package service_test

// F-9 (owner decision 2026-12-14): an expired subscription is a
// FULL operational stop — background sends, schedules, away
// replies, rating prompts and inbound media downloads all stop,
// not just login. Each test expires the tenant AFTER the work was
// armed/queued, then proves nothing sends.

import (
	"context"
	"testing"
	"time"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// expireTenantF9 moves a tenant's expiry into the past.
func expireTenantF9(t *testing.T, st *store.Store, tenantID string) {
	t.Helper()
	past := time.Now().Add(-time.Hour)
	require.NoError(t, service.NewTenantService(st).ExtendExpiry(context.Background(), tenantID, &past))
}

// The expiry error reaches the login/expiry screen verbatim: it
// must never carry the raw tenant UUID (F-9).
func TestExpiryErrorCarriesNoTenantUUID(t *testing.T) {
	err := &service.TenantExpiredError{
		TenantID:  "tnt_0123456789abcdef",
		ExpiresAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	require.NotContains(t, err.Error(), "tnt_0123456789abcdef")
	require.Contains(t, err.Error(), "TENANT_EXPIRED")
	require.Contains(t, err.Error(), "2026-12-01")
}

// User sends and background system sends (away reply / rating
// prompt ride SendSystemText) all refuse after expiry; the other
// tenant is unaffected.
func TestExpiryBlocksUserAndSystemSends(t *testing.T) {
	env := newSendEnv(t)
	expireTenantF9(t, env.st, env.tenantA.ID)

	_, err := env.svc.SendSystemText(env.ctxA, 0, inboxDevA, inboxChatA1, "", "away reply", "f9-away")
	require.ErrorIs(t, err, service.ErrTenantExpired, "system send")

	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hi", "", "f9-user")
	require.ErrorIs(t, err, service.ErrTenantExpired, "user send")

	text, _, _ := env.sender.calls()
	require.Equal(t, 0, text, "nothing reached the gateway")

	// Tenant B still sends.
	_, err = env.svc.SendSystemText(env.ctxB, 0, inboxDevB, inboxChatB1, "", "still live", "f9-b")
	require.NoError(t, err)
	text, _, _ = env.sender.calls()
	require.Equal(t, 1, text)
}

// Inbound to an expired tenant schedules no away reply, and a
// reply armed before expiry never fires after it.
func TestExpiryAwayReplyInboundAndFire(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()

	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending, "armed while live")

	expireTenantF9(t, env.st, env.tenantA.ID)

	outcome, err := env.svc.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyCancelled, outcome)
	require.Empty(t, env.sender.sends, "no away reply sent after expiry")
	_, err = env.st.GetPendingAwayReply(context.Background(), pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "pending row dropped")

	// A fresh inbound schedules nothing.
	again, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat2, SenderJID: "8888888888@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.Nil(t, again)
}

// A close-rating prompt queued before expiry never sends after it:
// the resume tick expires the row instead of prompting.
func TestExpiryRatingPromptNoSend(t *testing.T) {
	env := newLifeEnv(t)
	enableCloseRating(t, env)
	_, err := env.svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := env.svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)

	expireTenantF9(t, env.st, env.tenantA.ID)

	sends := 0
	env.svc.SetRatingPromptSender(func(context.Context, int64, string, string, string, string, string, string) (string, error) {
		sends++
		return "wamid.prompt", nil
	})
	env.svc.ResumeQueuedRatings(env.ctxA, env.tenantA.ID)
	require.Equal(t, 0, sends, "no rating prompt after expiry")

	row, err := env.st.GetCloseRatingByEvent(context.Background(), env.tenantA.ID, closed.Event.ID)
	require.NoError(t, err)
	require.Equal(t, "expired", row.Status)
}

// Schedules: the sweep cancels owned AND unowned schedules on an
// expired tenant's device before they can fire; creating or
// resuming refuses, while pause/cancel (stopping) still work.
func TestExpiryScheduleSweepCreateResume(t *testing.T) {
	env := newScheduleTestEnv(t, "f9exp")
	admin := env.adminUser()

	owned, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-f9exp", "",
		futureInput("628123456789", "owned"), nil)
	require.NoError(t, err)
	env.backend.add("dev-f9exp", &domainSend.Schedule{
		ID: "sch-f9-unowned", MessageType: "text", Phone: "628123456789",
		Status: "active", ScheduledAt: time.Now().UTC().Add(time.Hour),
	})
	env.backend.add("dev-f9exp", &domainSend.Schedule{
		ID: "sch-f9-paused", MessageType: "text", Phone: "628123456789",
		Status: "paused", ScheduledAt: time.Now().UTC().Add(time.Hour),
	})

	expireTenantF9(t, env.st, env.tenant.ID)

	_, err = env.svc.CancelSchedulesOutsideCreatorGrant(context.Background())
	require.NoError(t, err)
	for _, id := range []string{owned.ScheduleID, "sch-f9-unowned", "sch-f9-paused"} {
		cur, err := env.backend.Get(env.ctx, "dev-f9exp", id)
		require.NoError(t, err)
		require.Equal(t, "cancelled", cur.Status, "schedule %s must not fire after expiry", id)
	}

	// No new schedule, no resume (resume re-arms a send).
	_, err = env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-f9exp", "",
		futureInput("628123456789", "too late"), nil)
	require.ErrorIs(t, err, service.ErrTenantExpired, "create after expiry")

	env.backend.add("dev-f9exp", &domainSend.Schedule{
		ID: "sch-f9-resume", MessageType: "text", Phone: "628123456789",
		Status: "paused", ScheduledAt: time.Now().UTC().Add(time.Hour),
	})
	err = env.svc.ScheduleAction(env.ctx, admin, "dev-f9exp", "", "sch-f9-resume", "resume")
	require.ErrorIs(t, err, service.ErrTenantExpired, "resume after expiry")
	cur, err := env.backend.Get(env.ctx, "dev-f9exp", "sch-f9-resume")
	require.NoError(t, err)
	require.Equal(t, "paused", cur.Status, "resume refused, still paused")

	// Stopping stays possible.
	require.NoError(t, env.svc.ScheduleAction(env.ctx, admin, "dev-f9exp", "", "sch-f9-resume", "cancel"))
}

// Inbound media download stops for an expired tenant; a live
// tenant on the same guard is unaffected.
func TestExpiryMediaDownloadGuard(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	a := mustDiskTenant(t, st, "f9-a", "628111@s.whatsapp.net", 0)
	mustDiskTenant(t, st, "f9-b", "628222@s.whatsapp.net", 0)

	require.NoError(t, tenants.GuardMediaDownload(ctx, "628111@s.whatsapp.net", 10),
		"live tenant downloads")

	expireTenantF9(t, st, a.ID)
	err := tenants.GuardMediaDownload(ctx, "628111@s.whatsapp.net", 10)
	require.ErrorIs(t, err, service.ErrTenantExpired)
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628222@s.whatsapp.net", 10),
		"other tenant unaffected")
}

// Expiry disconnects the embedded device (not logout) and blocks
// reconnect/login while expired; other tenants untouched.
func TestExpiryDisconnectsEmbeddedDevice(t *testing.T) {
	env := newScheduleTestEnv(t, "f9disc")
	var disconnected []string
	env.devices.SetEmbeddedDisconnect(func(deviceID string) error {
		disconnected = append(disconnected, deviceID)
		return nil
	})
	// Live tenant: nothing disconnected.
	require.Equal(t, 0, env.devices.DisconnectExpiredTenantDevices(context.Background()))
	require.Empty(t, disconnected)

	expireTenantF9(t, env.st, env.tenant.ID)
	require.Equal(t, 1, env.devices.DisconnectExpiredTenantDevices(context.Background()))
	require.Equal(t, []string{"dev-f9disc"}, disconnected)

	// Reconnect/login/create refuse while expired.
	admin := env.adminUser()
	require.ErrorIs(t, env.devices.Reconnect(env.ctx, admin, "dev-f9disc", ""), service.ErrTenantExpired)
	_, err := env.devices.LoginQR(env.ctx, admin, "dev-f9disc", "")
	require.ErrorIs(t, err, service.ErrTenantExpired)
	_, err = env.devices.CreateDevice(env.ctx, admin, "dev-new", "", "")
	require.ErrorIs(t, err, service.ErrTenantExpired)
	// Logout (stopping) still allowed.
	require.NoError(t, env.devices.Logout(env.ctx, admin, "dev-f9disc", ""))
}

// Renewal (Instinct #202 caveat): expiry-disconnected embedded
// device auto-reconnects after tenant renewal; remote/unknown
// mappings never marked, never reconnected.
func TestExpiryRenewalReconnectsEmbedded(t *testing.T) {
	env := newScheduleTestEnv(t, "f9renew")
	var disconnected []string
	env.devices.SetEmbeddedDisconnect(func(deviceID string) error {
		disconnected = append(disconnected, deviceID)
		return nil
	})
	expireTenantF9(t, env.st, env.tenant.ID)
	require.Equal(t, 1, env.devices.DisconnectExpiredTenantDevices(context.Background()))
	// Still expired: no reconnect.
	require.Equal(t, 0, env.devices.ReconnectRenewedTenantDevices(context.Background()))
	require.Empty(t, env.fake.reconnectedIDs())
	// Renew: reconnect sweep brings it back exactly once.
	future := time.Now().Add(24 * time.Hour)
	require.NoError(t, service.NewTenantService(env.st).ExtendExpiry(context.Background(), env.tenant.ID, &future))
	require.Equal(t, 1, env.devices.ReconnectRenewedTenantDevices(context.Background()))
	require.Equal(t, []string{"dev-f9renew"}, env.fake.reconnectedIDs())
	require.Equal(t, 0, env.devices.ReconnectRenewedTenantDevices(context.Background()))
}

// Ingest expiry gate (Instinct #202 caveat): events for an expired
// tenant are dropped (full stop), not cached/broadcast; live
// tenant unaffected.
func TestIngestExpiredTenantDropped(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	expireTenantF9(t, env.st, env.tenantA.ID)
	err := env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
		Message: inboundMsg(inboxDevA, inboxChatA1, "w-expired", "secret", false),
	})
	require.NoError(t, err)
	_, err = env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "w-expired")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, env.framesFor(env.tenantA.ID))
	// Live tenant B still ingests.
	err = env.ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevB, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatB1,
		Message: inboundMsg(inboxDevB, inboxChatB1, "w-live", "hi", false),
	})
	require.NoError(t, err)
	_, err = env.st.GetCachedMessage(ctx, env.tenantB.ID, "", inboxDevB, inboxChatB1, "w-live")
	require.NoError(t, err)
}

// Marker write failures (Instinct #214 caveat) are not silent:
// disconnect without marker does not count as renewal-tracked;
// clear failure keeps marker for retry.
func TestExpiryMarkerFailureHonest(t *testing.T) {
	env := newScheduleTestEnv(t, "f9mark")
	env.devices.SetEmbeddedDisconnect(func(string) error { return nil })
	expireTenantF9(t, env.st, env.tenant.ID)
	_, err := env.st.ExecForTest(context.Background(),
		"CREATE TRIGGER fail_mark BEFORE UPDATE ON tenant_devices BEGIN SELECT RAISE(ABORT, 'injected'); END")
	require.NoError(t, err)
	require.Equal(t, 0, env.devices.DisconnectExpiredTenantDevices(context.Background()),
		"unmarked disconnect not counted as tracked")
	_, err = env.st.ExecForTest(context.Background(), "DROP TRIGGER fail_mark")
	require.NoError(t, err)
	require.Equal(t, 1, env.devices.DisconnectExpiredTenantDevices(context.Background()))
	future := time.Now().Add(24 * time.Hour)
	require.NoError(t, service.NewTenantService(env.st).ExtendExpiry(context.Background(), env.tenant.ID, &future))
	_, err = env.st.ExecForTest(context.Background(),
		"CREATE TRIGGER fail_clear BEFORE UPDATE ON tenant_devices BEGIN SELECT RAISE(ABORT, 'injected'); END")
	require.NoError(t, err)
	require.Equal(t, 0, env.devices.ReconnectRenewedTenantDevices(context.Background()),
		"clear failure not counted; marker retained for retry")
	_, err = env.st.ExecForTest(context.Background(), "DROP TRIGGER fail_clear")
	require.NoError(t, err)
	require.Equal(t, 1, env.devices.ReconnectRenewedTenantDevices(context.Background()))
}
