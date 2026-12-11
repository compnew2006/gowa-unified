package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Send idempotency + gateway-event dedup (PR6).
//
// Mirrors Lite server/db/idempotency-repo.ts (Task 0.4/R1) and
// server/db/gateway-events-repo.ts (Task 4.12/D14):
//   - one idempotency key per send press, claimed pending BEFORE the
//     gateway call; a retry replays the stored result, never resends.
//   - a gateway event fingerprint is claimed first (INSERT OR IGNORE);
//     a redelivery after a crash is dropped, never handled twice.
// Timestamps here are unix MILLISECONDS (Lite's ms convention in these
// two tables; migration 005).

// IdempotencyPendingStaleAfter is how long a 'pending' claim may sit
// before a crashed process's key may be reclaimed (Lite
// IDEMPOTENCY_PENDING_STALE_MS = 5 minutes).
const IdempotencyPendingStaleAfter = 5 * time.Minute

// IdempotencyResultTTL is how long a completed result is replayable
// (Lite IDEMPOTENCY_RESULT_TTL_MS = 24 hours).
const IdempotencyResultTTL = 24 * time.Hour

// GatewayEventRetention is how long a claimed fingerprint is kept
// (Lite GATEWAY_EVENT_RETENTION_MS = 24 hours).
const GatewayEventRetention = 24 * time.Hour

// ClaimOutcome is what claiming an idempotency key found.
type ClaimOutcome string

const (
	// ClaimClaimed: the key is ours now; proceed with the gateway call.
	ClaimClaimed ClaimOutcome = "claimed"
	// ClaimReplay: a completed result exists; return it, do not resend.
	ClaimReplay ClaimOutcome = "replay"
	// ClaimInProgress: another attempt is in flight; refuse (409).
	ClaimInProgress ClaimOutcome = "in_progress"
	// ClaimConflict: the key belongs to a different send (409).
	ClaimConflict ClaimOutcome = "conflict"
)

// IdempotencyMeta identifies the send a key belongs to. A claim whose
// meta differs from the stored row is a client bug (same key reused
// for another send), not a retry.
type IdempotencyMeta struct {
	UserID       int64
	DeviceID     string
	ChatJID      string
	ConnectionID string
	Kind         string
}

// IdempotencyResult is the stored outcome of a completed send.
type IdempotencyResult struct {
	MessageID string `json:"message_id"`
	Status    string `json:"status"`
}

// ClaimIdempotencyKey claims key for this send, or reports what the
// existing claim says. The claim and its follow-up reads run inside one
// transaction; the store serializes writers (single connection), so two
// concurrent claims cannot both win.
func (s *Store) ClaimIdempotencyKey(ctx context.Context, tenantID, key string, meta IdempotencyMeta) (ClaimOutcome, *IdempotencyResult, error) {
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	var outcome ClaimOutcome
	var result *IdempotencyResult
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// Fast path: insert the fresh pending claim.
		res, err := tx.ExecContext(ctx, `
INSERT INTO sent_message_idempotency
  (tenant_id, idempotency_key, user_id, device_id, chat_jid, connection_id, kind, status, created_at, updated_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?)
ON CONFLICT(tenant_id, idempotency_key) DO NOTHING`,
			tenantID, key, meta.UserID, meta.DeviceID, meta.ChatJID, meta.ConnectionID, meta.Kind,
			nowMs, nowMs, nowMs+IdempotencyResultTTL.Milliseconds())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			outcome = ClaimClaimed
			return nil
		}

		// The key already exists: read the stored claim.
		var stored IdempotencyMeta
		var status, resultJSON string
		var createdAt, expiresAt int64
		var resultNull sql.NullString
		err = tx.QueryRowContext(ctx, `
SELECT user_id, device_id, chat_jid, connection_id, kind, status, result_json, created_at, expires_at
FROM sent_message_idempotency WHERE tenant_id = ? AND idempotency_key = ?`,
			tenantID, key).Scan(
			&stored.UserID, &stored.DeviceID, &stored.ChatJID, &stored.ConnectionID, &stored.Kind,
			&status, &resultNull, &createdAt, &expiresAt)
		if err != nil {
			return err
		}
		if resultNull.Valid {
			resultJSON = resultNull.String
		}

		// Same key, different send: refuse, never replay another send.
		if stored != meta {
			outcome = ClaimConflict
			return nil
		}
		// An expired result is a fresh attempt (the 24h TTL lapsed).
		if expiresAt <= nowMs && status != "pending" {
			if err := s.reclaimIdempotencyTx(ctx, tx, tenantID, key, nowMs); err != nil {
				return err
			}
			outcome = ClaimClaimed
			return nil
		}
		switch status {
		case "pending":
			if createdAt <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
				// Stale pending (crashed process): reclaim for a new attempt.
				if err := s.reclaimIdempotencyTx(ctx, tx, tenantID, key, nowMs); err != nil {
					return err
				}
				outcome = ClaimClaimed
				return nil
			}
			outcome = ClaimInProgress
		case "failed":
			// A gateway-rejected send may re-attempt with the same key.
			if err := s.reclaimIdempotencyTx(ctx, tx, tenantID, key, nowMs); err != nil {
				return err
			}
			outcome = ClaimClaimed
		case "sent", "unknown":
			// Terminal: replay the stored result, never resend. An
			// 'unknown' send may already have gone out.
			result = &IdempotencyResult{Status: status}
			if resultJSON != "" {
				if err := json.Unmarshal([]byte(resultJSON), result); err != nil {
					return err
				}
			}
			outcome = ClaimReplay
		default:
			return errors.New("lite store: unknown idempotency status " + status)
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return outcome, result, nil
}

