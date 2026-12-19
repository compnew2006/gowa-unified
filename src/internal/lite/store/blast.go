package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Restricted Blast persistence (migration 021). Every row is
// tenant-scoped; cross-tenant reads are ErrNotFound (404, never a
// leak). The engine's safety rests on three atomic primitives here:
// recipient claim (CAS pending→sending), daily-cap reservation
// (one transaction, never refunded), and campaign status CAS.

var (
	// ErrBlastIdempotencyExists marks a campaign insert that lost the
	// (tenant, idempotency_key) unique race; the caller reloads the
	// winning row and compares content hashes.
	ErrBlastIdempotencyExists = errors.New("lite store: blast idempotency key already exists")
	// ErrBlastFenced marks a finish/unclaim/decision attempted by a
	// worker whose lease token no longer owns the recipient (lease
	// expired and/or reclaimed by another worker). The stale worker
	// must not complete, fail, or send.
	ErrBlastFenced = errors.New("lite store: blast recipient claim fenced (stale worker)")
	// ErrBlastOptOutRemovalRefused marks a DELETE opt-out that lacks
	// an opt-in NEWER than the opt-out (409): an old CSV attestation
	// can never silently override a later STOP.
	ErrBlastOptOutRemovalRefused = errors.New("lite store: blast opt-out removal requires a newer opt-in")
)

