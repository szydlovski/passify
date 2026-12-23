package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Environments can be cloned in one action: every service with its spec,
// the shared variables, and the domains, which become generated hosts under
// the platform domain (custom hosts belong to the environment they came
// from). Variables that name a mapped host get the new host instead.

// cloneOptions shape a clone.
type cloneOptions struct {
	// Overrides set shared variables of the new environment after the
	// copy; "" removes one. ${{preview.*}} placeholders are filled in.
	Overrides map[string]string
	// Preview makes the clone a pull request's preview.
	Preview *store.Preview
	// Prepare adjusts each copied spec (previews: branch or base image).
	Prepare func(base store.Service, sp *spec.Service)
	Actor   string
	// OmitSecrets leaves values that look secret out of the copy (see
	// looksSecret): a pull request's code runs in a preview.
	OmitSecrets bool
}

// cloneResult says what a clone did.
type cloneResult struct {
	Environment store.Environment `json:"environment"`
	Services    []store.Service   `json:"services"`
	// Hosts maps each custom host of the base to its generated host.
	Hosts map[string]string `json:"hosts"`
	// Dropped lists custom hosts that got no generated host (no platform domain).
	Dropped []string `json:"dropped,omitempty"`
}

// baseServices loads an environment's services with the spec each one
// runs (the deployed revision, else the current one).
func (s *Server) baseServices(ctx context.Context, envID string) ([]store.Service, error) {
	list, err := s.st.Services(ctx, store.ServiceFilter{EnvID: envID})
	if err != nil {
		return nil, err
	}
	return s.st.WithSpecs(ctx, list, func(v store.Service) int {
		if v.DeployedRevision == 0 {
			return v.Revision
		}
		return v.DeployedRevision
	})
}

func copySpec(sp *spec.Service) *spec.Service {
	b, _ := json.Marshal(sp)
	var out spec.Service
	_ = json.Unmarshal(b, &out)
	return &out
}

// hostMap maps every custom host the base routes to its generated host
// in the new environment.
func hostMap(base []store.Service, env, project, platform string) (map[string]string, []string) {
	owners := engine.HostOwners(base)
	out := map[string]string{}
	var dropped []string
	for h, owner := range owners {
		if platform == "" {
			dropped = append(dropped, h)
			continue
		}
		// A generated host of the base is re-derived the same way.
		out[h] = engine.PlatformHost(owner, env, project, platform)
	}
	sort.Strings(dropped)
	return out, dropped
}

// rewriteHosts swaps whole host names in v for their mapped ones.
func rewriteHosts(v string, hosts map[string]string) string {
	if len(hosts) == 0 || v == "" {
		return v
	}
	keys := make([]string, 0, len(hosts))
	for h := range hosts {
		keys = append(keys, h)
	}
	// Longest first, so a.b.example.com wins over b.example.com.
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, h := range keys {
		re := regexp.MustCompile(`(^|[^a-zA-Z0-9.-])` + regexp.QuoteMeta(h) + `($|[^a-zA-Z0-9.-])`)
		// Repeat: adjacent matches share their boundary characters.
		for i := 0; i < 4 && re.MatchString(v); i++ {
			v = re.ReplaceAllString(v, "${1}"+hosts[h]+"${2}")
		}
	}
	return v
}

func fillPreview(v string, pv *store.Preview, mainURL string) string {
	if pv == nil || !strings.Contains(v, "preview.") {
		return v
	}
	host := strings.TrimPrefix(mainURL, "https://")
	r := strings.NewReplacer(
		"${{preview.number}}", fmt.Sprint(pv.Number),
		"${{preview.branch}}", pv.Branch,
		"${{preview.url}}", mainURL,
		"${{preview.host}}", host,
	)
	return r.Replace(v)
}

