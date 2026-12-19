package service_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 6 (Instinct on #266): STOP outbox reads are never
// size/mtime-cached (unreadable/replaced at same size+mtime is
// detected by watcher and away); authorization refusal is
// zero-write for the whole request (no campaign, no proof, no
// STOP maintenance, no device cache — maintenance is engine
// tick/start only, device cache refreshes after the authorized
// insert); demotion after an authorized commit does not refuse
// the response (linearization at the write transaction); DB
// read failure during a gateway call cancels to
// outcome_unknown with no resend; a real killed process with an
// unknown outcome never resends after reopening from disk.
// Fake senders only; Blast stays gate-locked in production.

// Same size + same mtime, different content: the away check
// must re-open the file and fail closed on the corrupt
// replacement — a (size, mtime) cache would have served the
// previous valid read.
func TestBlastRound6OutboxReplacedSameSizeMtimeAwayDetects(t *testing.T) {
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
	schedule := func() (*store.PendingAwayReply, error) {
		return bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
			DeviceID: inboxDevA, ChatJID: chatJID, SenderJID: chatJID,
			EventTimestampMs: bhMondayMs,
		})
	}

	// Valid file STOP for a DIFFERENT recipient: away reads the
	// file, does not block this chat.
	valid := stopEntryJSON(t, env.tenantA.ID, "966500000009", inboxDevA, "",
		time.UnixMilli(bhMondayMs).Add(-time.Hour))
	path := writeStopOutboxRaw(t, env.st, valid)
	info, err := os.Stat(path)
	require.NoError(t, err)
	pending, err := schedule()
	require.NoError(t, err)
	require.NotNil(t, pending, "valid outbox for another recipient does not block away")
	_, _ = env.st.DeletePendingAwayReply(ctx, env.tenantA.ID, pending.ID)

	// Replace with corrupt content of the SAME size and restore
	// the SAME mtime: only an actual open/read detects this.
	corrupt := strings.Repeat("x", len(valid)-1) + "\n"
	require.Equal(t, len(valid), len(corrupt))
	require.NoError(t, os.WriteFile(path, []byte(corrupt), 0o600))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	pending, err = schedule()
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable,
		"away re-opens the outbox: same size+mtime corrupt replacement fails closed")
	require.Nil(t, pending)
	require.Empty(t, away.sends)

	// chmod-unreadable variant (where the OS enforces it for
	// this user; root bypasses permission bits).
	require.NoError(t, os.WriteFile(path, []byte(valid), 0o600))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	require.NoError(t, os.Chmod(path, 0o000))
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	if f, ferr := os.Open(path); ferr != nil {
		pending, err = schedule()
		require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable,
			"away detects chmod-unreadable outbox at same size+mtime")
		require.Nil(t, pending)
	} else {
		_ = f.Close()
		t.Log("chmod 000 still readable for this user (root); corrupt-replacement variant above covers re-open detection")
	}
}

// Watcher variant: during a gateway call the outbox is replaced
// with corrupt content at the same size+mtime as a valid entry
// the watcher just read — the next poll must cancel the call.
func TestBlastRound6OutboxReplacedSameSizeMtimeWatcherCancels(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "watcher-samesize-1",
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

	// Valid entry for another recipient; let the watcher read it.
	valid := stopEntryJSON(t, env.tenantA.ID, "966500000009", inboxDevA, "",
		env.now.Add(-time.Hour))
	path := writeStopOutboxRaw(t, env.st, valid)
	info, err := os.Stat(path)
	require.NoError(t, err)
	time.Sleep(60 * time.Millisecond) // several watcher polls on the valid file

	// Same size, same mtime, corrupt content.
	corrupt := strings.Repeat("x", len(valid)-1) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(corrupt), 0o600))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not cancel on same-size+mtime corrupt outbox replacement")
	}
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown")
}