// BlastCampaign is one blast_campaigns row. Counts is derived from
// blast_recipients at read time (never stored, so it cannot drift);
// TotalCount/ExcludedCount freeze the creation-time CSV outcome.
type BlastCampaign struct {
	ID              string
	TenantID        string
	DeviceID        string // storage id
	ConnectionID    string // '' = embedded
	Name            string
	Template        string
	Status          string // draft|running|paused|cancelled|completed|failed
	IntervalSeconds int
	ScheduledAt     *time.Time
	NextSendAt      *time.Time
	CreatedBy       int64
	IdempotencyKey  string
	ContentHash     string
	TotalCount      int
	ExcludedCount   int
	Counts          map[string]int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// BlastRecipient is one blast_recipients row. Excluded rows with a
// trustworthy phone (opted out / blocked / over campaign cap) are
// stored as skipped_* so the campaign detail shows them; rows with
// no valid phone or no opt-in evidence exist only in the preview
// response and the audit log.
type BlastRecipient struct {
	ID            string
	CampaignID    string
	TenantID      string
	Phone         string // normalized international digits
	JID           string
	VariablesJSON string
	OptInSource   string
	OptInAt       time.Time
	Status        string
	MessageID     string
	Error         string
	Attempts      int
	// Claim fencing (migration 022): worker id + random lease token
	// + epoch of the current claim; empty when unclaimed.
	ClaimWorker string
	ClaimToken  string
	ClaimEpoch  int
	// Durable send intent/outcome on the recipient itself:
	// SendIdempotencyKey is stamped by the atomic send decision
	// before the gateway call; SendOutcome is '' | intent | sent |
	// failed | unknown. It survives idempotency-key purge, so a
	// late recovery can never resend an unconfirmed message.
	SendIdempotencyKey string
	SendOutcome        string
	ClaimedAt          *time.Time
	SentAt             *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// BlastOptIn is one blast_opt_ins row: the recorded consent evidence
// for a phone, upserted from campaign CSVs.
type BlastOptIn struct {
	TenantID   string
	Phone      string
	Source     string
	OptedInAt  time.Time
	RecordedBy int64
	// Device the attestation was uploaded for (migration 022).
	DeviceID     string
	ConnectionID string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// BlastOptOut is one blast_opt_outs row. An opt-out always wins over
// an opt-in at send time; the opt-in row is kept as evidence.
// DeviceID/ConnectionID attribute an inbound STOP to the device it
// arrived on (migration 023): an unresolved 'lid:<digits>' opt-out
// pauses Blast sends from that device until resolved/reviewed.
type BlastOptOut struct {
	TenantID     string
	Phone        string
	Source       string // manual | inbound_keyword
	Keyword      string
	Reason       string
	DeviceID     string
	ConnectionID string
	CreatedAt    time.Time
}

// BlastUsageRow is one blast_daily_usage row (per device per date).
type BlastUsageRow struct {
	DeviceID      string
	UsageDate     string
	ReservedCount int
}

// BlastAuditEntry is one blast_audit row. ActorUserID 0 = system
// (engine transitions, inbound opt-out keyword).
type BlastAuditEntry struct {
	TenantID    string
	ActorUserID int64
	Action      string
	CampaignID  string
	DeviceID    string
	Detail      map[string]any
	CreatedAt   time.Time
}

const blastCampaignColumns = `id, tenant_id, device_id, connection_id, name, template,
  status, interval_seconds, scheduled_at, next_send_at, created_by,
  idempotency_key, content_hash, total_count, excluded_count, created_at, updated_at`

func scanBlastCampaign(row rowScanner) (*BlastCampaign, error) {
	var c BlastCampaign
	var scheduled, nextSend sql.NullInt64
	var created, updated int64
	if err := row.Scan(&c.ID, &c.TenantID, &c.DeviceID, &c.ConnectionID, &c.Name,
		&c.Template, &c.Status, &c.IntervalSeconds, &scheduled, &nextSend,
		&c.CreatedBy, &c.IdempotencyKey, &c.ContentHash, &c.TotalCount,
		&c.ExcludedCount, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	c.ScheduledAt = fromUnixPtr(scheduled)
	c.NextSendAt = fromUnixPtr(nextSend)
	c.CreatedAt = fromUnix(created)
	c.UpdatedAt = fromUnix(updated)
	c.Counts = map[string]int{}
	return &c, nil
}

const blastRecipientColumns = `id, campaign_id, tenant_id, phone, jid, variables_json,
  opt_in_source, opt_in_at, status, message_id, error, attempts,
  claimed_at, sent_at, created_at, updated_at,
  claim_worker, claim_token, claim_epoch, send_idempotency_key, send_outcome`

func scanBlastRecipient(row rowScanner) (*BlastRecipient, error) {
	var r BlastRecipient
	var optInAt, created, updated int64
	var claimed, sent sql.NullInt64
	if err := row.Scan(&r.ID, &r.CampaignID, &r.TenantID, &r.Phone, &r.JID,
		&r.VariablesJSON, &r.OptInSource, &optInAt, &r.Status, &r.MessageID,
		&r.Error, &r.Attempts, &claimed, &sent, &created, &updated,
		&r.ClaimWorker, &r.ClaimToken, &r.ClaimEpoch,
		&r.SendIdempotencyKey, &r.SendOutcome); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.OptInAt = fromUnix(optInAt)
	r.ClaimedAt = fromUnixPtr(claimed)
	r.SentAt = fromUnixPtr(sent)
	r.CreatedAt = fromUnix(created)
	r.UpdatedAt = fromUnix(updated)
	return &r, nil
}

// blastCounts fills Counts for the given campaigns from recipients.
func (s *Store) blastCounts(ctx context.Context, campaigns []*BlastCampaign) error {
	if len(campaigns) == 0 {
		return nil
	}
	byID := make(map[string]*BlastCampaign, len(campaigns))
	placeholders := make([]string, len(campaigns))
	args := make([]any, len(campaigns))
	for i, c := range campaigns {
		byID[c.ID] = c
		placeholders[i] = "?"
		args[i] = c.ID
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT campaign_id, status, COUNT(*) FROM blast_recipients
WHERE campaign_id IN (`+strings.Join(placeholders, ",")+`)
GROUP BY campaign_id, status`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var campaignID, status string
		var n int
		if err := rows.Scan(&campaignID, &status, &n); err != nil {
			return err
		}
		if c := byID[campaignID]; c != nil {
			c.Counts[status] = n
		}
	}
	return rows.Err()
}

func insertBlastAuditTx(ctx context.Context, ex execer, e BlastAuditEntry) error {
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	at := e.CreatedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err = ex.ExecContext(ctx, `
INSERT INTO blast_audit (tenant_id, actor_user_id, action, campaign_id, device_id, detail_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.TenantID, e.ActorUserID, e.Action, e.CampaignID, e.DeviceID, string(raw), unix(at))
	return err
}

// InsertBlastAudit appends one audit row.
func (s *Store) InsertBlastAudit(ctx context.Context, e BlastAuditEntry) error {
	return insertBlastAuditTx(ctx, s.db, e)
}

// CreateBlastCampaign inserts the campaign, its recipients, the
// opt-in evidence upserts, and the creation audit rows in ONE
// transaction: a campaign never exists half-populated. IDs and
// timestamps are generated when empty.
func (s *Store) CreateBlastCampaign(ctx context.Context, c *BlastCampaign,
	recipients []*BlastRecipient, optIns []BlastOptIn, audit []BlastAuditEntry) error {
	now := time.Now().UTC()
	if c.ID == "" {
		c.ID = newID("blast")
	}
	c.CreatedAt, c.UpdatedAt = now, now
	return s.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO blast_campaigns (id, tenant_id, device_id, connection_id, name, template,
  status, interval_seconds, scheduled_at, next_send_at, created_by,
  idempotency_key, content_hash, total_count, excluded_count, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.TenantID, c.DeviceID, c.ConnectionID, c.Name, c.Template,
			c.Status, c.IntervalSeconds, toUnixPtr(c.ScheduledAt), toUnixPtr(c.NextSendAt),
			c.CreatedBy, c.IdempotencyKey, c.ContentHash, c.TotalCount, c.ExcludedCount,
			unix(now), unix(now))
		if err != nil {
			if isUniqueViolation(err) {
				return ErrBlastIdempotencyExists
			}
			return fmt.Errorf("lite store: create blast campaign: %w", err)
		}
		for _, r := range recipients {
			if r.ID == "" {
				r.ID = newID("brc")
			}
			r.CampaignID, r.TenantID = c.ID, c.TenantID
			r.CreatedAt, r.UpdatedAt = now, now
			if _, err := tx.ExecContext(ctx, `
INSERT INTO blast_recipients (id, campaign_id, tenant_id, phone, jid, variables_json,
  opt_in_source, opt_in_at, status, message_id, error, attempts, claimed_at, sent_at,
  created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', 0, NULL, NULL, ?, ?)`,
				r.ID, r.CampaignID, r.TenantID, r.Phone, r.JID, r.VariablesJSON,
				r.OptInSource, unix(r.OptInAt), r.Status, unix(now), unix(now)); err != nil {
				return fmt.Errorf("lite store: create blast recipient: %w", err)
			}
		}
		for _, oi := range optIns {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at, device_id, connection_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, phone) DO UPDATE SET
  source = excluded.source, opted_in_at = excluded.opted_in_at,
  recorded_by = excluded.recorded_by, updated_at = excluded.updated_at,
  device_id = excluded.device_id, connection_id = excluded.connection_id
WHERE excluded.opted_in_at >= blast_opt_ins.opted_in_at`,
				c.TenantID, oi.Phone, oi.Source, unix(oi.OptedInAt), oi.RecordedBy,
				unix(now), unix(now), oi.DeviceID, oi.ConnectionID); err != nil {
				return fmt.Errorf("lite store: upsert blast opt-in: %w", err)
			}
		}
		for _, e := range audit {
			e.TenantID, e.CampaignID, e.DeviceID = c.TenantID, c.ID, c.DeviceID
			if err := insertBlastAuditTx(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetBlastCampaign returns one tenant-scoped campaign with counts.
func (s *Store) GetBlastCampaign(ctx context.Context, tenantID, id string) (*BlastCampaign, error) {
	c, err := scanBlastCampaign(s.db.QueryRowContext(ctx,
		"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
		tenantID, id))
	if err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, []*BlastCampaign{c}); err != nil {
		return nil, err
	}
	return c, nil
}

// GetBlastCampaignByIdempotencyKey returns the campaign a tenant
// already created under key, or ErrNotFound.
func (s *Store) GetBlastCampaignByIdempotencyKey(ctx context.Context, tenantID, key string) (*BlastCampaign, error) {
	c, err := scanBlastCampaign(s.db.QueryRowContext(ctx,
		"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND idempotency_key = ?",
		tenantID, key))
	if err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, []*BlastCampaign{c}); err != nil {
		return nil, err
	}
	return c, nil
}

// ListBlastCampaigns returns a tenant's campaigns, newest first.
func (s *Store) ListBlastCampaigns(ctx context.Context, tenantID string, limit, offset int) ([]*BlastCampaign, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+blastCampaignColumns+` FROM blast_campaigns
WHERE tenant_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		tenantID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*BlastCampaign
	for rows.Next() {
		c, err := scanBlastCampaign(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListBlastRecipients returns one campaign's recipients (tenant
// scoped), oldest first, plus the total for pagination.
func (s *Store) ListBlastRecipients(ctx context.Context, tenantID, campaignID string, limit, offset int) ([]*BlastRecipient, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM blast_recipients WHERE tenant_id = ? AND campaign_id = ?`,
		tenantID, campaignID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+blastRecipientColumns+` FROM blast_recipients
WHERE tenant_id = ? AND campaign_id = ? ORDER BY created_at, id LIMIT ? OFFSET ?`,
		tenantID, campaignID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []*BlastRecipient
	for rows.Next() {
		r, err := scanBlastRecipient(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// TransitionBlastCampaign CAS-moves a campaign from one of `from`
// to `to`, optionally rescheduling next_send_at, and writes the
// audit row in the same transaction. Cancelling also terminalizes
// pending recipients as skipped_cancelled (a recipient already
// claimed 'sending' finishes its single attempt — the send
// idempotency key makes a double send impossible). Returns false
// when the CAS lost (wrong current status or cross-tenant).
func (s *Store) TransitionBlastCampaign(ctx context.Context, tenantID, id string,
	from []string, to string, nextSendAt *time.Time, setNextSend bool,
	audit BlastAuditEntry) (bool, error) {
	now := time.Now().UTC()
	moved := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		placeholders := make([]string, len(from))
		args := []any{to, unix(now)}
		if setNextSend {
			args = append(args, toUnixPtr(nextSendAt))
		}
		args = append(args, tenantID, id)
		for i, f := range from {
			placeholders[i] = "?"
			args = append(args, f)
		}
		setNext := ""
		if setNextSend {
			setNext = ", next_send_at = ?"
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = ?, updated_at = ?`+setNext+`
WHERE tenant_id = ? AND id = ? AND status IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		moved = true
		if to == "cancelled" {
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients SET status = 'skipped_cancelled', updated_at = ?
WHERE campaign_id = ? AND status = 'pending'`, unix(now), id); err != nil {
				return err
			}
		}
		audit.TenantID, audit.CampaignID = tenantID, id
		return insertBlastAuditTx(ctx, tx, audit)
	})
	return moved, err
}

// CountBlastCampaigns returns a tenant's campaign total (list
// pagination total — never a silent truncation).
func (s *Store) CountBlastCampaigns(ctx context.Context, tenantID string) (int, error) {
	var total int
	err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_campaigns WHERE tenant_id = ?", tenantID).Scan(&total)
	return total, err
}

// ListDueBlastCampaigns returns running campaigns whose next send
// is due (engine tick), oldest due first.
func (s *Store) ListDueBlastCampaigns(ctx context.Context, now time.Time, limit int) ([]*BlastCampaign, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+blastCampaignColumns+` FROM blast_campaigns
WHERE status = 'running' AND next_send_at IS NOT NULL AND next_send_at <= ?
ORDER BY next_send_at, id LIMIT ?`, unix(now), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*BlastCampaign
	for rows.Next() {
		c, err := scanBlastCampaign(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ReclaimStaleBlastSending recovers recipients stuck in 'sending'
// since before `before` (worker crash / lease expiry), clearing the
// claim identity so the old worker is fenced out. Recovery is
// outcome-aware (round 2): the send idempotency record is consulted
// FIRST, however old it is (blast keys are never purged while a
// recipient is non-terminal, and ClaimIdempotencyKey never reclaims
// one either) —
//   - recorded 'sent'    → recipient 'sent' with the stored
//     message_id, NO new gateway call (the success Finish that was
//     lost in the crash is reconstructed from the idempotency
//     record, even after the 24h result TTL);
//   - recorded 'unknown' → recipient failed/outcome_unknown, never
//     resent;
//   - recorded 'failed'  → recipient failed (one attempt per
//     recipient, ever);
//   - stale 'pending'    → the claiming process died mid-send; the
//     outcome is unconfirmed, so unknown/terminal, never resent;
//   - no record / fresh pending → back to 'pending' for the engine
//     (the durable key replays through the send path).
func (s *Store) ReclaimStaleBlastSending(ctx context.Context, before time.Time) (int64, error) {
	now := time.Now().UTC()
	var total int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT r.id, r.send_idempotency_key, i.status, i.result_json, i.created_at
FROM blast_recipients r
LEFT JOIN sent_message_idempotency i
  ON i.tenant_id = r.tenant_id AND i.idempotency_key = r.send_idempotency_key
WHERE r.status = 'sending' AND r.claimed_at IS NOT NULL AND r.claimed_at < ?`,
			unix(before))
		if err != nil {
			return err
		}
		type stale struct {
			id, key, idemStatus, resultJSON string
			idemCreatedMs                   int64
		}
		var staleRows []stale
		for rows.Next() {
			var r stale
			var status, result sql.NullString
			var created sql.NullInt64
			if err := rows.Scan(&r.id, &r.key, &status, &result, &created); err != nil {
				_ = rows.Close()
				return err
			}
			r.idemStatus, r.resultJSON, r.idemCreatedMs = status.String, result.String, created.Int64
			staleRows = append(staleRows, r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, r := range staleRows {
			status, outcome, messageID, errText := "pending", "", "", ""
			switch r.idemStatus {
			case "sent":
				status, outcome = "sent", "sent"
				var res IdempotencyResult
				if r.resultJSON != "" && json.Unmarshal([]byte(r.resultJSON), &res) == nil {
					messageID = res.MessageID
				}
			case "unknown":
				status, outcome = "failed", "unknown"
				errText = "outcome_unknown: send outcome unconfirmed, not resent"
			case "failed":
				status, outcome = "failed", "failed"
				errText = "send_failed: recorded gateway failure, not resent"
			case "pending":
				if r.idemCreatedMs <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
					status, outcome = "failed", "unknown"
					errText = "outcome_unknown: send outcome unconfirmed, not resent"
				}
			}
			var sentAt sql.NullInt64
			if status == "sent" {
				sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
			}
			res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = CASE WHEN ? != '' THEN ? ELSE message_id END,
    error = CASE WHEN ? != '' THEN ? ELSE error END, sent_at = ?,
    send_outcome = CASE WHEN ? != '' THEN ? ELSE send_outcome END,
    claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending'`,
				status, messageID, messageID, errText, errText, sentAt,
				outcome, outcome, unix(now), r.id)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	return total, err
}

// ClaimNextBlastRecipient atomically claims the oldest pending
// recipient of a campaign (CAS pending→sending, attempts+1,
// claimed_at lease) and stamps the claim identity: workerID, a
// fresh random lease token, and epoch = attempts. Only the holder
// of that token, inside the lease, may decide/finish the send —
// a stale worker is fenced (ErrBlastFenced). ErrNotFound when
// none is pending.
func (s *Store) ClaimNextBlastRecipient(ctx context.Context, tenantID, campaignID, workerID string, now time.Time) (*BlastRecipient, error) {
	var claimed *BlastRecipient
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		r, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+` FROM blast_recipients
WHERE tenant_id = ? AND campaign_id = ? AND status = 'pending' ORDER BY created_at, id LIMIT 1`, tenantID, campaignID))
		if err != nil {
			return err
		}
		token := newID("blease")
		res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'sending', attempts = attempts + 1, claimed_at = ?, updated_at = ?,
    claim_worker = ?, claim_token = ?, claim_epoch = attempts + 1,
    send_idempotency_key = CASE WHEN send_idempotency_key = ''
      THEN 'blast:' || id ELSE send_idempotency_key END
WHERE id = ? AND status = 'pending'`, unix(now), unix(now), workerID, token, r.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound // lost the claim race; next tick retries
		}
		r.Status = "sending"
		r.Attempts++
		r.ClaimedAt = &now
		r.ClaimWorker, r.ClaimToken, r.ClaimEpoch = workerID, token, r.Attempts
		if r.SendIdempotencyKey == "" {
			r.SendIdempotencyKey = "blast:" + r.ID
		}
		claimed = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// FinishBlastRecipient terminalizes a claimed recipient
// (sent|failed|skipped_*) with a fenced CAS: status 'sending', the
// exact lease token, and claimed_at inside the lease window
// (claimed_at >= now-lease). A worker whose lease expired — even
// if nobody reclaimed yet — is refused with ErrBlastFenced, so it
// can never complete/fail a recipient after its turn ended. The
// durable send_outcome is stamped in the same write. A skipped
// recipient also writes its individual audit row.
func (s *Store) FinishBlastRecipient(ctx context.Context, r *BlastRecipient,
	status, messageID, errText string, now time.Time, lease time.Duration, audit *BlastAuditEntry) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var sentAt sql.NullInt64
		outcome := ""
		switch status {
		case "sent":
			sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
			outcome = "sent"
		case "failed":
			outcome = "failed"
			if strings.HasPrefix(errText, "outcome_unknown") {
				outcome = "unknown"
			}
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = ?, error = ?, sent_at = ?, claimed_at = NULL,
    claim_worker = '', claim_token = '',
    send_outcome = CASE WHEN ? != '' THEN ? ELSE send_outcome END,
    updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ? AND claim_token != ''
  AND claimed_at IS NOT NULL AND claimed_at >= ?`,
			status, messageID, errText, sentAt, outcome, outcome, unix(now),
			r.ID, r.ClaimToken, unix(now.Add(-lease)))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrBlastFenced
		}
		if audit != nil {
			audit.TenantID, audit.CampaignID = r.TenantID, r.CampaignID
			return insertBlastAuditTx(ctx, tx, *audit)
		}
		return nil
	})
}

