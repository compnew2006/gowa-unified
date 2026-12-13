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

// ErrTrialDisabled is returned by CreateTrialSignup when the owner
// has trials turned off (or the stored duration is unusable), so a
// disabled trial can never materialize. The service layer aliases
// it; the handler maps it to 403 TRIAL_DISABLED.
var ErrTrialDisabled = errors.New("lite store: trial signup is disabled")

// MaxTrialDurationDays bounds the trial duration actually granted at
// signup (landing PR2 residual from PR1): even if the settings row
// holds an absurd duration (hand-edited DB, future bug), a signup
// never grants more than ~10 years. The snapshot plan records the
// bounded value, so plan and tenant expiry always agree.
const MaxTrialDurationDays = 3650

const trialSettingsQuery = `
SELECT enabled, duration_days, max_devices, max_users,
  storage_quota_bytes, disk_quota_bytes, updated_at
FROM platform_trial_settings WHERE id = 1`

func scanTrialSettings(row rowScanner) (*TrialSettings, error) {
	var ts TrialSettings
	var enabled int
	var updated int64
	err := row.Scan(&enabled, &ts.DurationDays, &ts.MaxDevices, &ts.MaxUsers,
		&ts.StorageQuotaBytes, &ts.DiskQuotaBytes, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		// Seeded by migration 016; a missing row (hand-edited DB)
		// reads as the migration defaults rather than an error, so
		// callers never need a nil check.
		return &TrialSettings{DurationDays: 14, MaxDevices: 1, MaxUsers: 3}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lite store: get trial settings: %w", err)
	}
	ts.Enabled = enabled != 0
	ts.UpdatedAt = fromUnix(updated)
	return &ts, nil
}

// GetTrialSettings returns the platform trial settings.
func (s *Store) GetTrialSettings(ctx context.Context) (*TrialSettings, error) {
	return scanTrialSettings(s.db.QueryRowContext(ctx, trialSettingsQuery))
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

// trialSnapshotPlan builds the per-signup snapshot plan row for the
// given trial terms (not yet inserted). DurationDays is bounded to
// MaxTrialDurationDays so the snapshot never promises more than the
// signup expiry math grants.
func trialSnapshotPlan(ts *TrialSettings) *Plan {
	id := newID("plan")
	days := ts.DurationDays
	if days > MaxTrialDurationDays {
		days = MaxTrialDurationDays
	}
	return &Plan{
		ID:                id,
		Name:              "Trial " + id,
		MaxDevices:        ts.MaxDevices,
		MaxUsers:          ts.MaxUsers,
		StorageQuotaBytes: ts.StorageQuotaBytes,
		DiskQuotaBytes:    ts.DiskQuotaBytes,
		DurationDays:      days,
		IsTrial:           true,
	}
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
//
// NOTE: public signup does NOT use this standalone path — it uses
// CreateTrialSignup so snapshot + tenant + admin land atomically.
func (s *Store) CreateTrialPlanSnapshot(ctx context.Context, ts *TrialSettings) (*Plan, error) {
	return s.CreatePlan(ctx, trialSnapshotPlan(ts))
}

// CreateTrialSignup is the public-signup write path (landing PR2,
// spec D-L5/D-L8): snapshot plan + tenant + tenant admin in ONE
// transaction. Any failure (duplicate username above all) rolls the
// whole thing back — no orphan snapshot rows, no tenant without an
// admin, no admin without a tenant.
//
// The trial settings are re-read INSIDE the transaction and the
// snapshot/expiry are derived from that read, so a settings change
// (or disabling trials) racing a signup can never produce a tenant
// on terms that were no longer offered. Disabled trials — and an
// enabled row with a non-positive duration, which the admin API
// refuses to store — return ErrTrialDisabled and write nothing.
//
// Expiry = now + the snapshot's (bounded) DurationDays. The admin's
// role is forced to "admin" and insertTenantWithAdminTx forces its
// tenant_id to the new tenant: this path can never create a
// super-admin, whatever the caller put in the struct.
func (s *Store) CreateTrialSignup(ctx context.Context, tenantName string, admin *User) (*Plan, *Tenant, *User, error) {
	var plan *Plan
	var tenant *Tenant
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		ts, err := scanTrialSettings(tx.QueryRowContext(ctx, trialSettingsQuery))
		if err != nil {
			return err
		}
		if !ts.Enabled || ts.DurationDays < 1 {
			return ErrTrialDisabled
		}
		plan = trialSnapshotPlan(ts)
		if err := insertPlan(ctx, tx, plan); err != nil {
			return err
		}
		expires := time.Now().UTC().Add(time.Duration(plan.DurationDays) * 24 * time.Hour)
		tenant = &Tenant{Name: tenantName, PlanID: plan.ID, ExpiresAt: &expires}
		admin.Role = "admin"
		return insertTenantWithAdminTx(ctx, tx, tenant, admin)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return plan, tenant, admin, nil
}
