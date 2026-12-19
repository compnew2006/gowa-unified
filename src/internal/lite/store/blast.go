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
	ClaimedAt     *time.Time
	SentAt        *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// BlastOptIn is one blast_opt_ins row: the recorded consent evidence
// for a phone, upserted from campaign CSVs.
type BlastOptIn struct {
	TenantID   string
	Phone      string
	Source     string
	OptedInAt  time.Time
	RecordedBy int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// BlastOptOut is one blast_opt_outs row. An opt-out always wins over
// an opt-in at send time; the opt-in row is kept as evidence.
type BlastOptOut struct {
	TenantID  string
	Phone     string
	Source    string // manual | inbound_keyword
	Keyword   string
	Reason    string
	CreatedAt time.Time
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
  claimed_at, sent_at, created_at, updated_at`

func scanBlastRecipient(row rowScanner) (*BlastRecipient, error) {
	var r BlastRecipient
	var optInAt, created, updated int64
	var claimed, sent sql.NullInt64
	if err := row.Scan(&r.ID, &r.CampaignID, &r.TenantID, &r.Phone, &r.JID,
		&r.VariablesJSON, &r.OptInSource, &optInAt, &r.Status, &r.MessageID,
		&r.Error, &r.Attempts, &claimed, &sent, &created, &updated); err != nil {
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
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, phone) DO UPDATE SET
  source = excluded.source, opted_in_at = excluded.opted_in_at,
  recorded_by = excluded.recorded_by, updated_at = excluded.updated_at`,
				c.TenantID, oi.Phone, oi.Source, unix(oi.OptedInAt), oi.RecordedBy,
				unix(now), unix(now)); err != nil {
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

// ReclaimStaleBlastSending returns recipients stuck in 'sending'
// since before `before` (worker crash mid-send) to 'pending'. The
// retry reuses the same send idempotency key (blast:<recipient_id>),
// so a message that actually went out replays instead of doubling.
func (s *Store) ReclaimStaleBlastSending(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE blast_recipients SET status = 'pending', claimed_at = NULL, updated_at = ?
WHERE status = 'sending' AND claimed_at IS NOT NULL AND claimed_at < ?`,
		unix(time.Now().UTC()), unix(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ClaimNextBlastRecipient atomically claims the oldest pending
// recipient of a campaign (CAS pending→sending, attempts+1,
// claimed_at lease). ErrNotFound when none is pending.
func (s *Store) ClaimNextBlastRecipient(ctx context.Context, tenantID, campaignID string, now time.Time) (*BlastRecipient, error) {
	var claimed *BlastRecipient
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		r, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+` FROM blast_recipients
WHERE tenant_id = ? AND campaign_id = ? AND status = 'pending' ORDER BY created_at, id LIMIT 1`, tenantID, campaignID))
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'sending', attempts = attempts + 1, claimed_at = ?, updated_at = ?
WHERE id = ? AND status = 'pending'`, unix(now), unix(now), r.ID)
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
		claimed = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// FinishBlastRecipient terminalizes a claimed recipient
// (sent|failed|skipped_*) with a CAS from 'sending'. A skipped
// recipient also writes its individual audit row.
func (s *Store) FinishBlastRecipient(ctx context.Context, r *BlastRecipient,
	status, messageID, errText string, now time.Time, audit *BlastAuditEntry) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var sentAt sql.NullInt64
		if status == "sent" {
			sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = ?, error = ?, sent_at = ?, claimed_at = NULL, updated_at = ?
WHERE id = ? AND status = 'sending'`,
			status, messageID, errText, sentAt, unix(now), r.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if audit != nil {
			audit.TenantID, audit.CampaignID = r.TenantID, r.CampaignID
			return insertBlastAuditTx(ctx, tx, *audit)
		}
		return nil
	})
}

// UnclaimBlastRecipient returns a claimed recipient to pending
// without a send attempt (daily cap reached). The attempt counter
// stays incremented: it records claims, and the cap reservation —
// not this counter — is the hard bound.
func (s *Store) UnclaimBlastRecipient(ctx context.Context, tenantID, recipientID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE blast_recipients SET status = 'pending', claimed_at = NULL, updated_at = ?
WHERE tenant_id = ? AND id = ? AND status = 'sending'`, unix(time.Now().UTC()), tenantID, recipientID)
	return err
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

// AddBlastOptOut records an opt-out (+audit) unless one already
// exists. Returns whether a new row was created.
func (s *Store) AddBlastOptOut(ctx context.Context, o BlastOptOut, actorUserID int64) (bool, error) {
	now := time.Now().UTC()
	if o.CreatedAt.IsZero() {
		o.CreatedAt = now
	}
	created := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_opt_outs (tenant_id, phone, source, keyword, reason, created_at)
VALUES (?, ?, ?, ?, ?, ?)`,
			o.TenantID, o.Phone, o.Source, o.Keyword, o.Reason, unix(o.CreatedAt))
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

// DeleteBlastOptOut removes a tenant's opt-out (+audit). Returns
// false when absent (cross-tenant indistinguishable).
func (s *Store) DeleteBlastOptOut(ctx context.Context, tenantID, phone string, actorUserID int64) (bool, error) {
	now := time.Now().UTC()
	deleted := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"DELETE FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?", tenantID, phone)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		deleted = true
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: tenantID, ActorUserID: actorUserID, Action: "opt_out_removed",
			Detail: map[string]any{"phone": phone}, CreatedAt: now,
		})
	})
	return deleted, err
}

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
SELECT tenant_id, phone, source, keyword, reason, created_at FROM blast_opt_outs
WHERE tenant_id = ? ORDER BY created_at DESC, phone LIMIT ? OFFSET ?`, tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastOptOut
	for rows.Next() {
		var o BlastOptOut
		var created int64
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &o.Keyword, &o.Reason, &created); err != nil {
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
SELECT tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at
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
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &optedIn, &o.RecordedBy, &created, &updated); err != nil {
			return nil, 0, err
		}
		o.OptedInAt, o.CreatedAt, o.UpdatedAt = fromUnix(optedIn), fromUnix(created), fromUnix(updated)
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// BlastOptOutPhones returns the subset of phones opted out for a
// tenant (chunked IN, preview path).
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
		rows, err := s.db.QueryContext(ctx,
			"SELECT phone FROM blast_opt_outs WHERE tenant_id = ? AND phone IN ("+
				strings.Join(placeholders, ",")+")", args...)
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
SELECT tenant_id, phone, source, keyword, reason, created_at FROM blast_opt_outs
WHERE tenant_id = ? AND phone = ?`, tenantID, phone).
		Scan(&o.TenantID, &o.Phone, &o.Source, &o.Keyword, &o.Reason, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o.CreatedAt = fromUnix(created)
	return &o, nil
}
