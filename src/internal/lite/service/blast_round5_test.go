package service_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 5 (Instinct on #265): STOP outbox unreadable/corrupt/
// partial reads fail closed with an explicit error on every
// decision path (missing file stays normal); super-admin
// re-authorization is atomic with the campaign write/return
// (demotion DURING the request writes nothing); first STOP
// instant wins across file + DB; file-only STOP under a linked
// LID blocks watcher/away/remove like a DB STOP. Fake senders
// only; Blast stays gate-locked in production.

func demoteSuperAdmin(t *testing.T, env *blastEnv) {
	t.Helper()
	_, err := env.st.ExecForTest(context.Background(),
		`UPDATE users SET role = 'admin', tenant_id = ? WHERE id = ?`,
		env.tenantA.ID, env.superUser.ID)
	require.NoError(t, err)
}

func outboxPath(env *blastEnv) string {
	return filepath.Join(filepath.Dir(env.st.Path()), "blast-stop-outbox.jsonl")
}

// Unreadable outbox (a directory squats on the path; also chmod
// 000 where the OS enforces it): preview/create/send/away all
// refuse with the explicit unreadable error — never "no records".
// Removing it (missing file) restores normal decisions.
func TestBlastRound5UnreadableOutboxFailClosedEverywhere(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "unreadable-1", blastCSV(blastRowFor("966500000001", "Ali")))
	require.NoError(t, os.Mkdir(outboxPath(env), 0o700))

	_, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "preview fail-closed on unreadable outbox")

	in := service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: blastCSV(blastRowFor("966500000002", "Sara")), IdempotencyKey: "unreadable-2",
	}
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "create fail-closed on unreadable outbox")

	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends(), "engine fail-closed on unreadable outbox")
	got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "running", got.Status, "campaign untouched, decisions paused")
	require.Equal(t, "pending", recipients[0].Status)

	// Away schedule propagates the error and schedules nothing.
	away := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, away, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }))
	defer bh.Stop()
	_, err = bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	chatJID := "966500000001@s.whatsapp.net"
	pending, err := bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: chatJID, SenderJID: chatJID,
		EventTimestampMs: bhMondayMs,
	})
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "away schedule propagates unreadable outbox")
	require.Nil(t, pending)

	// Opt-out removal refuses too.
	err = env.svc.RemoveOptOut(env.ctxA, env.actorA, "966500000001")
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "remove fail-closed on unreadable outbox")

	// Missing file = no records, normal decisions resume.
	require.NoError(t, os.Remove(outboxPath(env)))
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.NoError(t, err, "missing outbox file is normal")
	require.Equal(t, 1, preview.ValidCount)
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends(), "send resumes once the file is gone/readable")
}

// Corrupt newline-terminated line and unquarantined partial tail:
// away/watcher decisions fail closed; preview quarantines the
// partial tail (round 4) but a corrupt complete line keeps
// refusing until an operator removes it.
func TestBlastRound5CorruptAndPartialOutboxFailClosed(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	away := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, away, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }))
	defer bh.Stop()
	_, err := bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	chatJID := "966500000001@s.whatsapp.net"
	schedule := func() (*store.PendingAwayReply, error) {
		return bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
			DeviceID: inboxDevA, ChatJID: chatJID, SenderJID: chatJID,
			EventTimestampMs: bhMondayMs,
		})
	}

	// Partial tail only (crash mid-append, no newline): away must
	// not read it as empty.
	writeStopOutboxRaw(t, env.st, `{"tenant_id":"`+env.tenantA.ID+`","key":"9665`)
	pending, err := schedule()
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "partial tail blocks away decision")
	require.Nil(t, pending)

	// Round 6: preview refuses read-only (no maintenance in an
	// actor request); the engine tick quarantines the partial
	// tail, then preview and away work.
	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable,
		"preview fail-closed until tick quarantines the partial tail")
	env.svc.RunBlastTick(ctx, env.now)
	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.NoError(t, err, "tick replay quarantines partial tail")
	pending, err = schedule()
	require.NoError(t, err)
	require.NotNil(t, pending, "away schedules after quarantine")
	_, _ = env.st.DeletePendingAwayReply(ctx, env.tenantA.ID, pending.ID)

	// Corrupt complete line: every decision refuses.
	writeStopOutboxRaw(t, env.st, "this is not json\n")
	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "corrupt line blocks preview")
	pending, err = schedule()
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable, "corrupt line blocks away")
	require.Nil(t, pending)
	require.Empty(t, away.sends)
}

