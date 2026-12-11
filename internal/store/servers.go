package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Remote servers: other machines whose passifyd runs as an agent and
// reports to this one. The local server is not stored; it is always "local".

const serversSchema = `
CREATE TABLE IF NOT EXISTS servers (
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, token_hash TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL, last_seen TEXT NOT NULL DEFAULT '', info TEXT NOT NULL DEFAULT '{}');
`

// RemoteServer is a server that reports as an agent.
type RemoteServer struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	CreatedAt time.Time       `json:"createdAt"`
	LastSeen  time.Time       `json:"lastSeen,omitzero"`
	Info      json.RawMessage `json:"info"`
}

func (s *Store) CreateServer(ctx context.Context, name, tokenHash string) (RemoteServer, error) {
	r := RemoteServer{ID: NewID("srv"), Name: name, CreatedAt: time.Now().UTC(), Info: json.RawMessage("{}")}
	_, err := s.db.ExecContext(ctx, `INSERT INTO servers(id,name,token_hash,created_at) VALUES(?,?,?,?)`,
		r.ID, name, tokenHash, r.CreatedAt.Format(time.RFC3339Nano))
	if isUnique(err) {
		return r, ErrConflict
	}
	return r, err
}

const serverCols = `id, name, created_at, last_seen, info`

func scanServer(row interface{ Scan(...any) error }) (RemoteServer, error) {
	var r RemoteServer
	var created, seen, info string
	if err := row.Scan(&r.ID, &r.Name, &created, &seen, &info); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, ErrNotFound
		}
		return r, err
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	r.LastSeen, _ = time.Parse(time.RFC3339Nano, seen)
	r.Info = json.RawMessage(info)
	return r, nil
}

func (s *Store) RemoteServers(ctx context.Context) ([]RemoteServer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+serverCols+` FROM servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RemoteServer{}
	for rows.Next() {
		r, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) RemoteServer(ctx context.Context, id string) (RemoteServer, error) {
	return scanServer(s.db.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE id=?`, id))
}

// ServerByToken finds the server an agent token belongs to.
func (s *Store) ServerByToken(ctx context.Context, tokenHash string) (RemoteServer, error) {
	return scanServer(s.db.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE token_hash=?`, tokenHash))
}

// TouchServer records a report: when, and what the agent said about itself.
func (s *Store) TouchServer(ctx context.Context, id string, info json.RawMessage) error {
	if len(info) == 0 {
		info = json.RawMessage("{}")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET last_seen=?, info=? WHERE id=?`, now(), string(info), id)
	return err
}

// DeleteServer forgets a server and its metrics.
func (s *Store) DeleteServer(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM servers WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM metrics WHERE server=?`, id)
	return err
}
