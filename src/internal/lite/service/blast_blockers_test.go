package service_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Instinct blocker round service tests. Fake gateway only
// (fakeBlastSender); nothing sends for real, no real numbers
// (9665… test fixtures already used across the Blast suite).

func blastMkUser(t *testing.T, env *blastEnv, username, roleSlug string) *store.SessionUser {
	t.Helper()
	ctx := context.Background()
	role, err := env.st.GetRoleBySlug(ctx, roleSlug)
	require.NoError(t, err)
	legacy := "agent"
	if roleSlug == "admin" {
		legacy = "admin"
	}
	u, err := env.st.CreateUser(ctx, &store.User{
		TenantID: &env.tenantA.ID, Username: username, DisplayName: username,
		Role: legacy, RoleID: &role.ID, PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	return mustSessionUser(t, env.st, u)
}

func TestBlastNonDelegableCustomRoleAndNonAdminRefused(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	ctx := context.Background()
	roles := service.NewRoleService(env.st)

	// Creating a custom role with any blast key is refused: the
	// keys no longer exist and cannot be delegated to any tenant
	// role, by anyone.
	for _, key := range []string{"blast:read", "blast:write", "blast:manage"} {
		_, err := roles.CreateRole(env.ctxA, env.actorA, service.RoleInput{
			Name: "Delegates " + key, Permissions: []string{"chats:read", key},
		})
		require.ErrorIs(t, err, service.ErrBlastPermissionNotDelegable, key)
	}
	// Editing an existing custom role to add a blast key: refused.
	custom, err := roles.CreateRole(env.ctxA, env.actorA, service.RoleInput{
		Name: "Helpers", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
	perms := []string{"chats:read", "blast:manage"}
	_, err = roles.UpdateRole(env.ctxA, env.actorA, custom.ID, service.RolePatch{Permissions: &perms})
	require.ErrorIs(t, err, service.ErrBlastPermissionNotDelegable)

	// Tenant admin, manager, agent and custom-role users are ALL
	// refused on every Blast surface: super-admin only.
	campaign := env.create(t, "nondeleg-1", blastCSV(blastRowFor("966500000001", "A")))
	customUser, err := env.st.CreateUser(ctx, &store.User{
		TenantID: &env.tenantA.ID, Username: "blast-custom", Role: "agent",
		RoleID: &custom.ID, PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	for _, actor := range []*store.SessionUser{
		mustSessionUser(t, env.st, env.userA), // tenant system admin
		blastMkUser(t, env, "blast-manager", "manager"),
		blastMkUser(t, env, "blast-agent", "agent"),
		mustSessionUser(t, env.st, customUser),
	} {
		_, err := env.svc.Status(env.ctxA, actor)
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, err = env.svc.Preview(env.ctxA, actor, inboxDevA, "", "Hi {{name}}",
			blastCSV(blastRowFor("966500000002", "B")))
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, _, err = env.svc.CreateCampaign(env.ctxA, actor, service.BlastCampaignInput{
			Name: "X", DeviceID: inboxDevA, Template: "Hi {{name}}",
			CSVText: blastCSV(blastRowFor("966500000002", "B")), IdempotencyKey: "nondeleg-x",
		})
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, _, err = env.svc.ListCampaigns(env.ctxA, actor, 10, 0)
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, _, _, err = env.svc.GetCampaign(env.ctxA, actor, campaign.ID, 10, 0)
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, err = env.svc.PauseCampaign(env.ctxA, actor, campaign.ID)
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, _, err = env.svc.AddOptOut(env.ctxA, actor, "966500000003", "")
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
		_, _, err = env.svc.ListOptOuts(env.ctxA, actor, 10, 0)
		require.ErrorIs(t, err, service.ErrBlastForbidden, actor.RoleSlug)
	}

	// Defense in depth: a custom role that SOMEHOW holds blast keys
	// (written directly at store level, pre-022 data) and a session
	// carrying them is still refused everywhere.
	rogue, err := env.st.CreateRole(ctx, env.tenantA.ID, "Rogue", "", "custom-rogue",
		[]string{"blast:read", "blast:write", "blast:manage"}, false)
	require.NoError(t, err)
	rogueUser, err := env.st.CreateUser(ctx, &store.User{
		TenantID: &env.tenantA.ID, Username: "rogue-user", Role: "agent",
		RoleID: &rogue.ID, PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	rogueSU := mustSessionUser(t, env.st, rogueUser)
	require.NotContains(t, rogueSU.Permissions, "blast:manage",
		"blast keys are not in the catalog; a stale role row grants nothing")
	_, err = env.svc.Status(env.ctxA, rogueSU)
	require.ErrorIs(t, err, service.ErrBlastForbidden)
	_, err = env.svc.PauseCampaign(env.ctxA, rogueSU, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastForbidden)

	// The tenant system admin role itself holds no blast keys
	// (migration 023 stripped every role).
	adminRole, err := env.st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	adminPerms, err := env.st.GetRolePermissions(ctx, adminRole.ID)
	require.NoError(t, err)
	for _, key := range adminPerms {
		require.NotContains(t, key, "blast:")
	}
	// The platform super-admin succeeds on the same surfaces.
	_, err = env.svc.Status(env.ctxA, env.actorA)
	require.NoError(t, err)
}

func TestBlastSuperAdminManagesCampaignTenantAdminRefused(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	campaign := env.create(t, "manage-1", blastCSV(blastRowFor("966500000001", "A")))

	// Tenant system admin: get/list/pause/resume/cancel all refuse.
	tenantAdmin := mustSessionUser(t, env.st, env.userA)
	_, _, _, err := env.svc.GetCampaign(env.ctxA, tenantAdmin, campaign.ID, 10, 0)
	require.ErrorIs(t, err, service.ErrBlastForbidden)
	_, _, err = env.svc.ListCampaigns(env.ctxA, tenantAdmin, 10, 0)
	require.ErrorIs(t, err, service.ErrBlastForbidden)
	_, err = env.svc.PauseCampaign(env.ctxA, tenantAdmin, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastForbidden)
	_, err = env.svc.ResumeCampaign(env.ctxA, tenantAdmin, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastForbidden)
	_, err = env.svc.CancelCampaign(env.ctxA, tenantAdmin, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastForbidden)

	// Platform super-admin manages the same campaign.
	_, _, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	_, err = env.svc.PauseCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	_, err = env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	_, err = env.svc.CancelCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
}

func TestBlastCreatorRevocationPausesBeforeSend(t *testing.T) {
	ctx := context.Background()
	// Creator super-admin deactivated while campaign pending
	// (a second active super-admin exists, so deactivation is
	// allowed): engine pauses, sends nothing, recipient stays
	// pending for a future super-admin resume.
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	campaign := env.create(t, "revoke-super", blastCSV(blastRowFor("966500000001", "A")))
	_, err := env.st.ExecForTest(ctx, `
INSERT INTO users (tenant_id, username, display_name, role, password_hash, is_active, created_at)
VALUES (NULL, 'blast-super-2', 'Second', 'super_admin', 'x', 1, 0)`)
	require.NoError(t, err)
	require.NoError(t, env.st.SetUserActive(ctx, env.superUser.ID, false))
	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends(), "deactivated creator must not send")
	got, err := env.st.GetBlastCampaign(ctx, env.tenantA.ID, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)
	require.Equal(t, 1, got.Counts["pending"], "recipient stays pending")

	// Creator account deleted outright: same pause.
	env2 := newBlastEnv(t)
	env2.enableBlast(t, 10, 20, 5)
	campaign2 := env2.create(t, "revoke-delete", blastCSV(blastRowFor("966500000001", "A")))
	_, err = env2.st.ExecForTest(ctx, "DELETE FROM users WHERE id = ?", env2.superUser.ID)
	require.NoError(t, err)
	env2.svc.RunBlastTick(ctx, env2.now)
	require.Zero(t, env2.sender.uniqueSends(), "deleted creator must not send")
	got2, err := env2.st.GetBlastCampaign(ctx, env2.tenantA.ID, campaign2.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", got2.Status)

	// Device moved to another tenant while campaign pending.
	env3 := newBlastEnv(t)
	env3.enableBlast(t, 10, 20, 5)
	campaign3 := env3.create(t, "revoke-device", blastCSV(blastRowFor("966500000001", "A")))
	_, err = env3.st.ExecForTest(ctx,
		"UPDATE tenant_devices SET tenant_id = ? WHERE device_id = ?", env3.tenantB.ID, inboxDevA)
	require.NoError(t, err)
	env3.svc.RunBlastTick(ctx, env3.now)
	require.Zero(t, env3.sender.uniqueSends(), "moved device must not send")
	got3, err := env3.st.GetBlastCampaign(ctx, env3.tenantA.ID, campaign3.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", got3.Status)
}

func TestBlastTwoWorkersOnePacingSlotNoDoubleSend(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	campaign := env.create(t, "two-workers", blastCSV(
		blastRowFor("966500000001", "A"),
		blastRowFor("966500000002", "B"),
		blastRowFor("966500000003", "C"),
	))
	// A second engine instance (distinct worker id) on the same
	// store + fake gateway, ticking at the same instant.
	other := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); env.svc.RunBlastTick(context.Background(), env.now) }()
		go func() { defer wg.Done(); other.RunBlastTick(context.Background(), env.now) }()
	}
	wg.Wait()
	require.Equal(t, 1, env.sender.uniqueSends(),
		"one pacing interval = exactly one send across workers")
	got, err := env.st.GetBlastCampaign(context.Background(), env.tenantA.ID, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, 1, got.Counts["sent"])
	require.Equal(t, 2, got.Counts["pending"])

	// Next interval: exactly one more.
	env.now = env.now.Add(61 * time.Second)
	env.svc.RunBlastTick(context.Background(), env.now)
	other.RunBlastTick(context.Background(), env.now)
	require.Equal(t, 2, env.sender.uniqueSends())
}

func TestBlastDecisionRechecksAfterClaim(t *testing.T) {
	decide := func(t *testing.T, env *blastEnv, campaign *store.BlastCampaign) *store.BlastSendDecision {
		t.Helper()
		ctx := context.Background()
		claimed, err := env.st.ClaimNextBlastRecipient(ctx, env.tenantA.ID, campaign.ID, "w-test", env.now)
		require.NoError(t, err)
		decision, err := env.st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
			Recipient: claimed, Now: env.now, Lease: 5 * time.Minute,
			UsageDate: "2026-12-19", DeviceCap: 10, TenantCap: 20,
			HardDeviceCap: 500, HardTenantCap: 2000,
			NextPacingAt:   env.now.Add(time.Minute),
			NextUsageDayAt: env.now.Add(24 * time.Hour), GateOpen: true,
		})
		require.NoError(t, err)
		return decision
	}

	// Pause between claim and decision.
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	campaign := env.create(t, "decide-pause", blastCSV(blastRowFor("966500000001", "A")))
	claimed, err := env.st.ClaimNextBlastRecipient(context.Background(), env.tenantA.ID, campaign.ID, "w-test", env.now)
	require.NoError(t, err)
	_, err = env.svc.PauseCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	decision, err := env.st.DecideBlastSend(context.Background(), store.BlastSendDecisionParams{
		Recipient: claimed, Now: env.now, Lease: 5 * time.Minute, UsageDate: "2026-12-19",
		DeviceCap: 10, TenantCap: 20, HardDeviceCap: 500, HardTenantCap: 2000,
		NextPacingAt: env.now.Add(time.Minute), NextUsageDayAt: env.now.Add(24 * time.Hour), GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "not_due", decision.Outcome)
	require.Zero(t, env.sender.uniqueSends())

	// Opt-out between claim and decision.
	env2 := newBlastEnv(t)
	env2.enableBlast(t, 10, 20, 5)
	campaign2 := env2.create(t, "decide-optout", blastCSV(blastRowFor("966500000001", "A")))
	_, _, err = env2.svc.AddOptOut(env2.ctxA, env2.actorA, "966500000001", "stop")
	require.NoError(t, err)
	require.Equal(t, "skipped_optout", decide(t, env2, campaign2).Outcome)

	// Plan disabled between claim and decision.
	env3 := newBlastEnv(t)
	env3.enableBlast(t, 10, 20, 5)
	campaign3 := env3.create(t, "decide-plan", blastCSV(blastRowFor("966500000001", "A")))
	plan, err := env3.st.GetPlan(context.Background(), env3.tenantA.PlanID)
	require.NoError(t, err)
	plan.BlastEnabled = false
	require.NoError(t, env3.st.UpdatePlan(context.Background(), plan))
	d := decide(t, env3, campaign3)
	require.Equal(t, "paused_system", d.Outcome)
	require.Equal(t, "blast_not_enabled", d.Reason)
}

func TestBlastEngineHardCapsClampStoredPlan(t *testing.T) {
	env := newBlastEnv(t)
	ctx := context.Background()
	// Stored plan ABOVE the hard ceilings (written directly,
	// bypassing validation): the engine must still clamp.
	plan, err := env.st.GetPlan(ctx, env.tenantA.PlanID)
	require.NoError(t, err)
	plan.BlastEnabled = true
	plan.BlastDailyCapPerDevice = 9999
	plan.BlastDailyCapTenant = 9999
	plan.BlastMaxRecipientsPerCampaign = 9999
	require.NoError(t, env.st.UpdatePlan(ctx, plan))

	// Campaign recipient cap clamps to 500 in preview.
	var rows []string
	for i := 0; i < 501; i++ {
		rows = append(rows, blastRowFor(fmt.Sprintf("9665%07d", i), "A"))
	}
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", blastCSV(rows...))
	require.NoError(t, err)
	require.Equal(t, 500, preview.ValidCount)
	require.Equal(t, 1, preview.ExcludedCount)
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, "over_campaign_cap", preview.Excluded[0].Reason)

	// Daily device cap clamps to 500 in the decision even when the
	// caller passes the stored 9999: pre-fill usage to 500.
	campaign := env.create(t, "hard-cap", blastCSV(blastRowFor("966500000001", "A")))
	for i := 0; i < 500; i++ {
		ok, err := env.st.ReserveBlastDailyCap(ctx, env.tenantA.ID, inboxDevA, "2026-12-19", 500, 2000)
		require.NoError(t, err)
		require.True(t, ok)
	}
	claimed, err := env.st.ClaimNextBlastRecipient(ctx, env.tenantA.ID, campaign.ID, "w-test", env.now)
	require.NoError(t, err)
	decision, err := env.st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
		Recipient: claimed, Now: env.now, Lease: 5 * time.Minute, UsageDate: "2026-12-19",
		DeviceCap: 9999, TenantCap: 9999, HardDeviceCap: 500, HardTenantCap: 2000,
		NextPacingAt: env.now.Add(time.Minute), NextUsageDayAt: env.now.Add(24 * time.Hour), GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "cap_reached", decision.Outcome)
	require.Zero(t, env.sender.uniqueSends())
}

func TestBlastPreviewFullExclusionsAndNoWrites(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	// 1500 excluded rows: every reason returned, no first-1000 cap.
	var rows []string
	for i := 0; i < 1500; i++ {
		rows = append(rows, fmt.Sprintf("bad-%d,signup-form,2026-01-01,A", i))
	}
	rows = append(rows, blastRowFor("966500000001", "A"))
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", blastCSV(rows...))
	require.NoError(t, err)
	require.Equal(t, 1500, preview.ExcludedCount)
	require.Len(t, preview.Excluded, 1500)
	require.Equal(t, 1, preview.ValidCount)
	// Preview wrote nothing: no campaigns, no opt-ins.
	list, _, err := env.svc.ListCampaigns(env.ctxA, env.actorA, 10, 0)
	require.NoError(t, err)
	require.Empty(t, list)
	_, total, err := env.svc.ListOptIns(env.ctxA, env.actorA, 10, 0)
	require.NoError(t, err)
	require.Zero(t, total)
}

func TestBlastGenericOptInSourceRejectedAndDeviceBound(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", blastCSV(
		"966500000001,csv,2026-01-01,A",
		"966500000002,list,2026-01-01,B",
		"966500000003,signup-form,2026-01-01,C",
	))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount)
	require.Equal(t, 2, preview.ExcludedCount)
	for _, ex := range preview.Excluded {
		require.Equal(t, "missing_opt_in", ex.Reason)
	}
	env.create(t, "optin-device", blastCSV(blastRowFor("966500000003", "C")))
	optIns, _, err := env.svc.ListOptIns(env.ctxA, env.actorA, 10, 0)
	require.NoError(t, err)
	require.Len(t, optIns, 1)
	require.Equal(t, inboxDevA, optIns[0].DeviceID, "attestation binds to the upload device")
}

