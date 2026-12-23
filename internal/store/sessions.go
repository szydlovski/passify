package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Panel sessions live here, not only in a signed cookie, so one browser
// can be signed out from another and "sign out everywhere" works without
// rotating the API token. The cookie holds a random secret; only its
// SHA-256 is stored.

const sessionsSchema = `
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY, secret_hash TEXT NOT NULL UNIQUE, token_fp TEXT NOT NULL,
  who TEXT NOT NULL, method TEXT NOT NULL, ip TEXT NOT NULL DEFAULT '', user_agent TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, last_seen TEXT NOT NULL, expires_at TEXT NOT NULL);
`

type Session struct {
	ID        string    `json:"id"`
	Who       string    `json:"who"`    // email for the provider, else "password" / "token"
	Method    string    `json:"method"` // password, token, oidc
	IP        string    `json:"ip"`
	UserAgent string    `json:"userAgent"`
	CreatedAt time.Time `json:"createdAt"`
	LastSeen  time.Time `json:"lastSeen"`
	ExpiresAt time.Time `json:"expiresAt"`
	// Role is what the session may do: "admin" (everything) or "viewer"
	// (read-only: looks, never changes).
	Role string `json:"role"`
	// TokenFP ties the session to the API token it was made under: rotating
	// the token still signs everyone out.
	TokenFP string `json:"-"`
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTS(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// CreateSession stores a new session under the hash of its cookie secret.
func (s *Store) CreateSession(ctx context.Context, secretHash string, se Session) (Session, error) {
	if se.ID == "" {
		se.ID = NewID("ses")
	}
	if se.Role == "" {
		se.Role = RoleAdmin
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(id,secret_hash,token_fp,who,method,ip,user_agent,created_at,last_seen,expires_at,role)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, se.ID, secretHash, se.TokenFP, se.Who, se.Method, se.IP, se.UserAgent,
		ts(se.CreatedAt), ts(se.LastSeen), ts(se.ExpiresAt), se.Role)
	return se, err
}

const sessionCols = `id,token_fp,who,method,ip,user_agent,created_at,last_seen,expires_at,role`

func scanSession(r interface{ Scan(...any) error }) (Session, error) {
	var se Session
	var c, l, e string
	err := r.Scan(&se.ID, &se.TokenFP, &se.Who, &se.Method, &se.IP, &se.UserAgent, &c, &l, &e, &se.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return se, ErrNotFound
	}
	se.CreatedAt, se.LastSeen, se.ExpiresAt = parseTS(c), parseTS(l), parseTS(e)
	return se, err
}

// Roles for sessions and app grants.
const (
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

// DeleteSessionsByMethod signs out every session made one way (e.g. with
// the read-only token when it is rotated) and says how many it removed.
func (s *Store) DeleteSessionsByMethod(ctx context.Context, method string) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE method=?`, method)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SessionByHash finds an unexpired session by its cookie secret's hash.
func (s *Store) SessionByHash(ctx context.Context, secretHash string, now time.Time) (Session, error) {
	return scanSession(s.db.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM sessions WHERE secret_hash=? AND expires_at>?`,
		secretHash, ts(now)))
}

// SessionByID finds an unexpired session.
func (s *Store) SessionByID(ctx context.Context, id string, now time.Time) (Session, error) {
	return scanSession(s.db.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM sessions WHERE id=? AND expires_at>?`, id, ts(now)))
}

// TouchSession records that a session was used.
func (s *Store) TouchSession(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen=? WHERE id=?`, ts(at), id)
	return err
}

// Sessions lists unexpired sessions, most recently used first, and drops
// expired ones.
func (s *Store) Sessions(ctx context.Context, now time.Time) ([]Session, error) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at<=?`, ts(now))
	rows, err := s.db.QueryContext(ctx, `SELECT `+sessionCols+` FROM sessions ORDER BY last_seen DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		se, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// DeleteSession signs one session out.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSessions signs out every session but keepID ("" keeps none) and
// says how many it removed.
func (s *Store) DeleteSessions(ctx context.Context, keepID string) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id<>?`, keepID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
