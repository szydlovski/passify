package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// Project variables: one grid of every shared variable across a project's
// environments, required inputs, and copying values around without them
// ever leaving the server. Answers carry whether a value is set and a short
// fingerprint, never the value.

var envRefRe = regexp.MustCompile(`\$\{\{\s*env\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// specTexts returns every value of a spec that may hold references.
func specTexts(sp *spec.Service) map[string]string {
	out := map[string]string{}
	if sp == nil {
		return out
	}
	maps.Copy(out, sp.Env)
	if sp.Build != nil {
		for k, v := range sp.Build.Args {
			out["build.args."+k] = v
		}
		for k, v := range sp.Build.Secrets {
			out["build.secrets."+k] = v
		}
	}
	return out
}

// envRefs lists the shared variables a spec uses, sorted.
func envRefs(sp *spec.Service) []string {
	seen := map[string]bool{}
	for _, v := range specTexts(sp) {
		for _, m := range envRefRe.FindAllStringSubmatch(v, -1) {
			seen[m[1]] = true
		}
	}
	out := slices.Collect(maps.Keys(seen))
	sort.Strings(out)
	return out
}

// missingInputs names the shared variables sp uses that have no value in
// the service's environment. A deploy is refused while any are missing.
func (s *Server) missingInputs(ctx context.Context, v store.Service, sp *spec.Service) ([]string, error) {
	refs := envRefs(sp)
	if len(refs) == 0 {
		return nil, nil
	}
	ev, err := s.st.EnvVars(ctx, v.EnvID)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, n := range refs {
		if _, ok := ev.Vars[n]; !ok {
			missing = append(missing, n)
		}
	}
	return missing, nil
}

func missingInputsError(v store.Service, missing []string) error {
	return errf(422, "missing_inputs", "fill them in on the project's Variables tab, or PUT /projects/{ref}/variables",
		"%s can't deploy: %s has no value for %s", v.Name, v.Environment, strings.Join(missing, ", "))
}

type varCell struct {
	Set         bool     `json:"set"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	UsedBy      []string `json:"usedBy,omitempty"` // services of that environment
}

type varRow struct {
	Name        string             `json:"name"`
	Input       bool               `json:"input"` // declared as a required input
	Description string             `json:"description,omitempty"`
	Cells       map[string]varCell `json:"cells"` // by environment name
}

