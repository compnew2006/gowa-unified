package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Instinct round-2 operational tests (fake gateway only): logout
// does not stop a campaign, replay re-authorization, the
// post-commit pre-send recheck, late recovery after the 24h TTL,
// STOP tombstone precedence, unresolved-LID device pause, and
// away-reply withdrawal on STOP.

func TestBlastLogoutDoesNotStopCampaign(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	ctx := context.Background()
	token, err := env.st.CreateSession(ctx, env.superUser.ID)
	require.NoError(t, err)
	env.create(t, "logout-1", blastCSV(blastRowFor("966500000001", "A")))
	// Creator logs out (session revoked): standing super-admin
	// authority, not the session, carries the campaign.
	require.NoError(t, env.st.DeleteSession(ctx, token))
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends(), "logout must not stop the campaign")
}

func TestBlastReplayReauthorizesDeviceAndTenant(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	ctx := context.Background()
	in := service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: blastCSV(blastRowFor("966500000001", "A")), IdempotencyKey: "replay-auth",
	}
	in = env.withPreview(t, in)
	first, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.True(t, created)

	// Unchanged authority: replay returns the stored campaign.
	again, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, first.ID, again.ID)

	// Same key under a different explicit tenant: the device does
	// not belong there, so nothing is returned.
	got, _, err := env.svc.CreateCampaign(env.ctxB, env.actorB, in)
	require.Error(t, err)
	require.Nil(t, got)

	// Device moved to another tenant: replay refuses, the stored
	// campaign is NOT returned.
	_, err = env.st.ExecForTest(ctx,
		"UPDATE tenant_devices SET tenant_id = ? WHERE device_id = ?", env.tenantB.ID, inboxDevA)
	require.NoError(t, err)
	got, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.Error(t, err, "replay after device move must refuse")
	require.Nil(t, got)
}

func TestBlastPreSendRecheckStopAndRevocation(t *testing.T) {
	ctx := context.Background()

	// STOP lands after the atomic decision commits, before the
	// gateway call: recheck cancels, cap stays consumed.
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	campaign := env.create(t, "recheck-stop", blastCSV(blastRowFor("966500000001", "A")))
	svc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastPreSendHook(func() {
			_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "966500000001", "stop")
			require.NoError(t, err)
		}))
	svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends(), "STOP during reservation must prevent the send")
	recipients, _, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "skipped_optout", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "pre_send_recheck")
	_, usage, err := env.st.BlastUsageForDate(ctx, env.tenantA.ID, "2026-12-19")
	require.NoError(t, err)
	require.Equal(t, 1, usage, "reserved cap stays consumed (documented, not refunded)")

	// Super-admin revocation in the same window: no send, campaign
	// paused with the reason on the recipient.
	env2 := newBlastEnv(t)
	env2.enableBlast(t, 10, 20, 5)
	campaign2 := env2.create(t, "recheck-revoke", blastCSV(blastRowFor("966500000001", "A")))
	_, err = env2.st.ExecForTest(ctx, `
INSERT INTO users (tenant_id, username, display_name, role, password_hash, is_active, created_at)
VALUES (NULL, 'blast-super-2', 'Second', 'super_admin', 'x', 1, 0)`)
	require.NoError(t, err)
	svc2 := service.NewBlastService(env2.st, env2.devices, env2.sender,
		service.WithBlastClock(func() time.Time { return env2.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastPreSendHook(func() {
			require.NoError(t, env2.st.SetUserActive(ctx, env2.superUser.ID, false))
		}))
	svc2.RunBlastTick(ctx, env2.now)
	require.Zero(t, env2.sender.uniqueSends(), "revocation during reservation must prevent the send")
	got, err := env2.st.GetBlastCampaign(ctx, env2.tenantA.ID, campaign2.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)
	recipients, _, err = env2.st.ListBlastRecipients(ctx, env2.tenantA.ID, campaign2.ID, 10, 0)
	require.NoError(t, err)
	require.Contains(t, recipients[0].Error, "creator_not_super_admin")
	_, usage, err = env2.st.BlastUsageForDate(ctx, env2.tenantA.ID, "2026-12-19")
	require.NoError(t, err)
	require.Equal(t, 1, usage, "reserved cap stays consumed on revocation too")
}

func TestBlastLateRecoveryAfterTTLNeverDoubleSends(t *testing.T) {
	ctx := context.Background()
	for _, outcome := range []string{"sent", "unknown"} {
		env := newBlastEnv(t)
		env.enableBlast(t, 10, 20, 5)
		campaign := env.create(t, "late-"+outcome, blastCSV(blastRowFor("966500000001", "A")))
		recipients, _, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
		require.NoError(t, err)
		recipient := recipients[0]

		// Worker claimed + gateway answered, but the recipient
		// state save was lost (crash): recipient stuck 'sending',
		// outcome only in the idempotency record, now past its
		// 24h TTL.
		_, err = env.st.ClaimNextBlastRecipient(ctx, env.tenantA.ID, campaign.ID, "w-dead", env.now)
		require.NoError(t, err)
		_, err = env.st.ExecForTest(ctx, `
INSERT INTO sent_message_idempotency
  (tenant_id, idempotency_key, device_id, chat_jid, user_id, status, result_json, created_at, updated_at, expires_at)
VALUES (?, ?, ?, ?, 0, ?, '{"message_id":"mid-late-1","status":"sent"}', ?, ?, ?)`,
			env.tenantA.ID, "blast:"+recipient.ID, inboxDevA, recipient.JID, outcome,
			env.now.Add(-72*time.Hour).UnixMilli(), env.now.Add(-72*time.Hour).UnixMilli(),
			env.now.Add(-48*time.Hour).UnixMilli())
		require.NoError(t, err)

		// Purge must not delete the blast outcome record.
		removed, err := env.st.DeleteExpiredIdempotencyKeys(ctx, env.tenantA.ID, env.now)
		require.NoError(t, err)
		require.Zero(t, removed)

		// Recovery tick long after: terminalize from the record,
		// never call the gateway again.
		env.svc.RunBlastTick(ctx, env.now.Add(72*time.Hour))
		require.Zero(t, env.sender.uniqueSends(), "outcome %s: no double-send", outcome)
		recipients, _, err = env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
		require.NoError(t, err)
		if outcome == "sent" {
			require.Equal(t, "sent", recipients[0].Status)
			require.Equal(t, "mid-late-1", recipients[0].MessageID)
		} else {
			require.Equal(t, "failed", recipients[0].Status)
			require.Equal(t, "unknown", recipients[0].SendOutcome)
		}
		// A second recovery tick still sends nothing.
		env.svc.RunBlastTick(ctx, env.now.Add(96*time.Hour))
		require.Zero(t, env.sender.uniqueSends())
	}
}

func TestBlastStopTombstoneBeatsOlderOptIn(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	ctx := context.Background()

	// STOP recorded at env.now; then the opt-out row is lifted
	// directly in the DB (manual bypass). The tombstone remains.
	_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "966500000001", "stop")
	require.NoError(t, err)
	_, err = env.st.ExecForTest(ctx,
		"DELETE FROM blast_opt_outs WHERE tenant_id = ? AND phone = '966500000001'", env.tenantA.ID)
	require.NoError(t, err)

	// Preview with the older (2026-01-01) attestation: excluded.
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000001", "A")))
	require.NoError(t, err)
	require.Zero(t, preview.ValidCount, "latest STOP wins over older opt-in even after manual lift")
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)

	// A strictly newer documented opt-in wins.
	env.now = env.now.Add(2 * time.Hour)
	fresh := env.now.Add(-time.Hour).Format(time.RFC3339)
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(fmt.Sprintf("966500000001,signup-form,%s,A", fresh)))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount, "newer opt-in after STOP is allowed")
}

