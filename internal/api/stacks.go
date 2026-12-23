package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"passify/internal/engine"
	"passify/internal/github"
	"passify/internal/mcp"
	"passify/internal/spec"
	"passify/internal/stack"
	"passify/internal/store"
)

// An environment can follow a stack file (passify.json) in a repository,
// or in a folder uploaded with passify up. Applying the file creates the
// services it names and sets the fields it names on them; everything else
// (services it doesn't name, variables with values, custom domains added
// in the panel) is left alone.

// stackChange is what applying the file does to one service.
type stackChange struct {
	Service string `json:"service"`
	// Action: create, update, unchanged, or error.
	Action string     `json:"action"`
	Fields []string   `json:"fields,omitempty"`
	Plan   *spec.Plan `json:"plan,omitempty"`
	Error  string     `json:"error,omitempty"`
	sp     *spec.Service
	cur    *store.Service
}

// stackInput is one input the file declares, and whether the environment
// has a value for it yet.
type stackInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Generate    bool   `json:"generate,omitempty"`
	Format      string `json:"format,omitempty"` // of the generated value
	Set         bool   `json:"set"`
}

type stackPlan struct {
	Source    stackSource   `json:"source"`
	Changes   []stackChange `json:"changes"`
	Inputs    []stackInput  `json:"inputs"`
	Unmanaged []string      `json:"unmanaged"` // services the file doesn't name
	Problems  []string      `json:"problems,omitempty"`
	file      *stack.File
	// again plans change i anew against the service as it is now.
	again func(ctx context.Context, i int) error
}

type stackSource struct {
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path"`
	SHA    string `json:"sha,omitempty"`
}

func (p *stackPlan) ok() bool {
	if len(p.Problems) > 0 {
		return false
	}
	for _, c := range p.Changes {
		if c.Action == "error" {
			return false
		}
	}
	return true
}

