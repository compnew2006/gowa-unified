package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Ingest drop records (L-05): a bounded-queue drop (or an enqueue
// after Stop) leaves a durable row here instead of only a log line,
// so lost inbound events stay countable and attributable after a
// restart. Rows are tenant-scoped when the device resolves to a
// tenant; an unknown device records tenant_id NULL (platform scope),
// which no tenant-scoped read below ever returns — it cannot leak
// into another tenant.

// IngestDrop is one row of ingest_dropped_events.
type IngestDrop struct {
	ID           int64
	TenantID     string // "" when the device was unknown (NULL in DB)
	ConnectionID string
	DeviceID     string
	Code         string
	ChatJID      string
	MessageID    string
	Reason       string // "queue_full" or "stopped"
	DroppedAtMs  int64
}

// RecordIngestDrops inserts one batch of drop records in a single
// transaction. An empty TenantID stores NULL (unknown device).
func (s *Store) RecordIngestDrops(ctx context.Context, drops []IngestDrop) error {
	if len(drops) == 0 {
		return nil
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO ingest_dropped_events
  (tenant_id, connection_id, device_id, code, chat_jid, message_id, reason, dropped_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("lite store: prepare ingest drop insert: %w", err)
		}
		defer func() { _ = stmt.Close() }()
		for _, d := range drops {
			var tenantID any
			if d.TenantID != "" {
				tenantID = d.TenantID
			}
			if _, err := stmt.ExecContext(ctx, tenantID, d.ConnectionID, d.DeviceID,
				d.Code, d.ChatJID, d.MessageID, d.Reason, d.DroppedAtMs); err != nil {
				return fmt.Errorf("lite store: record ingest drop: %w", err)
			}
		}
		return nil
	})
}

// ListIngestDrops returns one tenant's drop records, newest first.
// Strictly tenant-scoped: another tenant's rows and NULL-tenant
// (unknown-device) rows are never returned.
func (s *Store) ListIngestDrops(ctx context.Context, tenantID string, limit int) ([]IngestDrop, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, tenant_id, connection_id, device_id, code, chat_jid, message_id, reason, dropped_at_ms
FROM ingest_dropped_events
WHERE tenant_id = ?
ORDER BY id DESC
LIMIT ?`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("lite store: list ingest drops: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []IngestDrop
	for rows.Next() {
		var d IngestDrop
		if err := rows.Scan(&d.ID, &d.TenantID, &d.ConnectionID, &d.DeviceID,
			&d.Code, &d.ChatJID, &d.MessageID, &d.Reason, &d.DroppedAtMs); err != nil {
			return nil, fmt.Errorf("lite store: scan ingest drop: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lite store: list ingest drops: %w", err)
	}
	return out, nil
}

// CountIngestDrops returns one tenant's durable drop count.
func (s *Store) CountIngestDrops(ctx context.Context, tenantID string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM ingest_dropped_events WHERE tenant_id = ?`, tenantID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("lite store: count ingest drops: %w", err)
	}
	return n, nil
}
