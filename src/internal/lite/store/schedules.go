package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Schedule ownership (PR7, migration 006).
//
// Mirrors Lite server/db/schedule-ownership-repo.ts (P0-2): the gateway
// schedule records carry no creator, so Lite records who created each
// schedule at creation time. The server is the authority: can-manage
// decisions and list annotation read these rows; anything without a row
// (pre-existing or ambiguous schedules) is admin/supervisor-only.
// Fail closed everywhere: on any doubt, record nothing and deny.
//
// Every query filters by tenant_id (spec D16/R-T4); the (connection_id,
// schedule_id) key is per-connection because the same schedule id on
// two gateways has two independent owners (Lite Task 0.3/X1).

// ScheduleOwner is one ownership row (creator only; the chat JID reads
// separately via GetScheduleChatJID).
type ScheduleOwner struct {
	CreatedByUserID int64
	CreatedByName   string
}

// RecordScheduleOwnership stamps (or re-stamps) the creator of a
// schedule. INSERT OR REPLACE: re-creating the same key updates the
// creator, it never duplicates the row.
func (s *Store) RecordScheduleOwnership(ctx context.Context, tenantID, connectionID, scheduleID, deviceID string, userID int64, userName, chatJID string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT OR REPLACE INTO schedule_ownership
  (connection_id, schedule_id, device_id, created_by_user_id, created_by_name, chat_jid, created_at, tenant_id, user_paused, next_run_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0)`,
		connectionID, scheduleID, deviceID, userID, userName, chatJID, time.Now().UTC().Unix(), tenantID)
	if err != nil {
		return err
	}
	return nil
}

// GetScheduleOwnership returns the creator of a schedule, or
// ErrNotFound when no row exists for this tenant/connection/schedule.
func (s *Store) GetScheduleOwnership(ctx context.Context, tenantID, connectionID, scheduleID, deviceID string) (*ScheduleOwner, error) {
	var owner ScheduleOwner
	err := s.db.QueryRowContext(ctx, `
SELECT created_by_user_id, created_by_name FROM schedule_ownership
WHERE tenant_id = ? AND connection_id = ? AND schedule_id = ? AND device_id = ?`,
		tenantID, connectionID, scheduleID, deviceID).Scan(&owner.CreatedByUserID, &owner.CreatedByName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &owner, nil
}

// GetScheduleChatJID returns the recipient chat recorded at creation
// ("" when the schedule has no ownership row or no known chat, e.g.
// created before the row existed — Lite returns null the same way).
func (s *Store) GetScheduleChatJID(ctx context.Context, tenantID, connectionID, scheduleID, deviceID string) string {
	var chatJID string
	err := s.db.QueryRowContext(ctx, `
SELECT chat_jid FROM schedule_ownership
WHERE tenant_id = ? AND connection_id = ? AND schedule_id = ? AND device_id = ?`,
		tenantID, connectionID, scheduleID, deviceID).Scan(&chatJID)
	if err != nil {
		return ""
	}
	return chatJID
}

// ListScheduleOwnersByDevice returns schedule_id → creator user id for
// one device on one connection, tenant-scoped (the list-annotation
// query).
func (s *Store) ListScheduleOwnersByDevice(ctx context.Context, tenantID, connectionID, deviceID string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT schedule_id, created_by_user_id FROM schedule_ownership
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var userID int64
		if err := rows.Scan(&id, &userID); err != nil {
			return nil, err
		}
		out[id] = userID
	}
	return out, rows.Err()
}

// DeleteScheduleOwnership drops one connection's ownership row (""
// is the embedded connection's row, spec D8 — not a wildcard).
func (s *Store) DeleteScheduleOwnership(ctx context.Context, tenantID, scheduleID, connectionID string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM schedule_ownership WHERE tenant_id = ? AND connection_id = ? AND schedule_id = ?",
		tenantID, connectionID, scheduleID)
	return err
}

// DeleteScheduleOwnershipAll drops the ownership rows on EVERY
// connection (Lite's legacy deleteScheduleOwnership(scheduleId) with
// no connection).
func (s *Store) DeleteScheduleOwnershipAll(ctx context.Context, tenantID, scheduleID string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM schedule_ownership WHERE tenant_id = ? AND schedule_id = ?",
		tenantID, scheduleID)
	return err
}

// TransferScheduleOwnership moves the ownership row to a new schedule
// id (reschedule recreate path): the mapping moves with the same owner
// and chat once the recreate is fully committed. A missing old row is
// a no-op — the new schedule stays admin-only, never guessed.
func (s *Store) TransferScheduleOwnership(ctx context.Context, tenantID, deviceID, oldScheduleID, newScheduleID, connectionID string) error {
	if oldScheduleID == "" || newScheduleID == "" || oldScheduleID == newScheduleID {
		return nil
	}
	owner, err := s.GetScheduleOwnership(ctx, tenantID, connectionID, oldScheduleID, deviceID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	chatJID := s.GetScheduleChatJID(ctx, tenantID, connectionID, oldScheduleID, deviceID)
	var userPaused int
	var nextRun int64
	_ = s.db.QueryRowContext(ctx, `SELECT user_paused, next_run_at FROM schedule_ownership
WHERE tenant_id = ? AND connection_id = ? AND schedule_id = ? AND device_id = ?`,
		tenantID, connectionID, oldScheduleID, deviceID).Scan(&userPaused, &nextRun)
	if err := s.DeleteScheduleOwnership(ctx, tenantID, oldScheduleID, connectionID); err != nil {
		return err
	}
	if err := s.RecordScheduleOwnership(ctx, tenantID, connectionID, newScheduleID, deviceID, owner.CreatedByUserID, owner.CreatedByName, chatJID); err != nil {
		return err
	}
	return s.SetScheduleGuard(ctx, tenantID, connectionID, newScheduleID, userPaused != 0, nextRun)
}

// ScheduleOwnershipRow is one ownership row with its full key, for
// the grant-revocation sweep (grant parity PR-B).
type ScheduleOwnershipRow struct {
	TenantID        string
	ConnectionID    string
	ScheduleID      string
	DeviceID        string
	CreatedByUserID int64
	ChatJID         string
	UserPaused      bool
	NextRunAt       int64
}

// ListAllScheduleOwnership returns every ownership row across
// tenants. System-path only (the fire-guard sweep): callers must
// re-scope each row to its tenant before acting on it.
func (s *Store) ListAllScheduleOwnership(ctx context.Context) ([]ScheduleOwnershipRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, connection_id, schedule_id, device_id, created_by_user_id, chat_jid, user_paused, next_run_at
FROM schedule_ownership`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ScheduleOwnershipRow{}
	for rows.Next() {
		var r ScheduleOwnershipRow
		var userPaused int
		if err := rows.Scan(&r.TenantID, &r.ConnectionID, &r.ScheduleID, &r.DeviceID, &r.CreatedByUserID, &r.ChatJID, &userPaused, &r.NextRunAt); err != nil {
			return nil, err
		}
		r.UserPaused = userPaused != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetScheduleGuard updates the execution-guard state of one
// ownership row (user pause flag + due index).
func (s *Store) SetScheduleGuard(ctx context.Context, tenantID, connectionID, scheduleID string, userPaused bool, nextRunAt int64) error {
	up := 0
	if userPaused {
		up = 1
	}
	_, err := s.db.ExecContext(ctx, `UPDATE schedule_ownership
SET user_paused = ?, next_run_at = ?
WHERE tenant_id = ? AND connection_id = ? AND schedule_id = ?`,
		up, nextRunAt, tenantID, connectionID, scheduleID)
	return err
}

// ListScheduleGuardByDevice returns schedule_id -> user_paused for
// one device, tenant-scoped (list presentation: a guard-held
// schedule reads active, a user-paused one reads paused).
func (s *Store) ListScheduleGuardByDevice(ctx context.Context, tenantID, connectionID, deviceID string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT schedule_id, user_paused FROM schedule_ownership
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		var up int
		if err := rows.Scan(&id, &up); err != nil {
			return nil, err
		}
		out[id] = up != 0
	}
	return out, rows.Err()
}
