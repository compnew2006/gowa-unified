package service_test

import (
	"context"
	"errors"
	"os"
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