// UnclaimBlastRecipient returns a claimed recipient to pending
// without a send attempt (daily cap / pacing lost / system pause).
// Fenced by lease token like Finish: a stale worker cannot unclaim
// a recipient another worker now owns. The attempt counter stays
// incremented: it records claims, and the cap reservation — not
// this counter — is the hard bound.
func (s *Store) UnclaimBlastRecipient(ctx context.Context, r *BlastRecipient) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'pending', claimed_at = NULL, claim_worker = '', claim_token = '',
    updated_at = ?
WHERE tenant_id = ? AND id = ? AND status = 'sending' AND claim_token = ? AND claim_token != ''`,
		unix(time.Now().UTC()), r.TenantID, r.ID, r.ClaimToken)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrBlastFenced
	}
	return nil
}

// SetBlastCampaignNextSend advances next_send_at only while the
// campaign is still running (a pause/cancel during the send wins).
func (s *Store) SetBlastCampaignNextSend(ctx context.Context, tenantID, campaignID string, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE blast_campaigns SET next_send_at = ?, updated_at = ?
WHERE tenant_id = ? AND id = ? AND status = 'running'`, unix(next), unix(time.Now().UTC()), tenantID, campaignID)
	return err
}

// CompleteBlastCampaignIfDone moves a running campaign with no
// pending/sending recipients to completed (+audit), atomically.
// Returns whether it completed.
func (s *Store) CompleteBlastCampaignIfDone(ctx context.Context, c *BlastCampaign) (bool, error) {
	now := time.Now().UTC()
	done := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var open int
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM blast_recipients
WHERE campaign_id = ? AND status IN ('pending','sending')`, c.ID).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return nil
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'completed', next_send_at = NULL, updated_at = ?
WHERE id = ? AND status = 'running'`, unix(now), c.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		done = true
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: c.TenantID, ActorUserID: 0, Action: "campaign_completed",
			CampaignID: c.ID, DeviceID: c.DeviceID, CreatedAt: now,
		})
	})
	return done, err
}

// ReserveBlastDailyCap atomically reserves one send against BOTH
// the per-device and per-tenant daily caps for usageDate. The
// reservation is taken BEFORE the send attempt and is never
// refunded — a failed attempt still consumes the cap, so retries
// can never push a device past its ceiling. Returns false when
// either cap is already reached.
func (s *Store) ReserveBlastDailyCap(ctx context.Context, tenantID, deviceID, usageDate string,
	deviceCap, tenantCap int) (bool, error) {
	reserved := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// First write takes the SQLite write lock, serializing
		// concurrent reservations before either reads the totals.
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_daily_usage (tenant_id, device_id, usage_date, reserved_count)
VALUES (?, ?, ?, 0)`, tenantID, deviceID, usageDate); err != nil {
			return err
		}
		var deviceUsed, tenantUsed int
		if err := tx.QueryRowContext(ctx, `
SELECT reserved_count FROM blast_daily_usage
WHERE tenant_id = ? AND device_id = ? AND usage_date = ?`,
			tenantID, deviceID, usageDate).Scan(&deviceUsed); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(SUM(reserved_count), 0) FROM blast_daily_usage
WHERE tenant_id = ? AND usage_date = ?`, tenantID, usageDate).Scan(&tenantUsed); err != nil {
			return err
		}
		if deviceUsed >= deviceCap || tenantUsed >= tenantCap {
			return nil
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_daily_usage SET reserved_count = reserved_count + 1
WHERE tenant_id = ? AND device_id = ? AND usage_date = ? AND reserved_count < ?`,
			tenantID, deviceID, usageDate, deviceCap)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		reserved = n == 1
		return nil
	})
	return reserved, err
}

// BlastUsageForDate returns per-device usage rows and the tenant
// total for one usage date.
func (s *Store) BlastUsageForDate(ctx context.Context, tenantID, usageDate string) ([]BlastUsageRow, int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT device_id, usage_date, reserved_count FROM blast_daily_usage
WHERE tenant_id = ? AND usage_date = ? ORDER BY device_id`, tenantID, usageDate)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastUsageRow
	total := 0
	for rows.Next() {
		var r BlastUsageRow
		if err := rows.Scan(&r.DeviceID, &r.UsageDate, &r.ReservedCount); err != nil {
			return nil, 0, err
		}
		total += r.ReservedCount
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// insertBlastStopHistoryTx appends the STOP tombstone (migration
// 023). It is NEVER deleted by an opt-out removal: the latest STOP
// keeps winning over any opt-in that is not strictly newer. A
// non-empty fingerprint (inbound message identity) deduplicates
// redeliveries so a late redelivery cannot move the STOP time past
// a newer opt-in.
func insertBlastStopHistoryTx(ctx context.Context, ex execer, tenantID, phoneKey,
	source, keyword, deviceID, connectionID, fingerprint string, stoppedAt time.Time) error {
	_, err := ex.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_stop_history
  (tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		tenantID, phoneKey, source, keyword, deviceID, connectionID, fingerprint, unix(stoppedAt))
	return err
}

// lastBlastStopAtTx returns the latest STOP tombstone time for one
// key, or zero when the key never stopped.
func lastBlastStopAtTx(ctx context.Context, ex blastQuerier, tenantID, phoneKey string) (time.Time, error) {
	var stopped sql.NullInt64
	err := ex.QueryRowContext(ctx, `
SELECT MAX(stopped_at) FROM blast_stop_history WHERE tenant_id = ? AND phone_key = ?`,
		tenantID, phoneKey).Scan(&stopped)
	if err != nil {
		return time.Time{}, err
	}
	if !stopped.Valid {
		return time.Time{}, nil
	}
	return fromUnix(stopped.Int64), nil
}

// AddBlastOptOut records an opt-out (+audit +STOP tombstone) unless
// one already exists. Returns whether a new row was created. The
// tombstone is appended even when the opt-out row already exists: a
// fresh manual STOP is a fresh STOP for opt-in comparison.
func (s *Store) AddBlastOptOut(ctx context.Context, o BlastOptOut, actorUserID int64) (bool, error) {
	now := time.Now().UTC()
	if o.CreatedAt.IsZero() {
		o.CreatedAt = now
	}
	created := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := insertBlastStopHistoryTx(ctx, tx, o.TenantID, o.Phone, o.Source,
			o.Keyword, o.DeviceID, o.ConnectionID, "", o.CreatedAt); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_opt_outs
  (tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			o.TenantID, o.Phone, o.Source, o.Keyword, o.Reason, unix(o.CreatedAt),
			o.DeviceID, o.ConnectionID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		created = true
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: o.TenantID, ActorUserID: actorUserID, Action: "opt_out_added",
			Detail:    map[string]any{"phone": o.Phone, "source": o.Source, "keyword": o.Keyword},
			CreatedAt: now,
		})
	})
	return created, err
}

