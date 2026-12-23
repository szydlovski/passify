package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/backup"
	"passify/internal/github"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
	"passify/internal/uptime"
)

// Pull request previews: a pull request in a project's repository opens
// environment pr-<n>, cloned from the base environment. Services whose
// watch paths the pull request touches are built from its branch; the rest
// run the base's images. GitHub gets a deployment (with "View deployment")
// and one comment kept up to date. Closing or merging removes everything.

const keyPreviews = "previews.settings."

// PreviewSettings are a project's preview rules.
type PreviewSettings struct {
	Enabled bool   `json:"enabled"`
	Base    string `json:"base"` // environment to clone, default production
	// Database: "empty" (default) or "backup": databases start from the
	// base's latest app backup.
	Database string `json:"database"`
	// SeedService and SeedCommand run once in a fresh preview, after it is up.
	SeedService string `json:"seedService,omitempty"`
	SeedCommand string `json:"seedCommand,omitempty"`
	// TTLHours removes a preview this long after its last push (default 72).
	TTLHours int `json:"ttlHours"`
	// Max previews at once per project (default 3).
	Max int `json:"max"`
	// SleepMinutes stops a preview with no requests for this long; the next
	// request wakes it. 0 never sleeps.
	SleepMinutes int `json:"sleepMinutes"`
	// Protection: "signin" (panel sign-in), "password" or "none".
	Protection string `json:"protection"`
	// Password is only ever sent in; what is kept is PasswordHash (bcrypt).
	// Settings saved before 1.0.4 may still hold Password itself.
	Password     string `json:"password,omitempty"`
	PasswordHash string `json:"passwordHash,omitempty"`
	// Secrets: "omit" (the default) leaves values that look secret (names
	// like *_TOKEN, *_SECRET, *PASSWORD*, *_KEY, URLs with a password) out
	// of previews, since a pull request's code runs there; set them in
	// Overrides. "copy" copies every value of the base.
	Secrets string `json:"secrets,omitempty"`
	// Overrides set shared variables in previews; values may use
	// ${{preview.url}}, ${{preview.host}}, ${{preview.number}},
	// ${{preview.branch}}. "" removes a copied variable.
	Overrides map[string]string `json:"overrides,omitempty"`
}

func defaultPreviewSettings() PreviewSettings {
	return PreviewSettings{Base: "production", Database: "empty", TTLHours: 72, Max: 3, SleepMinutes: 30, Protection: "signin", Secrets: "omit"}
}

func (s *Server) previewSettings(ctx context.Context, projectID string) (PreviewSettings, error) {
	c := defaultPreviewSettings()
	raw, err := s.st.Setting(ctx, keyPreviews+projectID)
	if errors.Is(err, store.ErrNotFound) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

// previewState is what runs in the background for previews.
type previewState struct {
	mu       sync.Mutex
	running  map[string]bool          // project id + "#" + number
	pending  map[string]previewAction // the latest request while one runs
	seen     map[string]time.Time     // preview host → last request
	codes    map[string]gateCode      // sign-in codes
	uptime   *uptime.Checker          // see watch.go
	gates    map[string]gate          // "host service" → a protected domain's gate
	owners   map[string]string        // host by name → the service that has it, "" for several
	hosts    map[string]previewHost   // preview host → its environment
	cookieMu sync.Mutex
	key      []byte
	// power: one sleep or wake per environment at a time, so a wake that
	// comes in while the stops are being queued waits for them.
	power sync.Map // env id → *sync.Mutex
}

type previewAction struct {
	pr    *github.PullRequest
	close bool
	actor string
	run   func(context.Context) error // instead of opening or closing it
}

func newPreviewState() *previewState {
	return &previewState{running: map[string]bool{}, pending: map[string]previewAction{},
		seen: map[string]time.Time{}, codes: map[string]gateCode{}}
}

func previewEnvName(n int) string { return "pr-" + strconv.Itoa(n) }

// queuePreview runs act for a project's pull request, after any action
// already running for it; only the latest waiting action is kept.
func (s *Server) queuePreview(projectID string, act previewAction) {
	key := previewKey(projectID, act.pr.Number)
	ps := s.previews
	ps.mu.Lock()
	if ps.running[key] {
		if act.run == nil { // else what runs now changes whether it is wanted
			ps.pending[key] = act
		}
		ps.mu.Unlock()
		return
	}
	ps.running[key] = true
	ps.mu.Unlock()
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			var err error
			switch {
			case act.run != nil:
				err = act.run(ctx)
			case act.close:
				err = s.closePreview(ctx, projectID, act.pr, act.actor)
			default:
				err = s.syncPreview(ctx, projectID, act.pr, act.actor)
			}
			cancel()
			if err != nil {
				s.log.Warn("preview", "project", projectID, "pr", act.pr.Number, "err", err)
			}
			ps.mu.Lock()
			next, ok := ps.pending[key]
			if !ok {
				delete(ps.running, key)
				ps.mu.Unlock()
				return
			}
			delete(ps.pending, key)
			ps.mu.Unlock()
			act = next
		}
	}()
}

func previewKey(projectID string, number int) string { return projectID + "#" + strconv.Itoa(number) }

// busy reports whether something runs for a pull request's preview.
func (ps *previewState) busy(projectID string, number int) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.running[previewKey(projectID, number)]
}

// projectRepos are the GitHub repositories the base environment builds from.
func projectRepos(svcs []store.Service) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range svcs {
		if v.Spec == nil || v.Spec.Git == nil {
			continue
		}
		r := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(v.Spec.Git.Repo, "https://github.com/"), "github.com/"), ".git"))
		if strings.Count(r, "/") == 1 && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