// cloneEnvironment copies base into a new environment named name.
func (s *Server) cloneEnvironment(ctx context.Context, p store.Project, base store.Environment, name string, opt cloneOptions) (cloneResult, error) {
	res := cloneResult{}
	svcs, err := s.baseServices(ctx, base.ID)
	if err != nil {
		return res, err
	}
	platform := s.eng.PlatformDomain(ctx)
	res.Hosts, res.Dropped = hostMap(svcs, name, p.Name, platform)
	if res.Hosts == nil {
		res.Hosts = map[string]string{}
	}
	if opt.Preview != nil {
		opt.Preview.MainURL = mainURL(svcs, res.Hosts, name, p.Name, platform)
	}
	env, err := s.st.CreateEnvironmentFrom(ctx, p.ID, name, base.ID, opt.Preview)
	if err != nil {
		return res, err
	}
	res.Environment = env
	fail := func(err error) (cloneResult, error) {
		_ = s.st.DeleteEnvironment(context.WithoutCancel(ctx), env.ID)
		return res, err
	}
	actor := opt.Actor
	if actor == "" {
		actor = "you"
	}
	mainU := ""
	if opt.Preview != nil {
		mainU = opt.Preview.MainURL
	}
	_ = mainU

	// Shared variables.
	ev, err := s.st.EnvVars(ctx, base.ID)
	if err != nil {
		return fail(err)
	}
	vars := map[string]string{}
	for k, v := range ev.Vars {
		if opt.OmitSecrets && looksSecret(k, v) {
			continue
		}
		vars[k] = rewriteHosts(v, res.Hosts)
	}
	for k, v := range opt.Overrides {
		if v == "" {
			delete(vars, k)
			continue
		}
		vars[k] = fillPreview(v, opt.Preview, mainU)
	}
	if len(vars) > 0 {
		if _, err := s.st.SetEnvVars(ctx, env.ID, -1, actor+" (clone of "+base.Name+")", vars); err != nil {
			return fail(err)
		}
	}

	// Services.
	for _, b := range svcs {
		sp := previewSpec(b, res.Hosts, opt.Preview, opt.Prepare, opt.OmitSecrets, opt.Overrides)
		if err := validSpec(sp, b.Name); err != nil {
			return fail(fmt.Errorf("%s: %w", b.Name, err))
		}
		v, err := s.st.CreateService(ctx, env.ID, b.Name, actor+" (clone of "+base.Name+")", sp)
		if err != nil {
			return fail(err)
		}
		s.copyAccess(ctx, b.ID, v.ID)
		v.Spec = sp
		res.Services = append(res.Services, v)
	}
	return res, nil
}

