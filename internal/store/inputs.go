package store

import (
	"context"
	"errors"
	"maps"
)

// Inputs are project variables declared without a value: a name and a short
// description of where the value comes from. A service that references an
// input with no value in its environment can't deploy until someone fills
// it in.
type Input struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Actor       string `json:"actor,omitempty"`
	CreatedAt   string `json:"createdAt,omitempty"`
}

func (s *Store) Inputs(ctx context.Context, projectID string) (map[string]Input, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name,description,actor,created_at FROM var_inputs WHERE project_id=?`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Input{}
	for rows.Next() {
		var in Input
		if err := rows.Scan(&in.Name, &in.Description, &in.Actor, &in.CreatedAt); err != nil {
			return nil, err
		}
		out[in.Name] = in
	}
	return out, rows.Err()
}

// SetInput declares an input or changes its description.
func (s *Store) SetInput(ctx context.Context, projectID, name, description, actor string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO var_inputs(project_id,name,description,actor,created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(project_id,name) DO UPDATE SET description=excluded.description`, projectID, name, description, actor, now())
	return err
}

// DeleteInput removes the declaration; values already set stay.
func (s *Store) DeleteInput(ctx context.Context, projectID, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM var_inputs WHERE project_id=? AND name=?`, projectID, name)
	return err
}

// PatchEnvVars sets and removes some shared variables, leaving the rest, as
// one new revision. Unlike SetEnvVars it needs no revision: it only touches
// the names it is given.
func (s *Store) PatchEnvVars(ctx context.Context, envID, actor string, set map[string]string, unset []string) (EnvVars, error) {
	for try := 0; ; try++ {
		cur, err := s.EnvVars(ctx, envID)
		if err != nil {
			return cur, err
		}
		next := maps.Clone(cur.Vars)
		maps.Copy(next, set)
		for _, k := range unset {
			delete(next, k)
		}
		saved, err := s.SetEnvVars(ctx, envID, cur.Revision, actor, next)
		if !errors.Is(err, ErrStale) || try == 100 {
			return saved, err
		}
	}
}

// Fingerprint is a short keyed hash of a value, so two values can be
// compared without showing either.
func (s *Store) Fingerprint(v string) string { return s.box.Fingerprint([]byte(v)) }
