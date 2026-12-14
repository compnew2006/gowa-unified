package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// Analytics (PR10): Lite's dashboard numbers, verified in Gowa-Lite @
// 0814ff8 (server/services/analytics-service.ts +
// server/db/analytics-repo.ts + shared/analytics.ts):
//
// - The overview covers the current RIYADH day (Asia/Riyadh, fixed
//   UTC+3, no DST): [midnight, midnight+24h), plus the YYYY-MM-DD day.
// - openChats = chat_assignments status 'open'; waitingChats = status
//   'pending' AND assigned_user_id IS NULL; closedToday = DISTINCT
//   (connection_id, device_id, chat_jid) 'closed' lifecycle events
//   inside the day (the overview counts every close, incl. system
//   closes with no actor; the per-agent table counts only closes with
//   an actor).
// - messages received/sent today = cached_messages inside the day by
//   is_from_me, revoked excluded, messages without a timestamp never
//   counted.
// - Per-agent "messages sent today" is NOT a Lite figure (Lite never
//   records which user sent a message) — dropped, not invented.
// - Agents endpoint: one row per ACTIVE NON-ADMIN user, sorted by
//   display name (ar) then username; assignedNow = open chats assigned
//   to them; closedToday = their closes today.
// - Device-restricted caller (Task 1.6/S8): every count scopes to
//   their allowed (connection, device) pairs; on /agents they see
//   only their own row.
//
// DEFERRED GAPS (named, owning PR — brief rule: do not invent
// figures): chat_assignments and chat_lifecycle_events are PR12-owned
// tables (store/migrations.go inventory) and do NOT exist yet, so
// openChats, waitingChats, closedToday, assignedNow and per-agent
// closedToday are NOT computable in PR10. They are returned as 0 and
// asserted as 0 below ONLY as the documented placeholder — the tests
// pin the computable figures (message counts, day, agent roster,
// tenancy, device scoping) exactly. See service/analytics.go DG-1.
//
// Hand-computed seed (now = 2026-12-11 10:30 Riyadh; day window
// [2026-12-11T00:00+03:00, 2026-12-12T00:00+03:00)):
//
// Tenant A, ("", dev-a): 3 inbound today, 2 outbound today,
//   1 inbound yesterday (excluded), 1 revoked inbound today
//   (excluded), 1 inbound exactly at endMs (excluded), 1 inbound
//   with timestamp_ms 0 (excluded).
// Tenant A, ("gw-1", dev-a): 1 inbound today (a DIFFERENT pair
//   from ("", dev-a) — pair scoping must not merge them).
// Tenant A, ("", dev-b): 1 inbound today, 1 outbound today.
// Tenant B, ("", dev-c): 2 inbound today, 1 outbound today.
//
// Expected, tenant A unrestricted: received 5, sent 3.
// Expected, tenant A restricted to ("", dev-a) bare: received 4,
// sent 2 (bare = device on any connection, grant parity PR-D —
// the ("gw-1", dev-a) inbound counts too).
// Expected, tenant A restricted to ("", dev-b): received 1, sent 1.
// Expected, tenant A restricted to ("gw-1", dev-a): received 1, sent 0.
// Expected, tenant B unrestricted: received 2, sent 1.

var riyadhZone = time.FixedZone("Asia/Riyadh", 3*3600)

// riyadhTime builds a Riyadh wall-clock instant.
func riyadhTime(year int, month time.Month, day, hour, min int) time.Time {
	return time.Date(year, month, day, hour, min, 0, 0, riyadhZone)
}

// analyticsNow is the fixed "now" every analytics test uses:
// 2026-12-11 10:30 Riyadh.
func analyticsNow() time.Time { return riyadhTime(2026, time.December, 11, 10, 30) }