// mainURL is the address a preview opens with: the generated host of the
// service serving "/" on its first custom host, else the first platform URL.
func mainURL(svcs []store.Service, hosts map[string]string, env, project, platform string) string {
	if platform == "" {
		return ""
	}
	sorted := append([]store.Service(nil), svcs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var fallback string
	for _, sv := range sorted {
		for _, d := range sv.Spec.Domains {
			if d.Platform() {
				if fallback == "" {
					fallback = "https://" + engine.PlatformHost(sv.Name, env, project, platform)
				}
				continue
			}
			if h, ok := hosts[d.Host]; ok && (len(d.Paths) == 0) {
				return "https://" + h
			}
			if h, ok := hosts[d.Host]; ok && fallback == "" {
				fallback = "https://" + h
			}
		}
	}
	return fallback
}

// opPoll is how often waitOp looks at an operation (tests shorten it).
var opPoll = 1500 * time.Millisecond

// waitOp waits for an operation to finish.
func (s *Server) waitOp(ctx context.Context, id string) (store.Operation, error) {
	for {
		op, err := s.st.Op(ctx, id)
		if err != nil {
			return op, err
		}
		if op.State != "running" && op.State != "queued" {
			return op, nil
		}
		select {
		case <-ctx.Done():
			return op, ctx.Err()
		case <-time.After(opPoll):
		}
	}
}

// deployAll deploys services in dependency order, databases first, and
// waits for every deploy, except those whose server is away. It returns each
// service's failure, if any.
func (s *Server) deployAll(ctx context.Context, svcs []store.Service, actor string, between func(context.Context) error) map[string]string {
	failed := map[string]string{}
	var dbs, rest []store.Service
	for _, v := range svcs {
		if v.Kind == spec.KindDatabase {
			dbs = append(dbs, v)
		} else {
			rest = append(rest, v)
		}
	}
	wave := func(list []store.Service) {
		var started []store.Operation
		later := map[string]<-chan store.Operation{}
		for _, v := range list {
			op, err := s.startDeployAs(ctx, v, actor)
			if err != nil && mustWait(err) {
				if later[v.Name], err = s.deployLater(ctx, v, actor); err == nil {
					continue
				}
			}
			if err != nil {
				failed[v.Name] = err.Error()
				continue
			}
			started = append(started, op)
		}
		for name, ch := range later {
			select {
			case op, ok := <-ch:
				if !ok {
					failed[name] = "could not be deployed after the operation it waited for"
					continue
				}
				if op.ID == "" { // the others don't wait for its server
					failed[name] = "its server doesn't answer: it is deployed once it does"
					continue
				}
				started = append(started, op)
			case <-ctx.Done():
				failed[name] = ctx.Err().Error()
			}
		}
		for _, op := range started {
			done, err := s.waitOp(ctx, op.ID)
			name := op.Target[strings.LastIndex(op.Target, ".")+1:]
			switch {
			case err != nil:
				failed[name] = err.Error()
			case done.State != "succeeded":
				failed[name] = done.Error
			}
		}
	}
	wave(dbs)
	if between != nil {
		if err := between(ctx); err != nil {
			failed["(databases)"] = err.Error()
		}
	}
	wave(rest)
	return failed
}

// startDeployAs deploys a service's newest revision outside a request.
func (s *Server) startDeployAs(ctx context.Context, v store.Service, actor string) (store.Operation, error) {
	v, err := s.st.Service(ctx, v.ID)
	if err != nil {
		return store.Operation{}, err
	}
	sp := v.Spec
	missing, err := s.missingInputs(ctx, v, sp)
	if err != nil {
		return store.Operation{}, err
	}
	if len(missing) > 0 {
		return store.Operation{}, missingInputsError(v, missing)
	}
	return s.runner.Start(ctx, ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "deploy", Actor: actor, Revision: v.Revision,
		Steps: engine.DeploySteps(sp),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		return s.eng.Deploy(ctx, rep, v, sp, v.Revision)
	})
}

// removeEnvironment deletes every service of an environment (containers,
// and volumes when purge is set), then the environment itself.
func (s *Server) removeEnvironment(ctx context.Context, env store.Environment, purge, force bool, actor string) error {
	if err := s.removeServices(ctx, env, purge, force, actor); err != nil {
		return err
	}
	if err := s.st.DeleteEnvironment(ctx, env.ID); err != nil {
		return err
	}
	s.eng.RemoveEnvNetwork(ctx, env.ID)
	if err := s.eng.SyncRoutes(ctx); err != nil {
		s.log.Warn("route sync after environment removal", "err", err)
	}
	s.notify("environments")
	return nil
}

