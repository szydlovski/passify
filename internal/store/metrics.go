package store

import (
	"context"
	"time"
)

// Server metrics: one JSON sample per row, at two resolutions (res in
// seconds: 15 for raw samples kept about a day, 300 for 5-minute averages
// kept 30 days). See internal/metrics.

const metricsSchema = `
CREATE TABLE IF NOT EXISTS metrics (
  res INTEGER NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(res, ts));
`

// SaveMetric stores one sample.
func (s *Store) SaveMetric(ctx context.Context, res int, ts time.Time, data []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO metrics(res,ts,data) VALUES(?,?,?)`, res, ts.Unix(), string(data))
	return err
}

// Metrics returns the samples of one resolution in [from, to], oldest first.
func (s *Store) Metrics(ctx context.Context, res int, from, to time.Time) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM metrics WHERE res=? AND ts>=? AND ts<=? ORDER BY ts`, res, from.Unix(), to.Unix())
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

// PruneMetrics drops samples of a resolution older than before.
func (s *Store) PruneMetrics(ctx context.Context, res int, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM metrics WHERE res=? AND ts<?`, res, before.Unix())
	return err
}
