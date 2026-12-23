package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
)

// Shared variables belong to an environment. Services use them as
// ${{env.NAME}}; every change is kept as a revision, like specs.

type EnvVars struct {
	EnvID     string            `json:"environmentId"`
	Revision  int               `json:"revision"` // 0 = never set
	Vars      map[string]string `json:"vars"`
	Actor     string            `json:"actor,omitempty"`
	UpdatedAt string            `json:"updatedAt,omitempty"`
}

// EnvVarRevision is one saved version, for the activity feed.
type EnvVarRevision struct {
	EnvVars
	Previous map[string]string `json:"-"`
}

func (s *Store) EnvVars(ctx context.Context, envID string) (EnvVars, error) {
	out := EnvVars{EnvID: envID, Vars: map[string]string{}}
	var sealed string
	err := s.db.QueryRowContext(ctx, `SELECT revision,sealed,actor,created_at FROM env_vars WHERE env_id=? ORDER BY revision DESC LIMIT 1`, envID).
		Scan(&out.Revision, &sealed, &out.Actor, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	return out, s.openVars(sealed, &out.Vars)
}

func (s *Store) openVars(sealed string, into *map[string]string) error {
	raw, err := s.box.Unseal(sealed)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// SetEnvVars stores vars as a new revision unless nothing changed.
// expectRev guards against overwriting someone else's edit (-1 = don't check).
func (s *Store) SetEnvVars(ctx context.Context, envID string, expectRev int, actor string, vars map[string]string) (EnvVars, error) {
	cur, err := s.EnvVars(ctx, envID)
	if err != nil {
		return cur, err
	}
	if expectRev >= 0 && expectRev != cur.Revision {
		return cur, ErrStale
	}
	if vars == nil {
		vars = map[string]string{}
	}
	if maps.Equal(cur.Vars, vars) {
		return cur, nil
	}
	raw, _ := json.Marshal(vars)
	next := EnvVars{EnvID: envID, Revision: cur.Revision + 1, Vars: vars, Actor: actor, UpdatedAt: now()}
	_, err = s.db.ExecContext(ctx, `INSERT INTO env_vars(env_id,revision,sealed,actor,created_at) VALUES(?,?,?,?,?)`,
		envID, next.Revision, s.box.Seal(raw), actor, next.UpdatedAt)
	if isUnique(err) {
		return cur, ErrStale // somebody else saved this revision just now
	}
	return next, err
}

// EnvVarHistory returns the latest revisions, newest first, each with the
// one before it so a caller can say what changed.
func (s *Store) EnvVarHistory(ctx context.Context, envID string, limit int) ([]EnvVarRevision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT revision,sealed,actor,created_at FROM env_vars WHERE env_id=? ORDER BY revision DESC LIMIT ?`, envID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []EnvVarRevision
	for rows.Next() {
		var r EnvVarRevision
		var sealed string
		r.EnvID = envID
		if err := rows.Scan(&r.Revision, &sealed, &r.Actor, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Vars = map[string]string{}
		if err := s.openVars(sealed, &r.Vars); err != nil {
			return nil, err
		}
		all = append(all, r)
	}
	for i := range all {
		if i+1 < len(all) {
			all[i].Previous = all[i+1].Vars
		} else {
			all[i].Previous = map[string]string{}
		}
	}
	if len(all) > limit {
		all = all[:limit]
	}
	return all, rows.Err()
}

// Environment looks one up by id.
func (s *Store) Environment(ctx context.Context, id string) (Environment, error) {
	e, err := scanEnv(s.db.QueryRowContext(ctx, `SELECT `+envCols+` FROM environments WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	return e, err
}