// readStack fetches the stack file from where src points.
func (s *Server) readStack(ctx context.Context, src stackSource) ([]byte, string, error) {
	if src.Path == "" {
		src.Path = stack.FileName
	}
	if id, ok := engine.UploadID(src.Repo); ok {
		b, err := s.eng.UploadFile(id, strings.TrimPrefix(src.Path, "/"))
		if err != nil {
			return nil, "", errf(404, "no_stack_file", "add a passify.json at the folder's root, or pass the file", "the upload has no %s", src.Path)
		}
		return b, id, nil
	}
	repo := stack.NormRepo(src.Repo)
	if strings.Count(repo, "/") != 1 {
		return nil, "", errf(400, "bad_repo", "use owner/name", "%q is not a GitHub repository", src.Repo)
	}
	b, sha, err := s.gh.FileAt(ctx, repo, src.Branch, src.Path)
	if errors.Is(err, github.ErrNoFile) {
		return nil, "", errf(404, "no_stack_file", "commit a passify.json (passify stack export writes one from what runs now)", "%s has no %s on %s", repo, src.Path, firstNonEmpty(src.Branch, "its default branch"))
	}
	if err != nil {
		return nil, "", githubErr(err)
	}
	return b, sha, nil
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// planStack works out what applying f to env does, without saving.
// mapHost rewrites custom hosts (previews); nil keeps them.
func (s *Server) planStack(ctx context.Context, p store.Project, env store.Environment, f *stack.File, src stackSource, mapHost func(string) string) (*stackPlan, error) {
	plan := &stackPlan{Source: src, Changes: []stackChange{}, Inputs: []stackInput{}, Unmanaged: []string{}, file: f}
	lite, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
	if err != nil {
		return nil, err
	}
	byName := map[string]store.Service{}
	for _, v := range lite {
		full, err := s.st.Service(ctx, v.ID)
		if err != nil {
			return nil, err
		}
		byName[v.Name] = full
		if _, ok := f.Services[v.Name]; !ok {
			plan.Unmanaged = append(plan.Unmanaged, v.Name)
		}
	}
	sort.Strings(plan.Unmanaged)
	branch := src.Branch
	if branch == "" && !strings.HasPrefix(src.Repo, engine.UploadPrefix) {
		branch = "main"
	}
	source := stack.Source{Repo: src.Repo, Branch: branch}
	if id, ok := engine.UploadID(src.Repo); ok {
		source = stack.Source{Repo: engine.UploadPrefix + id}
	}
	// First what every service becomes, then whether they fit together: the
	// file may give a domain of one to another.
	id := func(c *stackChange) string {
		if c.cur != nil {
			return c.cur.ID
		}
		return "new:" + c.Service
	}
	become := func(name string, v *store.Service) stackChange {
		c := stackChange{Service: name, cur: v}
		var cur *spec.Service
		if v != nil {
			cur = v.Spec
		}
		sp, fields, err := stack.Overlay(cur, f.Services[name], source, mapHost)
		if err == nil {
			keepSecrets(cur, sp)
			if err = s.dataSwitch(ctx, c.cur, sp); err == nil {
				err = validSpec(sp, name)
			}
		}
		if err != nil {
			c.Action, c.Error = "error", errorText(err)
			return c
		}
		c.sp, c.Fields = sp, fields
		return c
	}
	check := func(ctx context.Context, c *stackChange) {
		if c.Action == "error" {
			return
		}
		var all []store.Service
		for i := range plan.Changes {
			if o := &plan.Changes[i]; o.sp != nil {
				all = append(all, store.Service{ID: id(o), EnvID: env.ID, Name: o.Service, Project: p.Name, Environment: env.Name, Spec: o.sp})
			}
		}
		if err := s.domainClash(context.WithValue(store.WithPlanned(ctx, all), stackEnvKey{}, env.ID), id(c), c.sp); err != nil {
			c.Action, c.Error = "error", errorText(err)
			return
		}
		if c.cur == nil {
			c.Action = "create"
			return
		}
		d := spec.Diff(c.cur.Spec, c.sp)
		if d.Effect == "none" {
			c.Action = "unchanged"
			return
		}
		d.Warnings = s.moveWarnings(ctx, *c.cur, c.sp)
		c.Action, c.Plan = "update", &d
	}
	for _, name := range f.Names() {
		var cur *store.Service
		if v, ok := byName[name]; ok {
			cur = &v
		}
		plan.Changes = append(plan.Changes, become(name, cur))
	}
	for i := range plan.Changes {
		check(ctx, &plan.Changes[i])
	}
	plan.again = func(ctx context.Context, i int) error {
		v, err := s.st.Service(ctx, plan.Changes[i].cur.ID)
		if err != nil {
			return err
		}
		plan.Changes[i] = become(v.Name, &v)
		check(ctx, &plan.Changes[i])
		if c := plan.Changes[i]; c.Action == "error" {
			return errf(422, "invalid_stack", "fix the stack file and apply it again", "%s: %s", c.Service, c.Error)
		}
		return nil
	}
	ev, err := s.st.EnvVars(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	for _, k := range slices.Sorted(mapsKeys(f.Inputs)) {
		in := f.Inputs[k]
		_, set := ev.Vars[k]
		plan.Inputs = append(plan.Inputs, stackInput{Name: k, Description: in.Description, Generate: in.Generate, Format: in.Format, Set: set})
	}
	return plan, nil
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func errorText(err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Message
	}
	return err.Error()
}

// applyResult is what applyStack did.
type applyResult struct {
	Plan *stackPlan `json:"plan"`
	// Changed are the services created or updated, in deploy order.
	Changed []store.Service `json:"-"`
	// Deploying names the services being deployed in the background.
	Deploying []string `json:"deploying"`
	// Waiting are services that can't deploy until their inputs have values.
	Waiting map[string][]string `json:"waiting,omitempty"`
}

// applyStack saves what planStack worked out: inputs (generating the
// ones it may), new services, new revisions, and the environment's record
// of which fields come from the file. values fill inputs first.
func (s *Server) applyStack(ctx context.Context, p store.Project, env store.Environment, plan *stackPlan, values map[string]string, who string) (*applyResult, error) {
	if !plan.ok() {
		var msgs []string
		msgs = append(msgs, plan.Problems...)
		for _, c := range plan.Changes {
			if c.Action == "error" {
				msgs = append(msgs, c.Service+": "+c.Error)
			}
		}
		return nil, &apiError{Status: 422, Code: "invalid_stack", Message: strings.Join(msgs, "; "), Hint: "fix the stack file and apply it again"}
	}
	res := &applyResult{Plan: plan, Deploying: []string{}}
	set := map[string]string{}
	for _, in := range plan.Inputs {
		if err := s.st.SetInput(ctx, p.ID, in.Name, in.Description, who); err != nil {
			return nil, err
		}
		if v := values[in.Name]; v != "" {
			set[in.Name] = v
		} else if in.Generate && !in.Set {
			v, err := plan.file.Inputs[in.Name].Value()
			if err != nil {
				return nil, errf(422, "invalid_stack", "use format token, hex, base64 or alphanumeric and a length from 8 to 512", "inputs.%s: %s", in.Name, err)
			}
			set[in.Name] = v
		}
	}
	for k, v := range values {
		if _, declared := plan.file.Inputs[k]; !declared && v != "" && varName.MatchString(k) {
			set[k] = v
		}
	}
	if len(set) > 0 {
		if _, err := s.st.PatchEnvVars(ctx, env.ID, who, set, nil); err != nil {
			return nil, err
		}
	}
	managed := map[string][]string{}
	for i, c := range plan.Changes {
		managed[c.Service] = c.Fields
		switch c.Action {
		case "create":
			v, err := s.st.CreateService(ctx, env.ID, c.Service, who, c.sp)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", c.Service, err)
			}
			res.Changed = append(res.Changed, v)
		case "update":
			v, err := s.st.UpdateSpec(ctx, c.cur.ID, c.cur.Revision, who, c.sp)
			for try := 0; errors.Is(err, store.ErrStale) && try < 20; try++ {
				// Saved by somebody else meanwhile: keep that as well.
				if err = plan.again(ctx, i); err != nil {
					break
				}
				c = plan.Changes[i]
				v, err = s.st.UpdateSpec(ctx, c.cur.ID, c.cur.Revision, who, c.sp)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", c.Service, err)
			}
			res.Changed = append(res.Changed, v)
		case "unchanged":
			if c.cur.DeployedRevision == 0 {
				res.Changed = append(res.Changed, *c.cur) // never deployed yet
			}
		}
		plan.Changes[i] = c
	}
	st := env.Stack
	if st == nil {
		st = &store.Stack{Auto: true}
	}
	st.Repo, st.Branch, st.Path = plan.Source.Repo, plan.Source.Branch, plan.Source.Path
	st.SHA, st.SyncedAt, st.Error, st.Managed = plan.Source.SHA, time.Now().UTC().Format(time.RFC3339), "", managed
	if err := s.st.SetStack(ctx, env.ID, st); err != nil {
		return nil, err
	}
	s.notify("services")
	return res, nil
}

// deployChanged deploys what an apply changed, databases first, in the
// background. Services waiting for inputs are left out and reported.
func (s *Server) deployChanged(ctx context.Context, res *applyResult, who string) {
	var go_ []store.Service
	for _, v := range res.Changed {
		sp, err := s.st.Spec(ctx, v.ID, v.Revision)
		if err != nil {
			continue
		}
		missing, _ := s.missingInputs(ctx, v, sp)
		if len(missing) > 0 {
			if res.Waiting == nil {
				res.Waiting = map[string][]string{}
			}
			res.Waiting[v.Name] = missing
			continue
		}
		go_ = append(go_, v)
		res.Deploying = append(res.Deploying, v.Name)
	}
	if len(go_) == 0 {
		return
	}
	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Hour)
		defer cancel()
		if failed := s.deployAll(bg, go_, who, nil); len(failed) > 0 {
			s.log.Warn("stack: deploy failed", "failed", failed)
		}
	}()
}

