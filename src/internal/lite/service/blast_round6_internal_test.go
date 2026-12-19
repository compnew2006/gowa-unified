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

// Round 6 (Instinct on #266) white-box tests: quarantine
// directory-sync failure fails closed; the file -> DB -> file
// consistent read never loses a STOP moving/appending during
// the check; a STOP redelivered under a different addressing
// form (LID vs phone) is the same event and keeps its first
// instant. Fake data only; Blast stays gate-locked.

func round6Store(t *testing.T) (*store.Store, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenLiteDB(filepath.Join(dir, "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "round6"})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Round6 Co", PlanID: plan.ID})
	require.NoError(t, err)
	return st, tenant.ID, dir
}

// Quarantine directory-sync failure: replay must NOT report the
// partial tail quarantined — the line stays in the outbox, the
// status is unresolved with an explicit unreadable error, and
// decisions refuse. Once sync recovers, replay quarantines.
func TestBlastRound6QuarantineDirSyncFailureFailClosed(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	require.NoError(t, os.WriteFile(path,
		[]byte(`{"tenant_id":"`+tenantID+`","key":"9665`), 0o600))

	blastSyncDir = func(string) error { return errors.New("injected dir sync failure") }
	t.Cleanup(func() { blastSyncDir = syncDir })

	applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.Zero(t, applied)
	require.Positive(t, unresolved, "sync failure keeps the partial unresolved")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable,
		"quarantine sync failure propagates as a decision-refusing error")
	raw, rerr := os.ReadFile(path)
	require.NoError(t, rerr)
	require.Contains(t, string(raw), "9665", "partial line kept in outbox, never silently dropped")
	// Decision read also refuses while it sits there.
	_, err = blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable)

	// Append path: a new STOP append must abort (ingestion
	// retries) rather than concatenate onto the partial tail
	// when quarantine sync fails.
	err = appendBlastStopOutbox(st, blastStopOutboxEntry{
		TenantID: tenantID, Key: "966500000001", Keyword: "stop",
		Fingerprint: "fp-sync", DeviceID: "1111111111@s.whatsapp.net",
		StoppedAtUnix: time.Now().UTC().Add(-time.Hour).Unix(),
	})
	require.Error(t, err, "append aborts on quarantine sync failure")
	raw, rerr = os.ReadFile(path)
	require.NoError(t, rerr)
	require.NotContains(t, string(raw), "fp-sync", "entry not appended onto the partial tail")

	// Sync recovers: replay quarantines and drains.
	blastSyncDir = syncDir
	applied, unresolved, err = replayBlastStopOutboxFileStatus(ctx, st)
	require.NoError(t, err)
	require.Zero(t, unresolved)
	_ = applied
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err), "outbox drained after successful quarantine")
	corrupt, rerr := os.ReadFile(path + ".corrupt")
	require.NoError(t, rerr)
	require.Contains(t, string(corrupt), "9665")
}

// Consistent read: a STOP appended to the file DURING the check
// (after the DB read) is caught by the second file read; a STOP
// moving file -> DB during the check is caught by the first
// file read / DB read. Neither interleaving loses the STOP.
func TestBlastRound6ConsistentReadNeverLosesStop(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone := "966500000001"
	jid := phone + "@s.whatsapp.net"
	entry := blastStopOutboxEntry{
		TenantID: tenantID, Key: phone, Keyword: "stop",
		Fingerprint:   "blast-stop::::dev::" + phone + "::msg-consistent-1",
		DeviceID:      "1111111111@s.whatsapp.net",
		StoppedAtUnix: time.Now().UTC().Add(-time.Hour).Unix(),
	}

	// Append during the check (between DB read and second file
	// read): the sandwich must still see it.
	blastConsistentReadHook = func() {
		blastConsistentReadHook = nil
		require.NoError(t, appendBlastStopOutbox(st, entry))
	}
	t.Cleanup(func() { blastConsistentReadHook = nil })
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, jid)
	require.NoError(t, err)
	require.True(t, optedOut, "STOP appended during the check is not lost")

	// Move file -> DB (replay commits DB, removes file entry),
	// then check again: the DB side of the sandwich sees it —
	// there is no interleaving where neither side holds it,
	// because replay removes the file entry only after the DB
	// commit and the check reads file before DB.
	replayBlastStopOutboxFile(ctx, st)
	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, jid)
	require.NoError(t, err)
	require.True(t, optedOut, "STOP moving file -> DB during the check is not lost")
	ok, err := st.IsBlastOptedOut(ctx, tenantID, phone)
	require.NoError(t, err)
	require.True(t, ok, "replay landed the STOP in the DB")
}