// Demotion DURING create (after entry authorization, before the
// insert): the write transaction refuses — no campaign, no
// recipients, no opt-in evidence, no audit.
func TestBlastRound5DemotionDuringCreateWritesNothing(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "demote-during-create",
	})
	svc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastCreateBeforeInsertHook(func() { demoteSuperAdmin(t, env) }))
	_, _, err := svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "demotion during create refuses the write")
	total, err := env.st.CountBlastCampaigns(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Zero(t, total, "no campaign written after demotion")
	optIns, total, err := env.st.ListBlastOptIns(ctx, env.tenantA.ID, 10, 0)
	require.NoError(t, err)
	require.Zero(t, total, "no opt-in evidence written after demotion")
	require.Empty(t, optIns)
}

// Demotion DURING the concurrent-create conflict return and
// DURING a normal replay return: both refuse, and the winner
// campaign is the only write that ever happened.
func TestBlastRound5DemotionDuringConflictAndReplayReturn(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "demote-during-conflict",
	})

	var svc *service.BlastService
	innerDone := false
	svc = service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastCreateBeforeInsertHook(func() {
			if innerDone {
				return
			}
			innerDone = true
			_, _, err := svc.CreateCampaign(env.ctxA, env.actorA, in)
			require.NoError(t, err, "concurrent winner creates while authorized")
		}),
		service.WithBlastCreateConflictHook(func() { demoteSuperAdmin(t, env) }))
	_, _, err := svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastForbidden,
		"demotion during conflict return refuses the hand-back")
	total, err := env.st.CountBlastCampaigns(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 1, total, "only the winner campaign exists")

	// Restore the role, then demote DURING a normal replay return.
	_, err = env.st.ExecForTest(ctx,
		`UPDATE users SET role = 'super_admin', tenant_id = NULL WHERE id = ?`, env.superUser.ID)
	require.NoError(t, err)
	replaySvc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastReplayHook(func() { demoteSuperAdmin(t, env) }))
	_, _, err = replaySvc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastForbidden,
		"demotion during replay return refuses the hand-back")
	total, err = env.st.CountBlastCampaigns(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 1, total, "replay wrote nothing")
}

// First STOP instant wins across file + DB: file copy at t1
// (DB down), second copy reaches the DB at t2 with consent
// documented between t1 and t2 — replay must lower every DB
// record to t1 so the consent stands.
func TestBlastRound5FirstStopInstantWinsFileThenDB(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone := "966500000001"
	t1 := env.now.Add(-3 * time.Hour)
	consentAt := env.now.Add(-2 * time.Hour)
	t2 := env.now.Add(-time.Hour)

	// Documented consent between t1 and t2.
	env.create(t, "first-instant-consent", blastCSV(
		fmt.Sprintf("%s,signup-form,%s,Ali", phone, consentAt.Format(time.RFC3339)),
		blastRowFor("966500000002", "Sara")))

	// First copy: file only at t1 (fingerprint fp-first).
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID, phone, inboxDevA, "", t1))
	// stopEntryJSON fingerprints as fp-<key>; align the DB copy.
	// Second copy reaches the DB at t2 (receipt stamp, missing
	// message timestamp) and finalizes before replay runs.
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID,
		phone, "stop", "fp-"+phone, inboxDevA, "", t2))
	_, err := env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	row, err := env.st.GetBlastOptOut(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	require.Equal(t, t2.Unix(), row.CreatedAt.Unix(), "DB copy initially stamps t2")

	// Preview refuses read-only while the file copy is
	// undrained (round 6); the engine tick replays it: first
	// instant t1 must win, so the consent at t1+1h stands and
	// the row is valid.
	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(fmt.Sprintf("%s,signup-form,%s,Ali", phone, consentAt.Format(time.RFC3339))))
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnresolved,
		"preview fail-closed until tick drains the file copy")
	env.svc.RunBlastTick(ctx, env.now)
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(fmt.Sprintf("%s,signup-form,%s,Ali", phone, consentAt.Format(time.RFC3339))))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount,
		"first STOP instant t1 wins; consent between t1 and t2 is not flipped by the t2 receipt stamp")
	row, err = env.st.GetBlastOptOut(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), row.CreatedAt.Unix(), "opt-out row lowered to first instant")
}

