// Daily-reset persistence: Lite's device_daily_reset_settings
// (migration 011, schema-only since PR13) + the reset itself over
// chat_assignments / chat_lifecycle_events (Gowa-Lite
// server/db/daily-reset-repo.ts + shared/daily-reset-time.ts).
//
// Tenancy (spec D15/R-T3): every row carries tenant_id NOT NULL and
// every method scopes by it. Rows are keyed by the RESOLVED
// connection (embedded "" or the remote connection id), never by a
// raw request value (Lite Stage 6/F3, PR12 convention).
//
// Timestamps: last_run_date / last_run_at stay TEXT (Lite ISO
// date/datetime strings — the UI renders last_run_at directly);
// updated_at is INTEGER unix seconds (Go convention) rendered back
// as an RFC3339 string, null for the no-row defaults.
package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	// Embed the IANA database so LoadLocation works on minimal
	// images without system zoneinfo (same reason validations/
	// schedule_validation.go embeds it).
	_ "time/tzdata"
)

// DefaultDailyResetHour is Lite's DEFAULT_RESET_HOUR.
const DefaultDailyResetHour = 2

// DailyResetSettings is one device_daily_reset_settings row (Lite
// DailyResetSettings).
type DailyResetSettings struct {
	TenantID       string  `json:"-"`
	ConnectionID   string  `json:"connection_id"`
	DeviceID       string  `json:"device_id"`
	Enabled        bool    `json:"enabled"`
	ResetHour      int     `json:"reset_hour"`
	Timezone       string  `json:"timezone"`
	LastRunDate    string  `json:"last_run_date"`
	LastRunAt      *string `json:"last_run_at"`
	LastResetCount int     `json:"last_reset_count"`
	UpdatedAt      *string `json:"updated_at"`
}

// DailyResetResult is one reset run's outcome (Lite DailyResetResult).
type DailyResetResult struct {
	DeviceID     string   `json:"device_id"`
	ConnectionID string   `json:"connection_id"`
	ResetCount   int      `json:"reset_count"`
	ChatJIDs     []string `json:"chat_jids"`
	RunAt        string   `json:"run_at"`
	RunDate      string   `json:"run_date"`
	Trigger      string   `json:"trigger"` // schedule | manual
}

// DefaultDailyResetSettings is the no-row read (Lite
// getDailyResetSettings): disabled, hour 2, no timezone.
func DefaultDailyResetSettings(connectionID, deviceID string) *DailyResetSettings {
	return &DailyResetSettings{
		ConnectionID: connectionID,
		DeviceID:     deviceID,
		Enabled:      false,
		ResetHour:    DefaultDailyResetHour,
		Timezone:     "",
	}
}

const dailyResetColumns = `tenant_id, connection_id, device_id, enabled, reset_hour,
  timezone, last_run_date, last_run_at, last_reset_count, updated_at`

func scanDailyReset(row interface{ Scan(...any) error }) (*DailyResetSettings, error) {
	var s DailyResetSettings
	var enabled int
	var lastRunAt sql.NullString
	var updatedAt int64
	if err := row.Scan(&s.TenantID, &s.ConnectionID, &s.DeviceID, &enabled,
		&s.ResetHour, &s.Timezone, &s.LastRunDate, &lastRunAt,
		&s.LastResetCount, &updatedAt); err != nil {
		return nil, err
	}
	s.Enabled = enabled != 0
	if lastRunAt.Valid {
		s.LastRunAt = &lastRunAt.String
	}
	if updatedAt > 0 {
		rendered := time.Unix(updatedAt, 0).UTC().Format(time.RFC3339)
		s.UpdatedAt = &rendered
	}
	return &s, nil
}