// DeleteBlastOptOut removes a tenant's opt-out (+audit) ONLY when a
// recorded opt-in is strictly NEWER than the opt-out
// (opted_in_at > opt_out.created_at): a STOP can be lifted by fresh
// consent evidence, never by the old CSV row that predates it.
// Absent opt-out = ErrNotFound (cross-tenant indistinguishable);
// present but not liftable = ErrBlastOptOutRemovalRefused (409).
// The audit row records both timestamps and the attestation source
// (an uploader attestation, not independent proof — see service).
func (s *Store) DeleteBlastOptOut(ctx context.Context, tenantID, phone string, actorUserID int64) error {
	now := time.Now().UTC()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var optOutAt int64
		err := tx.QueryRowContext(ctx,
			"SELECT created_at FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?",
			tenantID, phone).Scan(&optOutAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		// The comparison is against the LATEST STOP tombstone, not
		// just this row: a STOP recorded after the row (or a pending
		// one) still wins, and the tombstone itself is never deleted
		// here — removal lifts the row only when fresh consent
		// postdates every STOP.
		lastStop, err := lastBlastStopAtTx(ctx, tx, tenantID, phone)
		if err != nil {
			return err
		}
		if unix(lastStop) > optOutAt {
			optOutAt = unix(lastStop)
		}
		var optedInAt int64
		var source string
		err = tx.QueryRowContext(ctx,
			"SELECT opted_in_at, source FROM blast_opt_ins WHERE tenant_id = ? AND phone = ?",
			tenantID, phone).Scan(&optedInAt, &source)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && optedInAt <= optOutAt) {
			return ErrBlastOptOutRemovalRefused
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?", tenantID, phone); err != nil {
			return err
		}
		// A pending STOP for the same key must not resurrect it.
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key = ?", tenantID, phone); err != nil {
			return err
		}
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: tenantID, ActorUserID: actorUserID, Action: "opt_out_removed",
			Detail: map[string]any{"phone": phone,
				"opt_out_at": unixTime(optOutAt), "opted_in_at": unixTime(optedInAt),
				"opt_in_source": source},
			CreatedAt: now,
		})
	})
}

func unixTime(sec int64) string { return fromUnix(sec).Format(time.RFC3339) }

// IsBlastOptedOut reports whether a phone opted out for a tenant.
func (s *Store) IsBlastOptedOut(ctx context.Context, tenantID, phone string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?",
		tenantID, phone).Scan(&n)
	return n > 0, err
}