// File-only STOP under a LINKED LID blocks the away reply for the
// phone chat (schedule and fire) exactly like a DB STOP.
func TestBlastRound5FileLIDStopBlocksAway(t *testing.T) {
	env := newBlastEnv(t)
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phone, lid))

	away := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, away, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }))
	defer bh.Stop()
	_, err := bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	chatJID := phone + "@s.whatsapp.net"
	schedule := func() (*store.PendingAwayReply, error) {
		return bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
			DeviceID: inboxDevA, ChatJID: chatJID, SenderJID: chatJID,
			EventTimestampMs: bhMondayMs,
		})
	}

	// Queue one reply first, then the file-only LID STOP lands:
	// fire must cancel it.
	pending, err := schedule()
	require.NoError(t, err)
	require.NotNil(t, pending)
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"lid:"+lid, inboxDevA, "", time.UnixMilli(bhMondayMs).Add(-time.Hour)))
	outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyCancelled, outcome,
		"file-only LID STOP cancels the queued away reply for the linked phone")
	require.Empty(t, away.sends)

	// And no fresh schedule for the linked phone chat.
	again, err := schedule()
	require.NoError(t, err)
	require.Nil(t, again, "file-only LID STOP blocks away scheduling for the linked phone")

	// The LID chat form is blocked too.
	lidPending, err := bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: lid + "@lid", SenderJID: lid + "@lid",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.Nil(t, lidPending)
}

// File-only STOP under a LINKED LID landing DURING a gateway call
// cancels the send (watcher identity parity), outcome_unknown,
// never resent.
func TestBlastRound5FileLIDStopCancelsWatcher(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phone, lid))
	campaign := env.create(t, "watcher-lid-1", blastCSV(blastRowFor(phone, "Ali")))

	sender := &blockingBlastSender{entered: make(chan struct{})}
	engine := service.NewBlastService(env.st, env.devices, sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastSendPollInterval(10*time.Millisecond))
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.RunBlastTick(ctx, env.now)
	}()
	<-sender.entered
	// STOP exists only in the file, under the linked LID.
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"lid:"+lid, inboxDevA, "", env.now.Add(-time.Minute)))
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not cancel on file-only linked-LID STOP")
	}
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown")
	engine.RunBlastTick(ctx, env.now.Add(time.Hour))
	_, recipients, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status, "never resent")
}

// Unreadable outbox landing DURING a gateway call cancels the
// send (watcher fail-closed on error, not just on confirmed STOP).
func TestBlastRound5UnreadableOutboxCancelsWatcher(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "watcher-unreadable-1",
		blastCSV(blastRowFor("966500000001", "Ali")))

	sender := &blockingBlastSender{entered: make(chan struct{})}
	engine := service.NewBlastService(env.st, env.devices, sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastSendPollInterval(10*time.Millisecond))
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.RunBlastTick(ctx, env.now)
	}()
	<-sender.entered
	writeStopOutboxRaw(t, env.st, "corrupt line, not json\n")
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not cancel on corrupt STOP outbox")
	}
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown")
}

// Opt-out removal: a file-only STOP under a linked LID gates the
// lift by the same timing rule — consent older than the file
// STOP refuses; consent strictly newer lifts both rows.
func TestBlastRound5RemoveOptOutFileLIDTiming(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phone, lid))
	// DB opt-out row (manual, env.now) + consent before the file STOP.
	_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, phone, "manual")
	require.NoError(t, err)
	// Move the service clock past every attestation instant below
	// (future-dated consent is not evidence).
	base := env.now
	env.now = base.Add(4 * time.Hour)
	consentAt := base.Add(time.Hour)
	env.create(t, "remove-lid-consent", blastCSV(
		fmt.Sprintf("%s,signup-form,%s,Ali", phone, consentAt.Format(time.RFC3339)),
		blastRowFor("966500000002", "Sara")))
	// File STOP under the linked LID AFTER the consent: lift refused
	// (replay lands it, latest stop is the file instant).
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"lid:"+lid, inboxDevA, "", base.Add(2*time.Hour)))
	err = env.svc.RemoveOptOut(env.ctxA, env.actorA, phone)
	require.ErrorIs(t, err, service.ErrBlastOptOutRemovalRefused,
		"consent older than the file LID STOP cannot lift")
	ok, err := env.st.IsBlastOptedOut(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	require.True(t, ok, "opt-out row remains")

	// Engine tick drains the file STOP into the DB (round 6:
	// removal itself performs no maintenance).
	env.svc.RunBlastTick(ctx, env.now)

	// Strictly newer consent lifts (both phone and LID rows).
	env.create(t, "remove-lid-consent-2", blastCSV(
		fmt.Sprintf("%s,signup-form,%s,Ali", phone, base.Add(3*time.Hour).Format(time.RFC3339)),
		blastRowFor("966500000003", "Omar")))
	require.NoError(t, env.svc.RemoveOptOut(env.ctxA, env.actorA, phone))
	ok, err = env.st.IsBlastOptedOut(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = env.st.IsBlastOptedOut(ctx, env.tenantA.ID, "lid:"+lid)
	require.NoError(t, err)
	require.False(t, ok, "LID-keyed row lifted with the phone")
}