type neededInput struct {
	Environment string   `json:"environment"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	UsedBy      []string `json:"usedBy,omitempty"`
}

type projectVars struct {
	Environments []string      `json:"environments"`
	Variables    []varRow      `json:"variables"`
	Needed       []neededInput `json:"needed"` // missing values that block a deploy or were declared as inputs
}

func (s *Server) projectVars(ctx context.Context, p store.Project) (projectVars, error) {
	out := projectVars{Environments: []string{}, Variables: []varRow{}, Needed: []neededInput{}}
	inputs, err := s.st.Inputs(ctx, p.ID)
	if err != nil {
		return out, err
	}
	rows := map[string]*varRow{}
	row := func(name string) *varRow {
		if r, ok := rows[name]; ok {
			return r
		}
		r := &varRow{Name: name, Cells: map[string]varCell{}}
		if in, ok := inputs[name]; ok {
			r.Input, r.Description = true, in.Description
		}
		rows[name] = r
		return r
	}
	for name := range inputs {
		row(name)
	}
	list, err := s.st.Services(ctx, store.ServiceFilter{ProjectID: p.ID})
	if err != nil {
		return out, err
	}
	usedBy := map[string]map[string][]string{} // env -> var -> services
	hasServices := map[string]bool{}
	for _, o := range list {
		hasServices[o.Environment] = true
		full, err := s.st.Service(ctx, o.ID)
		if err != nil {
			continue
		}
		for _, n := range envRefs(full.Spec) {
			if usedBy[o.Environment] == nil {
				usedBy[o.Environment] = map[string][]string{}
			}
			usedBy[o.Environment][n] = append(usedBy[o.Environment][n], o.Name)
			row(n)
		}
	}
	vals := map[string]map[string]string{}
	for _, e := range p.Environments {
		out.Environments = append(out.Environments, e.Name)
		ev, err := s.st.EnvVars(ctx, e.ID)
		if err != nil {
			return out, err
		}
		vals[e.Name] = ev.Vars
		for n := range ev.Vars {
			row(n)
		}
	}
	for _, r := range rows {
		for _, e := range out.Environments {
			c := varCell{UsedBy: usedBy[e][r.Name]}
			if v, ok := vals[e][r.Name]; ok {
				c.Set, c.Fingerprint = true, s.st.Fingerprint(v)
			} else if len(c.UsedBy) > 0 || (r.Input && hasServices[e]) {
				out.Needed = append(out.Needed, neededInput{Environment: e, Name: r.Name, Description: r.Description, UsedBy: c.UsedBy})
			}
			r.Cells[e] = c
		}
		out.Variables = append(out.Variables, *r)
	}
	sort.Slice(out.Variables, func(i, j int) bool { return out.Variables[i].Name < out.Variables[j].Name })
	sort.Slice(out.Needed, func(i, j int) bool {
		a, b := out.Needed[i], out.Needed[j]
		if a.Environment != b.Environment {
			return slices.Index(out.Environments, a.Environment) < slices.Index(out.Environments, b.Environment)
		}
		return a.Name < b.Name
	})
	return out, nil
}

func (s *Server) getProjectVars(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	v, err := s.projectVars(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// putProjectVars sets values in any environments at once (the "fill in the
// inputs" form). Body {"values": {"production": {"NAME": "…"}}, "unset"?:
// {"production": ["NAME"]}}. Names not mentioned stay as they are.
func (s *Server) putProjectVars(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	var body struct {
		Values map[string]map[string]string `json:"values"`
		Unset  map[string][]string          `json:"unset"`
		// Generate fills random values Passify makes, never shown:
		// {"production": {"KEY": "hex:64"}} (format token, hex, base64 or
		// alphanumeric; length optional), or a key pair ("ed25519", "p256",
		// "rsa"): KEY gets the private key, KEY_PUBLIC the public one.
		// Names that already have a value keep it.
		Generate map[string]map[string]string `json:"generate"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	for e, names := range body.Generate {
		var cur map[string]string
		if env, ok := findEnv(p, e); ok {
			ev, err := s.st.EnvVars(r.Context(), env.ID)
			if err != nil {
				return err
			}
			cur = ev.Vars
		}
		for k, recipe := range names {
			if _, ok := cur[k]; ok {
				continue
			}
			vals, err := secret.GenerateNamed(k, recipe)
			if err != nil {
				return errf(422, "invalid_format", secret.RecipeHelp, "%s: %s", k, err)
			}
			if body.Values == nil {
				body.Values = map[string]map[string]string{}
			}
			if body.Values[e] == nil {
				body.Values[e] = map[string]string{}
			}
			for name, v := range vals {
				if _, given := body.Values[e][name]; !given {
					body.Values[e][name] = v
				}
			}
		}
		if body.Values[e] == nil && len(names) > 0 {
			if _, ok := findEnv(p, e); !ok {
				return errf(404, "not_found", "", "environment %q not found in %s", e, p.Name)
			}
		}
	}
	envs := map[string]store.Environment{}
	for _, e := range p.Environments {
		envs[e.Name] = e
	}
	touched := map[string]bool{}
	for e := range body.Values {
		touched[e] = true
	}
	for e := range body.Unset {
		touched[e] = true
	}
	for e := range touched {
		if _, ok := envs[e]; !ok {
			return errf(404, "not_found", "", "environment %q not found in %s", e, p.Name)
		}
		for k := range body.Values[e] {
			if !varName.MatchString(k) {
				return errf(422, "invalid_name", "names use letters, digits and _, and don't start with a digit", "invalid variable name %q", k)
			}
		}
	}
	changed := map[string][]string{}
	for e := range touched {
		before, err := s.st.EnvVars(r.Context(), envs[e].ID)
		if err != nil {
			return err
		}
		if _, err := s.st.PatchEnvVars(r.Context(), envs[e].ID, actor(r), body.Values[e], body.Unset[e]); err != nil {
			return err
		}
		for k, v := range body.Values[e] {
			if old, ok := before.Vars[k]; !ok || old != v {
				changed[e] = append(changed[e], k)
			}
		}
		for _, k := range body.Unset[e] {
			if _, ok := before.Vars[k]; ok {
				changed[e] = append(changed[e], k)
			}
		}
	}
	return s.answerVars(w, r, p, changed)
}