// stackFailed records a sync that couldn't happen.
func (s *Server) stackFailed(ctx context.Context, env store.Environment, err error) {
	if env.Stack == nil {
		return
	}
	st := *env.Stack
	st.Error, st.SyncedAt = errorText(err), time.Now().UTC().Format(time.RFC3339)
	_ = s.st.SetStack(ctx, env.ID, &st)
	s.notify("services")
}

// ---- handlers ----

type stackView struct {
	Environment string       `json:"environment"`
	Stack       *store.Stack `json:"stack"`
}

func (s *Server) getStack(w http.ResponseWriter, r *http.Request) error {
	_, env, err := s.environment(r.Context(), r.PathValue("ref"), r.PathValue("env"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, stackView{Environment: env.Name, Stack: env.Stack})
	return nil
}

// putStack links an environment to a repository's stack file, changes
// the link, or (repo "") unlinks it. Linking doesn't apply anything.
func (s *Server) putStack(w http.ResponseWriter, r *http.Request) error {
	_, env, err := s.environment(r.Context(), r.PathValue("ref"), r.PathValue("env"))
	if err != nil {
		return err
	}
	var body struct {
		Repo   string `json:"repo"`
		Branch string `json:"branch"`
		Path   string `json:"path"`
		Auto   *bool  `json:"auto"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if strings.TrimSpace(body.Repo) == "" {
		if err := s.st.SetStack(r.Context(), env.ID, nil); err != nil {
			return err
		}
		s.notify("services")
		writeJSON(w, 200, stackView{Environment: env.Name})
		return nil
	}
	st := env.Stack
	if st == nil {
		st = &store.Stack{Auto: true}
	}
	if _, ok := engine.UploadID(body.Repo); ok {
		st.Repo = body.Repo
	} else {
		repo := stack.NormRepo(body.Repo)
		if strings.Count(repo, "/") != 1 {
			return errf(400, "bad_repo", "use owner/name", "%q is not a GitHub repository", body.Repo)
		}
		st.Repo = repo
	}
	st.Branch = strings.TrimSpace(body.Branch)
	if st.Branch == "" {
		st.Branch = "main"
	}
	st.Path = strings.TrimPrefix(strings.TrimSpace(body.Path), "/")
	if st.Path == "" {
		st.Path = stack.FileName
	}
	if strings.Contains(st.Path, "..") {
		return errf(400, "bad_path", "", "path must stay inside the repository")
	}
	if body.Auto != nil {
		st.Auto = *body.Auto
	}
	if err := s.st.SetStack(r.Context(), env.ID, st); err != nil {
		return err
	}
	s.notify("services")
	writeJSON(w, 200, stackView{Environment: env.Name, Stack: st})
	return nil
}

// stackRequest is the body of plan and apply: the file inline, an upload
// to read it from, or neither (the linked repository).
type stackRequest struct {
	File   json.RawMessage   `json:"file"`
	Upload string            `json:"upload"`
	Path   string            `json:"path"`
	Values map[string]string `json:"values"`
	Deploy *bool             `json:"deploy"`
}

func (s *Server) stackFor(r *http.Request, req stackRequest) (store.Project, store.Environment, *stackPlan, error) {
	ctx := r.Context()
	p, env, err := s.environment(ctx, r.PathValue("ref"), r.PathValue("env"))
	if err != nil {
		return p, env, nil, err
	}
	src := stackSource{Path: firstNonEmpty(strings.TrimPrefix(req.Path, "/"), stack.FileName)}
	switch {
	case req.Upload != "":
		if _, ok := engine.UploadID(engine.UploadPrefix + req.Upload); !ok {
			return p, env, nil, errf(400, "bad_upload", "upload the folder first: POST /api/v1/uploads", "unknown upload %q", req.Upload)
		}
		src.Repo = engine.UploadPrefix + req.Upload
		src.SHA = req.Upload
	case env.Stack != nil:
		src = stackSource{Repo: env.Stack.Repo, Branch: env.Stack.Branch, Path: firstNonEmpty(env.Stack.Path, stack.FileName)}
	}
	var raw []byte
	if len(req.File) > 0 && string(req.File) != "null" {
		raw = req.File
		var str string
		if json.Unmarshal(req.File, &str) == nil {
			raw = []byte(str) // the file as text
		}
	} else {
		if src.Repo == "" {
			return p, env, nil, errf(409, "no_stack", "link the environment to a repository first (PUT …/stack), or send the file", "%s doesn't follow a stack file", env.Name)
		}
		b, sha, err := s.readStack(ctx, src)
		if err != nil {
			return p, env, nil, err
		}
		raw, src.SHA = b, sha
	}
	f, err := stack.Parse(raw)
	if err != nil {
		return p, env, nil, &apiError{Status: 422, Code: "invalid_stack", Message: err.Error(), Hint: "fix every listed problem in the file"}
	}
	plan, err := s.planStack(ctx, p, env, f, src, nil)
	return p, env, plan, err
}

// otherFile refuses a file sent by hand where the environment follows
// another one: the next push would undo it, or never come again.
func otherFile(env store.Environment, req stackRequest) error {
	st := lockedEnv(env)
	if st == nil {
		return nil
	}
	_, folder := engine.UploadID(st.Repo)
	inline := len(req.File) > 0 && string(req.File) != "null"
	if req.Upload == "" && !inline || req.Upload != "" && folder {
		return nil
	}
	return errf(409, fileLockCode, fileHint(st), "%s follows %s, so another file can't be applied to it", env.Name, fileSource(st))
}

func (s *Server) planStackHandler(w http.ResponseWriter, r *http.Request) error {
	var req stackRequest
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			return err
		}
	}
	_, env, plan, err := s.stackFor(r, req)
	if err != nil {
		return err
	}
	if err := otherFile(env, req); err != nil {
		plan.Problems = append(plan.Problems, errorText(err))
	}
	writeJSON(w, 200, plan)
	return nil
}

func (s *Server) applyStackHandler(w http.ResponseWriter, r *http.Request) error {
	var req stackRequest
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			return err
		}
	}
	p, env, plan, err := s.stackFor(r, req)
	if err != nil {
		return err
	}
	if err := otherFile(env, req); err != nil {
		return err
	}
	res, err := s.applyStack(r.Context(), p, env, plan, req.Values, actor(r))
	if err != nil {
		return err
	}
	if req.Deploy == nil || *req.Deploy {
		s.deployChanged(r.Context(), res, actor(r))
	}
	writeJSON(w, 200, res)
	return nil
}

// exportStack writes a stack file from what an environment runs.
func (s *Server) exportStack(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, env, err := s.environment(ctx, r.PathValue("ref"), r.PathValue("env"))
	if err != nil {
		return err
	}
	lite, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
	if err != nil {
		return err
	}
	var named []stack.Named
	used := map[string]bool{}
	for _, v := range lite {
		full, err := s.st.Service(ctx, v.ID)
		if err != nil {
			return err
		}
		sp := full.Spec
		if readOnly(r) && sp != nil && sp.Compose != nil && sp.Compose.Inline != "" {
			cp, cc := *sp, *sp.Compose
			cc.Inline = mcp.Hidden
			cp.Compose = &cc
			sp = &cp
		}
		named = append(named, stack.Named{Name: v.Name, Spec: sp})
		for _, n := range envRefs(full.Spec) {
			used[n] = true
		}
	}
	inputs, err := s.st.Inputs(ctx, p.ID)
	if err != nil {
		return err
	}
	in := map[string]string{}
	for k, v := range inputs {
		if used[k] {
			in[k] = v.Description
		}
	}
	f, notes := stack.Export(p.Name, named, in)
	text := f.Marshal()
	if r.URL.Query().Get("format") == "file" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="passify.json"`)
		_, _ = w.Write(text)
		return nil
	}
	writeJSON(w, 200, map[string]any{"file": json.RawMessage(text), "text": string(text), "notes": append([]string{}, notes...)})
	return nil
}

