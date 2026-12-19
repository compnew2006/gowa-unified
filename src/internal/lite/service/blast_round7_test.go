package service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 7 (Instinct on #267), part 1: a filesystem open/read
// failure of the STOP outbox DURING a gateway call — distinct
// from corrupt content (round 6) — cancels the call, the
// recipient terminalizes outcome_unknown, and no later tick
// resends. A request already handed to the gateway cannot be
// recalled; cancellation only helps if the sender honors its
// context, which is why the outcome is unknown, never resent.
// Fake sender only; Blast stays gate-locked in production.
func TestBlastRound7OutboxOpenFailureDuringGatewayCallCancels(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "watcher-openfail-1",
		blastCSV(blastRowFor("966500000001", "Ali")))

	var failOpen atomic.Bool
	sender := &countingBlockingSender{entered: make(chan struct{})}
	engine := service.NewBlastService(env.st, env.devices, sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastSendPollInterval(10*time.Millisecond),
		service.WithBlastStopOutboxOpenForTest(func(path string) (*os.File, error) {
			if failOpen.Load() {
				return nil, errors.New("injected outbox open failure")
			}
			return os.Open(path)
		}))
	t.Cleanup(service.RestoreBlastStopOutboxOpenForTest)

	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.RunBlastTick(ctx, env.now)
	}()
	<-sender.entered

	// The outbox file becomes unopenable mid-call (valid file
	// present so stat succeeds and only the open fails).
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"966500000009", inboxDevA, "", env.now.Add(-time.Hour)))
	failOpen.Store(true)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not cancel on outbox open failure during gateway call")
	}
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown",
		"cancelled mid-call on open failure is outcome_unknown, never resent")
	require.Equal(t, 1, sender.calls())

	// No resend on later ticks once the file is readable again
	// (drain the other recipient's STOP first via engine tick).
	failOpen.Store(false)
	engine.RunBlastTick(ctx, env.now.Add(time.Hour))
	engine.RunBlastTick(ctx, env.now.Add(2*time.Hour))
	require.Equal(t, 1, sender.calls(), "no second gateway call after outcome_unknown")
}

// Round 7 (Instinct on #267), blocker 2: the zero-write claim
// for an authorization refusal now covers the REMOTE sender
// path, local key file included. Resolving a remote gateway
// decrypts its stored password; that decrypt used to chmod the
// local settings key file to 0600 — a write inside a request
// that could still be refused at the atomic proof/insert
// transaction. Decrypt is now strictly read-only (key
// generation and startup tightening unchanged), and this test
// proves preview AND create refusals on a remote pair leave
// the key file mode/content, the storage directory, campaigns,
// proofs' usability, and the device cache untouched.
func TestBlastRound7RemoteAuthorizationRefusalZeroWrite(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	storageID := "966500000001@s.whatsapp.net"
	require.NoError(t, env.st.MapDevice(ctx, storageID, env.tenantA.ID, "Remote Line"))
	mock := newMockGowaServer(t)
	conn, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "GW Remote", URL: mock.srv.URL, Username: "gowa-user", Password: "gowa-pass", Enabled: true,
	})
	require.NoError(t, err)

	// Loosen the local key file: any chmod during the refused
	// requests would tighten it back to 0600 and be caught.
	keyPath := env.st.Path() + ".key"
	keyBefore, err := os.ReadFile(keyPath)
	require.NoError(t, err, "encrypted gateway password created a local key file")
	require.NoError(t, os.Chmod(keyPath, 0o644))
	dirBefore, err := os.ReadDir(filepath.Dir(env.st.Path()))
	require.NoError(t, err)
	namesBefore := map[string]bool{}
	for _, e := range dirBefore {
		namesBefore[e.Name()] = true
	}
	cacheBefore, err := env.st.ListAllConnectionDevices(ctx, conn.ID)
	require.NoError(t, err)

	csvText := blastCSV(blastRowFor("966500000009", "Ali"))
	assertZeroWrite := func(stage string) {
		t.Helper()
		info, err := os.Stat(keyPath)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o644), info.Mode().Perm(),
			stage+": refused remote request must not chmod the local key file")
		keyAfter, err := os.ReadFile(keyPath)
		require.NoError(t, err)
		require.Equal(t, keyBefore, keyAfter, stage+": key file content unchanged")
		dirAfter, err := os.ReadDir(filepath.Dir(env.st.Path()))
		require.NoError(t, err)
		for _, e := range dirAfter {
			require.True(t, namesBefore[e.Name()], stage+": no new file %s", e.Name())
		}
		total, err := env.st.CountBlastCampaigns(ctx, env.tenantA.ID)
		require.NoError(t, err)
		require.Zero(t, total, stage+": no campaign written")
		cacheAfter, err := env.st.ListAllConnectionDevices(ctx, conn.ID)
		require.NoError(t, err)
		require.Len(t, cacheAfter, len(cacheBefore), stage+": no device-cache write")
		_, err = os.Stat(outboxPath(env))
		require.True(t, os.IsNotExist(err), stage+": no STOP maintenance file created")
	}

	// Preview on the remote pair, demotion before the atomic
	// proof write: refusal, zero writes (key file included).
	previewSvc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastPreviewBeforeProofHook(func() { demoteSuperAdmin(t, env) }))
	preview, err := previewSvc.Preview(env.ctxA, env.actorA, storageID, conn.ID, "Hi {{name}}", csvText)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "demotion before proof write refuses remote preview")
	require.Nil(t, preview)
	assertZeroWrite("preview")

	// Restore role, take a real preview proof, then create on
	// the remote pair with demotion before the insert.
	_, err = env.st.ExecForTest(ctx,
		`UPDATE users SET role = 'super_admin', tenant_id = NULL WHERE id = ?`, env.superUser.ID)
	require.NoError(t, err)
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: storageID, ConnectionID: conn.ID,
		Template: "Hi {{name}}", CSVText: csvText, IdempotencyKey: "remote-zero-write-1",
	})
	// The successful preview above is an authorized write; the
	// snapshot for the create refusal starts now.
	dirBefore, err = os.ReadDir(filepath.Dir(env.st.Path()))
	require.NoError(t, err)
	namesBefore = map[string]bool{}
	for _, e := range dirBefore {
		namesBefore[e.Name()] = true
	}
	cacheBefore, err = env.st.ListAllConnectionDevices(ctx, conn.ID)
	require.NoError(t, err)
	createSvc := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastCreateBeforeInsertHook(func() { demoteSuperAdmin(t, env) }))
	_, created, err := createSvc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "demotion before insert refuses remote create")
	require.False(t, created)
	assertZeroWrite("create")
}