// previewPlan decides, per service, whether a preview builds the pull
// request's branch or runs the base's image.
func previewPlan(pr *github.PullRequest, files []string) func(base store.Service, sp *spec.Service) bool {
	return func(base store.Service, sp *spec.Service) bool {
		sp.AutoDeploy = false
		if sp.Git == nil {
			return false
		}
		same := sameRepo(sp.Git.Repo, pr.Base.Repo.FullName)
		reuse := base.LiveImage != "" && sp.Kind == spec.KindApp
		switch {
		case same && (watched(sp.Git.WatchPaths, files) || !reuse):
			sp.Git.Branch = pr.Head.Ref
			return true
		case reuse:
			sp.Image, sp.Git, sp.Build = base.LiveImage, nil, nil
		}
		return false
	}
}

// syncPreview opens or updates a pull request's preview and deploys it.
func (s *Server) syncPreview(ctx context.Context, projectID string, pr *github.PullRequest, who string) error {
	p, err := s.st.Project(ctx, projectID)
	if err != nil {
		return err
	}
	cfg, err := s.previewSettings(ctx, p.ID)
	if err != nil {
		return err
	}
	base, ok := findEnv(p, cfg.Base)
	if !ok {
		return fmt.Errorf("base environment %q not found", cfg.Base)
	}
	repo := pr.Base.Repo.FullName
	name := previewEnvName(pr.Number)
	files, err := s.gh.PullFiles(ctx, repo, pr.Number)
	if err != nil {
		return fmt.Errorf("list changed files: %w", err)
	}
	plan := previewPlan(pr, files)
	var built, stackProblems []string
	// A pull request that edits the stack file previews the edit.
	pstack, err := s.previewStack(ctx, base, pr, files)
	if err != nil {
		stackProblems = append(stackProblems, "stack file: "+err.Error())
	}
	bases0, err := s.baseServices(ctx, base.ID)
	if err != nil {
		return err
	}
	stackHosts, _ := hostMap(bases0, name, p.Name, s.eng.PlatformDomain(ctx))
	prepare := func(b store.Service, sp *spec.Service) {
		build := plan(b, sp)
		if ok, err := pstack.overlay(b, sp, stackHosts); err != nil {
			stackProblems = append(stackProblems, b.Name+": "+err.Error())
		} else if ok {
			build = true
		}
		if build {
			built = append(built, b.Name)
		}
	}
	now := time.Now().UTC()
	expires := now.Add(time.Duration(max(cfg.TTLHours, 1)) * time.Hour).Format(time.RFC3339)
	env, exists := findEnv(p, name)
	if exists && env.Preview == nil {
		return fmt.Errorf("%s already exists and is not a preview", name)
	}
	fresh := !exists
	var svcs []store.Service
	if fresh {
		count := 0
		for _, e := range p.Environments {
			if e.Preview != nil {
				count++
			}
		}
		if limit := max(cfg.Max, 1); count >= limit {
			body := s.previewComment(ctx, p, &store.Preview{Number: pr.Number, State: "limit",
				Message: fmt.Sprintf("%s already has %d previews, the most it keeps at once. Close another pull request, or raise the limit in Passify.", p.Name, limit)}, cfg)
			_, err := s.gh.UpsertComment(ctx, repo, pr.Number, 0, body)
			return err
		}
		pv := &store.Preview{Repo: repo, Number: pr.Number, Title: pr.Title, Branch: pr.Head.Ref, SHA: pr.Head.SHA,
			URL: pr.HTMLURL, Author: pr.User.Login, State: "deploying", CreatedAt: now.Format(time.RFC3339), ExpiresAt: expires}
		res, err := s.cloneEnvironment(ctx, p, base, name, cloneOptions{Overrides: cfg.Overrides, Preview: pv, Prepare: prepare, Actor: who,
			OmitSecrets: cfg.Secrets != "copy"})
		if err != nil {
			return fmt.Errorf("clone %s: %w", base.Name, err)
		}
		env, svcs = res.Environment, res.Services
		env.Preview.Built = built
	} else {
		// Follow the base's current specs, re-deciding what to build.
		bases, err := s.baseServices(ctx, base.ID)
		if err != nil {
			return err
		}
		current, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
		if err != nil {
			return err
		}
		byName := map[string]store.Service{}
		for _, v := range current {
			byName[v.Name] = v
		}
		hosts, _ := hostMap(bases, name, p.Name, s.eng.PlatformDomain(ctx))
		for _, b := range bases {
			sp := previewSpec(b, hosts, env.Preview, prepare, cfg.Secrets != "copy", cfg.Overrides)
			if err := validSpec(sp, b.Name); err != nil {
				return fmt.Errorf("%s: %w", b.Name, err)
			}
			v, ok := byName[b.Name]
			if !ok {
				if v, err = s.st.CreateService(ctx, env.ID, b.Name, who, sp); err != nil {
					return err
				}
				s.copyAccess(ctx, b.ID, v.ID)
			} else {
				v, err = s.st.EditSpec(ctx, v.ID, who, func(cur store.Service) (*spec.Service, error) {
					// The preview's own variables (edited in the panel, or
					// secrets left out of the copy and set here) win.
					next := copySpec(sp)
					for k, val := range cur.Spec.Env {
						if _, copied := next.Env[k]; !copied {
							if next.Env == nil {
								next.Env = map[string]string{}
							}
							next.Env[k] = val
						}
					}
					return next, nil
				})
				if err != nil {
					return err
				}
			}
			svcs = append(svcs, v)
		}
		env.Preview.Title, env.Preview.Branch, env.Preview.SHA = pr.Title, pr.Head.Ref, pr.Head.SHA
		env.Preview.State, env.Preview.Message, env.Preview.ExpiresAt, env.Preview.Built = "deploying", "", expires, built
	}
	extra, extraNames, err := s.previewExtraServices(ctx, env, pstack, bases0, stackHosts, who)
	if err != nil {
		stackProblems = append(stackProblems, err.Error())
	}
	svcs = append(svcs, extra...)
	env.Preview.Built = append(env.Preview.Built, extraNames...)
	pv := env.Preview
	s.savePreview(ctx, env.ID, pv)

	// GitHub: a deployment for this commit, and the comment.
	ghEnv := p.Name + " · " + name
	if id, err := s.gh.CreateDeployment(ctx, repo, pr.Head.SHA, ghEnv, "Passify preview"); err != nil {
		s.log.Warn("preview: create deployment", "err", err)
	} else {
		pv.DeploymentID = id
		_ = s.gh.SetDeploymentStatus(ctx, repo, id, "in_progress", "", s.previewLogURL(ctx, p, name), "Deploying")
	}
	s.updatePreviewComment(ctx, p, env, cfg)

	// Deploy: databases, their data, then everything else.
	var between func(context.Context) error
	if fresh && cfg.Database == "backup" {
		between = func(ctx context.Context) error { return s.restorePreviewData(ctx, base, svcs) }
	}
	failed := s.deployAll(ctx, svcs, "GitHub pull request #"+strconv.Itoa(pr.Number), between)
	if len(stackProblems) > 0 {
		failed["passify.json"] = strings.Join(stackProblems, "; ")
	}
	if fresh && len(failed) == 0 && cfg.SeedService != "" && strings.TrimSpace(cfg.SeedCommand) != "" {
		if err := s.seedPreview(ctx, svcs, cfg); err != nil {
			failed["seed"] = err.Error()
		}
	}

	env2, err := s.st.Environment(ctx, env.ID)
	if err == nil && env2.Preview != nil {
		env2.Preview.DeploymentID, env2.Preview.Built = pv.DeploymentID, pv.Built
		env = env2
		pv = env.Preview
	}
	pv.State, pv.Message = "ready", ""
	ghState, desc := "success", "Preview ready"
	if len(failed) > 0 {
		var parts []string
		for k, v := range failed {
			parts = append(parts, k+": "+v)
		}
		sort.Strings(parts)
		pv.State, pv.Message = "failed", strings.Join(parts, "; ")
		ghState, desc = "failure", "Deploy failed: "+pv.Message
	}
	s.savePreview(ctx, env.ID, pv)
	if pv.DeploymentID != 0 {
		if err := s.gh.SetDeploymentStatus(ctx, repo, pv.DeploymentID, ghState, pv.MainURL, s.previewLogURL(ctx, p, name), desc); err != nil {
			s.log.Warn("preview: deployment status", "err", err)
		}
	}
	s.updatePreviewComment(ctx, p, env, cfg)
	s.markSeen(ctx, env.ID)
	return nil
}

