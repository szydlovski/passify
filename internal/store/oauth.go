package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Connected apps: MCP clients (Claude, other assistants) that registered
// themselves over OAuth and were approved by someone signed in to the panel.
// A grant holds one access token and one refresh token; only their SHA-256
// is stored, and both rotate on every refresh.

const oauthSchema = `
CREATE TABLE IF NOT EXISTS oauth_clients (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, redirect_uris TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS oauth_grants (
  id TEXT PRIMARY KEY, client_id TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
  who TEXT NOT NULL, token_fp TEXT NOT NULL,
  access_hash TEXT NOT NULL UNIQUE, access_expires TEXT NOT NULL,
  refresh_hash TEXT NOT NULL UNIQUE, expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL, last_used TEXT NOT NULL);
`

// OAuthClient is an app that registered itself (dynamic client registration).
type OAuthClient struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirectUris"`
	CreatedAt    time.Time `json:"createdAt"`
}

// OAuthGrant is one approval of an app: what the panel lists under
// connected apps.
type OAuthGrant struct {
	ID         string    `json:"id"`
	ClientID   string    `json:"clientId"`
	ClientName string    `json:"clientName"`
	Who        string    `json:"who"` // who approved it, as their session says
	CreatedAt  time.Time `json:"createdAt"`
	LastUsed   time.Time `json:"lastUsed"`
	ExpiresAt  time.Time `json:"expiresAt"` // when the refresh token runs out
	TokenFP    string    `json:"-"`
	// Audience is what the tokens open: "mcp" (only /mcp, secrets hidden) or
	// "api" (the whole API, like the panel: the CLI).
	Audience string `json:"audience"`
	// Role is what the app may do: "admin" or "viewer" (read-only).
	Role string `json:"role"`
	// AccessExpires is when the current access token stops working.
	AccessExpires time.Time `json:"-"`
}

// CreateOAuthClient registers an app. Registrations nobody approved within a
// day are dropped, so open registration can't fill the table.
func (s *Store) CreateOAuthClient(ctx context.Context, c OAuthClient) (OAuthClient, error) {
	if c.ID == "" {
		c.ID = NewID("app")
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM oauth_clients WHERE created_at<? AND id NOT IN (SELECT client_id FROM oauth_grants)`,
		ts(time.Now().Add(-24*time.Hour)))
	uris, _ := json.Marshal(c.RedirectURIs)
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_clients(id,name,redirect_uris,created_at) VALUES(?,?,?,?)`,
		c.ID, c.Name, string(uris), ts(c.CreatedAt))
	return c, err
}

// PendingOAuthClients counts registrations without an approval yet.
func (s *Store) PendingOAuthClients(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_clients WHERE id NOT IN (SELECT client_id FROM oauth_grants)`).Scan(&n)
	return n, err
}

func (s *Store) OAuthClient(ctx context.Context, id string) (OAuthClient, error) {
	var c OAuthClient
	var uris, created string
	err := s.db.QueryRowContext(ctx, `SELECT id,name,redirect_uris,created_at FROM oauth_clients WHERE id=?`, id).
		Scan(&c.ID, &c.Name, &uris, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	_ = json.Unmarshal([]byte(uris), &c.RedirectURIs)
	c.CreatedAt = parseTS(created)
	return c, nil
}

// CreateOAuthGrant stores an approval with the hashes of its first tokens.
func (s *Store) CreateOAuthGrant(ctx context.Context, g OAuthGrant, accessHash, refreshHash string) (OAuthGrant, error) {
	if g.ID == "" {
		g.ID = NewID("grt")
	}
	if g.Audience == "" {
		g.Audience = "mcp"
	}
	if g.Role == "" {
		g.Role = RoleAdmin
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_grants(id,client_id,who,token_fp,access_hash,access_expires,refresh_hash,expires_at,created_at,last_used,audience,role)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, g.ID, g.ClientID, g.Who, g.TokenFP, accessHash, ts(g.AccessExpires), refreshHash,
		ts(g.ExpiresAt), ts(g.CreatedAt), ts(g.LastUsed), g.Audience, g.Role)
	return g, err
}

const grantCols = `g.id,g.client_id,c.name,g.who,g.token_fp,g.created_at,g.last_used,g.expires_at,g.access_expires,g.audience,g.role`

func scanGrant(r interface{ Scan(...any) error }) (OAuthGrant, error) {
	var g OAuthGrant
	var c, l, e, a string
	err := r.Scan(&g.ID, &g.ClientID, &g.ClientName, &g.Who, &g.TokenFP, &c, &l, &e, &a, &g.Audience, &g.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	g.CreatedAt, g.LastUsed, g.ExpiresAt, g.AccessExpires = parseTS(c), parseTS(l), parseTS(e), parseTS(a)
	return g, err
}

// GrantByAccess finds the grant an unexpired access token belongs to.
func (s *Store) GrantByAccess(ctx context.Context, accessHash string, now time.Time) (OAuthGrant, error) {
	return scanGrant(s.db.QueryRowContext(ctx, `SELECT `+grantCols+` FROM oauth_grants g JOIN oauth_clients c ON c.id=g.client_id
		WHERE g.access_hash=? AND g.access_expires>?`, accessHash, ts(now)))
}

// GrantByRefresh finds the grant an unexpired refresh token belongs to.
func (s *Store) GrantByRefresh(ctx context.Context, refreshHash string, now time.Time) (OAuthGrant, error) {
	return scanGrant(s.db.QueryRowContext(ctx, `SELECT `+grantCols+` FROM oauth_grants g JOIN oauth_clients c ON c.id=g.client_id
		WHERE g.refresh_hash=? AND g.expires_at>?`, refreshHash, ts(now)))
}

// RotateOAuthGrant replaces a grant's tokens, but only if oldRefresh is still
// its refresh token: two refreshes racing with one token can't both win.
func (s *Store) RotateOAuthGrant(ctx context.Context, id, oldRefresh, accessHash string, accessExp time.Time, refreshHash string, exp time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE oauth_grants SET access_hash=?, access_expires=?, refresh_hash=?, expires_at=?, last_used=?
		WHERE id=? AND refresh_hash=?`, accessHash, ts(accessExp), refreshHash, ts(exp), now(), id, oldRefresh)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchOAuthGrant records that a grant's access token was used.
func (s *Store) TouchOAuthGrant(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE oauth_grants SET last_used=? WHERE id=?`, ts(at), id)
	return err
}

// OAuthGrants lists live approvals, most recently used first, and drops
// expired ones.
func (s *Store) OAuthGrants(ctx context.Context, now time.Time) ([]OAuthGrant, error) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE expires_at<=?`, ts(now))
	rows, err := s.db.QueryContext(ctx, `SELECT `+grantCols+` FROM oauth_grants g JOIN oauth_clients c ON c.id=g.client_id ORDER BY g.last_used DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OAuthGrant{}
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// DeleteOAuthGrant disconnects an app: both its tokens stop working.
func (s *Store) DeleteOAuthGrant(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteOAuthGrantByToken revokes the grant either token belongs to (RFC 7009).
func (s *Store) DeleteOAuthGrantByToken(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE access_hash=? OR refresh_hash=?`, hash, hash)
	return err
}

// DeleteOAuthGrantsByWho disconnects every app one sign-in approved (e.g.
// the read-only token's, when it is rotated).
func (s *Store) DeleteOAuthGrantsByWho(ctx context.Context, who string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE who=?`, who)
	return err
}