// Zero-write authorization refusal, whole request: preview,
// create, replay return, and opt-out removal perform NO STOP
// maintenance and NO device-cache write before their atomic
// authorized write — an undrained file STOP refuses read-only
// with the file byte-identical afterwards, and a demotion
// landing before the atomic write leaves no campaign, no
// proof, no opt-in evidence.
func TestBlastRound6AuthorizationRefusalZeroWriteWholeRequest(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "zero-write-1",
	})
	campaign, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.True(t, created)

	// Undrained file STOP: preview/create/remove refuse
	// read-only; the file is byte-identical (no maintenance
	// drain inside the actor request) and nothing else writes.
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"966500000009", inboxDevA, "", env.now.Add(-time.Hour)))
	before, err := os.ReadFile(outboxPath(env))
	require.NoError(t, err)

	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", csvText)
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnresolved, "preview refuses undrained outbox read-only")
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, service.BlastCampaignInput{
		Name: "Promo2", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "zero-write-2",
	})
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnresolved, "create refuses undrained outbox read-only")
	err = env.svc.RemoveOptOut(env.ctxA, env.actorA, "966500000001")
	require.Error(t, err, "removal refuses while the outbox is undrained")

	after, err := os.ReadFile(outboxPath(env))
	require.NoError(t, err)
	require.Equal(t, before, after, "refused requests performed no STOP maintenance")
	total, err := env.st.CountBlastCampaigns(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 1, total, "no extra campaign written")
	_, err = env.st.GetBlastOptOut(ctx, env.tenantA.ID, "966500000009")
	require.ErrorIs(t, err, store.ErrNotFound, "file STOP not applied by actor requests")

	// Replay return while undrained also refuses read-only
	// before any return path: file untouched.
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnresolved,
		"replay refuses undrained outbox read-only")
	after, err = os.ReadFile(outboxPath(env))
	require.NoError(t, err)
	require.Equal(t, before, after, "replay refusal performed no STOP maintenance")
	_ = campaign

	// Drain via engine tick (maintenance owner), then replay
	// return with demotion during it: refuses, zero writes.
	env.svc.RunBlastTick(ctx, env.now)
	_, err = os.Stat(outboxPath(env))
	require.True(t, os.IsNotExist(err), "engine tick drained the outbox")
	replaySvc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastReplayHook(func() { demoteSuperAdmin(t, env) }))
	_, _, err = replaySvc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "demotion during replay refuses the hand-back")
	total, err = env.st.CountBlastCampaigns(ctx, env.tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 1, total, "replay refusal wrote no campaign")

	// Restore role for the preview-proof demotion below.
	_, err = env.st.ExecForTest(ctx,
		`UPDATE users SET role = 'super_admin', tenant_id = NULL WHERE id = ?`, env.superUser.ID)
	require.NoError(t, err)

	// Demotion before the atomic proof write: preview refuses,
	// no proof is usable afterwards.
	previewSvc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastPreviewBeforeProofHook(func() { demoteSuperAdmin(t, env) }))
	preview, err := previewSvc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", csvText)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "demotion before proof write refuses preview")
	require.Nil(t, preview)
}

// Demotion AFTER an authorized commit (round 6 linearization):
// the response succeeds — the write was authorized inside its
// transaction and is audited; refusing the response would leave
// a write the caller was told never happened. The engine's
// creator check governs sends from then on.
func TestBlastRound6DemotionAfterAuthorizedCommitStillReturns(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "post-commit-demote-1",
	})
	svc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastCreateAfterInsertHook(func() { demoteSuperAdmin(t, env) }))
	campaign, created, err := svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err, "authorized commit returns success despite later demotion")
	require.True(t, created)
	require.NotNil(t, campaign)

	// Engine must not send for the demoted creator.
	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends(), "demoted creator's campaign never sends")

	// Transition linearization: restore, pause with demotion
	// after the transition commit — response succeeds, state moved.
	_, err = env.st.ExecForTest(ctx,
		`UPDATE users SET role = 'super_admin', tenant_id = NULL WHERE id = ?`, env.superUser.ID)
	require.NoError(t, err)
	transSvc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastTransitionAfterWriteHook(func() { demoteSuperAdmin(t, env) }))
	// Campaign was paused by the engine (demoted creator), so
	// cancel is the valid transition here.
	cancelled, err := transSvc.CancelCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err, "authorized transition commit returns success despite later demotion")
	require.Equal(t, "cancelled", cancelled.Status)
}

// DB read failure DURING a fake gateway call: the watcher
// cancels the call, the recipient terminalizes outcome_unknown,
// and no later tick resends.
func TestBlastRound6DBReadFailureDuringGatewayCallCancels(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "watcher-dbfail-1",
		blastCSV(blastRowFor("966500000001", "Ali")))

	sender := &countingBlockingSender{entered: make(chan struct{})}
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

	// Break DB suppression reads mid-call.
	_, err := env.st.ExecForTest(ctx, `ALTER TABLE blast_opt_outs RENAME TO blast_opt_outs_bak`)
	require.NoError(t, err)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not cancel on DB read failure during gateway call")
	}
	_, err = env.st.ExecForTest(ctx, `ALTER TABLE blast_opt_outs_bak RENAME TO blast_opt_outs`)
	require.NoError(t, err)

	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown",
		"cancelled mid-call on DB failure is outcome_unknown, never resent")
	require.Equal(t, 1, sender.calls())
	engine.RunBlastTick(ctx, env.now.Add(time.Hour))
	require.Equal(t, 1, sender.calls(), "no second gateway call after outcome_unknown")
}