// copiedVolume names the fresh volume a copy gets in place of an existing
// one: "data" for a database's, else the old name in lowercase.
func copiedVolume(sp *spec.Service, v spec.Volume) string {
	if sp.Kind == spec.KindDatabase || sp.Kind == spec.KindBucket {
		return "data"
	}
	return strings.ToLower(v.External)
}

// previewSpec is a base service's spec as a preview runs it.
func previewSpec(b store.Service, hosts map[string]string, pv *store.Preview, prepare func(store.Service, *spec.Service), omitSecrets bool, overrides map[string]string) *spec.Service {
	sp := copySpec(b.Spec)
	// A copy starts with volumes of its own: what the base took over from
	// elsewhere on the server (volumes, networks, a compose project) is the
	// base's alone, and two databases on one volume would destroy it.
	for i, v := range sp.Volumes {
		if v.External != "" {
			sp.Volumes[i].Name, sp.Volumes[i].External = copiedVolume(sp, v), ""
		}
	}
	sp.Networks = nil
	if sp.Compose != nil {
		sp.Compose.Project = ""
	}
	if pv != nil {
		// A pull request's code never gets the base's host mounts (the
		// Docker socket would be root on the server).
		var vols []spec.Volume
		for _, v := range sp.Volumes {
			if v.Source == "" {
				vols = append(vols, v)
			}
		}
		sp.Volumes = vols
		if sp.Compose != nil {
			sp.Compose.Host = false
		}
	}
	if omitSecrets {
		for k, v := range sp.Env {
			if looksSecret(k, v) {
				// An override of the same name fills it in instead.
				if o, ok := overrides[k]; ok && o != "" {
					sp.Env[k] = o
				} else {
					delete(sp.Env, k)
				}
			}
		}
		if sp.Build != nil {
			for k, v := range sp.Build.Args {
				if looksSecret(k, v) {
					delete(sp.Build.Args, k)
				}
			}
			sp.Build.Secrets = nil
		}
	}
	var ds []spec.Domain
	for _, d := range sp.Domains {
		if !d.Platform() {
			nh, ok := hosts[d.Host]
			if !ok || !d.Serves() {
				continue
			}
			d.Host, d.HTTPS, d.Proxied = nh, nil, false
		}
		ds = append(ds, d)
	}
	sp.Domains = copiedDomains(ds, pv != nil)
	// Server ports belong to one service; a copy would take them twice.
	sp.Ports = nil
	if pv != nil {
		// A pull request's preview doesn't run the scheduled jobs.
		sp.Cron = nil
	}
	mainU := ""
	if pv != nil {
		mainU = pv.MainURL
	}
	for k, v := range sp.Env {
		sp.Env[k] = fillPreview(rewriteHosts(v, hosts), pv, mainU)
	}
	if sp.Build != nil {
		for k, v := range sp.Build.Args {
			sp.Build.Args[k] = fillPreview(rewriteHosts(v, hosts), pv, mainU)
		}
	}
	if prepare != nil {
		prepare(b, sp)
	}
	return sp
}

func (s *Server) savePreview(ctx context.Context, envID string, pv *store.Preview) {
	if err := s.st.SetPreview(ctx, envID, pv); err != nil {
		s.log.Warn("preview: save", "err", err)
	}
	s.notify("environments")
}

