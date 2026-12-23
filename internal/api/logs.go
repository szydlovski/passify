package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"passify/internal/logs"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Log history (see internal/logs): Vector, and VictoriaLogs unless you
// bring a store, run as ordinary services in the "logs" project.

const logsKey = "logs.config"

func (s *Server) logsConfig(ctx context.Context) (logs.Config, bool, error) {
	var c logs.Config
	b, err := s.st.Setting(ctx, logsKey)
	if errors.Is(err, store.ErrNotFound) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	return c, true, json.Unmarshal(b, &c)
}

type logsView struct {
	Configured  bool          `json:"configured"`
	Store       string        `json:"store,omitempty"`
	URL         string        `json:"url,omitempty"`
	Retention   string        `json:"retention,omitempty"`
	User        string        `json:"user,omitempty"`
	HasPassword bool          `json:"hasPassword,omitempty"`
	Project     string        `json:"project"`
	Services    []ServiceView `json:"services"`
}

func (s *Server) getLogsIntegration(w http.ResponseWriter, r *http.Request) error {
	c, ok, err := s.logsConfig(r.Context())
	if err != nil {
		return err
	}
	v := logsView{Configured: ok, Project: logs.Project, Services: []ServiceView{}}
	if ok {
		v.Store, v.URL, v.Retention, v.User, v.HasPassword = c.Store, c.URL, c.Retention, c.User, c.Password != ""
	}
	if p, err := s.st.Project(r.Context(), logs.Project); err == nil {
		if svcs, err := s.servicesView(r.Context(), store.ServiceFilter{ProjectID: p.ID}); err == nil {
			v.Services = svcs
		}
	}
	writeJSON(w, 200, v)
	return nil
}

// setupLogs: POST /api/v1/logs {"store","url","retention","user","password"}.
// Creates or updates the logs project's services and deploys them. A blank
// password keeps the saved one for the same user.
func (s *Server) setupLogs(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var c logs.Config
	if err := readJSON(r, &c); err != nil {
		return err
	}
	if err := c.Normalize(); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	if old, ok, _ := s.logsConfig(ctx); ok && c.Password == "" && c.User != "" && old.User == c.User {
		c.Password = old.Password
	}
	p, err := s.st.Project(ctx, logs.Project)
	if errors.Is(err, store.ErrNotFound) {
		p, err = s.st.CreateProject(ctx, logs.Project)
	}
	if err != nil {
		return err
	}
	if len(p.Environments) == 0 {
		return errf(500, "internal", "", "project %s has no environment", logs.Project)
	}
	envID, envName := p.Environments[0].ID, p.Environments[0].Name
	for _, e := range p.Environments {
		if e.Name == "production" {
			envID, envName = e.ID, e.Name
		}
	}

	var started []store.Operation
	if c.Managed() {
		op, err := s.upsertAndDeploy(r, envID, p.Name, envName, "victorialogs", &spec.Service{
			Kind: spec.KindApp, Image: logs.VictoriaLogsImage,
			Command: []string{"-storageDataPath=/data", "-retentionPeriod=" + c.Retention, "-httpListenAddr=:9428"},
			Volumes: []spec.Volume{{Name: "data", Target: "/data"}},
			Health:  &spec.Health{Path: "/health", Port: 9428},
		})
		if err != nil {
			return err
		}
		started = append(started, op)
	}
	op, err := s.upsertAndDeploy(r, envID, p.Name, envName, "vector", shipperSpec(c, ""))
	if err != nil {
		return err
	}
	started = append(started, op)
	// Every other server reads its own containers' logs.
	if servers, err := s.st.RemoteServers(ctx); err == nil && s.fleet != nil {
		for _, srv := range servers {
			name := shipperName(srv.Name)
			if v, ok := s.logShipper(ctx, srv.Name); ok {
				name = v.Name
			}
			op, err := s.upsertAndDeploy(r, envID, p.Name, envName, name, shipperSpec(c, srv.Name))
			if err != nil {
				s.log.Warn("log history: shipper", "server", srv.Name, "err", err)
				continue
			}
			started = append(started, op)
		}
	}
	b, _ := json.Marshal(c)
	if err := s.st.SetSetting(ctx, logsKey, b); err != nil {
		return err
	}
	s.log.Info("log history set up", "store", c.Store, "managed", c.Managed(), "by", actor(r))
	writeJSON(w, 202, map[string]any{"operations": started})
	return nil
}

// shipperSpec is Vector's service on a server ("" = the main one). It
// reaches the managed store by name, through the mesh on other servers.
func shipperSpec(c logs.Config, server string) *spec.Service {
	storeURL := c.URL
	if c.Managed() {
		storeURL = "http://victorialogs:9428"
	}
	return &spec.Service{
		Kind: spec.KindApp, Image: logs.VectorImage, Server: server,
		Volumes: []spec.Volume{
			{Source: "/var/run/docker.sock", Target: "/var/run/docker.sock", ReadOnly: true},
			{Name: "data", Target: "/var/lib/vector"},
		},
		Files: []spec.File{{Target: "/etc/vector/vector.yaml", Content: logs.VectorConfig(c, storeURL), Secret: c.Password != ""}},
	}
}

// shipperName names the log shipper of another server.
func shipperName(server string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(server) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	n := strings.Trim(b.String(), "-")
	if len(n) > 40 {
		n = strings.Trim(n[:40], "-")
	}
	if n == "" {
		n = "server"
	}
	return "vector-" + n
}

// logShipper finds the log shipper that runs on a server.
func (s *Server) logShipper(ctx context.Context, server string) (store.Service, bool) {
	for _, v := range s.logShippers(ctx) {
		if v.Spec.Server == server {
			return v, true
		}
	}
	return store.Service{}, false
}