func TestBlastIdempotentReplayAfterScheduleAndOptOutRemoval(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	scheduled := env.now.Add(time.Hour)
	in := service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText:     blastCSV(blastRowFor("966500000001", "A")),
		ScheduledAt: &scheduled, IdempotencyKey: "replay-1",
	}
	in = env.withPreview(t, in)
	first, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.True(t, created)
	// Retry AFTER the scheduled time: returns the original, no 400.
	env.now = scheduled.Add(time.Hour)
	again, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, first.ID, again.ID)

	// Opt-out removal: older attestation (2026-01-01) cannot lift
	// a fresh opt-out; a newer attestation can.
	_, _, err = env.svc.AddOptOut(env.ctxA, env.actorA, "966500000001", "")
	require.NoError(t, err)
	err = env.svc.RemoveOptOut(env.ctxA, env.actorA, "966500000001")
	require.ErrorIs(t, err, service.ErrBlastOptOutRemovalRefused)
	// Fresh attestation dated now (after the opt-out).
	env.now = env.now.Add(time.Hour)
	fresh := env.now.Format(time.RFC3339)
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo2", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: blastCSV(
			fmt.Sprintf("966500000001,signup-form,%s,A", fresh),
			blastRowFor("966500000002", "B")),
		IdempotencyKey: "replay-2",
	}))
	require.NoError(t, err)
	require.NoError(t, env.svc.RemoveOptOut(env.ctxA, env.actorA, "966500000001"))
}