// ListBlastOptOuts returns a tenant's opt-outs, newest first.
func (s *Store) ListBlastOptOuts(ctx context.Context, tenantID string, limit, offset int) ([]BlastOptOut, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_outs WHERE tenant_id = ?", tenantID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id FROM blast_opt_outs
WHERE tenant_id = ? ORDER BY created_at DESC, phone LIMIT ? OFFSET ?`, tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastOptOut
	for rows.Next() {
		var o BlastOptOut
		var created int64
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &o.Keyword, &o.Reason, &created, &o.DeviceID, &o.ConnectionID); err != nil {
			return nil, 0, err
		}
		o.CreatedAt = fromUnix(created)
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// ListBlastOptIns returns a tenant's recorded opt-ins, newest
// evidence first (audit surface).
func (s *Store) ListBlastOptIns(ctx context.Context, tenantID string, limit, offset int) ([]BlastOptIn, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_ins WHERE tenant_id = ?", tenantID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at, device_id, connection_id
FROM blast_opt_ins WHERE tenant_id = ?
ORDER BY opted_in_at DESC, phone LIMIT ? OFFSET ?`, tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastOptIn
	for rows.Next() {
		var o BlastOptIn
		var optedIn, created, updated int64
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &optedIn, &o.RecordedBy, &created, &updated, &o.DeviceID, &o.ConnectionID); err != nil {
			return nil, 0, err
		}
		o.OptedInAt, o.CreatedAt, o.UpdatedAt = fromUnix(optedIn), fromUnix(created), fromUnix(updated)
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// BlastOptOutPhones returns the subset of phones opted out for a
// tenant (chunked IN, preview path). A phone also counts as opted
// out when a LID linked to it (blast_lid_links) carries a
// 'lid:<digits>' opt-out — a STOP sent under LID addressing must
// stop phone-addressed Blast too.
func (s *Store) BlastOptOutPhones(ctx context.Context, tenantID string, phones []string) (map[string]bool, error) {
	out := map[string]bool{}
	for start := 0; start < len(phones); start += 400 {
		end := min(start+400, len(phones))
		chunk := phones[start:end]
		placeholders := make([]string, len(chunk))
		args := []any{tenantID}
		for i, ph := range chunk {
			placeholders[i] = "?"
			args = append(args, ph)
		}
		in := "(" + strings.Join(placeholders, ",") + ")"
		rows, err := s.db.QueryContext(ctx, `
SELECT phone FROM blast_opt_outs WHERE tenant_id = ? AND phone IN `+in+`
UNION SELECT phone_key FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key IN `+in,
			append(append([]any{}, args...), args...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ph string
			if err := rows.Scan(&ph); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[ph] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
		// LID-linked opt-outs for the same chunk.
		lidArgs := append([]any{tenantID}, args[1:]...)
		lidArgs = append(lidArgs, tenantID)
		lrows, err := s.db.QueryContext(ctx, `
SELECT l.phone FROM blast_lid_links l
WHERE l.tenant_id = ? AND l.phone IN `+in+`
  AND (EXISTS (SELECT 1 FROM blast_opt_outs o
               WHERE o.tenant_id = l.tenant_id AND o.phone = 'lid:' || l.lid)
    OR EXISTS (SELECT 1 FROM blast_opt_out_pending pp
               WHERE pp.tenant_id = l.tenant_id AND pp.phone_key = 'lid:' || l.lid))`,
			lidArgs[:len(lidArgs)-1]...)
		if err != nil {
			return nil, err
		}
		for lrows.Next() {
			var ph string
			if err := lrows.Scan(&ph); err != nil {
				_ = lrows.Close()
				return nil, err
			}
			out[ph] = true
		}
		if err := lrows.Err(); err != nil {
			_ = lrows.Close()
			return nil, err
		}
		_ = lrows.Close()
	}
	return out, nil
}

// BlastBlockedJIDs returns the subset of chat JIDs blocked on one
// scoped device (chat_device_states, the lifecycle block list).
func (s *Store) BlastBlockedJIDs(ctx context.Context, tenantID, connectionID, deviceID string, jids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for start := 0; start < len(jids); start += 400 {
		end := min(start+400, len(jids))
		chunk := jids[start:end]
		placeholders := make([]string, len(chunk))
		args := []any{tenantID, connectionID, deviceID}
		for i, jid := range chunk {
			placeholders[i] = "?"
			args = append(args, jid)
		}
		rows, err := s.db.QueryContext(ctx, `
SELECT chat_jid FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND is_blocked = 1
  AND chat_jid IN (`+strings.Join(placeholders, ",")+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var jid string
			if err := rows.Scan(&jid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[jid] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// GetBlastOptOut returns one tenant-scoped opt-out row.
func (s *Store) GetBlastOptOut(ctx context.Context, tenantID, phone string) (*BlastOptOut, error) {
	var o BlastOptOut
	var created int64
	err := s.db.QueryRowContext(ctx, `
SELECT tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id FROM blast_opt_outs
WHERE tenant_id = ? AND phone = ?`, tenantID, phone).
		Scan(&o.TenantID, &o.Phone, &o.Source, &o.Keyword, &o.Reason, &created, &o.DeviceID, &o.ConnectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o.CreatedAt = fromUnix(created)
	return &o, nil
}

// blastQuerier is execer + reads, satisfied by *sql.DB and *sql.Tx.
type blastQuerier interface {
	execer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// --- Platform super-admin authority (round 2) ---

// IsSuperAdminUser reports whether userID is, in the DB right now,
// an ACTIVE platform super-admin (role 'super_admin', no tenant).
// This is the ONLY Blast authority: no tenant role — not even the
// tenant system admin — qualifies, and no blast:* permission key
// exists anymore (migration 023). A deleted, deactivated, or demoted
// creator fails this check; a mere logout does not (sessions are
// never consulted for campaign continuation).
func (s *Store) IsSuperAdminUser(ctx context.Context, userID int64) (bool, error) {
	return isSuperAdminUserTx(ctx, s.db, userID)
}

func isSuperAdminUserTx(ctx context.Context, ex blastQuerier, userID int64) (bool, error) {
	if userID == 0 {
		return false, nil
	}
	var n int
	err := ex.QueryRowContext(ctx, `
SELECT COUNT(*) FROM users
WHERE id = ? AND role = 'super_admin' AND tenant_id IS NULL AND is_active = 1`,
		userID).Scan(&n)
	return n > 0, err
}

// blastDeviceOwnedTx reports whether the campaign device still
// belongs to the tenant: an embedded mapping (tenant_devices) or a
// remote connection-device row for exactly this (connection, device).
// A device moved to another tenant or deleted fails closed.
func blastDeviceOwnedTx(ctx context.Context, ex blastQuerier, tenantID, connectionID, deviceID string) (bool, error) {
	var n int
	err := ex.QueryRowContext(ctx, `
SELECT (SELECT COUNT(*) FROM tenant_devices WHERE tenant_id = ? AND device_id = ?)
     + (SELECT COUNT(*) FROM connection_devices
        WHERE tenant_id = ? AND connection_id = ? AND device_id = ?)`,
		tenantID, deviceID, tenantID, connectionID, deviceID).Scan(&n)
	return n > 0, err
}

// BlastDeviceOwnedByTenant is blastDeviceOwnedTx for the service
// layer (idempotent-replay re-authorization).
func (s *Store) BlastDeviceOwnedByTenant(ctx context.Context, tenantID, connectionID, deviceID string) (bool, error) {
	return blastDeviceOwnedTx(ctx, s.db, tenantID, connectionID, deviceID)
}

// blastUnresolvedLIDOptOutTx reports whether an unresolved LID STOP
// blocks Blast sends from this device: an opt-out (or pending STOP)
// keyed 'lid:<digits>' with NO known phone link, attributed to this
// (connection, device) — or to an unknown device (” rows from
// before migration 023, which fail closed for every device). The
// person who said STOP cannot be tied to a phone number, so sending
// from that device could message exactly them; the campaign pauses
// until the link is learned or an operator removes/reviews the
// opt-out. A LID opt-out WITH a known link is recipient-scoped
// instead (blastOptedOutTx) and does not pause the device.
func blastUnresolvedLIDOptOutTx(ctx context.Context, ex blastQuerier, tenantID, connectionID, deviceID string) (bool, error) {
	var n int
	err := ex.QueryRowContext(ctx, `
SELECT
 (SELECT COUNT(*) FROM blast_opt_outs o
  WHERE o.tenant_id = ? AND o.phone LIKE 'lid:%'
    AND (o.device_id = '' OR (o.device_id = ? AND o.connection_id = ?))
    AND NOT EXISTS (SELECT 1 FROM blast_lid_links l
                    WHERE l.tenant_id = o.tenant_id
                      AND 'lid:' || l.lid = o.phone))
+(SELECT COUNT(*) FROM blast_opt_out_pending pp
  WHERE pp.tenant_id = ? AND pp.phone_key LIKE 'lid:%'
    AND (pp.device_id = '' OR (pp.device_id = ? AND pp.connection_id = ?))
    AND NOT EXISTS (SELECT 1 FROM blast_lid_links l
                    WHERE l.tenant_id = pp.tenant_id
                      AND 'lid:' || l.lid = pp.phone_key))`,
		tenantID, deviceID, connectionID, tenantID, deviceID, connectionID).Scan(&n)
	return n > 0, err
}

// BlastUnresolvedLIDOptOut is blastUnresolvedLIDOptOutTx for the
// preview path.
func (s *Store) BlastUnresolvedLIDOptOut(ctx context.Context, tenantID, connectionID, deviceID string) (bool, error) {
	return blastUnresolvedLIDOptOutTx(ctx, s.db, tenantID, connectionID, deviceID)
}

// BlastLastStopTimes returns, per phone, the latest STOP tombstone
// time naming that phone directly or via a linked LID key. Preview
// compares each row's opt_in_at against it: the last STOP wins
// unless the attestation is strictly newer, even when the opt-out
// row itself was lifted.
func (s *Store) BlastLastStopTimes(ctx context.Context, tenantID string, phones []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for start := 0; start < len(phones); start += 400 {
		end := min(start+400, len(phones))
		chunk := phones[start:end]
		placeholders := make([]string, len(chunk))
		args := []any{tenantID}
		for i, ph := range chunk {
			placeholders[i] = "?"
			args = append(args, ph)
		}
		in := "(" + strings.Join(placeholders, ",") + ")"
		rows, err := s.db.QueryContext(ctx, `
SELECT phone_key, MAX(stopped_at) FROM blast_stop_history
WHERE tenant_id = ? AND phone_key IN `+in+` GROUP BY phone_key`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var phone string
			var stopped int64
			if err := rows.Scan(&phone, &stopped); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[phone] = fromUnix(stopped)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
		// Linked-LID tombstones for the same chunk.
		lrows, err := s.db.QueryContext(ctx, `
SELECT l.phone, MAX(h.stopped_at) FROM blast_lid_links l
JOIN blast_stop_history h
  ON h.tenant_id = l.tenant_id AND h.phone_key = 'lid:' || l.lid
WHERE l.tenant_id = ? AND l.phone IN `+in+` GROUP BY l.phone`, args...)
		if err != nil {
			return nil, err
		}
		for lrows.Next() {
			var phone string
			var stopped int64
			if err := lrows.Scan(&phone, &stopped); err != nil {
				_ = lrows.Close()
				return nil, err
			}
			if at := fromUnix(stopped); at.After(out[phone]) {
				out[phone] = at
			}
		}
		if err := lrows.Err(); err != nil {
			_ = lrows.Close()
			return nil, err
		}
		_ = lrows.Close()
	}
	return out, nil
}

// deviceIDFormsTx returns every id form a scoped device is known
// by (storage id plus connection_devices gateway id / JID), so a
// device grant stored under any form matches — the same parity
// assertDeviceGrantAny applies at request time.
func deviceIDFormsTx(ctx context.Context, ex blastQuerier, tenantID, connectionID, deviceID string) ([]string, error) {
	forms := []string{deviceID}
	rows, err := ex.QueryContext(ctx, `
SELECT gateway_device_id, jid FROM connection_devices
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var gw, jid string
		if err := rows.Scan(&gw, &jid); err != nil {
			return nil, err
		}
		for _, f := range []string{gw, jid} {
			if f != "" && f != deviceID {
				forms = append(forms, f)
			}
		}
	}
	return forms, rows.Err()
}

// DeviceIDForms is deviceIDFormsTx for service-layer grant checks
// on an already-stored campaign (connection, device) pair.
func (s *Store) DeviceIDForms(ctx context.Context, tenantID, connectionID, deviceID string) ([]string, error) {
	return deviceIDFormsTx(ctx, s.db, tenantID, connectionID, deviceID)
}

// --- Atomic final send decision ---

// BlastSendDecision is DecideBlastSend's outcome. Exactly one of
// the dispositions has already been applied inside the decision
// transaction, except Outcome == "send", where the caller must
// make the gateway call with IdempotencyKey and then Finish.
type BlastSendDecision struct {
	Outcome string // send|skipped_optout|skipped_blocked|skipped_cancelled|
	// paused_system|cap_reached|pacing_lost|not_due|fenced|unknown_outcome
	Reason         string // pause/skip reason detail
	IdempotencyKey string
}

// BlastSendDecisionParams carries the caller-computed pacing/cap
// inputs. Caps are the EFFECTIVE caps (service clamps plan values
// to the hard ceilings; the store re-clamps defensively via
// HardDeviceCap/HardTenantCap so a stored plan can never widen
// them, even if the service is bypassed).
type BlastSendDecisionParams struct {
	Recipient      *BlastRecipient
	Now            time.Time
	Lease          time.Duration
	UsageDate      string
	DeviceCap      int
	TenantCap      int
	HardDeviceCap  int
	HardTenantCap  int
	NextPacingAt   time.Time // next_send_at if this attempt proceeds
	NextUsageDayAt time.Time // next_send_at if the daily cap is full
	// GateOpen is the LITE_BLAST_FEATURE_GATE activation lock as
	// read by the engine at decision time. False pauses the
	// campaign (blast_gate_locked) even if the stored plan is
	// enabled — the lock outranks plan data.
	GateOpen bool
}

// DecideBlastSend is the single atomic gate between claim and the
// gateway call. In ONE transaction it re-decides, from current DB
// state: claim fencing (token + lease), campaign still running and
// due, tenant not expired, plan still Blast-enabled, creator still
// tenant system admin with a device grant, recipient not opted out
// (phone or linked LID) and not blocked, the per-campaign pacing
// slot (CAS on next_send_at, so two workers can never send inside
// one interval), and the daily-cap reservation (clamped to the
// hard ceilings). Only then does it stamp the durable send intent
// (send_outcome='intent' + send_idempotency_key) and return
// Outcome "send" — the gateway is called strictly after commit.
//
// Non-send dispositions are applied in the same transaction:
// opt-out/blocked/cancelled terminalize the recipient (skipped_*),
// expiry/plan-off/creator-revoked pause the campaign with an
// audited reason and unclaim the recipient, cap defers the
// campaign to the next usage day, pacing-lost/not-due unclaim.
func (s *Store) DecideBlastSend(ctx context.Context, p BlastSendDecisionParams) (*BlastSendDecision, error) {
	r := p.Recipient
	now := p.Now
	decision := &BlastSendDecision{}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// First write takes the SQLite write lock, serializing
		// concurrent decisions before any of them reads state.
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_daily_usage (tenant_id, device_id, usage_date, reserved_count)
SELECT tenant_id, device_id, ?, 0 FROM blast_campaigns WHERE id = ?`,
			p.UsageDate, r.CampaignID); err != nil {
			return err
		}
		campaign, err := scanBlastCampaign(tx.QueryRowContext(ctx,
			"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.CampaignID))
		if err != nil {
			return err
		}
		recipient, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+" FROM blast_recipients WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.ID))
		if err != nil {
			return err
		}
		// Fencing: only the current lease holder, inside its lease.
		if recipient.Status != "sending" || recipient.ClaimToken == "" ||
			recipient.ClaimToken != r.ClaimToken || recipient.ClaimedAt == nil ||
			recipient.ClaimedAt.Before(now.Add(-p.Lease)) {
			decision.Outcome = "fenced"
			return nil
		}
		unclaim := func() error {
			_, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'pending', claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
				unix(now), r.ID, r.ClaimToken)
			return err
		}
		skip := func(status, reason string) error {
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, error = ?, claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
				status, reason, unix(now), r.ID, r.ClaimToken); err != nil {
				return err
			}
			decision.Outcome, decision.Reason = status, reason
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "recipient_skipped",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"phone": recipient.Phone, "reason": reason, "phase": "send"},
			})
		}
		pauseSystem := func(reason string) error {
			if err := unclaim(); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'paused', updated_at = ?
WHERE id = ? AND status = 'running'`, unix(now), campaign.ID); err != nil {
				return err
			}
			decision.Outcome, decision.Reason = "paused_system", reason
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "campaign_paused",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"reason": reason},
			})
		}

		// A recorded outcome is terminal: never resend, however
		// late the recovery. The recipient row's send_outcome is
		// the durable record; when the crash lost the Finish write,
		// the send idempotency record (never purged for blast keys,
		// never reclaimed by ClaimIdempotencyKey) reconstructs it —
		// 'sent' marks the recipient sent with the stored message
		// id and NO new gateway call, even after the 24h TTL.
		if done, err := terminalizeRecordedBlastOutcomeTx(ctx, tx, recipient, now); err != nil {
			return err
		} else if done != "" {
			decision.Outcome, decision.Reason = done, done
			return nil
		}

		// Campaign state, re-decided now (pause/cancel between
		// claim and decision wins).
		switch {
		case campaign.Status == "cancelled":
			return skip("skipped_cancelled", "cancelled")
		case campaign.Status != "running" || campaign.NextSendAt == nil ||
			campaign.NextSendAt.After(now):
			if err := unclaim(); err != nil {
				return err
			}
			decision.Outcome = "not_due"
			return nil
		}

		// Shared pre-send blockers, re-decided from current DB
		// state: activation lock, tenant expiry, plan, creator
		// still platform super-admin, device still the tenant's,
		// no unresolved LID STOP on this device, opt-out/STOP
		// tombstone, blocked. The post-commit recheck
		// (RecheckBlastSend) runs the identical checks immediately
		// before the gateway call.
		blocker, planDeviceCap, planTenantCap, err := blastSendBlockerTx(ctx, tx, campaign, recipient, now, p.GateOpen)
		if err != nil {
			return err
		}
		deviceCap, tenantCap := p.DeviceCap, p.TenantCap
		if p.HardDeviceCap > 0 && deviceCap > p.HardDeviceCap {
			deviceCap = p.HardDeviceCap
		}
		if p.HardTenantCap > 0 && tenantCap > p.HardTenantCap {
			tenantCap = p.HardTenantCap
		}
		// The engine enforces min(plan, hard) itself: a stored
		// plan above the ceilings (or a caller passing wider caps)
		// cannot widen the bound.
		if planDeviceCap > 0 && planDeviceCap < deviceCap {
			deviceCap = planDeviceCap
		}
		if planTenantCap > 0 && planTenantCap < tenantCap {
			tenantCap = planTenantCap
		}
		switch blocker {
		case "":
			// proceed to pacing + cap reservation below
		case "opted_out":
			return skip("skipped_optout", "opted_out")
		case "blocked":
			return skip("skipped_blocked", "blocked")
		default:
			return pauseSystem(blocker)
		}

		// Pacing slot CAS: exactly one worker advances next_send_at
		// from the due value; a second worker inside the same
		// interval loses and unclaims without sending.
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET next_send_at = ?, updated_at = ?
WHERE id = ? AND status = 'running' AND next_send_at = ? AND next_send_at <= ?`,
			unix(p.NextPacingAt), unix(now), campaign.ID,
			unix(*campaign.NextSendAt), unix(now))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			if err := unclaim(); err != nil {
				return err
			}
			decision.Outcome = "pacing_lost"
			return nil
		}

		// Daily-cap reservation (device + tenant), never refunded.
		var deviceUsed, tenantUsed int
		if err := tx.QueryRowContext(ctx, `
SELECT reserved_count FROM blast_daily_usage
WHERE tenant_id = ? AND device_id = ? AND usage_date = ?`,
			r.TenantID, campaign.DeviceID, p.UsageDate).Scan(&deviceUsed); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(SUM(reserved_count), 0) FROM blast_daily_usage
WHERE tenant_id = ? AND usage_date = ?`, r.TenantID, p.UsageDate).Scan(&tenantUsed); err != nil {
			return err
		}
		if deviceUsed >= deviceCap || tenantUsed >= tenantCap {
			if err := unclaim(); err != nil {
				return err
			}
			// Defer to the next usage day (still running; the
			// pacing CAS above already moved next_send_at, this
			// overwrites it with the day boundary).
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET next_send_at = ?, updated_at = ?
WHERE id = ? AND status = 'running'`,
				unix(p.NextUsageDayAt), unix(now), campaign.ID); err != nil {
				return err
			}
			decision.Outcome, decision.Reason = "cap_reached", "daily_cap"
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "campaign_daily_cap_reached",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"usage_date": p.UsageDate},
			})
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE blast_daily_usage SET reserved_count = reserved_count + 1
WHERE tenant_id = ? AND device_id = ? AND usage_date = ? AND reserved_count < ?`,
			r.TenantID, campaign.DeviceID, p.UsageDate, deviceCap); err != nil {
			return err
		}

		// Stamp the durable send intent BEFORE the gateway call.
		key := recipient.SendIdempotencyKey
		if key == "" {
			key = "blast:" + recipient.ID
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET send_idempotency_key = ?, send_outcome = 'intent', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
			key, unix(now), r.ID, r.ClaimToken); err != nil {
			return err
		}
		decision.Outcome = "send"
		decision.IdempotencyKey = key
		return nil
	})
	if err != nil {
		return nil, err
	}
	return decision, nil
}

// blastSendBlockerTx is the shared pre-send blocker check run by
// BOTH the atomic decision (DecideBlastSend, before pacing/cap
// reservation) and the post-commit final recheck (RecheckBlastSend,
// immediately before the gateway call). It re-reads current DB
// state: activation lock, tenant expiry, plan enablement (returning
// the stored plan caps for the caller's clamping), creator still an
// active platform super-admin (logout never blocks; deactivation /
// demotion / deletion does), device still owned by the tenant, no
// unresolved LID STOP on this device, recipient opt-out/STOP
// tombstone, and the lifecycle block list. Returns "" when the send
// may proceed, "opted_out"/"blocked" for a recipient skip, or a
// pause reason otherwise.
func blastSendBlockerTx(ctx context.Context, ex blastQuerier, campaign *BlastCampaign,
	recipient *BlastRecipient, now time.Time, gateOpen bool) (string, int, int, error) {
	if !gateOpen {
		return "blast_gate_locked", 0, 0, nil
	}
	var expiresAt sql.NullInt64
	var planID sql.NullString
	if err := ex.QueryRowContext(ctx,
		"SELECT expires_at, plan_id FROM tenants WHERE id = ?", campaign.TenantID).
		Scan(&expiresAt, &planID); err != nil {
		return "", 0, 0, err
	}
	if expiresAt.Valid && expiresAt.Int64 <= unix(now) {
		return "tenant_expired", 0, 0, nil
	}
	planDevice, planTenant := 0, 0
	planEnabled := false
	if planID.Valid && planID.String != "" {
		var enabled, planCampaign int
		err := ex.QueryRowContext(ctx, `
SELECT blast_enabled, blast_daily_cap_per_device, blast_daily_cap_tenant,
       blast_max_recipients_per_campaign FROM plans WHERE id = ?`, planID.String).
			Scan(&enabled, &planDevice, &planTenant, &planCampaign)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", 0, 0, err
		}
		if err == nil && enabled == 1 && planDevice > 0 && planTenant > 0 && planCampaign > 0 {
			planEnabled = true
		}
	}
	if !planEnabled {
		return "blast_not_enabled", 0, 0, nil
	}
	creator, err := isSuperAdminUserTx(ctx, ex, campaign.CreatedBy)
	if err != nil {
		return "", 0, 0, err
	}
	if !creator {
		return "creator_not_super_admin", 0, 0, nil
	}
	owned, err := blastDeviceOwnedTx(ctx, ex, campaign.TenantID, campaign.ConnectionID, campaign.DeviceID)
	if err != nil {
		return "", 0, 0, err
	}
	if !owned {
		return "device_not_in_tenant", 0, 0, nil
	}
	unresolved, err := blastUnresolvedLIDOptOutTx(ctx, ex, campaign.TenantID, campaign.ConnectionID, campaign.DeviceID)
	if err != nil {
		return "", 0, 0, err
	}
	if unresolved {
		return "unresolved_lid_opt_out", 0, 0, nil
	}
	optedOut, err := blastOptedOutTx(ctx, ex, campaign.TenantID, recipient.Phone, recipient.JID, recipient.OptInAt)
	if err != nil {
		return "", 0, 0, err
	}
	if optedOut {
		return "opted_out", planDevice, planTenant, nil
	}
	var blocked int
	err = ex.QueryRowContext(ctx, `
SELECT is_blocked FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
		campaign.TenantID, campaign.ConnectionID, campaign.DeviceID, recipient.JID).Scan(&blocked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", 0, 0, err
	}
	if blocked == 1 {
		return "blocked", planDevice, planTenant, nil
	}
	return "", planDevice, planTenant, nil
}

// terminalizeRecordedBlastOutcomeTx applies a recorded send outcome
// to a claimed recipient and reports the disposition ("sent" |
// "unknown_outcome" | "failed_outcome"), or "" when no outcome is
// recorded and the send decision may proceed. Sources, in order:
// the recipient row's durable send_outcome, then the send
// idempotency record for the recipient's key (the crash-lost-Finish
// reconstruction; blast keys are never purged and never reclaimed,
// so this holds after the 24h TTL too). A stale idempotency
// 'pending' is an unconfirmed outcome: unknown, never resent.
func terminalizeRecordedBlastOutcomeTx(ctx context.Context, tx *sql.Tx,
	recipient *BlastRecipient, now time.Time) (string, error) {
	status, outcome, messageID, errText := "", "", "", ""
	switch recipient.SendOutcome {
	case "sent":
		status, outcome = "sent", "sent"
	case "unknown":
		status, outcome = "failed", "unknown"
		errText = "outcome_unknown: send outcome unconfirmed, not resent"
	case "failed":
		status, outcome = "failed", "failed"
		errText = "send_failed: recorded gateway failure, not resent"
	}
	if status == "" && recipient.SendIdempotencyKey != "" {
		var idemStatus string
		var result sql.NullString
		var createdMs int64
		err := tx.QueryRowContext(ctx, `
SELECT status, result_json, created_at FROM sent_message_idempotency
WHERE tenant_id = ? AND idempotency_key = ?`,
			recipient.TenantID, recipient.SendIdempotencyKey).Scan(&idemStatus, &result, &createdMs)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if err == nil {
			switch idemStatus {
			case "sent":
				status, outcome = "sent", "sent"
				var res IdempotencyResult
				if result.Valid && result.String != "" &&
					json.Unmarshal([]byte(result.String), &res) == nil {
					messageID = res.MessageID
				}
			case "unknown":
				status, outcome = "failed", "unknown"
				errText = "outcome_unknown: send outcome unconfirmed, not resent"
			case "failed":
				status, outcome = "failed", "failed"
				errText = "send_failed: recorded gateway failure, not resent"
			case "pending":
				if createdMs <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
					status, outcome = "failed", "unknown"
					errText = "outcome_unknown: send outcome unconfirmed, not resent"
				}
			}
		}
	}
	if status == "" {
		return "", nil
	}
	var sentAt sql.NullInt64
	if status == "sent" {
		sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = CASE WHEN ? != '' THEN ? ELSE message_id END,
    error = CASE WHEN ? != '' THEN ? ELSE error END, sent_at = ?,
    send_outcome = ?, claimed_at = NULL, claim_worker = '', claim_token = '',
    updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
		status, messageID, messageID, errText, errText, sentAt, outcome,
		unix(now), recipient.ID, recipient.ClaimToken); err != nil {
		return "", err
	}
	switch outcome {
	case "sent":
		return "sent", nil
	case "unknown":
		return "unknown_outcome", nil
	default:
		return "failed_outcome", nil
	}
}

