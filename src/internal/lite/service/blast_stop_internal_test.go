package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// STOP durable file outbox (round 3): when every DB write for a
// STOP fails (injected), the STOP lands in the append+fsync file
// outbox in the Lite storage directory and ingestion proceeds;
// replay after recovery registers the opt-out and clears the file.
// A second scenario proves the full-failure path: DB down AND file
// unwritable still fails ingestion for retry/redelivery.
func TestBlastStopDBFailureFileOutboxThenReplay(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenLiteDB(filepath.Join(dir, "gowa-lite.db"))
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
	stopAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	evt := IngestEvent{
		DeviceID: deviceID, Code: "MESSAGE_RECEIVED", ChatJID: chatJID,
		Message: &store.CachedMessage{
			DeviceID: deviceID, ChatJID: chatJID, ID: "stop-retry-1",
			SenderJID: chatJID, Content: "stop",
			TimestampMs: stopAt.UnixMilli(),
		},
	}

	// DB writes fail for the STOP record.
	blastStopRecordHook = func() error { return errors.New("injected DB failure") }
	t.Cleanup(func() { blastStopRecordHook = nil })

	// Ingestion succeeds: the STOP is durable in the file outbox.
	require.NoError(t, ingest.Ingest(ctx, evt))
	outboxPath := filepath.Join(dir, blastStopOutboxFileName)
	raw, err := os.ReadFile(outboxPath)
	require.NoError(t, err, "STOP must be in the durable file outbox")
	require.Contains(t, string(raw), "966500000001")
	ok, err := st.IsBlastOptedOut(ctx, tenant.ID, "966500000001")
	require.NoError(t, err)
	require.False(t, ok, "not yet applied to the DB")

	// DB recovers: replay (engine tick / startup path) registers
	// the opt-out with the ORIGINAL stop time and clears the file.
	blastStopRecordHook = nil
	applied := replayBlastStopOutboxFile(ctx, st)
	require.Equal(t, 1, applied)
	ok, err = st.IsBlastOptedOut(ctx, tenant.ID, "966500000001")
	require.NoError(t, err)
	require.True(t, ok, "STOP registered after replay")
	row, err := st.GetBlastOptOut(ctx, tenant.ID, "966500000001")
	require.NoError(t, err)
	require.Equal(t, stopAt.Unix(), row.CreatedAt.Unix(), "original message time, not replay time")
	_, err = os.Stat(outboxPath)
	require.True(t, os.IsNotExist(err), "drained outbox file removed")

	// Replay again: no-op. Duplicate redelivery: no-op success.
	require.Equal(t, 0, replayBlastStopOutboxFile(ctx, st))
	require.NoError(t, ingest.Ingest(ctx, evt))
}

// Full failure: DB write fails AND the file outbox cannot be
// written (a directory squats on the outbox path) — ingestion must
// error so the caller retries/redelivers, never dedup-swallow.
func TestBlastStopFullFailureStillRetries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenLiteDB(filepath.Join(dir, "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "stop-full-fail"})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Stop Co", PlanID: plan.ID})
	require.NoError(t, err)
	deviceID := "1111111111@s.whatsapp.net"
	require.NoError(t, st.MapDevice(ctx, deviceID, tenant.ID, "Line"))
	require.NoError(t, os.Mkdir(filepath.Join(dir, blastStopOutboxFileName), 0o700))

	ingest := NewEventIngest(st, NewTenantService(st), nil)
	chatJID := "966500000002@s.whatsapp.net"
	evt := IngestEvent{
		DeviceID: deviceID, Code: "MESSAGE_RECEIVED", ChatJID: chatJID,
		Message: &store.CachedMessage{
			DeviceID: deviceID, ChatJID: chatJID, ID: "stop-full-1",
			SenderJID: chatJID, Content: "stop",
		},
	}
	blastStopRecordHook = func() error { return errors.New("injected DB failure") }
	t.Cleanup(func() { blastStopRecordHook = nil })
	err = ingest.Ingest(ctx, evt)
	require.ErrorIs(t, err, errBlastStopRecord)
}

// Append after a crash-truncated partial tail: the new entry must
// not concatenate onto the partial line; replay applies the new
// entry and quarantines the partial.
func TestBlastStopAppendAfterPartialTail(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenLiteDB(filepath.Join(dir, "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "stop-partial"})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Stop Co", PlanID: plan.ID})
	require.NoError(t, err)
	path := filepath.Join(dir, blastStopOutboxFileName)
	require.NoError(t, os.WriteFile(path, []byte(`{"tenant_id":"x","key":"9665`), 0o600))
	require.NoError(t, appendBlastStopOutbox(st, blastStopOutboxEntry{
		TenantID: tenant.ID, Key: "966500000001", Keyword: "stop",
		Fingerprint: "fp-after-partial", DeviceID: "1111111111@s.whatsapp.net",
		StoppedAtUnix: time.Now().UTC().Add(-time.Hour).Unix(),
	}))
	applied, unresolved, rerr := replayBlastStopOutboxFileStatus(ctx, st)
	require.NoError(t, rerr)
	require.Equal(t, 1, applied, "appended entry applies despite the partial tail")
	require.Zero(t, unresolved)
	ok, err := st.IsBlastOptedOut(ctx, tenant.ID, "966500000001")
	require.NoError(t, err)
	require.True(t, ok)
	corrupt, err := os.ReadFile(path + ".corrupt")
	require.NoError(t, err)
	require.Contains(t, string(corrupt), "9665")
}
