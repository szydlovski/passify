package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

var varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *Server) environment(ctx context.Context, projectRef, env string) (store.Project, store.Environment, error) {
	p, err := s.st.Project(ctx, projectRef)
	if err != nil {
		return p, store.Environment{}, err
	}
	for _, e := range p.Environments {
		if e.Name == env || e.ID == env {
			return p, e, nil
		}
	}
	return p, store.Environment{}, errf(404, "not_found", "", "environment %q not found in %s", env, p.Name)
}

// envVarsView adds which services use each shared variable, so the panel
// can say what a change will affect.
type envVarsView struct {
	store.EnvVars
	UsedBy map[string][]string `json:"usedBy"` // variable -> service names
}

func (s *Server) envVarsView(ctx context.Context, ev store.EnvVars) envVarsView {
	v := envVarsView{EnvVars: ev, UsedBy: map[string][]string{}}
	list, _ := s.st.Services(ctx, store.ServiceFilter{EnvID: ev.EnvID})
	for _, o := range list {
		full, err := s.st.Service(ctx, o.ID)
		if err != nil || full.Spec == nil {
			continue
		}
		texts := []map[string]string{full.Spec.Env}
		if full.Spec.Build != nil {
			texts = append(texts, full.Spec.Build.Args, full.Spec.Build.Secrets)
		}
		seen := map[string]bool{}
		for _, m := range texts {
			for _, val := range m {
				for name := range ev.Vars {
					if !seen[name] && strings.Contains(val, "env."+name) && refUses(val, name) {
						seen[name] = true
						v.UsedBy[name] = append(v.UsedBy[name], o.Name)
					}
				}
			}
		}
	}
	for k := range v.UsedBy {
		sort.Strings(v.UsedBy[k])
	}
	return v
}

func refUses(val, name string) bool {
	return regexp.MustCompile(`\$\{\{\s*env\.` + regexp.QuoteMeta(name) + `\s*\}\}`).MatchString(val)
}

func (s *Server) getEnvVars(w http.ResponseWriter, r *http.Request) error {
	_, e, err := s.environment(r.Context(), r.PathValue("ref"), r.PathValue("env"))
	if err != nil {
		return err
	}
	ev, err := s.st.EnvVars(r.Context(), e.ID)
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.envVarsView(r.Context(), ev))
	return nil
}

// putEnvVars replaces the shared variables. Services see the change on
// their next deploy; the response lists which ones use the changed names.
func (s *Server) putEnvVars(w http.ResponseWriter, r *http.Request) error {
	_, e, err := s.environment(r.Context(), r.PathValue("ref"), r.PathValue("env"))
	if err != nil {
		return err
	}
	var body struct {
		Vars     map[string]string `json:"vars"`
		Revision *int              `json:"revision"` // the revision you edited; omit to skip the check
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	var bad []string
	for k := range body.Vars {
		if !varName.MatchString(k) {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return errf(422, "invalid_name", "names use letters, digits and _, and don't start with a digit", "invalid variable names: %s", strings.Join(bad, ", "))
	}
	expect := -1
	if body.Revision != nil {
		expect = *body.Revision
	}
	before, err := s.st.EnvVars(r.Context(), e.ID)
	if err != nil {
		return err
	}
	ev, err := s.st.SetEnvVars(r.Context(), e.ID, expect, actor(r), body.Vars)
	if err != nil {
		return err
	}
	view := s.envVarsView(r.Context(), ev)
	changed := map[string]bool{}
	for k, v := range before.Vars {
		if nv, ok := ev.Vars[k]; !ok || nv != v {
			changed[k] = true
		}
	}
	for k := range ev.Vars {
		if _, ok := before.Vars[k]; !ok {
			changed[k] = true
		}
	}
	affected := map[string]bool{}
	for k := range changed {
		for _, svc := range view.UsedBy[k] {
			affected[svc] = true
		}
	}
	names := make([]string, 0, len(affected))
	for k := range affected {
		names = append(names, k)
	}
	sort.Strings(names)
	s.notify("activity")
	writeJSON(w, 200, map[string]any{"variables": view, "redeploy": names})
	return nil
}

// serviceRefs lists the references in a service's variables and whether
// each resolves, without any values.
func (s *Server) serviceRefs(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	refs, err := s.eng.Refs(r.Context(), v.EnvID, refVars(v.Spec))
	if err != nil {
		return err
	}
	writeJSON(w, 200, refs)
	return nil
}

// refVars is every value of sp that may hold references: variables,
// build arguments and build secrets.
func refVars(sp *spec.Service) map[string]string {
	all := map[string]string{}
	if sp == nil {
		return all
	}
	for k, val := range sp.Env {
		all[k] = val
	}
	if sp.Build != nil {
		for k, val := range sp.Build.Args {
			all["build.args."+k] = val
		}
		for k, val := range sp.Build.Secrets {
			all["build.secrets."+k] = val
		}
	}
	return all
}

// brokenRefs lists the references in sp that don't resolve in the
// environment, as "VAR: ${{ref}}: why". Missing shared variables are left
// to the inputs check, which says how to fill them in.
func (s *Server) brokenRefs(ctx context.Context, envID string, sp *spec.Service) []string {
	refs, err := s.eng.Refs(ctx, envID, refVars(sp))
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range refs {
		if r.OK || strings.HasPrefix(r.Ref, "env.") {
			continue
		}
		out = append(out, fmt.Sprintf("%s: ${{%s}}: %s", r.Var, r.Ref, r.Err))
	}
	return out
}

// notify tells open panels that something other than a service changed.
func (s *Server) notify(kind string) { s.hub.Publish(ops.Event{Type: kind}) }