// createUpload stores a folder (a .tar.gz body) for passify up.
func (s *Server) createUpload(w http.ResponseWriter, r *http.Request) error {
	id, size, err := s.eng.SaveUpload(http.MaxBytesReader(w, r.Body, engine.MaxUpload+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errf(413, "too_large", "leave build output and dependencies out (.passifyignore)", "the upload is too large")
		}
		return errf(400, "bad_upload", "send the folder as a .tar.gz", "%s", err)
	}
	s.pruneUploads(r.Context(), id)
	writeJSON(w, 201, map[string]any{"id": id, "size": size, "repo": engine.UploadPrefix + id})
	return nil
}

// pruneUploads removes uploads older than two weeks that no service or
// environment builds from any more.
func (s *Server) pruneUploads(ctx context.Context, keepID string) {
	keep := map[string]bool{keepID: true}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return
	}
	for _, v := range svcs {
		revs, _ := s.st.Revisions(ctx, v.ID)
		for _, rv := range revs {
			if sp, err := s.st.Spec(ctx, v.ID, rv.Revision); err == nil && sp.Git != nil {
				if id, ok := engine.UploadID(sp.Git.Repo); ok {
					keep[id] = true
				}
			}
		}
	}
	projects, _ := s.st.Projects(ctx)
	for _, p := range projects {
		for _, e := range p.Environments {
			if e.Stack != nil {
				if id, ok := engine.UploadID(e.Stack.Repo); ok {
					keep[id] = true
				}
			}
		}
	}
	s.eng.PruneUploads(keep, 14*24*time.Hour)
}