// logShippers lists the logs project's shippers on other servers.
func (s *Server) logShippers(ctx context.Context) []store.Service {
	p, err := s.st.Project(ctx, logs.Project)
	if err != nil {
		return nil
	}
	list, err := s.st.Services(ctx, store.ServiceFilter{ProjectID: p.ID})
	if err != nil {
		return nil
	}
	var out []store.Service
	for _, v := range list {
		if !strings.HasPrefix(v.Name, "vector") {
			continue
		}
		full, err := s.st.Service(ctx, v.ID)
		if err == nil && full.Spec != nil && full.Spec.Server != "" && full.Spec.Image == logs.VectorImage {
			out = append(out, full)
		}
	}
	return out
}

// shipperTries keeps a server whose agent reports from starting its log
// shipper more than once every few minutes.
var shipperTries sync.Map // server id → time.Time

// ensureLogShipper starts log history on a server that joined after it
// was set up: called on its agent's reports.
func (s *Server) ensureLogShipper(srv store.RemoteServer) {
	if last, ok := shipperTries.Load(srv.ID); ok && time.Since(last.(time.Time)) < 5*time.Minute {
		return
	}
	shipperTries.Store(srv.ID, time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, ok, err := s.logsConfig(ctx)
	if err != nil || !ok {
		return
	}
	v, found := s.logShipper(ctx, srv.Name)
	if found && (v.DeployedRevision > 0 || s.runner.Busy(v.ID) != "") {
		return
	}
	if !found {
		main, err := s.st.ServiceByPath(ctx, logs.Project, "production", "vector")
		if err != nil {
			return // log history isn't running on the main server either
		}
		sp := shipperSpec(c, srv.Name)
		name := shipperName(srv.Name)
		sp.Normalize(name)
		if sp.Validate() != nil {
			return
		}
		if v, err = s.st.CreateService(ctx, main.EnvID, name, "passify", sp); err != nil {
			s.log.Warn("log history: shipper", "server", srv.Name, "err", err)
			return
		}
	}
	if _, err := s.startDeployAs(ctx, v, "passify"); err != nil {
		s.log.Warn("log history: shipper deploy", "server", srv.Name, "err", err)
		return
	}
	s.log.Info("log history: shipper started", "server", srv.Name)
}

// removeLogShipper deletes a server's log shipper as the server leaves.
func (s *Server) removeLogShipper(r *http.Request, server string) {
	v, ok := s.logShipper(r.Context(), server)
	if !ok {
		return
	}
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "delete", Actor: actor(r),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		if err := s.eng.Remove(ctx, rep, v, v.Spec, true, true); err != nil {
			rep.Logf("the server can't be reached (%v): its log shipper container stays there", err)
		}
		return s.st.DeleteService(ctx, v.ID)
	})
	if err != nil {
		s.log.Warn("log history: remove shipper", "server", server, "err", err)
		return
	}
	// Once the server is forgotten, its container can't be removed any more.
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	_, _ = s.waitOp(ctx, op.ID)
}

// upsertAndDeploy creates a service of the logs project, or saves a new
// revision of it, and deploys it.
func (s *Server) upsertAndDeploy(r *http.Request, envID, project, env, name string, sp *spec.Service) (store.Operation, error) {
	ctx := r.Context()
	if err := validSpec(sp, name); err != nil {
		return store.Operation{}, err
	}
	v, err := s.st.ServiceByPath(ctx, project, env, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		v, err = s.st.CreateService(ctx, envID, name, actor(r), sp)
	case err == nil:
		v, err = s.st.UpdateSpec(ctx, v.ID, 0, actor(r), sp)
	}
	if err != nil {
		return store.Operation{}, err
	}
	return s.startDeploy(r, v, v.Revision, "deploy")
}

// removeLogs: DELETE /api/v1/logs forgets the integration. Its services
// keep running until the logs project is deleted.
func (s *Server) removeLogs(w http.ResponseWriter, r *http.Request) error {
	if err := s.st.SetSetting(r.Context(), logsKey, nil); err != nil {
		return err
	}
	s.log.Info("log history removed", "by", actor(r))
	w.WriteHeader(204)
	return nil
}

// logHistory: GET /api/v1/services/{id}/logs/history?q=&since=24h&limit=500
func (s *Server) logHistory(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	v, err := s.loadService(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	c, ok, err := s.logsConfig(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errf(409, "not_configured", "set up log history under Settings → Integrations", "log history is not set up")
	}
	since := 24 * time.Hour
	if x := r.URL.Query().Get("since"); x != "" {
		if since, err = parseSince(x); err != nil {
			return errf(400, "invalid", `like "1h", "24h" or "7d"`, "%q is not a time span", x)
		}
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	base := c.URL
	if c.Managed() {
		vl, err := s.st.ServiceByPath(ctx, logs.Project, "production", "victorialogs")
		if err == nil {
			base, err = s.eng.ServiceAddr(ctx, vl.ID, 9428)
		}
		if err != nil {
			return errf(503, "unavailable", "check the logs project's victorialogs service", "the log store is not running: %s", err)
		}
	}
	lines, err := logs.Search(ctx, c, base, logs.Query{Service: v.ID, Text: r.URL.Query().Get("q"), Since: since, Limit: limit})
	if err != nil {
		return errf(502, "store_failed", "", "%s", err)
	}
	writeJSON(w, 200, map[string]any{"lines": lines})
	return nil
}

func parseSince(x string) (time.Duration, error) {
	if n, err := strconv.Atoi(x[:max(len(x)-1, 0)]); err == nil && len(x) > 1 && x[len(x)-1] == 'd' && n > 0 {
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(x)
	if err == nil && d <= 0 {
		err = errors.New("not positive")
	}
	return d, err
}