// BlastRecheckParams carries the post-commit final recheck inputs.
type BlastRecheckParams struct {
	Recipient *BlastRecipient
	Now       time.Time
	Lease     time.Duration
	GateOpen  bool
}

// RecheckBlastSend is the FINAL check immediately before the gateway
// call, closing the post-commit window as far as technically
// possible: DecideBlastSend committed (pacing slot + daily cap
// reserved, durable intent stamped), and anything that changed
// since — STOP/opt-out, creator super-admin revoked, gate locked,
// plan disabled, tenant expired, device moved, unresolved LID STOP,
// blocked, campaign paused/cancelled, lease fencing lost — cancels
// this send. The recipient is terminalized skipped with the reason
// (error + audit, phase=pre_send_recheck); the reserved daily cap
// stays consumed (never refunded, documented) and system reasons
// also pause the campaign. Returns ("", nil) when the gateway call
// may proceed.
//
// HONEST LIMIT: a change landing between this recheck's commit and
// the gateway network call itself cannot be intercepted — that
// residual window (one DB commit → one network dispatch) is
// technically unclosable from this side; it is documented, not
// hidden. Everything before it is re-decided here.
func (s *Store) RecheckBlastSend(ctx context.Context, p BlastRecheckParams) (string, error) {
	r := p.Recipient
	now := p.Now
	reason := ""
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// First write takes the SQLite write lock, serializing the
		// recheck against a concurrent STOP/revocation write.
		if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients SET updated_at = updated_at WHERE id = ?`, r.ID); err != nil {
			return err
		}
		campaign, err := scanBlastCampaign(tx.QueryRowContext(ctx,
			"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.CampaignID))
		if err != nil {
			return err
		}
		recipient, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+" FROM blast_recipients WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.ID))
		if err != nil {
			return err
		}
		skipWith := func(status, why string, pause bool) error {
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, error = ?, claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
				status, "pre_send_recheck:"+why, unix(now), r.ID, r.ClaimToken); err != nil {
				return err
			}
			if pause {
				if _, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'paused', updated_at = ?
WHERE id = ? AND status = 'running'`, unix(now), campaign.ID); err != nil {
					return err
				}
			}
			reason = why
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "recipient_skipped",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"phone": recipient.Phone, "reason": why,
					"phase": "pre_send_recheck", "cap_consumed": true,
					"campaign_paused": pause},
			})
		}
		// Fencing: only the current lease holder may send.
		if recipient.Status != "sending" || recipient.ClaimToken == "" ||
			recipient.ClaimToken != r.ClaimToken || recipient.ClaimedAt == nil ||
			recipient.ClaimedAt.Before(now.Add(-p.Lease)) {
			reason = "fenced"
			return nil
		}
		if campaign.Status != "running" {
			return skipWith("skipped_cancelled", "campaign_"+campaign.Status, false)
		}
		blocker, _, _, err := blastSendBlockerTx(ctx, tx, campaign, recipient, now, p.GateOpen)
		if err != nil {
			return err
		}
		switch blocker {
		case "":
			return nil
		case "opted_out":
			return skipWith("skipped_optout", blocker, false)
		case "blocked":
			return skipWith("skipped_blocked", blocker, false)
		default:
			return skipWith("skipped_cancelled", blocker, true)
		}
	})
	return reason, err
}