// serviceEnv returns a service's variables with references resolved: what
// its containers get. passify run and passify env pull use it; through the
// MCP server the values are hidden.
func (s *Server) serviceEnv(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	env, err := s.eng.ResolveEnv(r.Context(), v.EnvID, v.Spec.Env)
	if err != nil {
		return errf(422, "broken_references", "fix the references on the service's Variables tab", "%s", err)
	}
	s.log.Info("service variables read", "service", target(v), "by", actor(r), "ip", s.clientIP(r))
	if env == nil {
		env = map[string]string{}
	}
	writeJSON(w, 200, map[string]any{"service": target(v), "env": env})
	return nil
}

// syncStacksOnPush applies the stack file of every environment that
// follows repo@branch with auto on, when the push changed the file. It
// returns the services that changed, to deploy with the push, and whether
// every file was applied.
func (s *Server) syncStacksOnPush(ctx context.Context, repo, branch string, changed []string) (map[string]bool, bool) {
	out, ok := map[string]bool{}, true
	projects, err := s.st.Projects(ctx)
	if err != nil {
		return out, false
	}
	for _, p := range projects {
		for _, env := range p.Environments {
			st := env.Stack
			if st == nil || !st.Auto || env.Preview != nil || !sameRepo(st.Repo, repo) || st.Branch != branch {
				continue
			}
			path := firstNonEmpty(st.Path, stack.FileName)
			if !slices.Contains(changed, path) {
				continue
			}
			src := stackSource{Repo: st.Repo, Branch: st.Branch, Path: path}
			raw, sha, err := s.readStack(ctx, src)
			if err != nil {
				s.stackFailed(ctx, env, err)
				ok = false
				continue
			}
			src.SHA = sha
			f, err := stack.Parse(raw)
			if err != nil {
				s.stackFailed(ctx, env, err)
				ok = false
				continue
			}
			plan, err := s.planStack(ctx, p, env, f, src, nil)
			if err == nil {
				var res *applyResult
				if res, err = s.applyStack(ctx, p, env, plan, nil, "GitHub push"); err == nil {
					for _, v := range res.Changed {
						out[v.ID] = true
					}
				}
			}
			if err != nil {
				s.stackFailed(ctx, env, err)
				ok = false
				s.log.Warn("stack: apply on push", "project", p.Name, "environment", env.Name, "err", err)
			}
		}
	}
	return out, ok
}