func TestBlastStopRedeliveryLIDAndAwaySuppression(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	awayCalls := 0
	env.ingest.BusinessHoursHook = func(context.Context, string, service.IngestEvent) { awayCalls++ }

	ingest := func(id, chatJID, senderJID, altJID, content string) {
		t.Helper()
		msg := inboundMsg(inboxDevA, chatJID, id, content, false)
		msg.SenderJID = senderJID
		require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: chatJID,
			Message: msg, SenderAltJID: altJID,
		}))
	}

	// STOP: opt-out recorded, away hook NOT called.
	ingest("s1", "966500000001@s.whatsapp.net", "966500000001@s.whatsapp.net", "", "stop")
	require.Zero(t, awayCalls, "away reply must never answer a STOP")
	ok, err := env.st.IsBlastOptedOut(ctx, env.tenantA.ID, "966500000001")
	require.NoError(t, err)
	require.True(t, ok)
	// Redelivery of the same message: still fine, still no away.
	ingest("s1", "966500000001@s.whatsapp.net", "966500000001@s.whatsapp.net", "", "stop")
	require.Zero(t, awayCalls)
	// Ordinary message: away hook runs.
	ingest("s2", "966500000001@s.whatsapp.net", "966500000001@s.whatsapp.net", "", "hello there")
	require.Equal(t, 1, awayCalls)

	// Simulate a finalize failure: pending row exists, opt-out row
	// deleted; redelivery of the (deduplicated) message heals it.
	require.NoError(t, env.st.RecordBlastOptOutPending(ctx, env.tenantA.ID, "966500000009", "stop", "fp", inboxDevA, ""))
	ingest("s3", "966500000009@s.whatsapp.net", "966500000009@s.whatsapp.net", "", "stop")
	ingest("s3", "966500000009@s.whatsapp.net", "966500000009@s.whatsapp.net", "", "stop")
	ok, err = env.st.IsBlastOptedOut(ctx, env.tenantA.ID, "966500000009")
	require.NoError(t, err)
	require.True(t, ok)

	// LID chat with phone alt addressing: resolves to the phone.
	ingest("s4", "123456789@lid", "123456789@lid", "966500000010@s.whatsapp.net", "إيقاف")
	ok, err = env.st.IsBlastOptedOut(ctx, env.tenantA.ID, "966500000010")
	require.NoError(t, err)
	require.True(t, ok, "LID STOP with alt phone resolves to phone opt-out")

	// LID chat with NO alt and no known link: keyed by LID, and
	// blocks a recipient once the link is learned.
	ingest("s5", "987654321@lid", "987654321@lid", "", "stop")
	_, err = env.st.GetBlastOptOut(ctx, env.tenantA.ID, "lid:987654321")
	require.NoError(t, err)
	blocked, err := env.st.IsBlastOptedOutForRecipient(ctx, env.tenantA.ID,
		"966500000011", "966500000011@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, blocked)
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000011", "987654321"))
	blocked, err = env.st.IsBlastOptedOutForRecipient(ctx, env.tenantA.ID,
		"966500000011", "966500000011@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, blocked, "LID-keyed STOP blocks the linked phone recipient")
}

func TestBlastDailyCapTimezoneDayBoundary(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 1, 5, 5) // one send per device per day
	ctx := context.Background()
	// Tenant timezone Asia/Riyadh (UTC+3): 2026-12-19 22:30 UTC is
	// already 2026-12-20 01:30 in Riyadh.
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, "timezone", "Asia/Riyadh"))
	env.now = time.Date(2026, 12, 19, 22, 30, 0, 0, time.UTC)
	env.create(t, "tz-1", blastCSV(
		blastRowFor("966500000001", "A"), blastRowFor("966500000002", "B")))
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends())
	status, err := env.svc.Status(env.ctxA, env.actorA)
	require.NoError(t, err)
	require.Equal(t, "2026-12-20", status.UsageDate, "usage date follows tenant timezone")
	require.Equal(t, 1, status.UsageTenant)
	// Same Riyadh day, later UTC: cap still full, no second send.
	env.now = env.now.Add(2 * time.Hour) // 2026-12-20 03:30 Riyadh
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends())
	// Next Riyadh day (2026-12-20 21:00 UTC = 2026-12-21 00:00 Riyadh).
	env.now = time.Date(2026, 12, 20, 21, 5, 0, 0, time.UTC)
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 2, env.sender.uniqueSends(), "fresh cap on the tenant's next day")
}

