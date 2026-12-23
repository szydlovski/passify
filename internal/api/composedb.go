package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"passify/internal/backup"
	"passify/internal/engine"
	"passify/internal/ops"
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
	writeJSON(w, 200, map[string]any{"databases": found, "moving": s.eng.Converting(r.Context(), v.ID)})
	return nil
}

// moveComposeDatabase: POST /api/v1/services/{id}/databases/{name}/move
// {"name": "shop-db", "plan": true}. Moves a stack's database, with its
// data, into a database service of its own; with plan it only says what
// would happen.
func (s *Server) moveComposeDatabase(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var req struct {
		Name string `json:"name"`
		Plan bool   `json:"plan"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	service := r.PathValue("name")
	if req.Name == "" {
		req.Name = strings.Trim(strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(v.Name+"-"+service)), "-")
	}
	if !spec.ValidName(req.Name) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid service name %q", req.Name)
	}
	if err := s.checkEnvLock(r.Context(), v.EnvID, v.Project+"."+v.Environment); err != nil {
		return err
	}
	have, err := s.st.Services(r.Context(), store.ServiceFilter{ProjectID: v.ProjectID})
	if err != nil {
		return err
	}
	if slices.ContainsFunc(have, func(o store.Service) bool { return o.EnvID == v.EnvID && o.Name == req.Name }) {
		return errf(409, "exists", `choose another with "name"`, "%s.%s already has a service %s", v.Project, v.Environment, req.Name)
	}
	if busy := s.runner.Busy(v.ID); busy != "" {
		op, _ := s.st.Op(r.Context(), busy)
		return &ops.BusyError{Op: op}
	}
	p, err := s.eng.PlanConvert(r.Context(), v, service, req.Name)
	if err != nil {
		return errf(422, "cannot_move", "", "%v", err)
	}
	if req.Plan {
		writeJSON(w, 200, p)
		return nil
	}
	who := actor(r)
	db, err := s.st.CreateService(r.Context(), v.EnvID, req.Name, who, p.Spec)
	if err != nil {
		return err
	}
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "move database " + service, Actor: who, Revision: v.Revision,
		Steps: engine.ConvertSteps(p), IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		return s.eng.ConvertDatabase(ctx, rep, v, db, p, who)
	})
	if err != nil {
		_ = s.st.DeleteService(context.WithoutCancel(r.Context()), db.ID)
		return err
	}
	writeJSON(w, 202, op)
	return nil
}

// cancelComposeMove: DELETE /api/v1/services/{id}/databases/{name}/move
// starts a stack that waits for its changed file as it was.
func (s *Server) cancelComposeMove(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	c := s.eng.Converting(r.Context(), v.ID)
	if c == nil || c.Service != r.PathValue("name") {
		return errf(404, "not_found", "", "%s is not being moved out of %s", r.PathValue("name"), target(v))
	}
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "cancel moving " + c.Service, Actor: actor(r), Revision: v.Revision,
		IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error { return s.eng.CancelConvert(ctx, rep, v.ID) })
	if err != nil {
		return err
	}
	writeJSON(w, 202, op)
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
	return s.setComposePolicy(r.Context(), v, name, adopted)
}

func (s *Server) setComposePolicy(ctx context.Context, v store.Service, name string, adopted bool) error {
	p, _, err := s.policyOf(ctx, v.ID)
	if err != nil {
		return err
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

// policyOf is a service's backup policy, and whether it has one.
func (s *Server) policyOf(ctx context.Context, id string) (backup.Policy, bool, error) {
	cfg, err := s.backups.AppConfig(ctx)
	for _, p := range cfg.Policies {
		if p.ServiceID == id {
			return p, true, err
		}
	}
	return backup.Policy{ServiceID: id, Enabled: true, Hour: 2}, false, err
}

// databaseMoved hands a stack's backups of a database on to the service the
// database moved into, so that it doesn't go without.
func (s *Server) databaseMoved(ctx context.Context, stackID, name, dbID string) {
	if err := s.moveDatabasePolicy(ctx, stackID, name, dbID); err != nil {
		s.log.Warn("backup policy after moving a database", "service", stackID, "compose", name, "err", err)
	}
	s.notify("backups")
}

func (s *Server) moveDatabasePolicy(ctx context.Context, stackID, name, dbID string) error {
	stack, err := s.loadService(ctx, stackID)
	if err != nil {
		return err
	}
	adopted := slices.Contains(s.eng.Adopted(ctx, stackID), name)
	if adopted {
		if err := s.eng.SetAdopted(ctx, stack, name, false); err != nil {
			return err
		}
	}
	if s.backups == nil {
		return nil
	}
	was, ok, err := s.policyOf(ctx, stackID)
	if err != nil || !ok {
		return err
	}
	// The new one first: a stack that can't be read now keeps its old
	// policy, which then reports the missing database.
	db, err := s.loadService(ctx, dbID)
	if err != nil {
		return err
	}
	have, err := s.backups.BackupableOf(ctx, db)
	if err != nil {
		return err
	}
	if adopted || len(was.Volumes) > 0 {
		if _, err := s.backups.SetPolicy(ctx, backup.Policy{ServiceID: dbID, Enabled: was.Enabled, Hour: was.Hour, Databases: have.Databases, Targets: was.Targets}); err != nil {
			return err
		}
	}
	return s.setComposePolicy(ctx, stack, name, false)
}