// previewStack is the stack file a pull request's preview follows: the
// pull request's version of the base environment's file, when the pull
// request changes it. changed lists the services whose part of the file
// differs from the base branch's (all of them when that can't be read).
type previewStackFile struct {
	file    *stack.File
	changed map[string]bool
	src     stack.Source
}

func (s *Server) previewStack(ctx context.Context, base store.Environment, pr *github.PullRequest, files []string) (*previewStackFile, error) {
	st := base.Stack
	if st == nil || !sameRepo(st.Repo, pr.Base.Repo.FullName) {
		return nil, nil
	}
	path := firstNonEmpty(st.Path, stack.FileName)
	if !slices.Contains(files, path) {
		return nil, nil
	}
	repo := stack.NormRepo(pr.Base.Repo.FullName)
	raw, _, err := s.gh.FileAt(ctx, repo, pr.Head.SHA, path)
	if errors.Is(err, github.ErrNoFile) {
		return nil, nil // the pull request removes it: previews follow the base
	}
	if err != nil {
		return nil, fmt.Errorf("read %s from the pull request: %w", path, err)
	}
	f, err := stack.Parse(raw)
	if err != nil {
		return nil, err
	}
	out := &previewStackFile{file: f, changed: map[string]bool{}, src: stack.Source{Repo: repo, Branch: pr.Head.Ref}}
	var old *stack.File
	if b, _, err := s.gh.FileAt(ctx, repo, firstNonEmpty(st.Branch, pr.Base.Ref), path); err == nil {
		old, _ = stack.Parse(b)
	}
	for name, sec := range f.Services {
		if old == nil || !sameJSON(old.Services[name], sec) {
			out.changed[name] = true
		}
	}
	return out, nil
}