func getDailyResetRow(ctx context.Context, ex interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, tenantID, connectionID, deviceID string) (*DailyResetSettings, error) {
	s, err := scanDailyReset(ex.QueryRowContext(ctx,
		`SELECT `+dailyResetColumns+` FROM device_daily_reset_settings
		 WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// GetDailyResetSettings returns the saved row, or ErrNotFound when
// the device was never configured (the service renders the defaults).
func (s *Store) GetDailyResetSettings(ctx context.Context, tenantID, connectionID, deviceID string) (*DailyResetSettings, error) {
	return getDailyResetRow(ctx, s.db, tenantID, connectionID, deviceID)
}

// ListEnabledDailyResets returns every enabled row across tenants
// (Lite listEnabledDailyResets) — the scheduler job's input; each
// row carries its tenant so the reset and broadcast stay scoped.
func (s *Store) ListEnabledDailyResets(ctx context.Context) ([]*DailyResetSettings, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+dailyResetColumns+` FROM device_daily_reset_settings WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*DailyResetSettings{}
	for rows.Next() {
		row, err := scanDailyReset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ValidIANATimezone mirrors Lite isValidIanaTimezone: empty is valid
// (server-local), anything else must be a real IANA name. "Local" is
// rejected explicitly — Go's LoadLocation accepts it, Intl (and so
// Lite) does not.
func ValidIANATimezone(timezone string) bool {
	clean := strings.TrimSpace(timezone)
	if clean == "" {
		return true
	}
	if clean == "Local" {
		return false
	}
	_, err := time.LoadLocation(clean)
	return err == nil
}

// ResolveLocalDateHour mirrors Lite resolveLocalDateAndHour: the
// local calendar date key (YYYY-MM-DD) and hour (0-23) of now in the
// given IANA timezone; empty or unresolvable falls back to
// server-local time.
func ResolveLocalDateHour(now time.Time, timezone string) (dateKey string, hour int) {
	loc := time.Local
	if clean := strings.TrimSpace(timezone); clean != "" && clean != "Local" {
		if loaded, err := time.LoadLocation(clean); err == nil {
			loc = loaded
		}
	}
	local := now.In(loc)
	return local.Format("2006-01-02"), local.Hour()
}

// UpdateDailyResetSettings upserts the settings row (Lite
// updateDailyResetSettings), including its schedule-change
// last_run_date adjustment: enabling with today's hour already past
// marks today as run (start cleanly tomorrow instead of unassigning
// active chats mid-day); moving the hour later the same day after a
// run clears last_run_date so the upcoming hour still fires.
func (s *Store) UpdateDailyResetSettings(ctx context.Context, tenantID, connectionID, deviceID string, enabled bool, resetHour int, timezone string, now time.Time) (*DailyResetSettings, error) {
	var out *DailyResetSettings
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := getDailyResetRow(ctx, tx, tenantID, connectionID, deviceID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}

		nextLastRunDate := ""
		if existing != nil {
			nextLastRunDate = existing.LastRunDate
		}
		scheduleChanged := existing == nil ||
			existing.Enabled != enabled ||
			existing.ResetHour != resetHour ||
			existing.Timezone != timezone
		if enabled && scheduleChanged {
			dateKey, hour := ResolveLocalDateHour(now, timezone)
			switch {
			case hour > resetHour:
				nextLastRunDate = dateKey
			case hour < resetHour && nextLastRunDate == dateKey:
				nextLastRunDate = ""
			}
		}

		enabledInt := 0
		if enabled {
			enabledInt = 1
		}
		var lastRunAt any
		lastResetCount := 0
		if existing != nil {
			if existing.LastRunAt != nil {
				lastRunAt = *existing.LastRunAt
			}
			lastResetCount = existing.LastResetCount
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO device_daily_reset_settings (
  tenant_id, connection_id, device_id, enabled, reset_hour, timezone,
  last_run_date, last_run_at, last_reset_count, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id) DO UPDATE SET
  enabled = excluded.enabled,
  reset_hour = excluded.reset_hour,
  timezone = excluded.timezone,
  last_run_date = excluded.last_run_date,
  updated_at = excluded.updated_at`,
			tenantID, connectionID, deviceID, enabledInt, resetHour, timezone,
			nextLastRunDate, lastRunAt, lastResetCount, now.Unix()); err != nil {
			return err
		}
		out, err = getDailyResetRow(ctx, tx, tenantID, connectionID, deviceID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ResetAssignedChatsForDevice moves every open, assigned 1:1 chat of
// the device back to pending in one transaction (Lite
// resetAssignedChatsForDevice): groups, newsletters and
// status@broadcast are excluded, a 'released' lifecycle event is
// written per chat, and last_run_* is updated. A scheduled run
// (requiredDateKey set) is a no-op returning (nil, nil) when the row
// is missing, disabled, or already ran that local day — the
// once-per-local-day guard, re-checked inside the transaction. A
// manual run creates the settings row disabled if none exists.
func (s *Store) ResetAssignedChatsForDevice(ctx context.Context, tenantID, connectionID, deviceID string, actorUserID *int64, actorName, trigger string, now time.Time, requiredDateKey string) (*DailyResetResult, error) {
	if strings.TrimSpace(actorName) == "" {
		actorName = "System"
	}
	nowIso := now.UTC().Format(time.RFC3339)
	var result *DailyResetResult
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		settings, err := getDailyResetRow(ctx, tx, tenantID, connectionID, deviceID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if requiredDateKey != "" {
			if settings == nil || !settings.Enabled || settings.LastRunDate == requiredDateKey {
				return nil // result stays nil: guard blocked the run
			}
		}

		rows, err := tx.QueryContext(ctx, `
SELECT ca.chat_jid, ca.assigned_user_id, COALESCE(u.display_name, '')
FROM chat_assignments ca
LEFT JOIN users u ON u.id = ca.assigned_user_id
WHERE ca.tenant_id = ? AND ca.connection_id = ? AND ca.device_id = ?
  AND ca.status = 'open'
  AND ca.assigned_user_id IS NOT NULL
  AND LOWER(ca.chat_jid) <> 'status@broadcast'
  AND LOWER(ca.chat_jid) NOT LIKE '%@newsletter'
  AND LOWER(ca.chat_jid) NOT LIKE '%@g.us'`,
			tenantID, connectionID, deviceID)
		if err != nil {
			return err
		}
		type target struct {
			chatJID string
			userID  int64
			name    string
		}
		var targets []target
		for rows.Next() {
			var t target
			if err := rows.Scan(&t.chatJID, &t.userID, &t.name); err != nil {
				_ = rows.Close()
				return err
			}
			targets = append(targets, t)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}

		// F-4: per-chat CAS on the exact (open, assignee) state the
		// SELECT above read, inside the same transaction as its
		// 'released' event. A chat whose state moved since the read
		// (transferred, closed, released, deleted) is skipped — no
		// event, not counted — instead of being bulk-updated under
		// an event naming the previous assignee.
		chatJIDs := []string{}
		if len(targets) > 0 {
			note := "إعادة تعيين جماعية للمحادثات المسندة"
			if trigger == "schedule" {
				note = "إعادة تعيين يومية تلقائية حسب الجدول"
			}
			for _, t := range targets {
				res, err := tx.ExecContext(ctx, `
UPDATE chat_assignments
SET status = 'pending',
    assigned_user_id = NULL,
    assigned_at = NULL,
    claimed_at = NULL,
    closed_by_id = NULL,
    closed_at = NULL,
    close_reason = '',
    updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status = 'open'
  AND assigned_user_id IS ?`,
					now.Unix(), tenantID, connectionID, deviceID, t.chatJID, t.userID)
				if err != nil {
					return err
				}
				n, err := res.RowsAffected()
				if err != nil {
					return err
				}
				if n == 0 {
					continue
				}
				chatJIDs = append(chatJIDs, t.chatJID)
				targetID := t.userID
				if _, err := insertLifecycleEventTx(ctx, tx, &LifecycleEvent{
					TenantID: tenantID, ConnectionID: connectionID, DeviceID: deviceID,
					ChatJID: t.chatJID, EventType: "released",
					ActorUserID: actorUserID, ActorName: actorName,
					TargetUserID: &targetID, TargetName: t.name,
					Note: note, CreatedAt: now, CreatedAtMs: now.UnixMilli(),
				}); err != nil {
					return err
				}
			}
		}

		runDate := requiredDateKey
		if runDate == "" {
			tz := ""
			if settings != nil {
				tz = settings.Timezone
			}
			runDate, _ = ResolveLocalDateHour(now, tz)
		}
		if trigger == "schedule" {
			if _, err := tx.ExecContext(ctx, `
UPDATE device_daily_reset_settings
SET last_run_date = ?, last_run_at = ?, last_reset_count = ?, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
				runDate, nowIso, len(chatJIDs), now.Unix(),
				tenantID, connectionID, deviceID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO device_daily_reset_settings (
  tenant_id, connection_id, device_id, enabled, reset_hour, timezone,
  last_run_date, last_run_at, last_reset_count, updated_at
) VALUES (?, ?, ?, 0, ?, '', '', ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id) DO UPDATE SET
  last_run_at = excluded.last_run_at,
  last_reset_count = excluded.last_reset_count,
  updated_at = excluded.updated_at`,
				tenantID, connectionID, deviceID, DefaultDailyResetHour,
				nowIso, len(chatJIDs), now.Unix()); err != nil {
				return err
			}
		}

		result = &DailyResetResult{
			DeviceID: deviceID, ConnectionID: connectionID,
			ResetCount: len(chatJIDs), ChatJIDs: chatJIDs,
			RunAt: nowIso, RunDate: runDate, Trigger: trigger,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