func analyticsTenants(t *testing.T, st *store.Store, tag string) (ctxA, ctxB context.Context, adminA *store.User, tenantA, tenantB *store.Tenant) {
	t.Helper()
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	var err error
	tenantA, adminA, err = tenants.CreateTenantWithAdmin(
		ctx, "Analytics Co A "+tag, plan.ID, nil, "analytics-admin-a-"+tag, "pw123456", "Analytics Admin A")
	require.NoError(t, err)
	_, _, err = tenants.CreateTenantWithAdmin(
		ctx, "Analytics Co B "+tag, plan.ID, nil, "analytics-admin-b-"+tag, "pw123456", "Analytics Admin B")
	require.NoError(t, err)
	// Fetch tenant B's row: CreateTenantWithAdmin returns the tenant
	// as second value only through its (tenant, admin, err) order —
	// re-read it by listing is overkill; resolve via the admin user.
	adminB, err := st.GetUserByUsername(ctx, "analytics-admin-b-"+tag)
	require.NoError(t, err)
	require.NotNil(t, adminB.TenantID)
	tenantB = &store.Tenant{ID: *adminB.TenantID}
	return service.WithTenant(ctx, tenantA.ID, false),
		service.WithTenant(ctx, tenantB.ID, false),
		adminA, tenantA, tenantB
}

func analyticsAgent(t *testing.T, st *store.Store, tenantID, username, displayName string, active bool) *store.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("agentpass"), bcrypt.DefaultCost)
	require.NoError(t, err)
	u, err := st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: username, DisplayName: displayName,
		Role: "agent", PasswordHash: string(hash), IsActive: active,
	})
	require.NoError(t, err)
	return u
}

func analyticsSession(u *store.User, tenantID string, pairs ...string) *store.SessionUser {
	return &store.SessionUser{User: u, TenantID: &tenantID, AllowedDevicePairs: pairs}
}

func seedAnalyticsMessages(t *testing.T, st *store.Store, tenantA, tenantB *store.Tenant) {
	t.Helper()
	ctx := context.Background()
	mk := func(conn, dev, chat, id string, ts time.Time, fromMe, revoked bool) store.CachedMessage {
		return store.CachedMessage{
			ConnectionID: conn, DeviceID: dev, ChatJID: chat, ID: id,
			SenderJID: "111@s.whatsapp.net", Content: "hi",
			Timestamp: ts.Format(time.RFC3339), TimestampMs: ts.UnixMilli(),
			IsFromMe: fromMe, IsRevoked: revoked,
		}
	}
	msgsA := []store.CachedMessage{
		mk("", "dev-a", "111@s.whatsapp.net", "a1", riyadhTime(2026, time.December, 11, 8, 0), false, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a2", riyadhTime(2026, time.December, 11, 9, 15), false, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a3", riyadhTime(2026, time.December, 11, 10, 0), false, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a4", riyadhTime(2026, time.December, 11, 8, 30), true, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a5", riyadhTime(2026, time.December, 11, 9, 45), true, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a6", riyadhTime(2026, time.December, 10, 23, 30), false, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a7", riyadhTime(2026, time.December, 11, 12, 0), false, true),
		mk("", "dev-a", "111@s.whatsapp.net", "a8", riyadhTime(2026, time.December, 12, 0, 0), false, false),
		mk("", "dev-a", "111@s.whatsapp.net", "a9", time.UnixMilli(0), false, false),
		mk("gw-1", "dev-a", "111@s.whatsapp.net", "a10", riyadhTime(2026, time.December, 11, 11, 0), false, false),
		mk("", "dev-b", "222@s.whatsapp.net", "a11", riyadhTime(2026, time.December, 11, 7, 0), false, false),
		mk("", "dev-b", "222@s.whatsapp.net", "a12", riyadhTime(2026, time.December, 11, 7, 30), true, false),
	}
	_, err := st.UpsertCachedMessages(ctx, tenantA.ID, msgsA, store.UpsertCachedOptions{})
	require.NoError(t, err)
	msgsB := []store.CachedMessage{
		mk("", "dev-c", "333@s.whatsapp.net", "b1", riyadhTime(2026, time.December, 11, 8, 0), false, false),
		mk("", "dev-c", "333@s.whatsapp.net", "b2", riyadhTime(2026, time.December, 11, 9, 0), false, false),
		mk("", "dev-c", "333@s.whatsapp.net", "b3", riyadhTime(2026, time.December, 11, 8, 30), true, false),
	}
	_, err = st.UpsertCachedMessages(ctx, tenantB.ID, msgsB, store.UpsertCachedOptions{})
	require.NoError(t, err)
}