func TestBlastEngineStopAndClosedStoreNoLeak(t *testing.T) {
	env := newBlastEnv(t)
	svc := service.NewBlastService(env.st, env.devices, env.sender)
	svc.StartEngine()
	svc.StopEngine()
	svc.StopEngine() // idempotent
	// A tick on a closed store reports stop instead of logging
	// forever (the merge-CI race root cause).
	st := openTestStore(t)
	svc2 := service.NewBlastService(st, env.devices, env.sender)
	require.NoError(t, st.Close())
	svc2.RunBlastTick(context.Background(), time.Now()) // must not panic/log-loop
}

func TestBlastFeatureGateLockOutranksStoredPlan(t *testing.T) {
	env := newBlastEnv(t) // gate open in test env
	env.enableBlast(t, 10, 20, 5)
	campaign := env.create(t, "gate-1", blastCSV(blastRowFor("966500000001", "A")))

	// Lock the gate: status closed+locked, create refused, plan
	// save refused, engine sends nothing despite the stored
	// enabled plan and pauses the campaign with an audited reason.
	t.Setenv(service.BlastFeatureGateEnv, "")
	status, err := env.svc.Status(env.ctxA, env.actorA)
	require.NoError(t, err)
	require.False(t, status.Enabled)
	require.True(t, status.GateLocked)
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, env.withPreview(t, service.BlastCampaignInput{
		Name: "X", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: blastCSV(blastRowFor("966500000002", "B")), IdempotencyKey: "gate-2",
	}))
	require.ErrorIs(t, err, service.ErrBlastGateLocked)
	plans := service.NewPlanService(env.st)
	plan, err := plans.GetPlan(context.Background(), env.tenantA.PlanID)
	require.NoError(t, err)
	require.True(t, plan.BlastEnabled, "stored plan stays enabled; the lock outranks it")
	_, err = plans.UpdatePlan(context.Background(), plan.ID, plan)
	require.ErrorIs(t, err, service.ErrBlastGateLocked,
		"saving blast_enabled=true while locked is refused")
	env.svc.RunBlastTick(context.Background(), env.now)
	require.Zero(t, env.sender.uniqueSends(), "locked gate: engine must not send")
	got, err := env.st.GetBlastCampaign(context.Background(), env.tenantA.ID, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)

	// Open the gate + resume: the normal path sends.
	t.Setenv(service.BlastFeatureGateEnv, "open")
	status, err = env.svc.Status(env.ctxA, env.actorA)
	require.NoError(t, err)
	require.True(t, status.Enabled)
	require.False(t, status.GateLocked)
	_, err = env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	env.svc.RunBlastTick(context.Background(), env.now)
	require.Equal(t, 1, env.sender.uniqueSends())
}
