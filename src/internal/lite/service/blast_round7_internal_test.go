package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Round 7 (Instinct on #267) white-box tests, part 1: a STOP
// record that is well-formed JSON but whose identity key cannot
// be canonicalized must fail closed on EVERY read/check path —
// never be read past while blocking no recipient. Fake data
// only; Blast stays gate-locked.

func TestBlastRound7NonCanonicalStopIdentityFailClosed(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone := "966500000001"

	bad := []string{
		// Key not canonicalizable at all.
		`{"tenant_id":"` + tenantID + `","key":"not-a-phone!!","keyword":"stop","fingerprint":"fp-bad-1","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		// Local-format key (leading 0, ambiguous country).
		`{"tenant_id":"` + tenantID + `","key":"0500000001","keyword":"stop","fingerprint":"fp-bad-2","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		// Group JID key: no 1:1 identity.
		`{"tenant_id":"` + tenantID + `","key":"120363000000000000@g.us","keyword":"stop","fingerprint":"fp-bad-3","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		// Canonical key but non-canonicalizable phone field.
		`{"tenant_id":"` + tenantID + `","key":"` + phone + `","keyword":"stop","fingerprint":"fp-bad-4","phone":"call-me","stopped_at_unix":1700000000}`,
		// Canonical key contradicted by its phone field.
		`{"tenant_id":"` + tenantID + `","key":"` + phone + `","keyword":"stop","fingerprint":"fp-bad-5","phone":"966500000002","stopped_at_unix":1700000000}`,
		// LID key contradicted by its LID field.
		`{"tenant_id":"` + tenantID + `","key":"lid:123456789","keyword":"stop","fingerprint":"fp-bad-6","lid":"987654321","stopped_at_unix":1700000000}`,
		// Non-numeric LID field.
		`{"tenant_id":"` + tenantID + `","key":"lid:123456789","keyword":"stop","fingerprint":"fp-bad-7","lid":"abc","stopped_at_unix":1700000000}`,
	}
	for _, line := range bad {
		if _, ok := parseBlastStopOutboxLine(line); ok {
			t.Fatalf("non-canonical STOP identity parsed as valid: %s", line)
		}
	}

	// Every decision read path refuses with the explicit
	// unreadable error while such a record sits in the file.
	require.NoError(t, os.WriteFile(path, []byte(bad[0]+"\n"), 0o600))
	_, err := blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "entries read refuses")
	require.ErrorIs(t, checkBlastStopOutboxDrained(st), ErrBlastStopOutboxUnreadable,
		"actor drained check refuses")
	require.ErrorIs(t, blastFileStopTimes(st, tenantID, map[string]time.Time{}),
		ErrBlastStopOutboxUnreadable, "preview/create stop-times merge refuses")
	_, err = blastFileUnresolvedLID(ctx, st, tenantID, "", "1111111111@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "unresolved-LID check refuses")
	_, err = blastFileStopForRecipient(st, tenantID, phone, phone+"@s.whatsapp.net", nil)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "recipient file check refuses")
	_, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "away consistent check refuses")
	_, err = blastWatcherSuppressedConsistent(ctx, st, tenantID, phone,
		phone+"@s.whatsapp.net", "", "1111111111@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "watcher consistent check refuses")

	// Replay keeps it unresolved with the explicit error and
	// does NOT drop or apply it.
	applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.Zero(t, applied)
	require.Positive(t, unresolved, "replay keeps non-canonical record unresolved")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable)
	raw, rerr := os.ReadFile(path)
	require.NoError(t, rerr)
	require.Contains(t, string(raw), "not-a-phone", "record kept for operator review")

	// The store itself refuses to record a non-canonical STOP.
	err = st.RecordBlastOptOutPendingAt(ctx, tenantID, "not-a-phone!!", "stop",
		"fp-bad-store", "1111111111@s.whatsapp.net", "", time.Now().UTC())
	require.Error(t, err, "store refuses non-canonical STOP identity")

	// A canonical record still parses and blocks normally.
	good := `{"tenant_id":"` + tenantID + `","key":"` + phone +
		`","keyword":"stop","fingerprint":"fp-good","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`
	entry, ok := parseBlastStopOutboxLine(good)
	require.True(t, ok, "canonical STOP record parses")
	require.Equal(t, phone, entry.Key)
	require.NoError(t, os.WriteFile(path, []byte(good+"\n"), 0o600))
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "canonical file STOP blocks its recipient")
}

// Open/read failure of the outbox file (round 7): distinct from
// corrupt content — an injected open error and an injected
// mid-read error both surface as ErrBlastStopOutboxUnreadable
// on the decision reads, never as "no records".
func TestBlastRound7OutboxOpenReadFailureFailClosed(t *testing.T) {
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	good := `{"tenant_id":"` + tenantID + `","key":"966500000001","keyword":"stop",` +
		`"fingerprint":"fp-open","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(good), 0o600))

	// Open failure.
	blastStopOutboxOpen = func(string) (*os.File, error) {
		return nil, errors.New("injected open failure")
	}
	t.Cleanup(func() { blastStopOutboxOpen = os.Open })
	_, err := blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "open failure refuses, not empty")
	_, _, err = replayBlastStopOutboxFileStatus(context.Background(), st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "replay open failure unresolved")

	// Mid-read failure: open succeeds on a directory, read fails.
	blastStopOutboxOpen = func(string) (*os.File, error) { return os.Open(dir) }
	_, err = blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "read failure refuses, not empty")

	blastStopOutboxOpen = os.Open
	entries, err := blastStopOutboxEntries(st)
	require.NoError(t, err)
	require.Len(t, entries, 1, "file readable again after seam restore")
}