// restorePreviewData fills a fresh preview's databases from the base's
// latest app backup.
func (s *Server) restorePreviewData(ctx context.Context, base store.Environment, svcs []store.Service) error {
	if s.backups == nil {
		return errors.New("backups are off")
	}
	runs, err := s.backups.Runs(ctx, backup.Apps)
	if err != nil {
		return err
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].StartedAt.After(runs[j].StartedAt) })
	bases, err := s.st.Services(ctx, store.ServiceFilter{EnvID: base.ID})
	if err != nil {
		return err
	}
	baseID := map[string]string{}
	for _, b := range bases {
		baseID[b.Name] = b.ID
	}
	var errs []error
	for _, v := range svcs {
		if v.Kind != spec.KindDatabase {
			continue
		}
		full, err := s.st.Service(ctx, v.ID)
		if err != nil || full.Spec.Database == nil || !full.Spec.Database.HasDatabases() {
			continue
		}
		dbs := append([]string{full.Spec.Database.Database}, func() []string {
			var n []string
			for _, d := range full.Spec.Database.Databases {
				n = append(n, d.Name)
			}
			return n
		}()...)
		for _, db := range dbs {
			run, item, ok := latestDump(runs, baseID[v.Name], db)
			if !ok {
				continue
			}
			rc, err := s.backups.Open(ctx, backup.Apps, run, item)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", v.Name, db, err))
				continue
			}
			var log strings.Builder
			err = s.eng.RestoreDatabase(ctx, v.ID, full.Spec.Database, db, false, rc, &log)
			rc.Close()
			if err != nil {
				errs = append(errs, fmt.Errorf("restore %s/%s from %s: %w", v.Name, db, run, err))
			}
		}
	}
	return errors.Join(errs...)
}

func latestDump(runs []backup.Run, serviceID, db string) (string, string, bool) {
	for _, r := range runs {
		for _, it := range r.Items {
			if it.ServiceID == serviceID && it.Database == db && it.Error == "" && (it.Local || it.Uploaded) {
				return r.ID, it.Name, true
			}
		}
	}
	return "", "", false
}

