package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Server metrics: one JSON sample per row and server ("local", or a
// remote server's id), at two resolutions (res in seconds: 15 for raw
// samples kept about a day, 300 for 5-minute averages kept 30 days). See
// internal/metrics.

const metricsSchema = `
CREATE TABLE IF NOT EXISTS metrics (
  server TEXT NOT NULL DEFAULT 'local', res INTEGER NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL,
  PRIMARY KEY(server, res, ts));
`

// migrateMetrics moves a v0.3 metrics table (no server column) aside, so
// the new one is created and the samples copied into it as the local
// server's.
func migrateMetrics(db *sql.DB) (copy func() error, err error) {
	_, err = db.Exec(`SELECT server FROM metrics LIMIT 0`)
	if err == nil || !strings.Contains(err.Error(), "no such column") {
		return func() error { return nil }, nil // new, or no table yet
	}
	if _, err := db.Exec(`ALTER TABLE metrics RENAME TO metrics_v03`); err != nil {
		return nil, err
	}
	return func() error {
		if _, err := db.Exec(`INSERT OR IGNORE INTO metrics(server,res,ts,data) SELECT 'local',res,ts,data FROM metrics_v03`); err != nil {
			return err
		}
		_, err := db.Exec(`DROP TABLE metrics_v03`)
		return err
	}, nil
}

// SaveMetric stores one sample of a server.
func (s *Store) SaveMetric(ctx context.Context, server string, res int, ts time.Time, data []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO metrics(server,res,ts,data) VALUES(?,?,?,?)`, server, res, ts.Unix(), string(data))
	return err
}

// Metrics returns a server's samples of one resolution in [from, to],
// oldest first.
func (s *Store) Metrics(ctx context.Context, server string, res int, from, to time.Time) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM metrics WHERE server=? AND res=? AND ts>=? AND ts<=? ORDER BY ts`, server, res, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, []byte(d))
	}
	return out, rows.Err()
}

// PruneMetrics drops samples of a resolution older than before, for every
// server.
func (s *Store) PruneMetrics(ctx context.Context, res int, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM metrics WHERE res=? AND ts<?`, res, before.Unix())
	return err
}
