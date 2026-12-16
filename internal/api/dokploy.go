package api

import (
	"context"
	"errors"
	"net/http"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Taking over what Dokploy runs on this server (see engine/takeover.go).

func (s *Server) listDokploy(w http.ResponseWriter, r *http.Request) error {
	items, err := s.eng.Dokploy(r.Context())
	if err != nil {
		return errf(409, "no_dokploy", "Passify must run on the server Dokploy runs on", "%v", err)
	}
	writeJSON(w, 200, map[string]any{"items": items})
	return nil
}

// importDokploy makes a service from something Dokploy runs, without
// touching what runs: POST {"project","environment","name"}. A project or
// environment that doesn't exist yet is created.
func (s *Server) importDokploy(w http.ResponseWriter, r *http.Request) error {
	ctx, from := r.Context(), r.PathValue("name")
	var body struct {
		Project     string `json:"project"`
		Environment string `json:"environment"`
		Name        string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	it, sp, err := s.eng.DokploySpec(ctx, from)
	if err != nil {
		return errf(422, "cant_import", "", "%v", err)
	}
	if body.Name == "" {
		body.Name = it.Suggested
	}
	if body.Environment == "" {
		body.Environment = "production"
	}
	for _, n := range []string{body.Project, body.Environment, body.Name} {
		if !spec.ValidName(n) {
			return errf(400, "invalid_name", "project, environment and name use lowercase letters, digits and dashes", "invalid name %q", n)
		}
	}
	keepSecrets(nil, sp)
	if err := validSpec(sp, body.Name); err != nil {
		return err
	}
	if err := s.domainClash(ctx, "", sp); err != nil {
		return err
	}
	p, err := s.st.Project(ctx, body.Project)
	if errors.Is(err, store.ErrNotFound) {
		p, err = s.st.CreateProject(ctx, body.Project)
	}
	if err != nil {
		return err
	}
	var env store.Environment
	for _, e := range p.Environments {
		if e.Name == body.Environment {
			env = e
		}
	}
	if env.ID == "" {
		if env, err = s.st.CreateEnvironment(ctx, p.ID, body.Environment); err != nil {
			return err
		}
	}
	if err := s.checkEnvLock(ctx, env.ID, p.Name+"."+env.Name); err != nil {
		return err
	}
	v, err := s.st.CreateService(ctx, env.ID, body.Name, actor(r), sp)
	if err != nil {
		return err
	}
	if err := s.eng.LinkDokploy(ctx, from, v.ID); err != nil {
		return err
	}
	s.log.Info("imported from Dokploy", "from", from, "service", target(v), "by", actor(r))
	writeJSON(w, 201, map[string]any{"service": s.view(v, nil), "warnings": it.Warnings})
	return nil
}

// moveDokploy takes a service over, or gives it back.
func (s *Server) moveDokploy(back bool) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx, name := r.Context(), r.PathValue("name")
		items, err := s.eng.Dokploy(ctx)
		if err != nil {
			return errf(409, "no_dokploy", "", "%v", err)
		}
		var it engine.DokployItem
		for _, x := range items {
			if x.Name == name {
				it = x
			}
		}
		if it.ServiceID == "" {
			return errf(409, "not_imported", "import it first (passify dokploy import)", "%s isn't a service in Passify yet", name)
		}
		v, err := s.loadService(ctx, it.ServiceID)
		if err != nil {
			return err
		}
		kind, rev := "take over", v.Revision
		if back {
			kind, rev = "give back", v.DeployedRevision
		}
		sp, err := s.st.Spec(ctx, v.ID, rev)
		if err != nil {
			return err
		}
		steps := engine.TakeOverSteps(sp)
		if back {
			steps = engine.GiveBackSteps(sp)
		}
		v.Spec = sp
		op, err := s.runner.Start(ctx, ops.Request{
			ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: kind, Actor: actor(r), Revision: rev,
			Steps: steps, IdemKey: r.Header.Get("Idempotency-Key"),
		}, func(ctx context.Context, rep *ops.Reporter) error {
			if back {
				return s.eng.GiveBack(ctx, rep, v, sp)
			}
			return s.eng.TakeOver(ctx, rep, v, sp, rev)
		})
		if err != nil {
			return err
		}
		writeJSON(w, 202, op)
		return nil
	}
}
