package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Canned responses (PR8, migration 007).
//
// Mirrors Lite server/db/canned-responses-repo.ts (track A2): global
// responses for the whole team — every query below is tenant-scoped
// (spec D16/R-T4) but there is NO owner filter inside a tenant; any
// user of the tenant lists every response (Lite's GET is open to any
// logged-in user). The author is recorded for attribution only
// (created_by ON DELETE SET NULL, Lite Task 3.2/D5).

// CannedResponse is one canned_responses row. CreatedBy is nil when
// the author was deleted (or was never recorded); CreatedByName keeps
// the denormalized author name.
type CannedResponse struct {
	ID            int64
	Title         string
	Body          string
	CreatedBy     *int64
	CreatedByName string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

const cannedResponseColumns = `
  id, title, body, created_by, created_by_name, created_at, updated_at`

func scanCannedResponse(row *sql.Row) (*CannedResponse, error) {
	var r CannedResponse
	var createdBy sql.NullInt64
	var createdAt, updatedAt int64
	err := row.Scan(&r.ID, &r.Title, &r.Body, &createdBy, &r.CreatedByName, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if createdBy.Valid {
		r.CreatedBy = &createdBy.Int64
	}
	r.CreatedAt = time.Unix(createdAt, 0).UTC()
	r.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &r, nil
}

// CreateCannedResponse inserts a tenant-owned canned response.
func (s *Store) CreateCannedResponse(ctx context.Context, tenantID TenantID, title, body string, createdBy *int64, createdByName string) (*CannedResponse, error) {
	now := time.Now().UTC().Unix()
	var createdByValue any
	if createdBy != nil {
		createdByValue = *createdBy
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO canned_responses
  (title, body, created_by, created_by_name, created_at, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		title, body, createdByValue, createdByName, now, now, string(tenantID))
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.GetCannedResponse(ctx, tenantID, id)
}

// GetCannedResponse returns one response of this tenant, or
// ErrNotFound — the same answer as "no such response" for another
// tenant's row (spec R-T4).
func (s *Store) GetCannedResponse(ctx context.Context, tenantID TenantID, id int64) (*CannedResponse, error) {
	return scanCannedResponse(s.db.QueryRowContext(ctx, `
SELECT`+cannedResponseColumns+` FROM canned_responses
WHERE tenant_id = ? AND id = ?`, string(tenantID), id))
}

// ListCannedResponses returns all of the tenant's responses, oldest
// first (Lite: ORDER BY id ASC).
func (s *Store) ListCannedResponses(ctx context.Context, tenantID TenantID) ([]*CannedResponse, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT`+cannedResponseColumns+` FROM canned_responses
WHERE tenant_id = ? ORDER BY id ASC`, string(tenantID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*CannedResponse{}
	for rows.Next() {
		var r CannedResponse
		var createdBy sql.NullInt64
		var createdAt, updatedAt int64
		if err := rows.Scan(&r.ID, &r.Title, &r.Body, &createdBy, &r.CreatedByName, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		if createdBy.Valid {
			r.CreatedBy = &createdBy.Int64
		}
		r.CreatedAt = time.Unix(createdAt, 0).UTC()
		r.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		out = append(out, &r)
	}
	return out, rows.Err()
}

// UpdateCannedResponse replaces title and body (already resolved by
// the service from a partial patch) and bumps updated_at. It returns
// ErrNotFound for an unknown id or another tenant's row.
func (s *Store) UpdateCannedResponse(ctx context.Context, tenantID TenantID, id int64, title, body string) (*CannedResponse, error) {
	now := time.Now().UTC().Unix()
	res, err := s.db.ExecContext(ctx, `
UPDATE canned_responses
SET title = ?, body = ?, updated_at = ?
WHERE tenant_id = ? AND id = ?`,
		title, body, now, string(tenantID), id)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.GetCannedResponse(ctx, tenantID, id)
}

// DeleteCannedResponse drops one response of this tenant; it reports
// whether a row was deleted (false = unknown id or another tenant's
// row — never an error, so callers cannot probe tenant ownership).
func (s *Store) DeleteCannedResponse(ctx context.Context, tenantID TenantID, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"DELETE FROM canned_responses WHERE tenant_id = ? AND id = ?",
		string(tenantID), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
