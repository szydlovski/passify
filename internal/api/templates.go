package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"passify/internal/spec"
	"passify/internal/stack"
	"passify/internal/store"
)

// Templates are stack files to start a project from: a few built in, and
// your own (saved from an environment, or pasted).

const keyTemplates = "stack.templates"

var templateID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func (s *Server) userTemplates(ctx context.Context) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	b, err := s.st.Setting(ctx, keyTemplates)
	if err != nil || len(b) == 0 {
		return out, nil
	}
	return out, json.Unmarshal(b, &out)
}

func (s *Server) templates(ctx context.Context) ([]stack.Template, error) {
	out := stack.BuiltIn()
	mine, err := s.userTemplates(ctx)
	if err != nil {
		return nil, err
	}
	var own []stack.Template
	for id, raw := range mine {
		f, err := stack.Parse(raw)
		if err != nil {
			continue
		}
		own = append(own, stack.Describe(id, f, false))
	}
	sort.Slice(own, func(i, j int) bool { return own[i].Name < own[j].Name })
	return append(own, out...), nil
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) error {
	ts, err := s.templates(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, ts)
	return nil
}

// saveTemplate stores your own template. Body {"id"?, "file"}: file is a
// stack file (object or text). Source-built services in it build from the
// repository that is given when the template is used.
func (s *Server) saveTemplate(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		ID   string          `json:"id"`
		File json.RawMessage `json:"file"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	raw := []byte(body.File)
	var str string
	if json.Unmarshal(body.File, &str) == nil {
		raw = []byte(str)
	}
	f, err := stack.Parse(raw)
	if err != nil {
		return &apiError{Status: 422, Code: "invalid_stack", Message: err.Error(), Hint: "fix every listed problem in the file"}
	}
	if strings.TrimSpace(f.Name) == "" {
		return errf(422, "invalid_stack", `add a "name" to the file`, "a template needs a name")
	}
	id := body.ID
	if id == "" {
		id = slugify(f.Name)
	}
	if !templateID.MatchString(id) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid template id %q", id)
	}
	for _, b := range stack.BuiltIn() {
		if b.ID == id {
			return errf(409, "conflict", "pick another id", "%s is a built-in template", id)
		}
	}
	mine, err := s.userTemplates(r.Context())
	if err != nil {
		return err
	}
	f.Schema = ""
	mine[id] = f.Marshal()
	b, _ := json.Marshal(mine)
	if err := s.st.SetSetting(r.Context(), keyTemplates, b); err != nil {
		return err
	}
	writeJSON(w, 200, stack.Describe(id, f, false))
	return nil
}

func slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(name) {
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
			b.WriteRune(c)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 60 {
		out = strings.Trim(out[:60], "-")
	}
	return out
}

func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) error {
	mine, err := s.userTemplates(r.Context())
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	if _, ok := mine[id]; !ok {
		return errf(404, "not_found", "built-in templates can't be removed", "no template %q of yours", id)
	}
	delete(mine, id)
	b, _ := json.Marshal(mine)
	if err := s.st.SetSetting(r.Context(), keyTemplates, b); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// useTemplate starts a project (or adds to one) from a template. Body
// {"project","environment"?,"values"?:{"NAME":"…"},"repo"?,"branch"?,"deploy"?}.
// The project is created when it doesn't exist. Inputs without a value
// are generated when the template allows it, else left for the person.
func (s *Server) useTemplate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var body struct {
		Project     string            `json:"project"`
		Environment string            `json:"environment"`
		Values      map[string]string `json:"values"`
		Repo        string            `json:"repo"`
		Branch      string            `json:"branch"`
		Deploy      *bool             `json:"deploy"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	ts, err := s.templates(ctx)
	if err != nil {
		return err
	}
	var tpl *stack.Template
	for i := range ts {
		if ts[i].ID == r.PathValue("id") {
			tpl = &ts[i]
		}
	}
	if tpl == nil {
		return errf(404, "not_found", "list them with GET /api/v1/templates", "no template %q", r.PathValue("id"))
	}
	f, err := stack.Parse(tpl.File)
	if err != nil {
		return err
	}
	if !spec.ValidName(body.Project) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid project name %q", body.Project)
	}
	p, err := s.st.Project(ctx, body.Project)
	created := false
	if err == store.ErrNotFound {
		if p, err = s.st.CreateProject(ctx, body.Project); err != nil {
			return err
		}
		created = true
	} else if err != nil {
		return err
	}
	envName := firstNonEmpty(body.Environment, "production")
	env, ok := findEnv(p, envName)
	if !ok {
		return errf(404, "not_found", "", "environment %q not found in %s", envName, p.Name)
	}
	if err := s.checkEnvLock(ctx, env.ID, p.Name+"."+env.Name); err != nil {
		return err
	}
	src := stackSource{Path: stack.FileName}
	if body.Repo != "" {
		src.Repo, src.Branch = stack.NormRepo(body.Repo), firstNonEmpty(body.Branch, "main")
	}
	plan, err := s.planStack(ctx, p, env, f, src, nil)
	if err != nil {
		return err
	}
	for _, c := range plan.Changes {
		if c.Action == "update" || c.Action == "unchanged" {
			plan.Problems = append(plan.Problems, p.Name+"."+env.Name+" already has a service named "+c.Service)
		}
	}
	if !plan.ok() && created {
		_ = s.st.DeleteProject(ctx, p.ID)
	}
	res, err := s.applyStack(ctx, p, env, plan, body.Values, actor(r))
	if err != nil {
		return err
	}
	// A template is a starting point, not a link: the environment doesn't
	// follow it afterwards.
	_ = s.st.SetStack(ctx, env.ID, env.Stack)
	if body.Deploy == nil || *body.Deploy {
		s.deployChanged(ctx, res, actor(r))
	}
	writeJSON(w, 201, map[string]any{"project": p.Name, "environment": env.Name, "created": created,
		"services": serviceNames(res.Changed), "deploying": res.Deploying, "waiting": res.Waiting})
	return nil
}

func serviceNames(v []store.Service) []string {
	out := []string{}
	for _, s := range v {
		out = append(out, s.Name)
	}
	return out
}
