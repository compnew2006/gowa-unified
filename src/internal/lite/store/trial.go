package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// TrialSettings is the single platform_trial_settings row (migration
// 016, spec D-L4): the owner-configured free-trial terms. Platform
// scope — there is exactly one row (id = 1) and no tenant_id, so no
// tenant-scoped read can ever reach it; only the super-admin routes
// (/api/admin/trial-settings) and the future public signup flow read
// it. Quota 0 = unlimited, the existing plan convention.
//
// Defaults (seeded by migration 016): Enabled=false (the owner turns
// trials on), DurationDays=14, MaxDevices=1, MaxUsers=3,
// StorageQuotaBytes=0 and DiskQuotaBytes=0 (unlimited).
type TrialSettings struct {
	Enabled           bool
	DurationDays      int
	MaxDevices        int
	MaxUsers          int
	StorageQuotaBytes int64
	DiskQuotaBytes    int64
	UpdatedAt         time.Time
}

// GetTrialSettings returns the platform trial settings. The row is
// seeded by migration 016; a missing row (hand-edited DB) reads as
// the migration defaults rather than an error, so callers never need
// a nil check.
func (s *Store) GetTrialSettings(ctx context.Context) (*TrialSettings, error) {
	var ts TrialSettings
	var enabled int
	var updated int64
	err := s.db.QueryRowContext(ctx, `
SELECT enabled, duration_days, max_devices, max_users,
  storage_quota_bytes, disk_quota_bytes, updated_at
FROM platform_trial_settings WHERE id = 1`).Scan(
		&enabled, &ts.DurationDays, &ts.MaxDevices, &ts.MaxUsers,
		&ts.StorageQuotaBytes, &ts.DiskQuotaBytes, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return &TrialSettings{DurationDays: 14, MaxDevices: 1, MaxUsers: 3}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lite store: get trial settings: %w", err)
	}
	ts.Enabled = enabled != 0
	ts.UpdatedAt = fromUnix(updated)
	return &ts, nil
}

// UpdateTrialSettings rewrites the single trial-settings row. It
// affects NEW trials only: existing trial tenants hold their own
// snapshot plan row (CreateTrialPlanSnapshot), so changing these
// values never retroactively changes an existing trial's quotas
// (spec D-L4/D-L8).
func (s *Store) UpdateTrialSettings(ctx context.Context, ts *TrialSettings) error {
	ts.UpdatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO platform_trial_settings
  (id, enabled, duration_days, max_devices, max_users,
   storage_quota_bytes, disk_quota_bytes, updated_at)
VALUES (1, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  enabled = excluded.enabled,
  duration_days = excluded.duration_days,
  max_devices = excluded.max_devices,
  max_users = excluded.max_users,
  storage_quota_bytes = excluded.storage_quota_bytes,
  disk_quota_bytes = excluded.disk_quota_bytes,
  updated_at = excluded.updated_at`,
		boolInt(ts.Enabled), ts.DurationDays, ts.MaxDevices, ts.MaxUsers,
		ts.StorageQuotaBytes, ts.DiskQuotaBytes, unix(ts.UpdatedAt))
	if err != nil {
		return fmt.Errorf("lite store: update trial settings: %w", err)
	}
	return nil
}

// CreateTrialPlanSnapshot materializes the current trial terms as a
// NEW plan row (spec D-L8 snapshot mechanism, chosen over one shared
// hidden trial plan): the signup flow (landing PR2) assigns this
// row to the new trial tenant, so the tenant's quotas are frozen at
// signup. Later trial-settings changes update only the settings row
// and future snapshots — an existing trial tenant's plan row is
// never touched, which is exactly the non-retroactivity D-L4
// requires. (A single shared trial plan row would fail that: every
// trial tenant points at it, so editing it would rewrite all their
// quotas at once, and tenants have no quota-override columns.)
//
// The snapshot is IsTrial=true and VisibleOnLanding=false, carries
// no price/display text, and gets a unique internal name derived
// from its generated ID (plans.name is UNIQUE COLLATE NOCASE). The
// super-admin may later edit or reassign an individual trial
// tenant's snapshot like any other plan.
func (s *Store) CreateTrialPlanSnapshot(ctx context.Context, ts *TrialSettings) (*Plan, error) {
	id := newID("plan")
	return s.CreatePlan(ctx, &Plan{
		ID:                id,
		Name:              "Trial " + id,
		MaxDevices:        ts.MaxDevices,
		MaxUsers:          ts.MaxUsers,
		StorageQuotaBytes: ts.StorageQuotaBytes,
		DiskQuotaBytes:    ts.DiskQuotaBytes,
		DurationDays:      ts.DurationDays,
		IsTrial:           true,
	})
}
