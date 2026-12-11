package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Media dedup index (PR14, migration 012).
//
// Mirrors Lite server/db/media-dedup-repo.ts (track: one row per media
// file path, keyed by path, with its SHA-256 so the periodic dedup job
// can find every file sharing a hash) PLUS a NOT NULL tenant_id (spec
// D15/R-T3): the primary key is (tenant_id, path) and every query
// below filters by tenant_id (spec D16/R-T4). Lite is single-tenant,
// so its path-only PK and unscoped hash lookup do not port as-is.
// Timestamps are INTEGER unix seconds (Go convention); mtime_ms keeps
// Lite's millisecond value (the sweep compares it to the file's
// mtime in ms).

// DedupFile is one media_dedup row. TenantID is the owning tenant;
// FirstSeenAt is set on insert and kept on upsert (it orders
// canonical promotion: the oldest surviving copy wins).
type DedupFile struct {
	TenantID    string
	Path        string
	SHA256      string
	SizeBytes   int64
	MtimeMs     int64
	IsCanonical bool
	FirstSeenAt time.Time
	UpdatedAt   time.Time
}

const dedupFileColumns = `
  tenant_id, path, sha256, size_bytes, mtime_ms, is_canonical, first_seen_at, updated_at`

func scanDedupFile(row *sql.Row) (*DedupFile, error) {
	var f DedupFile
	var isCanonical int
	var firstSeenAt, updatedAt int64
	err := row.Scan(&f.TenantID, &f.Path, &f.SHA256, &f.SizeBytes, &f.MtimeMs,
		&isCanonical, &firstSeenAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f.IsCanonical = isCanonical != 0
	f.FirstSeenAt = time.Unix(firstSeenAt, 0).UTC()
	f.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &f, nil
}

func scanDedupFiles(rows *sql.Rows) ([]*DedupFile, error) {
	var out []*DedupFile
	for rows.Next() {
		var f DedupFile
		var isCanonical int
		var firstSeenAt, updatedAt int64
		if err := rows.Scan(&f.TenantID, &f.Path, &f.SHA256, &f.SizeBytes, &f.MtimeMs,
			&isCanonical, &firstSeenAt, &updatedAt); err != nil {
			return nil, err
		}
		f.IsCanonical = isCanonical != 0
		f.FirstSeenAt = time.Unix(firstSeenAt, 0).UTC()
		f.UpdatedAt = time.Unix(updatedAt, 0).UTC()
		out = append(out, &f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// UpsertDedupFile inserts or refreshes one tenant's row for a path.
// ON CONFLICT keeps first_seen_at: the INSERT values carry it, but
// the DO UPDATE clause deliberately does not touch it (Lite's rule).
func (s *Store) UpsertDedupFile(ctx context.Context, tenantID string, f DedupFile) error {
	now := time.Now().UTC().Unix()
	isCanonical := 0
	if f.IsCanonical {
		isCanonical = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO media_dedup
  (tenant_id, path, sha256, size_bytes, mtime_ms, is_canonical, first_seen_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, path) DO UPDATE SET
  sha256 = excluded.sha256,
  size_bytes = excluded.size_bytes,
  mtime_ms = excluded.mtime_ms,
  is_canonical = excluded.is_canonical,
  updated_at = excluded.updated_at`,
		tenantID, f.Path, f.SHA256, f.SizeBytes, f.MtimeMs, isCanonical, now, now)
	return err
}

// FindDedupFileByPath returns one tenant's row for a path, or
// ErrNotFound — the same answer as "no such row" for another tenant's
// row (spec R-T4).
func (s *Store) FindDedupFileByPath(ctx context.Context, tenantID, path string) (*DedupFile, error) {
	return scanDedupFile(s.db.QueryRowContext(ctx, `
SELECT`+dedupFileColumns+`
FROM media_dedup WHERE tenant_id = ? AND path = ?`, tenantID, path))
}

// FindDedupFilesByHash returns one tenant's rows sharing a hash,
// ordered by path (Lite's repo order).
func (s *Store) FindDedupFilesByHash(ctx context.Context, tenantID, sha256 string) ([]*DedupFile, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT`+dedupFileColumns+`
FROM media_dedup WHERE tenant_id = ? AND sha256 = ? ORDER BY path ASC`, tenantID, sha256)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanDedupFiles(rows)
}

// FindAllDedupFiles returns every row of one tenant, ordered by path.
func (s *Store) FindAllDedupFiles(ctx context.Context, tenantID string) ([]*DedupFile, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT`+dedupFileColumns+`
FROM media_dedup WHERE tenant_id = ? ORDER BY path ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanDedupFiles(rows)
}

// DeleteDedupFileByPath drops one tenant's row for a path. It is a
// no-op (nil error) when the tenant has no such row.
func (s *Store) DeleteDedupFileByPath(ctx context.Context, tenantID, path string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM media_dedup WHERE tenant_id = ? AND path = ?`, tenantID, path)
	return err
}

// SetDedupCanonical flips one tenant's row's canonical flag.
func (s *Store) SetDedupCanonical(ctx context.Context, tenantID, path string, canonical bool) error {
	isCanonical := 0
	if canonical {
		isCanonical = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE media_dedup SET is_canonical = ?, updated_at = ? WHERE tenant_id = ? AND path = ?`,
		isCanonical, time.Now().UTC().Unix(), tenantID, path)
	return err
}
