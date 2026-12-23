package store

import (
	"context"
	"database/sql"
	"errors"
)

// Backup history: one row per run, its details as sealed JSON (package
// backup owns their shape). Kept apart from the settings so that a run can
// stay listed for as long as one of its copies exists.
const backupRunsSchema = `
CREATE TABLE IF NOT EXISTS backup_runs (
  kind TEXT NOT NULL, id TEXT NOT NULL, sealed TEXT NOT NULL,
  PRIMARY KEY(kind, id));
`

// SaveBackupRun creates or replaces a run.
func (s *Store) SaveBackupRun(ctx context.Context, kind, id string, body []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO backup_runs(kind, id, sealed) VALUES(?, ?, ?)
		ON CONFLICT(kind, id) DO UPDATE SET sealed=excluded.sealed`, kind, id, s.box.Seal(body))
	return err
}

// BackupRun returns one run.
func (s *Store) BackupRun(ctx context.Context, kind, id string) ([]byte, error) {
	var sealed string
	err := s.db.QueryRowContext(ctx, `SELECT sealed FROM backup_runs WHERE kind=? AND id=?`, kind, id).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.box.Unseal(sealed)
}

// BackupRuns lists runs, newest first: those before the id given ("": from
// the newest), at most limit (0: all).
func (s *Store) BackupRuns(ctx context.Context, kind, before string, limit int) ([][]byte, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT sealed FROM backup_runs WHERE kind=? AND (?='' OR id<?) ORDER BY id DESC LIMIT ?`, kind, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var sealed string
		if err := rows.Scan(&sealed); err != nil {
			return nil, err
		}
		b, err := s.box.Unseal(sealed)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteBackupRun forgets a run.
func (s *Store) DeleteBackupRun(ctx context.Context, kind, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM backup_runs WHERE kind=? AND id=?`, kind, id)
	return err
}
