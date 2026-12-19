package service

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// STOP outbox guarantee under storage failure (round 2): the first
// pending-write fails (injected), ingestion errors so the caller
// retries/redelivers (embedded worker retry / webhook 503), and
// the retry records the opt-out — message dedup never swallows it
// because nothing was persisted before the STOP record.
func TestBlastStopFirstWriteFailureThenRedelivery(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "stop-retry"})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Stop Co", PlanID: plan.ID})
	require.NoError(t, err)
	deviceID := "1111111111@s.whatsapp.net"
	require.NoError(t, st.MapDevice(ctx, deviceID, tenant.ID, "Line"))

	ingest := NewEventIngest(st, NewTenantService(st), nil)
	chatJID := "966500000001@s.whatsapp.net"
	evt := IngestEvent{
		DeviceID: deviceID, Code: "MESSAGE_RECEIVED", ChatJID: chatJID,
		Message: &store.CachedMessage{
			DeviceID: deviceID, ChatJID: chatJID, ID: "stop-retry-1",
			SenderJID: chatJID, Content: "stop",
		},
	}

	failures := 1
	blastStopRecordHook = func() error {
		if failures > 0 {
			failures--
			return errors.New("injected storage failure")
		}
		return nil
	}
	t.Cleanup(func() { blastStopRecordHook = nil })

	// First delivery: STOP write fails -> ingestion errors, no
	// opt-out yet, and crucially the message was not deduplicated.
	err = ingest.Ingest(ctx, evt)
	require.Error(t, err)
	require.ErrorIs(t, err, errBlastStopRecord)
	ok, err := st.IsBlastOptedOut(ctx, tenant.ID, "966500000001")
	require.NoError(t, err)
	require.False(t, ok)

	// Redelivery of the SAME message succeeds and records it.
	require.NoError(t, ingest.Ingest(ctx, evt))
	ok, err = st.IsBlastOptedOut(ctx, tenant.ID, "966500000001")
	require.NoError(t, err)
	require.True(t, ok, "STOP recorded after retry, dedup did not swallow it")

	// A further duplicate redelivery stays a no-op success.
	require.NoError(t, ingest.Ingest(ctx, evt))
}
