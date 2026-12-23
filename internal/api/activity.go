package api

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"passify/internal/spec"
	"passify/internal/store"
)

// ActivityItem is one saved change to a service's settings.
type ActivityItem struct {
	ServiceID   string        `json:"serviceId"`
	Service     string        `json:"service"`
	Environment string        `json:"environment"`
	Revision    int           `json:"revision"`
	Actor       string        `json:"actor"`
	CreatedAt   string        `json:"createdAt"`
	Created     bool          `json:"created"`
	Summary     string        `json:"summary"`
	Changes     []spec.Change `json:"changes"`
	Deployed    bool          `json:"deployed"`
	// Kind is "service" for a service's settings, "variables" for the
	// environment's shared variables.
	Kind string `json:"kind"`
}

// projectActivity lists settings changes across a project's services,
// newest first, each with the diff against the revision before it (secret
// values masked).
func (s *Server) projectActivity(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := s.st.Project(ctx, r.PathValue("ref"))
	if err != nil {
		return err
	}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{ProjectID: p.ID})
	if err != nil {
		return err
	}
	out := []ActivityItem{}
	for _, v := range svcs {
		revs, err := s.st.Revisions(ctx, v.ID)
		if err != nil {
			return err
		}
		// Only the latest 30 per service: activity is for "what changed lately".
		if len(revs) > 30 {
			revs = revs[:30]
		}
		for _, rv := range revs {
			cur, err := s.st.Spec(ctx, v.ID, rv.Revision)
			if errors.Is(err, store.ErrNotFound) {
				break // deleted just now
			}
			if err != nil {
				return err
			}
			var prev *spec.Service
			if rv.Revision > 1 {
				if prev, err = s.st.Spec(ctx, v.ID, rv.Revision-1); err != nil {
					prev = nil
				}
			}
			it := ActivityItem{ServiceID: v.ID, Service: v.Name, Environment: v.Environment, Revision: rv.Revision,
				Actor: rv.Actor, CreatedAt: rv.CreatedAt, Created: rv.Revision == 1, Deployed: rv.Revision <= v.DeployedRevision}
			if it.Created {
				it.Summary = "Created as " + string(cur.Kind)
				it.Changes = []spec.Change{}
			} else {
				plan := spec.Diff(prev, cur)
				it.Summary, it.Changes = fieldsChanged(plan.Changes), plan.Changes
				if len(it.Changes) > 12 {
					it.Changes = it.Changes[:12]
				}
			}
			out = append(out, it)
		}
	}
	for i := range out {
		out[i].Kind = "service"
	}
	// Renames are not settings revisions: they come from their operations.
	if opsList, err := s.st.Ops(ctx, store.OpFilter{ProjectID: p.ID}, 500); err == nil {
		byID := map[string]store.Service{}
		for _, v := range svcs {
			byID[v.ID] = v
		}
		for _, o := range opsList {
			from, ok := strings.CutPrefix(o.Kind, renameOpPrefix)
			v, known := byID[o.ServiceID]
			if !ok || !known {
				continue
			}
			out = append(out, ActivityItem{Kind: "service", ServiceID: v.ID, Service: v.Name, Environment: v.Environment,
				Revision: o.Revision, Actor: o.Actor, CreatedAt: o.CreatedAt, Summary: "Renamed from " + from,
				Changes: []spec.Change{{Path: "name", Op: "change", From: from, To: v.Name}}, Deployed: true})
		}
	}
	envs, err := s.st.Environments(ctx, p.ID)
	if err != nil {
		return err
	}
	for _, e := range envs {
		hist, err := s.st.EnvVarHistory(ctx, e.ID, 30)
		if err != nil {
			return err
		}
		for _, h := range hist {
			// Values are never shown: shared variables often hold secrets.
			cs := []spec.Change{}
			for k := range h.Vars {
				if old, ok := h.Previous[k]; !ok {
					cs = append(cs, spec.Change{Path: k, Op: "add", To: "••••"})
				} else if old != h.Vars[k] {
					cs = append(cs, spec.Change{Path: k, Op: "change", From: "••••", To: "••••"})
				}
			}
			for k := range h.Previous {
				if _, ok := h.Vars[k]; !ok {
					cs = append(cs, spec.Change{Path: k, Op: "remove", From: "••••"})
				}
			}
			sort.Slice(cs, func(i, j int) bool { return cs[i].Path < cs[j].Path })
			out = append(out, ActivityItem{Kind: "variables", Service: "Shared variables", Environment: e.Name, Revision: h.Revision,
				Actor: h.Actor, CreatedAt: h.UpdatedAt, Summary: fmt.Sprintf("%d variable(s) changed", len(cs)), Changes: cs, Deployed: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	if len(out) > 150 {
		out = out[:150]
	}
	writeJSON(w, 200, out)
	return nil
}

// fieldsChanged names the top-level settings a diff touched, in words.
func fieldsChanged(cs []spec.Change) string {
	names := map[string]string{
		"env": "variables", "domains": "domains", "image": "image", "git": "source", "build": "build",
		"compose": "compose file", "volumes": "volumes", "health": "health check", "command": "command",
		"postgres": "database", "database": "database", "autoDeploy": "auto-deploy", "stopGrace": "stop grace", "init": "init",
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range cs {
		f := strings.FieldsFunc(c.Path, func(r rune) bool { return r == '.' || r == '[' || r == ':' })[0]
		if n, ok := names[f]; ok {
			f = n
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return "No changes"
	}
	return "Changed " + strings.Join(out, ", ")
}
