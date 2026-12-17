package api

import (
	"net/http"
	"slices"
	"strings"

	"passify/internal/backup"
	"passify/internal/engine"
	"passify/internal/spec"
	"passify/internal/store"
)

// Databases inside compose stacks (see engine/composedb.go): listed, and
// adopted for logical backups one compose service at a time.

func (s *Server) composeService(r *http.Request) (store.Service, error) {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return v, err
	}
	if v.Kind != spec.KindCompose {
		return v, errf(400, "invalid", "database services back up their databases already", "%s is not a compose stack", target(v))
	}
	rev := v.DeployedRevision
	if rev == 0 {
		rev = v.Revision
	}
	if v.Spec, err = s.st.Spec(r.Context(), v.ID, rev); err != nil {
		return v, err
	}
	return v, nil
}

// listComposeDatabases: GET /api/v1/services/{id}/databases
func (s *Server) listComposeDatabases(w http.ResponseWriter, r *http.Request) error {
	v, err := s.composeService(r)
	if err != nil {
		return err
	}
	found, err := s.eng.ComposeDatabases(r.Context(), v)
	if err != nil {
		return err
	}
	if found == nil {
		found = []engine.ComposeDB{}
	}
	writeJSON(w, 200, map[string]any{"databases": found})
	return nil
}

// adoptComposeDatabase: PUT /api/v1/services/{id}/databases/{name}
// {"adopted": true|false}. Adopting turns on daily logical backups of its
// databases (the service's policy gains them and drops their data volumes);
// releasing takes them out of the policy again.
func (s *Server) adoptComposeDatabase(w http.ResponseWriter, r *http.Request) error {
	v, err := s.composeService(r)
	if err != nil {
		return err
	}
	var req struct {
		Adopted bool `json:"adopted"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	name := r.PathValue("name")
	if err := s.eng.SetAdopted(r.Context(), v, name, req.Adopted); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	if s.backups != nil {
		if err := s.adoptPolicy(r, v, name, req.Adopted); err != nil {
			s.log.Warn("backup policy after adoption", "service", target(v), "err", err)
		}
		s.notify("backups")
	}
	s.log.Info("compose database adoption", "service", target(v), "compose", name, "adopted", req.Adopted, "by", actor(r))
	return s.listComposeDatabases(w, r)
}

func (s *Server) adoptPolicy(r *http.Request, v store.Service, name string, adopted bool) error {
	ctx := r.Context()
	cfg, err := s.backups.AppConfig(ctx)
	if err != nil {
		return err
	}
	p := backup.Policy{ServiceID: v.ID, Enabled: true, Hour: 2}
	for _, x := range cfg.Policies {
		if x.ServiceID == v.ID {
			p = x
		}
	}
	have, err := s.backups.BackupableOf(ctx, v)
	if err != nil {
		return err
	}
	p.Databases = slices.DeleteFunc(p.Databases, func(db string) bool { return strings.HasPrefix(db, name+"/") })
	if adopted {
		for _, db := range have.Databases {
			if strings.HasPrefix(db, name+"/") {
				p.Databases = append(p.Databases, db)
			}
		}
	}
	// Volumes now covered by the dump (or gone) drop out of the policy.
	p.Volumes = slices.DeleteFunc(p.Volumes, func(vol string) bool { _, ok := have.Volumes[vol]; return !ok })
	p.SQLite = slices.DeleteFunc(p.SQLite, func(f string) bool { _, _, err := have.SQLite(f); return err != nil })
	_, err = s.backups.SetPolicy(ctx, p)
	return err
}