func TestBlastUnresolvedLIDPausesDevice(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 10, 20, 5)
	ctx := context.Background()
	campaign := env.create(t, "lid-pause", blastCSV(blastRowFor("966500000001", "A")))

	// Unresolved LID STOP attributed to the campaign device.
	require.NoError(t, env.st.RecordBlastOptOutPending(ctx, env.tenantA.ID,
		"lid:555000111", "stop", "fp-lid", inboxDevA, ""))

	// Preview on that device excludes everything with the reason.
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "B")))
	require.NoError(t, err)
	require.Zero(t, preview.ValidCount)
	require.Equal(t, "unresolved_lid_opt_out", preview.Excluded[0].Reason)

	// Engine pauses instead of sending.
	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends())
	got, err := env.st.GetBlastCampaign(ctx, env.tenantA.ID, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)

	// Once the LID is linked to a phone, the device pause lifts
	// (the opt-out becomes recipient-scoped to that phone).
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000009", "555000111"))
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "B"), blastRowFor("966500000009", "Nine")))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount)
	require.Equal(t, "opted_out", preview.Excluded[0].Reason,
		"known LID link blocks only the linked recipient")
}

func TestBlastStopWithdrawsPendingAwayReply(t *testing.T) {
	env := newBlastEnv(t)
	ctx := context.Background()
	away := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, away, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }))
	defer bh.Stop()
	_, err := bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)

	chatJID := "966500000001@s.whatsapp.net"
	pending, err := bh.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: chatJID, SenderJID: chatJID,
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending, "away reply queued before STOP")

	// STOP arrives: the queued reply is withdrawn.
	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st), &fakeBroadcaster{})
	msg := inboundMsg(inboxDevA, chatJID, "stop-away-1", "stop", false)
	msg.SenderJID = chatJID
	require.NoError(t, ingest.Ingest(ctx, service.IngestEvent{
		DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: chatJID, Message: msg,
	}))
	_, err = env.st.GetPendingAwayReply(ctx, pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "pending away reply withdrawn on STOP")
	outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyGone, outcome)
	require.Empty(t, away.sends, "no away reply after STOP")

	// And a fresh schedule attempt for the opted-out chat refuses.
	again, err := bh.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: chatJID, SenderJID: chatJID,
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.Nil(t, again)
}
