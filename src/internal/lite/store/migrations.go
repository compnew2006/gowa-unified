package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Tenancy inventory (PR2, Step 1).
//
// Source: Gowa-Lite @ 0814ff8, server/db/schema.ts (function
// bootstrapSchemaTables) + server/db/*.ts repos. 34 tables exist in Lite's
// schema — verified by counting the CREATE TABLE statements in schema.ts
// (no other server file creates a real table; foreign-keys-migration.ts
// only rewrites DDL text). The per-PR list below enumerates all 34 Lite
// tables plus the 4 tables new in this repo, i.e. 38 rows in total.
// live in GOWA (ScheduleService) — Lite owns only schedule_ownership.
// Chats/messages live in GOWA's chat storage; Lite's cached_messages /
// message_* tables are Lite-side caches and read states.
//
// Rule (spec D15/R-T3): every tenant-owned table carries a NOT NULL
// tenant_id. The single exception is users.tenant_id, which is NULLABLE
// only for the platform super-admin (coordinator ruling, PR2; enforced by
// a CHECK constraint in migration 001, not by convention). Each table
// below gets its tenant_id column in the migration of the PR that creates
// it; this migration (001) creates only the tenancy foundation + users.
//
// Tables new in this repo (not in Lite): tenants, plans, tenant_devices,
// tenant_storage_usage (4 tables).
//
//   - PR2 (this migration): tenants, plans, tenant_devices,
//     tenant_storage_usage, users.
//   - PR3 (auth): sessions (tenant-scoped via users.user_id; PR3 decides
//     whether to denormalize tenant_id), roles, role_permissions.
//   - PR4 (devices/gateways): gowa_connections, user_device_access.
//   - PR5 (inbox read): cached_messages, chat_sync_state,
//     user_chat_read_states, message_reaction_changes, contact_avatars,
//     chat_lists, chat_list_items, user_chat_preferences.
//   - PR6 (send/WS): sent_message_idempotency, processed_gateway_events.
//   - PR7 (schedules): schedule_ownership.
//   - PR8 (canned): canned_responses.
//   - PR12 (lifecycle): conversation_notes, note_edit_history,
//     chat_assignments, chat_lifecycle_events, chat_device_states,
//     deleted_chats, chat_close_ratings.
//   - PR13 (business hours): device_business_settings,
//     business_hour_windows, away_reply_log, pending_away_replies,
//     device_daily_reset_settings, call_auto_reject_logs.
//   - PR14 (dedup): media_dedup.
//   - PR15 (backups/settings): settings (per-tenant: key becomes
//     (tenant_id, key)), user_preferences.
//
// Conventions for every migration in this file:
//   - Timestamps are INTEGER unix seconds (Lite mixes TEXT datetime and
//     INTEGER; the Go side uses INTEGER everywhere for unambiguous
//     comparison, e.g. tenants.expires_at vs time.Now()).
//   - IDs are TEXT (plan_ / tnt_ prefixed random IDs, see tenancy.go),
//     except users.id which stays INTEGER AUTOINCREMENT like Lite, so
//     Lite's session/user references keep their shape.
//   - Append-only: never reorder, rewrite, or delete an applied entry.
//     A later migration may only ADD tables/columns/indexes.
type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "001_tenancy",
		sql: `
CREATE TABLE IF NOT EXISTS plans (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  max_devices INTEGER NOT NULL DEFAULT 0 CHECK(max_devices >= 0),
  max_users INTEGER NOT NULL DEFAULT 0 CHECK(max_users >= 0),
  storage_quota_bytes INTEGER NOT NULL DEFAULT 0 CHECK(storage_quota_bytes >= 0),
  duration_days INTEGER NOT NULL DEFAULT 0 CHECK(duration_days >= 0),
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS tenants (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  plan_id TEXT REFERENCES plans(id) ON DELETE SET NULL,
  expires_at INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tenants_plan_id ON tenants(plan_id);

CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tenant_id TEXT REFERENCES tenants(id) ON DELETE CASCADE,
  -- Username is GLOBALLY unique (not per-tenant) by design, inherited
  -- from single-tenant Lite: login resolves the user before any tenant
  -- is known, so the login identifier must identify the user on its own;
  -- per-tenant usernames would need a tenant selector at login, which is
  -- not in the spec (coordinator ruling, fix round 1, Finding 5).
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  display_name TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL CHECK(role IN ('admin', 'agent', 'super_admin')),
  password_hash TEXT NOT NULL,
  is_active INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  CHECK (tenant_id IS NOT NULL OR role = 'super_admin')
);
CREATE INDEX IF NOT EXISTS idx_users_tenant_id ON users(tenant_id);

CREATE TABLE IF NOT EXISTS tenant_devices (
  device_id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  alias TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tenant_devices_tenant_id ON tenant_devices(tenant_id);

CREATE TABLE IF NOT EXISTS tenant_storage_usage (
  tenant_id TEXT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
  used_bytes INTEGER NOT NULL DEFAULT 0 CHECK(used_bytes >= 0),
  updated_at INTEGER NOT NULL
);
`,
	},
}

// applyMigrations applies, in order and each inside its own transaction,
// every migration whose version is not recorded in schema_migrations.
// It is idempotent: re-opening an up-to-date database applies nothing.
// (Backup-before-migration lands in PR15; until then a failed migration
// leaves the database untouched because its transaction rolls back.)
func applyMigrations(db *sql.DB) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  applied_at INTEGER NOT NULL
)`); err != nil {
		return fmt.Errorf("lite store: create schema_migrations: %w", err)
	}
	for _, m := range migrations {
		var exists int
		err := db.QueryRow(
			"SELECT COUNT(*) FROM schema_migrations WHERE version = ?", m.version,
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("lite store: check migration %d: %w", m.version, err)
		}
		if exists > 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("lite store: begin migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("lite store: apply migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, strftime('%s','now'))",
			m.version, m.name,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("lite store: record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("lite store: commit migration %d: %w", m.version, err)
		}
	}
	return nil
}

// withTx runs fn inside a transaction, committing on success and rolling
// back on error. Used by multi-row service operations (e.g. tenant +
// its admin must appear together or not at all).
func (s *Store) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