func (s *Server) seedPreview(ctx context.Context, svcs []store.Service, cfg PreviewSettings) error {
	for _, v := range svcs {
		if v.Name != cfg.SeedService {
			continue
		}
		out, err := s.eng.RunIn(ctx, v.ID, cfg.SeedCommand)
		if err != nil {
			return fmt.Errorf("%s in %s: %v: %s", cfg.SeedCommand, v.Name, err, lastLines(out, 5))
		}
		return nil
	}
	return fmt.Errorf("no service %q to seed from", cfg.SeedService)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

// closePreview removes a pull request's preview.
func (s *Server) closePreview(ctx context.Context, projectID string, pr *github.PullRequest, who string) error {
	p, err := s.st.Project(ctx, projectID)
	if err != nil {
		return err
	}
	env, ok := findEnv(p, previewEnvName(pr.Number))
	if !ok || env.Preview == nil || !strings.EqualFold(env.Preview.Repo, pr.Base.Repo.FullName) {
		return nil
	}
	return s.dropPreview(ctx, p, env, "Removed: the pull request was "+map[bool]string{true: "merged", false: "closed"}[pr.Merged]+".", who)
}

// dropPreview tears a preview down and tells GitHub.
func (s *Server) dropPreview(ctx context.Context, p store.Project, env store.Environment, why, who string) error {
	cfg, _ := s.previewSettings(ctx, p.ID)
	pv := env.Preview
	pv.State, pv.Message = "removing", why
	s.savePreview(ctx, env.ID, pv)
	if pv.DeploymentID != 0 {
		_ = s.gh.SetDeploymentStatus(ctx, pv.Repo, pv.DeploymentID, "inactive", "", "", why)
	}
	err := s.removeEnvironment(ctx, env, true, true, who)
	pv.State = "removed"
	if err != nil {
		pv.State, pv.Message = "failed", "removal failed: "+err.Error()
		s.savePreview(ctx, env.ID, pv)
	}
	if pv.CommentID != 0 {
		_, _ = s.gh.UpsertComment(ctx, pv.Repo, pv.Number, pv.CommentID, s.previewComment(ctx, p, pv, cfg))
	}
	s.forgetPreviewHosts(env.ID)
	return err
}

func (s *Server) previewLogURL(ctx context.Context, p store.Project, env string) string {
	if h := s.eng.PanelHost(ctx); h != "" {
		return "https://" + h + "/p/" + p.Name + "/" + env
	}
	return ""
}

// ---- the pull request comment ----

const commentMarker = "<!-- passify-preview -->"

func (s *Server) updatePreviewComment(ctx context.Context, p store.Project, env store.Environment, cfg PreviewSettings) {
	pv := env.Preview
	body := s.previewComment(ctx, p, pv, cfg)
	id, err := s.gh.UpsertComment(ctx, pv.Repo, pv.Number, pv.CommentID, body)
	if err != nil {
		s.log.Warn("preview: comment", "err", err)
		return
	}
	if id != pv.CommentID {
		pv.CommentID = id
		s.savePreview(ctx, env.ID, pv)
	}
}

func (s *Server) previewComment(ctx context.Context, p store.Project, pv *store.Preview, cfg PreviewSettings) string {
	var b strings.Builder
	b.WriteString(commentMarker + "\n")
	fmt.Fprintf(&b, "**Passify preview** · `%s` of %s\n\n", previewEnvName(pv.Number), p.Name)
	short := pv.SHA
	if len(short) > 7 {
		short = short[:7]
	}
	switch pv.State {
	case "limit":
		b.WriteString("⏸️ No preview yet. " + pv.Message + "\n")
		return b.String()
	case "removed", "removing":
		b.WriteString("🧹 " + pv.Message + " The preview and its data are gone.\n")
		return b.String()
	case "deploying":
		fmt.Fprintf(&b, "⏳ Deploying `%s`…\n", short)
	case "failed":
		fmt.Fprintf(&b, "❌ Deploying `%s` failed: %s\n", short, pv.Message)
	default:
		fmt.Fprintf(&b, "✅ Ready at `%s`", short)
		if pv.MainURL != "" {
			fmt.Fprintf(&b, ": %s", pv.MainURL)
		}
		b.WriteString("\n")
	}
	if list := s.previewURLs(ctx, p, pv); len(list) > 0 {
		b.WriteString("\n| Service | Address | Runs |\n|---|---|---|\n")
		built := map[string]bool{}
		for _, n := range pv.Built {
			built[n] = true
		}
		for _, row := range list {
			runs := "base image"
			switch {
			case built[row.name]:
				runs = "built from this branch"
			case row.kind == spec.KindDatabase:
				runs = map[string]string{"backup": "latest backup", "empty": "empty database"}[cfg.Database]
			}
			addr := "internal"
			if len(row.urls) > 0 {
				addr = strings.Join(row.urls, "<br>")
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", row.name, addr, runs)
		}
	}
	var notes []string
	if cfg.SleepMinutes > 0 {
		notes = append(notes, fmt.Sprintf("sleeps after %d minutes without requests and wakes on the next one", cfg.SleepMinutes))
	}
	switch cfg.Protection {
	case "signin":
		notes = append(notes, "asks for Passify sign-in")
	case "password":
		notes = append(notes, "asks for the preview password")
	}
	if t, err := time.Parse(time.RFC3339, pv.ExpiresAt); err == nil {
		notes = append(notes, "is removed "+t.UTC().Format("2 Jan 15:04 UTC")+" unless pushed to again")
	}
	if len(notes) > 0 {
		b.WriteString("\nThis preview " + strings.Join(notes, ", ") + ".")
	}
	if u := s.previewLogURL(ctx, p, previewEnvName(pv.Number)); u != "" {
		fmt.Fprintf(&b, " [Open in Passify](%s)", u)
	}
	b.WriteString("\n")
	return b.String()
}

type previewRow struct {
	name string
	kind spec.Kind
	urls []string
}

// previewURLs lists a preview's services with their addresses.
func (s *Server) previewURLs(ctx context.Context, p store.Project, pv *store.Preview) []previewRow {
	env, ok := findEnv(p, previewEnvName(pv.Number))
	if !ok {
		if fresh, err := s.st.Project(ctx, p.ID); err == nil {
			env, ok = findEnv(fresh, previewEnvName(pv.Number))
		}
	}
	if !ok {
		return nil
	}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
	if err != nil {
		return nil
	}
	routes, _ := s.eng.Routes(ctx)
	var out []previewRow
	for _, v := range svcs {
		row := previewRow{name: v.Name, kind: v.Kind}
		seen := map[string]bool{}
		for _, r := range routes {
			if r.ServiceID != v.ID {
				continue
			}
			u := "https://" + r.Host
			if len(r.Paths) > 0 {
				u += strings.Join(r.Paths, ", ")
			}
			if !seen[u] {
				seen[u] = true
				row.urls = append(row.urls, u)
			}
		}
		out = append(out, row)
	}
	return out
}

// ---- webhook ----

// pullRequestHook handles GitHub's pull_request events.
func (s *Server) pullRequestHook(w http.ResponseWriter, r *http.Request, body []byte) error {
	var ev struct {
		Action      string              `json:"action"`
		PullRequest *github.PullRequest `json:"pull_request"`
	}
	if err := json.Unmarshal(body, &ev); err != nil || ev.PullRequest == nil {
		return errf(400, "bad_request", "", "invalid pull_request payload")
	}
	pr := ev.PullRequest
	var act previewAction
	switch ev.Action {
	case "opened", "reopened", "synchronize", "ready_for_review":
		act = previewAction{pr: pr, actor: "GitHub pull request"}
	case "closed":
		act = previewAction{pr: pr, close: true, actor: "GitHub pull request"}
	default:
		writeJSON(w, 202, map[string]any{"ignored": ev.Action})
		return nil
	}
	if !act.close && pr.Fork() {
		writeJSON(w, 202, map[string]any{"ignored": "pull requests from forks get no preview"})
		return nil
	}
	ps, err := s.st.Projects(r.Context())
	if err != nil {
		return err
	}
	var queued []string
	for _, p := range ps {
		cfg, err := s.previewSettings(r.Context(), p.ID)
		if err != nil || (!cfg.Enabled && !act.close) {
			continue
		}
		base, ok := findEnv(p, cfg.Base)
		if !ok {
			continue
		}
		if act.close {
			// One that is being opened may not be there yet: the close waits.
			e, ok := findEnv(p, previewEnvName(pr.Number))
			mine := ok && e.Preview != nil && strings.EqualFold(e.Preview.Repo, pr.Base.Repo.FullName)
			if !mine && !s.previews.busy(p.ID, pr.Number) {
				continue
			}
		} else {
			svcs, err := s.baseServices(r.Context(), base.ID)
			if err != nil || !containsFold(projectRepos(svcs), pr.Base.Repo.FullName) {
				continue
			}
		}
		s.queuePreview(p.ID, act)
		queued = append(queued, p.Name)
	}
	writeJSON(w, 202, map[string]any{"previews": queued})
	return nil
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// ---- API ----

type previewsView struct {
	Settings    PreviewSettings       `json:"settings"`
	PasswordSet bool                  `json:"passwordSet"`
	Repos       []string              `json:"repos"`
	Access      *github.PreviewAccess `json:"access,omitempty"`
	Platform    string                `json:"platformDomain"`
	PanelDomain string                `json:"panelDomain"`
	Previews    []previewView         `json:"previews"`
}

type previewView struct {
	Environment store.Environment `json:"environment"`
	Services    []previewService  `json:"services"`
	LastRequest string            `json:"lastRequest,omitempty"`
}

type previewService struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Kind   string   `json:"kind"`
	State  string   `json:"state"`
	URLs   []string `json:"urls,omitempty"`
	Built  bool     `json:"built"`
	OpID   string   `json:"activeOperationId,omitempty"`
	Image  string   `json:"image,omitempty"`
	Branch string   `json:"branch,omitempty"`
}

func (s *Server) previewsState(ctx context.Context, p store.Project, withAccess bool) (previewsView, error) {
	cfg, err := s.previewSettings(ctx, p.ID)
	if err != nil {
		return previewsView{}, err
	}
	v := previewsView{Settings: cfg, PasswordSet: cfg.Password != "" || cfg.PasswordHash != "", Previews: []previewView{},
		Platform: s.eng.PlatformDomain(ctx), PanelDomain: s.eng.PanelHost(ctx)}
	v.Settings.Password, v.Settings.PasswordHash = "", ""
	if base, ok := findEnv(p, cfg.Base); ok {
		if svcs, err := s.baseServices(ctx, base.ID); err == nil {
			v.Repos = projectRepos(svcs)
		}
	}
	if v.Repos == nil {
		v.Repos = []string{}
	}
	if withAccess && s.gh.Info(ctx).Connected {
		a := s.gh.PreviewAccess(ctx)
		v.Access = &a
	}
	statuses, _ := s.eng.Statuses(ctx)
	routes, _ := s.eng.Routes(ctx)
	urls := s.serviceURLs(ctx)
	for _, e := range p.Environments {
		if e.Preview == nil {
			continue
		}
		pv := previewView{Environment: e, Services: []previewService{}}
		svcs, _ := s.st.Services(ctx, store.ServiceFilter{EnvID: e.ID})
		built := map[string]bool{}
		for _, n := range e.Preview.Built {
			built[n] = true
		}
		var last time.Time
		for _, sv := range svcs {
			ps := previewService{ID: sv.ID, Name: sv.Name, Kind: string(sv.Kind), Built: built[sv.Name], OpID: s.runner.Busy(sv.ID)}
			st, ok := statuses[sv.ID]
			switch {
			case ok:
				ps.State = st.State
			case sv.DeployedRevision == 0:
				ps.State = "new"
			default:
				ps.State = "missing"
			}
			if full, err := s.st.Service(ctx, sv.ID); err == nil && full.Spec != nil {
				ps.Image = full.Spec.Image
				if full.Spec.Git != nil {
					ps.Branch = full.Spec.Git.Branch
				}
			}
			ps.URLs = urls[sv.ID]
			for _, r := range routes {
				if r.ServiceID == sv.ID {
					if t := s.lastSeen(r.Host); t.After(last) {
						last = t
					}
				}
			}
			pv.Services = append(pv.Services, ps)
		}
		if !last.IsZero() {
			pv.LastRequest = last.UTC().Format(time.RFC3339)
		}
		v.Previews = append(v.Previews, pv)
	}
	sort.Slice(v.Previews, func(i, j int) bool {
		return v.Previews[i].Environment.Preview.Number > v.Previews[j].Environment.Preview.Number
	})
	return v, nil
}

func (s *Server) getPreviews(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	v, err := s.previewsState(r.Context(), p, r.URL.Query().Get("access") != "0")
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// putPreviews saves a project's preview settings. A blank password keeps
// the saved one.
func (s *Server) putPreviews(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	old, err := s.previewSettings(r.Context(), p.ID)
	if err != nil {
		return err
	}
	c := old
	c.Password = ""
	if err := readJSON(r, &c); err != nil {
		return err
	}
	c.PasswordHash = old.PasswordHash
	switch c.Secrets {
	case "":
		c.Secrets = "omit"
	case "omit", "copy":
	default:
		return errf(422, "invalid", "", `secrets must be "omit" or "copy"`)
	}
	if c.Base == "" {
		c.Base = "production"
	}
	if _, ok := findEnv(p, c.Base); !ok {
		return errf(422, "invalid", "", "environment %q not found in %s", c.Base, p.Name)
	}
	if e, _ := findEnv(p, c.Base); e.Preview != nil {
		return errf(422, "invalid", "", "a preview can't be the base of previews")
	}
	switch c.Database {
	case "":
		c.Database = "empty"
	case "empty", "backup":
	default:
		return errf(422, "invalid", "", `database must be "empty" or "backup"`)
	}
	switch c.Protection {
	case "":
		c.Protection = "signin"
	case "signin", "none":
	case "password":
		if c.Password == "" {
			c.Password = old.Password // a legacy plain one: hashed now
		}
		if c.Password == "" && c.PasswordHash == "" || c.Password != "" && len(c.Password) < 8 {
			return errf(422, "invalid", "", "the preview password needs at least 8 characters")
		}
		if c.Password != "" {
			h, err := bcrypt.GenerateFromPassword([]byte(c.Password), bcrypt.DefaultCost)
			if err != nil {
				return err
			}
			c.PasswordHash, c.Password = string(h), ""
		}
	default:
		return errf(422, "invalid", "", `protection must be "signin", "password" or "none"`)
	}
	if c.Protection != "password" {
		c.Password, c.PasswordHash = "", ""
	}
	if c.TTLHours <= 0 {
		c.TTLHours = 72
	}
	if c.Max <= 0 {
		c.Max = 3
	}
	if c.SleepMinutes < 0 {
		c.SleepMinutes = 0
	}
	if (c.SeedService == "") != (strings.TrimSpace(c.SeedCommand) == "") {
		return errf(422, "invalid", "", "set both the seed service and its command, or neither")
	}
	for k := range c.Overrides {
		if !varName.MatchString(k) {
			return errf(422, "invalid_name", "", "invalid variable name %q", k)
		}
	}
	raw, _ := json.Marshal(c)
	if err := s.st.SetSetting(r.Context(), keyPreviews+p.ID, raw); err != nil {
		return err
	}
	s.log.Info("preview settings saved", "project", p.Name, "enabled", c.Enabled, "by", actor(r))
	if err := s.eng.SyncRoutes(r.Context()); err != nil {
		s.log.Warn("route sync", "err", err)
	}
	s.notify("environments")
	return s.getPreviews(w, r)
}

// createPreview opens (or redeploys) the preview of an open pull request
// by number: POST {"number": 12}. The webhook does the same on its own.
func (s *Server) createPreview(w http.ResponseWriter, r *http.Request) error {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	var body struct {
		Number int    `json:"number"`
		Repo   string `json:"repo"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	cfg, err := s.previewSettings(r.Context(), p.ID)
	if err != nil {
		return err
	}
	base, ok := findEnv(p, cfg.Base)
	if !ok {
		return errf(422, "invalid", "", "base environment %q not found", cfg.Base)
	}
	svcs, err := s.baseServices(r.Context(), base.ID)
	if err != nil {
		return err
	}
	repos := projectRepos(svcs)
	repo := strings.ToLower(body.Repo)
	if repo == "" {
		if len(repos) != 1 {
			return errf(422, "invalid", "name the repository", "%s builds from %d repositories", base.Name, len(repos))
		}
		repo = repos[0]
	}
	if !containsFold(repos, repo) {
		return errf(422, "invalid", "", "no service of %s builds from %s", base.Name, repo)
	}
	pr, err := s.gh.PullRequest(r.Context(), repo, body.Number)
	if err != nil {
		return githubErr(err)
	}
	if pr.State != "open" {
		return errf(409, "closed", "", "pull request #%d is %s", pr.Number, pr.State)
	}
	if pr.Fork() {
		return errf(409, "fork", "", "pull request #%d comes from a fork; previews never build a fork's code", pr.Number)
	}
	s.queuePreview(p.ID, previewAction{pr: pr, actor: actor(r)})
	writeJSON(w, 202, map[string]any{"queued": previewEnvName(pr.Number)})
	return nil
}

func (s *Server) loadPreview(r *http.Request) (store.Project, store.Environment, error) {
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return p, store.Environment{}, err
	}
	n, _ := strconv.Atoi(r.PathValue("number"))
	env, ok := findEnv(p, previewEnvName(n))
	if !ok || env.Preview == nil {
		return p, env, errf(404, "not_found", "", "%s has no preview for #%d", p.Name, n)
	}
	return p, env, nil
}

func (s *Server) deletePreview(w http.ResponseWriter, r *http.Request) error {
	p, env, err := s.loadPreview(r)
	if err != nil {
		return err
	}
	who := actor(r)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := s.dropPreview(ctx, p, env, "Removed in Passify by "+who+".", who); err != nil {
			s.log.Warn("remove preview", "err", err)
		}
	}()
	writeJSON(w, 202, map[string]any{"removing": env.Name})
	return nil
}

func (s *Server) wakePreviewHandler(w http.ResponseWriter, r *http.Request) error {
	_, env, err := s.loadPreview(r)
	if err != nil {
		return err
	}
	s.wakePreview(env.ID, actor(r))
	writeJSON(w, 202, map[string]any{"waking": env.Name})
	return nil
}

func (s *Server) sleepPreviewHandler(w http.ResponseWriter, r *http.Request) error {
	_, env, err := s.loadPreview(r)
	if err != nil {
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := s.sleepPreview(ctx, env.ID, actor(r)); err != nil {
			s.log.Warn("preview sleep", "err", err)
		}
	}()
	writeJSON(w, 202, map[string]any{"sleeping": env.Name})
	return nil
}

// ---- lifecycle: expiry, sleep, wake ----

func (s *Server) lastSeen(host string) time.Time {
	s.previews.mu.Lock()
	defer s.previews.mu.Unlock()
	return s.previews.seen[host]
}

// Seen records a request to a preview host (from the proxy's access log).
func (s *Server) Seen(host string) {
	if s.previews == nil {
		return
	}
	s.previews.mu.Lock()
	s.previews.seen[host] = time.Now()
	s.previews.mu.Unlock()
}

// markSeen counts now as activity for every host of an environment.
func (s *Server) markSeen(ctx context.Context, envID string) {
	for _, h := range s.envHosts(ctx, envID) {
		s.Seen(h)
	}
}

func (s *Server) forgetPreviewHosts(envID string) {
	_ = envID // hosts age out with the map's reset on restart; nothing to do
}

// envHosts are the hosts an environment's services answer on.
func (s *Server) envHosts(ctx context.Context, envID string) []string {
	svcs, err := s.st.Services(ctx, store.ServiceFilter{EnvID: envID})
	if err != nil {
		return nil
	}
	ids := map[string]bool{}
	for _, v := range svcs {
		ids[v.ID] = true
	}
	routes, err := s.eng.Routes(ctx)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range routes {
		if ids[r.ServiceID] && !seen[r.Host] {
			seen[r.Host] = true
			out = append(out, r.Host)
		}
	}
	return out
}

// PreviewLoop removes expired previews and puts idle ones to sleep.
func (s *Server) PreviewLoop(ctx context.Context) {
	if s.previews == nil {
		return
	}
	boot := time.Now()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		envs, err := s.st.Previews(ctx)
		if err != nil {
			continue
		}
		for _, env := range envs {
			s.tendPreview(ctx, env, boot)
		}
	}
}

func (s *Server) tendPreview(ctx context.Context, env store.Environment, boot time.Time) {
	pv := env.Preview
	if s.previews.busy(env.ProjectID, pv.Number) {
		return
	}
	p, err := s.st.Project(ctx, env.ProjectID)
	if err != nil {
		return
	}
	cfg, err := s.previewSettings(ctx, p.ID)
	if err != nil {
		return
	}
	if t, err := time.Parse(time.RFC3339, pv.ExpiresAt); err == nil && time.Now().After(t) && pv.State != "removing" {
		s.queuePreview(env.ProjectID, previewAction{pr: &github.PullRequest{Number: pv.Number}, run: func(ctx context.Context) error {
			why := fmt.Sprintf("Removed after %d hours without a push.", cfg.TTLHours)
			return s.dropPreview(ctx, p, env, why, "preview time limit")
		}})
		return
	}
	if cfg.SleepMinutes <= 0 || pv.State != "ready" {
		return
	}
	last := boot
	if t, err := time.Parse(time.RFC3339Nano, pv.UpdatedAt); err == nil && t.After(last) {
		last = t
	}
	for _, h := range s.envHosts(ctx, env.ID) {
		if t := s.lastSeen(h); t.After(last) {
			last = t
		}
	}
	if time.Since(last) < time.Duration(cfg.SleepMinutes)*time.Minute {
		return
	}
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := s.sleepPreview(c, env.ID, "preview idle"); err != nil {
			s.log.Warn("preview sleep", "err", err)
		}
	}()
}

// sleepPreview stops a preview's services; its hosts then wake it.
func (s *Server) sleepPreview(ctx context.Context, envID, who string) error {
	env, err := s.st.Environment(ctx, envID)
	if err != nil || env.Preview == nil {
		return err
	}
	if env.Preview.State == "sleeping" {
		return nil
	}
	mu := s.powerLock(env.ID)
	mu.Lock()
	// As it is once a wake that was under way has ended.
	if env, err = s.st.Environment(ctx, envID); err != nil || env.Preview == nil {
		mu.Unlock()
		return err
	}
	env.Preview.State, env.Preview.Message = "sleeping", ""
	s.savePreview(ctx, env.ID, env.Preview)
	err = s.lifecycleAll(ctx, env.ID, "stop", who)
	mu.Unlock()
	if err != nil {
		return err
	}
	return s.eng.SyncRoutes(ctx)
}

// wakePreview starts a sleeping preview in the background.
func (s *Server) wakePreview(envID, who string) {
	ctx := context.Background()
	env, err := s.st.Environment(ctx, envID)
	if err != nil || env.Preview == nil || env.Preview.State != "sleeping" {
		return
	}
	env.Preview.State = "waking"
	s.savePreview(ctx, env.ID, env.Preview)
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		mu := s.powerLock(envID)
		mu.Lock()
		defer mu.Unlock() // the state is saved before a sleep begins
		err := s.lifecycleAll(c, envID, "start", who)
		env, e2 := s.st.Environment(c, envID)
		if e2 != nil || env.Preview == nil {
			return
		}
		env.Preview.State, env.Preview.Message = "ready", ""
		if err != nil {
			env.Preview.State, env.Preview.Message = "failed", "waking failed: "+err.Error()
		}
		s.savePreview(c, env.ID, env.Preview)
		s.markSeen(c, env.ID)
		if err := s.eng.SyncRoutes(c); err != nil {
			s.log.Warn("route sync", "err", err)
		}
	}()
}

// lifecycleAll stops or starts every deployed service of an environment
// (databases start first and stop last) and waits.
func (s *Server) lifecycleAll(ctx context.Context, envID, kind, who string) error {
	svcs, err := s.st.Services(ctx, store.ServiceFilter{EnvID: envID})
	if err != nil {
		return err
	}
	var dbs, rest []store.Service
	for _, v := range svcs {
		if v.DeployedRevision == 0 {
			continue
		}
		if v.Kind == spec.KindDatabase {
			dbs = append(dbs, v)
		} else {
			rest = append(rest, v)
		}
	}
	waves := [][]store.Service{dbs, rest}
	if kind == "stop" {
		waves = [][]store.Service{rest, dbs}
	}
	var errs []error
	for _, wave := range waves {
		var started []store.Operation
		for _, v := range wave {
			sp, err := s.st.Spec(ctx, v.ID, v.DeployedRevision)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			v := v
			v.Spec = sp
			op, err := s.runner.Start(ctx, ops.Request{ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: kind, Actor: who},
				func(ctx context.Context, rep *ops.Reporter) error {
					if kind == "stop" {
						return s.eng.Stop(ctx, rep, v, sp)
					}
					return s.eng.Start(ctx, rep, v, sp)
				})
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", v.Name, err))
				continue
			}
			started = append(started, op)
		}
		for _, op := range started {
			if done, err := s.waitOp(ctx, op.ID); err != nil || done.State != "succeeded" {
				errs = append(errs, fmt.Errorf("%s: %s", op.Target, done.Error))
			}
		}
	}
	return errors.Join(errs...)
}

// secretName matches variable names that usually hold credentials.
var secretName = regexp.MustCompile(`(?i)(secret|token|passw|pwd|private|credential|api_?key|access_?key|_key$|^key$|auth|dsn|webhook|signing|salt|cookie|license)`)

// looksSecret reports whether a copied value is probably a credential:
// its name says so, or it is a URL with a password in it. References
// (${{…}}) are never secret themselves: they resolve in the copy.
func looksSecret(name, value string) bool {
	if value == "" || strings.Contains(value, "${{") {
		return false
	}
	if secretName.MatchString(name) {
		return true
	}
	if u, err := url.Parse(value); err == nil && u.User != nil {
		if _, ok := u.User.Password(); ok {
			return true
		}
	}
	return false
}

func (s *Server) powerLock(envID string) *sync.Mutex {
	m, _ := s.previews.power.LoadOrStore(envID, &sync.Mutex{})
	return m.(*sync.Mutex)
}