// Same STOP event, different addressing form: first copy LID
// chat at t1, documented consent at t1+1h, redelivery as phone
// chat (sender-alt LID) with no message timestamp (receipt
// stamp t2). The redelivery is the SAME event — first instant
// t1 wins and the consent stands. Without identity-stable
// fingerprinting the t2 receipt stamp would flip the consent.
func TestBlastRound6StopRedeliveryDifferentIdentityFormKeepsFirstInstant(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid := "966500000001", "123456789"
	deviceID := "1111111111@s.whatsapp.net"
	t1 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	consentAt := t1.Add(time.Hour)

	// First copy: LID-addressed, original message time t1.
	lidMsg := &store.CachedMessage{
		DeviceID: deviceID, ChatJID: lid + "@lid", ID: "stop-form-1",
		SenderJID: lid + "@lid", Content: "stop",
		TimestampMs: t1.UnixMilli(),
	}
	intent, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+deviceID+"::"+lid+"@lid::stop-form-1", lidMsg, "", deviceID, "", nil)
	require.NoError(t, err)
	require.NotNil(t, intent)
	finalizeBlastStop(ctx, st, tenantID, intent)
	row, err := st.GetBlastOptOut(ctx, tenantID, "lid:"+lid)
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), row.CreatedAt.Unix(), "first copy stamps t1")

	// Documented consent between t1 and the redelivery.
	_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, 0, ?, ?)`,
		tenantID, phone, consentAt.Unix(), consentAt.Unix(), consentAt.Unix())
	require.NoError(t, err)
	// Link learned after the first copy.
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, lid))

	// Redelivery: phone-addressed, sender-alt LID, NO message
	// timestamp (receipt stamp would be now, after consent).
	phoneMsg := &store.CachedMessage{
		DeviceID: deviceID, ChatJID: phone + "@s.whatsapp.net", ID: "stop-form-1",
		SenderJID: phone + "@s.whatsapp.net", Content: "stop",
	}
	intent2, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+deviceID+"::"+phone+"@s.whatsapp.net::stop-form-1",
		phoneMsg, lid+"@lid", deviceID, "", nil)
	require.NoError(t, err)
	require.NotNil(t, intent2)
	require.Equal(t, t1.Unix(), intent2.StoppedAt.Unix(),
		"redelivery under a different identity form keeps the first instant")
	finalizeBlastStop(ctx, st, tenantID, intent2)

	optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, optedOut,
		"consent documented after the first STOP instant stands; the redelivery receipt stamp must not flip it")
}

// File-first variant: first copy LID form lands in the file
// outbox at t1 (DB write injected-failing), redelivery phone
// form reaches the DB at receipt time, then replay — the first
// instant t1 wins across both copies and both identity forms.
func TestBlastRound6StopFileFirstDifferentFormKeepsFirstInstant(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid := "966500000001", "123456789"
	deviceID := "1111111111@s.whatsapp.net"
	t1 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	consentAt := t1.Add(time.Hour)
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, lid))
	_, err := st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, 0, ?, ?)`,
		tenantID, phone, consentAt.Unix(), consentAt.Unix(), consentAt.Unix())
	require.NoError(t, err)

	// First copy: LID form, DB down -> file outbox at t1.
	blastStopRecordHook = func() error { return errors.New("injected DB failure") }
	t.Cleanup(func() { blastStopRecordHook = nil })
	lidMsg := &store.CachedMessage{
		DeviceID: deviceID, ChatJID: lid + "@lid", ID: "stop-form-2",
		SenderJID: lid + "@lid", Content: "stop",
		TimestampMs: t1.UnixMilli(),
	}
	intent, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+deviceID+"::"+lid+"@lid::stop-form-2", lidMsg, "", deviceID, "", nil)
	require.NoError(t, err)
	require.True(t, intent.FileOutboxed)
	blastStopRecordHook = nil

	// Redelivery: phone form, no timestamp, reaches the DB
	// before replay. It must adopt the file copy's t1.
	phoneMsg := &store.CachedMessage{
		DeviceID: deviceID, ChatJID: phone + "@s.whatsapp.net", ID: "stop-form-2",
		SenderJID: phone + "@s.whatsapp.net", Content: "stop",
	}
	intent2, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+deviceID+"::"+phone+"@s.whatsapp.net::stop-form-2",
		phoneMsg, lid+"@lid", deviceID, "", nil)
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), intent2.StoppedAt.Unix(),
		"phone-form copy adopts the file LID copy's first instant")
	finalizeBlastStop(ctx, st, tenantID, intent2)

	// Replay drains the file copy; still t1, consent stands.
	replayBlastStopOutboxFile(ctx, st)
	optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, optedOut, "first instant t1 wins across file+DB and LID+phone forms")
}
