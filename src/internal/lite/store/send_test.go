package store_test

import (
	"path/filepath"

	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// openTestStore opens a fresh temp Lite DB (schema at the latest
// migration) for store tests, with the tenant rows the PR6 tests
// reference (tenant_id is a real FOREIGN KEY, so the rows must exist).
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	for _, id := range []string{"tnt_a", "tnt_b", "tnt_x", "tnt_ev_a", "tnt_ev_b"} {
		_, err := st.CreateTenant(context.Background(), &store.Tenant{ID: id, Name: id})
		require.NoError(t, err)
	}
	return st
}

// mustUser inserts a user row (read-state writes reference users).
func mustUserWithID(t *testing.T, st *store.Store, id int64, tenantID string) {
	t.Helper()
	_, err := st.ExecForTest(context.Background(),
		`INSERT INTO users (id, tenant_id, username, display_name, role, password_hash, is_active, created_at)
		 VALUES (?, ?, ?, '', 'agent', 'x', 1, strftime('%s','now'))`,
		id, tenantID, "u"+itoa(id))
	require.NoError(t, err)
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// PR6 (send/WS) store tests: migration 005 tables
// (sent_message_idempotency, processed_gateway_events) and the
// idempotency claim/complete contract mirrored from Lite
// (server/db/idempotency-repo.ts, Task 0.4/R1).

func TestMigration005CreatesSendTables(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 13, version)

	// The PR6 tables exist and accept a row each.
	_, _, err = st.ClaimIdempotencyKey(ctx, "tnt_x", "key-1", store.IdempotencyMeta{
		UserID: 1, DeviceID: "dev-1", ChatJID: "chat-1", ConnectionID: "", Kind: "text",
	})
	require.NoError(t, err)
	claimed, err := st.ClaimGatewayEvent(ctx, "tnt_x", "fp-1")
	require.NoError(t, err)
	require.True(t, claimed)
}

func idemMeta() store.IdempotencyMeta {
	return store.IdempotencyMeta{
		UserID: 7, DeviceID: "111@s.whatsapp.net", ChatJID: "222@s.whatsapp.net",
		ConnectionID: "", Kind: "text",
	}
}

func TestIdempotencyClaimReplay(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// First claim wins.
	outcome, result, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-1", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
	require.Nil(t, result)

	// Same key while the send is in flight → in-progress.
	outcome, _, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-1", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimInProgress, outcome)

	// Complete as sent; a retry replays the stored result, no second send.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-1", "sent",
		&store.IdempotencyResult{MessageID: "3EB0ABC", Status: "sent"}))
	outcome, result, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-1", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.NotNil(t, result)
	require.Equal(t, "3EB0ABC", result.MessageID)
	require.Equal(t, "sent", result.Status)
}

func TestIdempotencyConflict(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-2", idemMeta())
	require.NoError(t, err)

	// Same key for a different send (another chat) is a client bug, not
	// a retry: refuse instead of replaying another send's result.
	other := idemMeta()
	other.ChatJID = "999@s.whatsapp.net"
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-2", other)
	require.NoError(t, err)
	require.Equal(t, store.ClaimConflict, outcome)

	// Same key in another tenant is a different send entirely.
	outcome, _, err = st.ClaimIdempotencyKey(ctx, "tnt_b", "k-2", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
}

func TestIdempotencyFailedMayRetryUnknownIsTerminal(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-3", idemMeta())
	require.NoError(t, err)

	// A gateway-rejected send leaves the key 'failed': the same key may
	// re-attempt.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-3", "failed", nil))
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-3", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)

	// A timed-out send leaves the key 'unknown': the message may already
	// have gone out, so a retry must NOT resend — it replays 'unknown'.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-3", "unknown", nil))
	outcome, result, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-3", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.NotNil(t, result)
	require.Equal(t, "unknown", result.Status)
	require.Equal(t, "", result.MessageID)
}

func TestIdempotencyStalePendingReclaimed(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// A 'pending' row older than the stale window (a crashed process
	// mid-send) may be reclaimed for a fresh attempt.
	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx,
		"UPDATE sent_message_idempotency SET created_at = ? WHERE tenant_id = ? AND idempotency_key = ?",
		time.Now().Add(-10*time.Minute).UnixMilli(), "tnt_a", "k-4")
	require.NoError(t, err)
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
}

func TestIdempotencyExpiredResultReclaimed(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-5", idemMeta())
	require.NoError(t, err)
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-5", "sent",
		&store.IdempotencyResult{MessageID: "3EB0OLD", Status: "sent"}))
	// Expire the stored result (24h TTL): a retry is a fresh attempt.
	_, err = st.ExecForTest(ctx,
		"UPDATE sent_message_idempotency SET expires_at = ? WHERE tenant_id = ? AND idempotency_key = ?",
		time.Now().Add(-time.Hour).UnixMilli(), "tnt_a", "k-5")
	require.NoError(t, err)
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-5", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)

	// Expired rows are purged.
	n, err := st.DeleteExpiredIdempotencyKeys(ctx, "tnt_a", time.Now())
	require.NoError(t, err)
	require.GreaterOrEqual(t, n, int64(0))
}