func TestRiyadhDayBounds(t *testing.T) {
	day, startMs, endMs := service.RiyadhDayBounds(analyticsNow())
	require.Equal(t, "2026-12-11", day)
	// 2026-12-11T00:00+03:00 == 2026-12-10T21:00:00Z.
	require.Equal(t, riyadhTime(2026, time.December, 11, 0, 0).UnixMilli(), startMs)
	require.Equal(t, startMs+24*60*60*1000, endMs)
	require.Equal(t, riyadhTime(2026, time.December, 12, 0, 0).UnixMilli(), endMs)
}

func TestAnalyticsOverviewCounts(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, adminA, tenantA, tenantB := analyticsTenants(t, st, "ov")
	seedAnalyticsMessages(t, st, tenantA, tenantB)
	svc := service.NewAnalyticsService(st)

	ov, err := svc.Overview(ctxA, analyticsSession(adminA, tenantA.ID), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, "2026-12-11", ov.Day)
	require.Equal(t, 5, ov.MessagesReceivedToday)
	require.Equal(t, 3, ov.MessagesSentToday)
	// DG-1 (PR12 owns the source tables): placeholders, not measured.
	require.Equal(t, 0, ov.OpenChats)
	require.Equal(t, 0, ov.WaitingChats)
	require.Equal(t, 0, ov.ClosedToday)
}

func TestAnalyticsOverviewTenantIsolation(t *testing.T) {
	st := openTestStore(t)
	_, ctxB, _, tenantA, tenantB := analyticsTenants(t, st, "iso")
	seedAnalyticsMessages(t, st, tenantA, tenantB)
	svc := service.NewAnalyticsService(st)

	adminB, err := st.GetUserByUsername(context.Background(), "analytics-admin-b-iso")
	require.NoError(t, err)
	ov, err := svc.Overview(ctxB, analyticsSession(adminB, tenantB.ID), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, "2026-12-11", ov.Day)
	// Tenant B sees only its own 2 received / 1 sent — none of A's 5/3.
	require.Equal(t, 2, ov.MessagesReceivedToday)
	require.Equal(t, 1, ov.MessagesSentToday)
}

func TestAnalyticsOverviewDeviceRestricted(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, adminA, tenantA, tenantB := analyticsTenants(t, st, "dev")
	seedAnalyticsMessages(t, st, tenantA, tenantB)
	svc := service.NewAnalyticsService(st)

	// Bare grant ("", dev-a): device on ANY connection
	// (deviceGrantAllows semantics) — the ("gw-1", dev-a) inbound
	// counts, dev-b does not.
	ov, err := svc.Overview(ctxA, analyticsSession(adminA, tenantA.ID, "::dev-a"), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, 4, ov.MessagesReceivedToday)
	require.Equal(t, 2, ov.MessagesSentToday)

	ov, err = svc.Overview(ctxA, analyticsSession(adminA, tenantA.ID, "::dev-b"), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, 1, ov.MessagesReceivedToday)
	require.Equal(t, 1, ov.MessagesSentToday)

	ov, err = svc.Overview(ctxA, analyticsSession(adminA, tenantA.ID, "gw-1::dev-a"), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, 1, ov.MessagesReceivedToday)
	require.Equal(t, 0, ov.MessagesSentToday)
}