// previewHosts maps a custom host to its generated one in a preview. A
// host that is already generated stays; any other becomes the service's
// platform address.
func previewHosts(hosts map[string]string) func(string) string {
	generated := map[string]bool{}
	for _, h := range hosts {
		generated[h] = true
	}
	return func(h string) string {
		if nh, ok := hosts[h]; ok {
			return nh
		}
		if generated[h] {
			return h
		}
		return ""
	}
}

func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return string(ja) == string(jb)
}

// overlay applies the pull request's file to one preview service whose
// part of it changed: the service builds from the pull request's branch
// with the file's fields on top. It reports whether it did.
func (ps *previewStackFile) overlay(b store.Service, sp *spec.Service, hosts map[string]string) (bool, error) {
	if ps == nil || !ps.changed[b.Name] {
		return false, nil
	}
	raw, ok := ps.file.Services[b.Name]
	if !ok {
		return false, nil
	}
	if sp.Git == nil && b.Spec != nil && b.Spec.Git != nil {
		// It was going to run the base's image: build it instead.
		g := *b.Spec.Git
		g.Branch = ps.src.Branch
		sp.Git, sp.Image = &g, ""
		if b.Spec.Build != nil {
			bb := *b.Spec.Build
			sp.Build = &bb
		}
	}
	out, _, err := stack.Overlay(sp, raw, ps.src, previewHosts(hosts))
	if err != nil {
		return false, err
	}
	var fileEnv struct {
		Env map[string]string `json:"env"`
	}
	_ = json.Unmarshal(raw, &fileEnv)
	for k := range fileEnv.Env {
		out.Env[k] = rewriteHosts(out.Env[k], hosts)
	}
	out.AutoDeploy = false
	*sp = *out
	return true, nil
}

// extraServices creates or updates the preview's services that the pull
// request's file adds (they aren't in the base environment).
func (s *Server) previewExtraServices(ctx context.Context, env store.Environment, ps *previewStackFile, bases []store.Service, hosts map[string]string, who string) ([]store.Service, []string, error) {
	if ps == nil {
		return nil, nil, nil
	}
	inBase := map[string]bool{}
	for _, b := range bases {
		inBase[b.Name] = true
	}
	current, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
	if err != nil {
		return nil, nil, err
	}
	byName := map[string]store.Service{}
	for _, v := range current {
		byName[v.Name] = v
	}
	var out []store.Service
	var names []string
	for _, name := range ps.file.Names() {
		if inBase[name] {
			continue
		}
		overlay := func(cur *store.Service) (*spec.Service, error) {
			var old *spec.Service
			if cur != nil {
				old = cur.Spec
			}
			sp, _, err := stack.Overlay(old, ps.file.Services[name], ps.src, previewHosts(hosts))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			sp.AutoDeploy = false
			keepSecrets(old, sp)
			if err := s.dataSwitch(ctx, cur, sp); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			if err := validSpec(sp, name); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			return sp, nil
		}
		v, exists := byName[name]
		if exists {
			v, err = s.st.EditSpec(ctx, v.ID, who, func(cur store.Service) (*spec.Service, error) { return overlay(&cur) })
		} else {
			var sp *spec.Service
			if sp, err = overlay(nil); err == nil {
				v, err = s.st.CreateService(ctx, env.ID, name, who, sp)
			}
		}
		if err != nil {
			return nil, nil, err
		}
		out = append(out, v)
		names = append(names, name)
	}
	return out, names, nil
}
