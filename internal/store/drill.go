package store

import (
	"context"
	"database/sql"
	"fmt"

	"passify/internal/secret"
)

// Inspection is what a restored copy of Passify's database holds.
type Inspection struct {
	Projects int `json:"projects"`
	Services int `json:"services"`
	// Secrets is how many sealed values (service specs, variables) the
	// restored master key opened.
	Secrets int `json:"secrets"`
}

// InspectFile checks a restored database: SQLite's integrity check, then
// every sealed service spec and variable set must open with box (the
// master key restored next to it). It never writes to the file.
func InspectFile(ctx context.Context, path string, box *secret.Box) (Inspection, error) {
	var in Inspection
	if err := CheckFile(ctx, path); err != nil {
		return in, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return in, err
	}
	defer db.Close()
	if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM projects), (SELECT COUNT(*) FROM services)`).Scan(&in.Projects, &in.Services); err != nil {
		return in, fmt.Errorf("read projects: %w", err)
	}
	for _, q := range []string{`SELECT sealed FROM service_specs`, `SELECT sealed FROM env_vars`} {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return in, err
		}
		for rows.Next() {
			var sealed string
			if err := rows.Scan(&sealed); err != nil {
				rows.Close()
				return in, err
			}
			if _, err := box.Unseal(sealed); err != nil {
				rows.Close()
				return in, fmt.Errorf("the restored master key doesn't open a stored secret: %w", err)
			}
			in.Secrets++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return in, err
		}
	}
	return in, nil
}
