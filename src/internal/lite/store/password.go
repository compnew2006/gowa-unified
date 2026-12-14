package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Password change/reset (F-12). Both paths update the hash and revoke
// EVERY session of the user in one transaction: a password change can
// never land while sessions opened under the old password stay live
// (same atomicity rule as UpdateUserAtomic, F-5). The caller decides
// what happens next — self-change issues a fresh session (rotation),
// a super-admin reset issues none.

// ChangeOwnPassword sets userID's hash only while the stored hash is
// still oldHash (the one the caller verified the current password
// against), so a concurrent change/reset between verification and
// this write fails closed with ErrInvalidCredentials instead of
// silently overwriting it. Returns how many sessions were revoked.
func (s *Store) ChangeOwnPassword(ctx context.Context, userID int64, oldHash, newHash string) (int64, error) {
	var revoked int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?",
			newHash, userID, oldHash)
		if err != nil {
			return fmt.Errorf("lite store: change password: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrInvalidCredentials
		}
		revoked, err = deleteAllSessions(ctx, tx, userID, "")
		return err
	})
	if err != nil {
		return 0, err
	}
	return revoked, nil
}

// ResetTenantAdminPassword sets the hash of a tenant ADMIN (system
// admin role, the CountActiveAdmins predicate) inside tenantID and
// revokes all of that admin's sessions, atomically. A user id from
// another tenant, a non-admin user, or an unknown id is ErrNotFound
// (cross-tenant access is a 404, spec D16) and nothing is revoked.
// Tenant admins reset their own agents through the user routes; the
// super-admin path exists to recover a locked-out tenant admin, so
// it deliberately reaches no further.
func (s *Store) ResetTenantAdminPassword(ctx context.Context, tenantID string, userID int64, newHash string) (int64, error) {
	var revoked int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE users SET password_hash = ?
WHERE id = ? AND tenant_id = ?
  AND (role_id IN (SELECT id FROM roles WHERE slug = 'admin')
       OR (role_id IS NULL AND role = 'admin'))`,
			newHash, userID, tenantID)
		if err != nil {
			return fmt.Errorf("lite store: reset tenant admin password: %w", err)
		}
		if err := expectOneRow(res, "tenant admin"); err != nil {
			return err
		}
		revoked, err = deleteAllSessions(ctx, tx, userID, "")
		return err
	})
	if err != nil {
		return 0, err
	}
	return revoked, nil
}