// blastOptedOutTx checks every opt-out key that can name this
// recipient: the phone itself, 'lid:<digits>' for any LID linked
// to the phone (blast_lid_links or a cached_messages addressing
// pair), a still-pending STOP for any of those keys (the outbox row
// is authoritative even before finalization), and the STOP
// tombstone history against the recipient's opt-in time (the last
// STOP wins unless the attestation is strictly newer).
func blastOptedOutTx(ctx context.Context, ex blastQuerier, tenantID, phone, jid string, optInAt time.Time) (bool, error) {
	keys := []string{phone}
	rows, err := ex.QueryContext(ctx,
		"SELECT lid FROM blast_lid_links WHERE tenant_id = ? AND phone = ?", tenantID, phone)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var lid string
		if err := rows.Scan(&lid); err != nil {
			_ = rows.Close()
			return false, err
		}
		keys = append(keys, "lid:"+lid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	_ = rows.Close()
	// Cached addressing pairs: a chat/sender pair where one side is
	// this phone JID and the other is a @lid names the same person.
	crows, err := ex.QueryContext(ctx, `
SELECT DISTINCT chat_jid, sender_jid FROM cached_messages
WHERE tenant_id = ? AND (chat_jid = ? OR sender_jid = ?)
  AND (chat_jid LIKE '%@lid' OR sender_jid LIKE '%@lid') LIMIT 20`,
		tenantID, jid, jid)
	if err != nil {
		return false, err
	}
	for crows.Next() {
		var chat, sender string
		if err := crows.Scan(&chat, &sender); err != nil {
			_ = crows.Close()
			return false, err
		}
		for _, side := range []string{chat, sender} {
			if strings.HasSuffix(side, "@lid") {
				keys = append(keys, "lid:"+strings.TrimSuffix(side, "@lid"))
			}
		}
	}
	if err := crows.Err(); err != nil {
		_ = crows.Close()
		return false, err
	}
	_ = crows.Close()
	placeholders := make([]string, len(keys))
	args := []any{tenantID}
	for i, k := range keys {
		placeholders[i] = "?"
		args = append(args, k)
	}
	in := "(" + strings.Join(placeholders, ",") + ")"
	var n int
	if err := ex.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_outs WHERE tenant_id = ? AND phone IN "+in, args...).
		Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	if err := ex.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key IN "+in, args...).
		Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	// STOP tombstone: the latest STOP wins over any opt-in that is
	// not strictly newer, even when the opt-out row was lifted.
	// (optInAt zero = no attestation to compare — the away-reply
	// caller, which checks only the CURRENT opt-out/pending above:
	// a lifted STOP with fresh consent must not block replies to
	// the customer's own messages forever.)
	var lastStop sql.NullInt64
	if err := ex.QueryRowContext(ctx,
		"SELECT MAX(stopped_at) FROM blast_stop_history WHERE tenant_id = ? AND phone_key IN "+in, args...).
		Scan(&lastStop); err != nil {
		return false, err
	}
	return !optInAt.IsZero() && lastStop.Valid && lastStop.Int64 >= unix(optInAt), nil
}

// IsBlastOptedOutForRecipient is blastOptedOutTx for callers
// outside a transaction.
func (s *Store) IsBlastOptedOutForRecipient(ctx context.Context, tenantID, phone, jid string) (bool, error) {
	return blastOptedOutTx(ctx, s.db, tenantID, phone, jid, time.Time{})
}

// --- STOP outbox + LID links ---

// RecordBlastOptOutPending durably records an inbound STOP intent
// BEFORE the message dedup claim (idempotent per tenant+key), with
// the device it arrived on and its STOP tombstone, in one
// transaction. The pending row alone already blocks sends
// (blastOptedOutTx, and an unresolved LID pending pauses the
// device); FinalizeBlastOptOutPending moves it into blast_opt_outs.
// The tombstone is fingerprint-deduplicated: a redelivery of the
// same STOP message never moves the STOP time.
func (s *Store) RecordBlastOptOutPending(ctx context.Context, tenantID, phoneKey, keyword, fingerprint, deviceID, connectionID string) error {
	now := time.Now().UTC()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_opt_out_pending
  (tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
			tenantID, phoneKey, keyword, fingerprint, unix(now), deviceID, connectionID); err != nil {
			return err
		}
		return insertBlastStopHistoryTx(ctx, tx, tenantID, phoneKey, "inbound_keyword",
			keyword, deviceID, connectionID, fingerprint, now)
	})
}