// reclaimIdempotencyTx resets a claim row to a fresh pending claim.
func (s *Store) reclaimIdempotencyTx(ctx context.Context, tx *sql.Tx, tenantID, key string, nowMs int64) error {
	_, err := tx.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = 'pending', result_json = NULL, created_at = ?, updated_at = ?, expires_at = ?
WHERE tenant_id = ? AND idempotency_key = ?`,
		nowMs, nowMs, nowMs+IdempotencyResultTTL.Milliseconds(), tenantID, key)
	return err
}

// CompleteIdempotencyKey records the outcome of a send. A nil result
// stores just the status (e.g. 'unknown' with no message id). Only a
// pending row is completed, so a reclaimed key cannot be overwritten
// by the attempt that lost it.
func (s *Store) CompleteIdempotencyKey(ctx context.Context, tenantID, key, status string, result *IdempotencyResult) error {
	if result == nil {
		result = &IdempotencyResult{Status: status}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	nowMs := time.Now().UTC().UnixMilli()
	_, err = s.db.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = ?, result_json = ?, updated_at = ?, expires_at = ?
WHERE tenant_id = ? AND idempotency_key = ? AND status = 'pending'`,
		status, string(raw), nowMs, nowMs+IdempotencyResultTTL.Milliseconds(), tenantID, key)
	return err
}

// DeleteExpiredIdempotencyKeys purges completed rows past their TTL.
// Returns the number of rows removed.
func (s *Store) DeleteExpiredIdempotencyKeys(ctx context.Context, tenantID string, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM sent_message_idempotency WHERE tenant_id = ? AND expires_at <= ?`,
		tenantID, now.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ClaimGatewayEvent claims a gateway-event fingerprint (at-most-once
// ingestion, Lite gateway-events-repo.ts). Returns true on first sight,
// false on a redelivery.
func (s *Store) ClaimGatewayEvent(ctx context.Context, tenantID, fingerprint string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO processed_gateway_events (tenant_id, fingerprint, received_at)
VALUES (?, ?, ?)
ON CONFLICT(tenant_id, fingerprint) DO NOTHING`,
		tenantID, fingerprint, time.Now().UTC().UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// PurgeExpiredGatewayEvents deletes fingerprints older than the
// retention window (received_at strictly before the cutoff). Returns
// the number of rows removed.
func (s *Store) PurgeExpiredGatewayEvents(ctx context.Context, tenantID string, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM processed_gateway_events WHERE tenant_id = ? AND received_at < ?`,
		tenantID, before.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
