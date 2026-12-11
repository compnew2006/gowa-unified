// Per-tenant settings KV (PR15, migration 013).
//
// Lite server/db/schema.ts:136-140 — settings (key TEXT PRIMARY KEY,
// value TEXT NOT NULL, updated_at TEXT) — adapted per-tenant: the PK
// is (tenant_id, key) (spec D15/R-T3), so every read/write is
// tenant-scoped and a cross-tenant key is simply not found (R-T4).
// The KV serves the keys other PRs deferred to it: inbox_policy
// (PR12), close_rating_enabled/prompt:<pair> (PR12),
// call_auto_reject_enabled/message:<pair> (PR13), and the legacy
// gowa_url/gowa_username/gowa_password keys (PR4 single-gateway
// compat). updated_at is INTEGER unix seconds per the Go convention.
package store

import (
	"context"
	"database/sql"
	"errors"
)

// GetSetting returns one tenant's setting value. ok is false when
// the key does not exist for this tenant — including when it exists
// under another tenant (R-T4: indistinguishable from missing).
func (s *Store) GetSetting(ctx context.Context, tenantID, key string) (value string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE tenant_id = ? AND key = ?",
		tenantID, key).Scan(&value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return value, true, nil
}

// SetSetting upserts one tenant's setting value.
func (s *Store) SetSetting(ctx context.Context, tenantID, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO settings (tenant_id, key, value, updated_at)
VALUES (?, ?, ?, strftime('%s','now'))
ON CONFLICT(tenant_id, key) DO UPDATE SET
  value = excluded.value, updated_at = excluded.updated_at`,
		tenantID, key, value)
	return err
}

// DeleteSetting removes one tenant's setting value. Deleting a
// missing key is a no-op.
func (s *Store) DeleteSetting(ctx context.Context, tenantID, key string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM settings WHERE tenant_id = ? AND key = ?", tenantID, key)
	return err
}