// FinalizeBlastOptOutPending moves one pending STOP into
// blast_opt_outs (+audit, device attribution carried over) and
// drops the pending row, atomically. The tombstone was already
// appended at record time and is re-asserted here (fingerprint
// dedup) for rows recorded before migration 023. Returns false
// when no pending row exists (already finalized).
func (s *Store) FinalizeBlastOptOutPending(ctx context.Context, tenantID, phoneKey string) (bool, error) {
	now := time.Now().UTC()
	done := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var keyword, fingerprint, deviceID, connectionID string
		var created int64
		err := tx.QueryRowContext(ctx, `
SELECT keyword, created_at, fingerprint, device_id, connection_id FROM blast_opt_out_pending
WHERE tenant_id = ? AND phone_key = ?`, tenantID, phoneKey).
			Scan(&keyword, &created, &fingerprint, &deviceID, &connectionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := insertBlastStopHistoryTx(ctx, tx, tenantID, phoneKey, "inbound_keyword",
			keyword, deviceID, connectionID, fingerprint, fromUnix(created)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_opt_outs
  (tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id)
VALUES (?, ?, 'inbound_keyword', ?, '', ?, ?, ?)`,
			tenantID, phoneKey, keyword, created, deviceID, connectionID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key = ?",
			tenantID, phoneKey); err != nil {
			return err
		}
		done = true
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return nil // opt-out already existed; pending dropped
		}
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: tenantID, ActorUserID: 0, Action: "opt_out_added",
			DeviceID:  deviceID,
			Detail:    map[string]any{"phone": phoneKey, "source": "inbound_keyword", "keyword": keyword},
			CreatedAt: now,
		})
	})
	return done, err
}

// ProcessBlastOptOutPending finalizes every pending STOP (engine
// tick retry path). One row's failure does not stop the rest.
func (s *Store) ProcessBlastOptOutPending(ctx context.Context, limit int) (int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone_key FROM blast_opt_out_pending
ORDER BY created_at LIMIT ?`, limit)
	if err != nil {
		return 0, err
	}
	type key struct{ tenant, phone string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.tenant, &k.phone); err != nil {
			_ = rows.Close()
			return 0, err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	done := 0
	var errs []error
	for _, k := range keys {
		ok, err := s.FinalizeBlastOptOutPending(ctx, k.tenant, k.phone)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			done++
		}
	}
	return done, errors.Join(errs...)
}

// LinkBlastLID records a learned phone<->LID pair for a tenant.
func (s *Store) LinkBlastLID(ctx context.Context, tenantID, phone, lid string) error {
	if phone == "" || lid == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_lid_links (tenant_id, phone, lid, created_at)
VALUES (?, ?, ?, ?)`, tenantID, phone, lid, unix(time.Now().UTC()))
	return err
}

// BlastPhoneForLID resolves a LID to a known phone for the tenant,
// or "" when no link is known locally.
func (s *Store) BlastPhoneForLID(ctx context.Context, tenantID, lid string) (string, error) {
	var phone string
	err := s.db.QueryRowContext(ctx, `
SELECT phone FROM blast_lid_links WHERE tenant_id = ? AND lid = ? LIMIT 1`,
		tenantID, lid).Scan(&phone)
	if errors.Is(err, sql.ErrNoRows) {
		// Fall back to cached addressing pairs.
		err = s.db.QueryRowContext(ctx, `
SELECT CASE WHEN chat_jid LIKE '%@s.whatsapp.net' THEN chat_jid ELSE sender_jid END
FROM cached_messages
WHERE tenant_id = ? AND (chat_jid = ? OR sender_jid = ?)
  AND (chat_jid LIKE '%@s.whatsapp.net' OR sender_jid LIKE '%@s.whatsapp.net')
LIMIT 1`, tenantID, lid+"@lid", lid+"@lid").Scan(&phone)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(phone, "@s.whatsapp.net"), nil
	}
	return phone, err
}