// removeServices deletes every service of an environment, one operation
// each, and says which it couldn't.
func (s *Server) removeServices(ctx context.Context, env store.Environment, purge, force bool, actor string) error {
	svcs, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
	if err != nil {
		return err
	}
	var errs []error
	for _, lite := range svcs {
		v, err := s.st.Service(ctx, lite.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.forgetLater(ctx, v.ID)
		if busy := s.runner.Busy(v.ID); busy != "" {
			s.runner.Cancel(busy)
			_, _ = s.waitOp(ctx, busy)
		}
		op, err := s.runner.Start(ctx, ops.Request{
			ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "delete", Actor: actor,
		}, func(ctx context.Context, rep *ops.Reporter) error {
			s.endJobs(ctx, v.ID)
			if err := s.eng.Remove(ctx, rep, v, v.Spec, purge, force); err != nil {
				return err
			}
			return s.st.DeleteService(ctx, v.ID)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", v.Name, err))
			continue
		}
		if done, err := s.waitOp(ctx, op.ID); err != nil || done.State != "succeeded" {
			errs = append(errs, fmt.Errorf("%s: %s", v.Name, done.Error))
		}
	}
	return errors.Join(errs...)
}

// ---- handlers ----

func findEnv(p store.Project, ref string) (store.Environment, bool) {
	for _, e := range p.Environments {
		if e.Name == ref || e.ID == ref {
			return e, true
		}
	}
	return store.Environment{}, false
}

// createEnvironment adds an environment, empty or cloned:
// POST {"name", "from"?, "overrides"?, "deploy"?}.
func (s *Server) createEnvironment(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	var body struct {
		Name      string            `json:"name"`
		From      string            `json:"from"`
		Overrides map[string]string `json:"overrides"`
		Deploy    bool              `json:"deploy"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if !spec.ValidName(body.Name) {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid environment name %q", body.Name)
	}
	if body.From == "" {
		e, err := s.st.CreateEnvironment(r.Context(), p.ID, body.Name)
		if err != nil {
			return err
		}
		s.notify("environments")
		writeJSON(w, 201, e)
		return nil
	}
	base, ok := findEnv(p, body.From)
	if !ok {
		return errf(404, "not_found", "", "environment %q not found in %s", body.From, p.Name)
	}
	for k := range body.Overrides {
		if !varName.MatchString(k) {
			return errf(422, "invalid_name", "names use letters, digits and _, and don't start with a digit", "invalid variable name %q", k)
		}
	}
	res, err := s.cloneEnvironment(r.Context(), p, base, body.Name, cloneOptions{Overrides: body.Overrides, Actor: actor(r)})
	if err != nil {
		var ae *apiError
		if errors.Is(err, store.ErrConflict) || errors.As(err, &ae) {
			return err
		}
		return errf(422, "clone_failed", "", "%v", err)
	}
	s.notify("environments")
	if body.Deploy && len(res.Services) > 0 {
		who := actor(r)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			if failed := s.deployAll(ctx, res.Services, who, nil); len(failed) > 0 {
				s.log.Warn("clone deploy", "environment", p.Name+"."+body.Name, "failed", failed)
			}
		}()
	}
	writeJSON(w, 201, res)
	return nil
}

// deleteEnvironment removes an environment and all its services:
// DELETE /projects/{ref}/environments/{env}?purge=1 also deletes volumes.
func (s *Server) deleteEnvironment(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	env, ok := findEnv(p, r.PathValue("env"))
	if !ok {
		return errf(404, "not_found", "", "environment %q not found in %s", r.PathValue("env"), p.Name)
	}
	if len(p.Environments) == 1 {
		return errf(409, "last_environment", "delete the project instead (projects.delete with services=1 takes its services with it)", "%s is the only environment of %s", env.Name, p.Name)
	}
	for _, o := range p.Environments {
		if o.BaseEnvID == env.ID && o.Preview != nil {
			return errf(409, "in_use", "close or remove its previews first", "previews of %s are based on %s", p.Name, env.Name)
		}
	}
	purge, force := r.URL.Query().Get("purge") == "1" || env.Preview != nil, r.URL.Query().Get("force") == "1"
	svcs, err := s.st.Services(r.Context(), store.ServiceFilter{EnvID: env.ID})
	if err != nil {
		return err
	}
	if err := s.checkReachable(r.Context(), svcs, force); err != nil {
		return err
	}
	who := actor(r)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := s.removeEnvironment(ctx, env, purge, force, who); err != nil {
			s.log.Warn("remove environment", "environment", p.Name+"."+env.Name, "err", err)
		}
	}()
	writeJSON(w, 202, map[string]any{"removing": env})
	return nil
}