func TestAnalyticsOverviewEmptyTenant(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, adminA, tenantA, _ := analyticsTenants(t, st, "empty")
	svc := service.NewAnalyticsService(st)

	ov, err := svc.Overview(ctxA, analyticsSession(adminA, tenantA.ID), analyticsNow())
	require.NoError(t, err)
	require.Equal(t, "2026-12-11", ov.Day)
	require.Zero(t, ov.OpenChats)
	require.Zero(t, ov.WaitingChats)
	require.Zero(t, ov.ClosedToday)
	require.Zero(t, ov.MessagesReceivedToday)
	require.Zero(t, ov.MessagesSentToday)
}

func TestAnalyticsOverviewSuperAdminSeesNothing(t *testing.T) {
	st := openTestStore(t)
	_, _, _, tenantA, tenantB := analyticsTenants(t, st, "super")
	seedAnalyticsMessages(t, st, tenantA, tenantB)
	svc := service.NewAnalyticsService(st)

	// Platform scope owns no tenant: zeros, not another tenant's data.
	// (Over HTTP the super-admin never reaches here — R20 denies it
	// at the RequirePermission gate with 403.)
	ov, err := svc.Overview(service.WithTenant(context.Background(), "", true), nil, analyticsNow())
	require.NoError(t, err)
	require.Equal(t, "2026-12-11", ov.Day)
	require.Zero(t, ov.MessagesReceivedToday)
	require.Zero(t, ov.MessagesSentToday)
}

func TestAnalyticsAgentsRoster(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, adminA, tenantA, tenantB := analyticsTenants(t, st, "agents")
	ahmed := analyticsAgent(t, st, tenantA.ID, "ahmed", "أحمد", true)
	sara := analyticsAgent(t, st, tenantA.ID, "sara", "سارة", true)
	analyticsAgent(t, st, tenantA.ID, "inactive", "خالد", false)
	analyticsAgent(t, st, tenantB.ID, "b-agent", "بتول", true)
	svc := service.NewAnalyticsService(st)

	rows, err := svc.Agents(ctxA, analyticsSession(adminA, tenantA.ID), analyticsNow())
	require.NoError(t, err)
	// Admin excluded, inactive excluded, tenant B's agent excluded:
	// exactly the two active agents of tenant A, display-name order.
	require.Len(t, rows, 2)
	require.Equal(t, ahmed.ID, rows[0].UserID)
	require.Equal(t, "ahmed", rows[0].Username)
	require.Equal(t, "أحمد", rows[0].DisplayName)
	require.Equal(t, sara.ID, rows[1].UserID)
	require.Equal(t, "sara", rows[1].Username)
	// DG-1 (PR12 owns the source tables): placeholders, not measured.
	require.Equal(t, 0, rows[0].AssignedNow)
	require.Equal(t, 0, rows[0].ClosedToday)
	require.Equal(t, 0, rows[1].AssignedNow)
	require.Equal(t, 0, rows[1].ClosedToday)
}

func TestAnalyticsAgentsDeviceRestrictedSeesOwnRow(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, _, tenantA, tenantB := analyticsTenants(t, st, "agents-dev")
	analyticsAgent(t, st, tenantA.ID, "ahmed", "أحمد", true)
	sara := analyticsAgent(t, st, tenantA.ID, "sara", "سارة", true)
	analyticsAgent(t, st, tenantB.ID, "b-agent", "بتول", true)
	svc := service.NewAnalyticsService(st)

	rows, err := svc.Agents(ctxA, analyticsSession(sara, tenantA.ID, "::dev-a"), analyticsNow())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, sara.ID, rows[0].UserID)
	require.Equal(t, "sara", rows[0].Username)
}

func TestAnalyticsAgentsEmptyTenant(t *testing.T) {
	st := openTestStore(t)
	ctxA, _, adminA, tenantA, _ := analyticsTenants(t, st, "agents-empty")
	svc := service.NewAnalyticsService(st)

	rows, err := svc.Agents(ctxA, analyticsSession(adminA, tenantA.ID), analyticsNow())
	require.NoError(t, err)
	require.Empty(t, rows)
}