// answerVars returns the grid plus which services use a changed name, so
// the caller can redeploy them.
func (s *Server) answerVars(w http.ResponseWriter, r *http.Request, p store.Project, changed map[string][]string) error {
	p, err := s.st.Project(r.Context(), p.ID)
	if err != nil {
		return err
	}
	v, err := s.projectVars(r.Context(), p)
	if err != nil {
		return err
	}
	redeploy := map[string]bool{}
	for _, row := range v.Variables {
		for e, names := range changed {
			if slices.Contains(names, row.Name) {
				for _, svc := range row.Cells[e].UsedBy {
					redeploy[p.Name+"."+e+"."+svc] = true
				}
			}
		}
	}
	list := slices.Collect(maps.Keys(redeploy))
	sort.Strings(list)
	s.notify("activity")
	writeJSON(w, 200, map[string]any{"variables": v, "redeploy": list})
	return nil
}

// putInput declares a required input (or changes its description).
func (s *Server) putInput(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	if !varName.MatchString(name) {
		return errf(422, "invalid_name", "names use letters, digits and _, and don't start with a digit", "invalid variable name %q", name)
	}
	var body struct {
		Description string `json:"description"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if err := s.st.SetInput(r.Context(), p.ID, name, strings.TrimSpace(body.Description), actor(r)); err != nil {
		return err
	}
	return s.answerVars(w, r, p, nil)
}

func (s *Server) deleteInput(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	if err := s.st.DeleteInput(r.Context(), p.ID, r.PathValue("name")); err != nil {
		return err
	}
	return s.answerVars(w, r, p, nil)
}

// ---- transfer: copy, move, promote, link ----

type varPlace struct {
	Environment string `json:"environment"`
	Service     string `json:"service,omitempty"` // empty: the project's shared variables
}

func (pl varPlace) String() string {
	if pl.Service == "" {
		return pl.Environment
	}
	return pl.Environment + "/" + pl.Service
}

// varBag reads and writes the variables of one place.
type varBag struct {
	place varPlace
	env   store.Environment
	svc   *store.Service // nil for the project's shared variables
	vars  map[string]string
	dirty bool
}

func (s *Server) openBag(ctx context.Context, p store.Project, pl varPlace) (*varBag, error) {
	b := &varBag{place: pl}
	for _, e := range p.Environments {
		if e.Name == pl.Environment || e.ID == pl.Environment {
			b.env = e
		}
	}
	if b.env.ID == "" {
		return nil, errf(404, "not_found", "", "environment %q not found in %s", pl.Environment, p.Name)
	}
	b.place.Environment = b.env.Name
	if pl.Service == "" {
		ev, err := s.st.EnvVars(ctx, b.env.ID)
		if err != nil {
			return nil, err
		}
		b.vars = maps.Clone(ev.Vars)
		return b, nil
	}
	v, err := s.loadService(ctx, p.Name+"."+b.env.Name+"."+pl.Service)
	if err != nil {
		return nil, errf(404, "not_found", "", "service %q not found in %s / %s", pl.Service, p.Name, b.env.Name)
	}
	if v.Spec == nil {
		return nil, errf(409, "no_spec", "", "%s has no spec yet", v.Name)
	}
	b.svc = &v
	b.vars = maps.Clone(v.Spec.Env)
	if b.vars == nil {
		b.vars = map[string]string{}
	}
	return b, nil
}

func (s *Server) saveBag(ctx context.Context, b *varBag, who string) error {
	if !b.dirty {
		return nil
	}
	if b.svc == nil {
		cur, err := s.st.EnvVars(ctx, b.env.ID)
		if err != nil {
			return err
		}
		_, err = s.st.SetEnvVars(ctx, b.env.ID, cur.Revision, who, b.vars)
		return err
	}
	sp := *b.svc.Spec
	sp.Env = b.vars
	_, err := s.st.UpdateSpec(ctx, b.svc.ID, b.svc.Revision, who, &sp)
	return err
}

type transferResult struct {
	Done    []string          `json:"done"`              // names written to the target
	Skipped map[string]string `json:"skipped,omitempty"` // name -> why
}

// transferVars copies, moves, promotes or links variables between services,
// environments and the project, without returning any value.
func (s *Server) transferVars(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := s.st.Project(ctx, r.PathValue("ref"))
	if err != nil {
		return err
	}
	var body struct {
		Mode      string   `json:"mode"` // copy, move, promote, link
		From      varPlace `json:"from"`
		To        varPlace `json:"to"`
		Names     []string `json:"names"`     // empty: all of the source's (copy/move between environments only)
		Rename    string   `json:"rename"`    // new name at the target; one name only
		Overwrite bool     `json:"overwrite"` // replace a value the target already has
		NamesOnly bool     `json:"namesOnly"` // copy between environments as required inputs, without values
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	bad := func(format string, a ...any) error {
		return errf(422, "invalid_transfer", "", format, a...)
	}
	if body.Rename != "" && (len(body.Names) != 1 || !varName.MatchString(body.Rename)) {
		return bad("rename needs exactly one name and a valid new name")
	}
	switch body.Mode {
	case "copy", "move":
	case "promote":
		if body.From.Service == "" || body.To.Service != "" {
			return bad("promote moves a service variable into the project's shared variables")
		}
		if body.To.Environment == "" {
			body.To.Environment = body.From.Environment
		}
		if body.To.Environment != body.From.Environment {
			return bad("promote stays in the service's environment")
		}
	case "link":
		if body.From.Service != "" || body.To.Service == "" {
			return bad("link adds a reference to a shared variable to a service")
		}
		if body.From.Environment == "" {
			body.From.Environment = body.To.Environment
		}
		if body.To.Environment != body.From.Environment {
			return bad("a service can only reference shared variables of its own environment")
		}
	default:
		return bad("mode must be copy, move, promote or link")
	}
	if body.From == body.To {
		return bad("source and target are the same")
	}
	if body.NamesOnly && (body.Mode != "copy" || body.From.Service != "" || body.To.Service != "") {
		return bad("namesOnly copies shared variable names between environments")
	}
	from, err := s.openBag(ctx, p, body.From)
	if err != nil {
		return err
	}
	to, err := s.openBag(ctx, p, body.To)
	if err != nil {
		return err
	}
	inputs, err := s.st.Inputs(ctx, p.ID)
	if err != nil {
		return err
	}
	names := body.Names
	if len(names) == 0 {
		if body.Mode == "link" || body.From.Service != "" || body.To.Service != "" {
			return bad("name the variables to %s", body.Mode)
		}
		names = slices.Sorted(maps.Keys(from.vars))
	}
	res := transferResult{Done: []string{}, Skipped: map[string]string{}}
	who := actor(r)
	for _, n := range names {
		target := n
		if body.Rename != "" {
			target = body.Rename
		}
		val, has := from.vars[n]
		if body.Mode == "link" {
			if _, declared := inputs[n]; !has && !declared {
				res.Skipped[n] = fmt.Sprintf("%s has no shared variable or input %s", from.place, n)
				continue
			}
			if _, exists := to.vars[target]; exists && !body.Overwrite {
				res.Skipped[n] = fmt.Sprintf("%s already sets %s", to.place, target)
				continue
			}
			to.vars[target], to.dirty = "${{env."+n+"}}", true
			res.Done = append(res.Done, target)
			continue
		}
		if !has {
			res.Skipped[n] = fmt.Sprintf("%s has no %s", from.place, n)
			continue
		}
		if body.NamesOnly {
			if _, declared := inputs[target]; !declared {
				if err := s.st.SetInput(ctx, p.ID, target, "", who); err != nil {
					return err
				}
			}
			res.Done = append(res.Done, target)
			continue
		}
		if old, exists := to.vars[target]; exists && !body.Overwrite && old != val {
			res.Skipped[n] = fmt.Sprintf("%s already has a different %s", to.place, target)
			continue
		}
		to.vars[target], to.dirty = val, true
		switch body.Mode {
		case "move":
			delete(from.vars, n)
			from.dirty = true
		case "promote":
			from.vars[n], from.dirty = "${{env."+target+"}}", true
		}
		res.Done = append(res.Done, target)
	}
	if len(res.Skipped) == 0 {
		res.Skipped = nil
	}
	for _, b := range []*varBag{to, from} {
		if b.dirty && b.svc != nil {
			if err := s.checkServiceLock(ctx, *b.svc, "change its variables in the file, or use project variables (${{env.NAME}}), which still change here", false); err != nil {
				return err
			}
		}
	}
	// The target first: a move never loses a value if the second write fails.
	if err := s.saveBag(ctx, to, who); err != nil {
		return err
	}
	if err := s.saveBag(ctx, from, who); err != nil {
		return err
	}
	grid, err := s.projectVars(ctx, p)
	if err != nil {
		return err
	}
	s.notify("activity")
	writeJSON(w, 200, map[string]any{"result": res, "variables": grid})
	return nil
}