type countingBlockingSender struct {
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	n       int
}

func (c *countingBlockingSender) SendBlastText(ctx context.Context, _, _, _, _, _ string) (service.SendResult, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	c.once.Do(func() { close(c.entered) })
	<-ctx.Done()
	return service.SendResult{}, ctx.Err()
}

func (c *countingBlockingSender) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// Real process kill: a child process running the engine is
// SIGKILLed inside the fake gateway call (durable intent
// stamped, outcome unknown). Reopening the store from the same
// disk file and ticking past the sending lease must
// terminalize outcome_unknown with ZERO further gateway calls.
func TestBlastRound6KillProcessUnknownOutcomeNeverResends(t *testing.T) {
	if os.Getenv("BLAST_ROUND6_KILL_CHILD") == "1" {
		runBlastKillChild(t)
		return
	}
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "kill-1", blastCSV(blastRowFor("966500000001", "Ali")))
	dbPath := env.st.Path()
	marker := filepath.Join(filepath.Dir(dbPath), "gateway-entered")

	cmd := exec.Command(os.Args[0], "-test.run", "^TestBlastRound6KillProcessUnknownOutcomeNeverResends$",
		"-test.count=1", "-test.timeout=60s")
	cmd.Env = append(os.Environ(),
		"BLAST_ROUND6_KILL_CHILD=1",
		"BLAST_ROUND6_DB="+dbPath,
		"BLAST_ROUND6_MARKER="+marker,
		"BLAST_ROUND6_NOW="+env.now.Format(time.RFC3339),
		service.BlastFeatureGateEnv+"=open",
	)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	require.NoError(t, cmd.Start())
	// Wait until the child is inside the gateway call.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("child never entered gateway call; output:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// SIGKILL mid-call: no finish, no outcome record.
	require.NoError(t, cmd.Process.Kill())
	_ = cmd.Wait()
	t.Logf("child killed inside gateway call; output:\n%s", out.String())

	// Reopen from disk (fresh store handle on the same file).
	require.NoError(t, env.st.Close())
	st2, err := store.OpenLiteDB(dbPath)
	require.NoError(t, err)
	defer func() { _ = st2.Close() }()
	sender := newFakeBlastSender()
	engine := service.NewBlastService(st2, nil, sender,
		service.WithBlastClock(func() time.Time { return env.now.Add(time.Hour) }),
		service.WithBlastJitter(func() int { return 0 }))
	engine.RunBlastTick(ctx, env.now.Add(time.Hour)) // past the 5m sending lease
	engine.RunBlastTick(ctx, env.now.Add(2*time.Hour))
	require.Zero(t, sender.uniqueSends(), "no gateway call after kill+reopen")
	require.Empty(t, sender.calls, "unknown outcome is never resent")

	got, err := st2.GetBlastCampaign(ctx, env.tenantA.ID, campaign.ID)
	require.NoError(t, err)
	_ = got
	recipients, _, err := st2.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients, 1)
	require.Equal(t, "failed", recipients[0].Status,
		"killed mid-call recipient terminalizes failed/outcome_unknown after reopen")
	require.Contains(t, recipients[0].Error, "outcome_unknown")
}

// runBlastKillChild is the child-process half: open the store,
// tick with a sender that signals entry then blocks forever
// (until SIGKILL).
func runBlastKillChild(t *testing.T) {
	dbPath := os.Getenv("BLAST_ROUND6_DB")
	marker := os.Getenv("BLAST_ROUND6_MARKER")
	now, err := time.Parse(time.RFC3339, os.Getenv("BLAST_ROUND6_NOW"))
	require.NoError(t, err)
	st, err := store.OpenLiteDB(dbPath)
	require.NoError(t, err)
	sender := &markerBlockingSender{marker: marker}
	engine := service.NewBlastService(st, nil, sender,
		service.WithBlastClock(func() time.Time { return now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastSendPollInterval(50*time.Millisecond))
	engine.RunBlastTick(context.Background(), now)
	// If the tick ever returns (it should not — the gateway
	// call blocks), block so the parent kill is still mid-call.
	select {}
}

type markerBlockingSender struct{ marker string }

func (m *markerBlockingSender) SendBlastText(ctx context.Context, _, _, _, _, _ string) (service.SendResult, error) {
	_ = os.WriteFile(m.marker, []byte("entered"), 0o600)
	<-ctx.Done()
	return service.SendResult{}, ctx.Err()
}
