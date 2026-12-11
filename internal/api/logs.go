package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"passify/internal/logs"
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
	storeURL := c.URL
	if c.Managed() {
		storeURL = "http://victorialogs:9428"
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
	op, err := s.upsertAndDeploy(r, envID, p.Name, envName, "vector", &spec.Service{
		Kind: spec.KindApp, Image: logs.VectorImage,
		Volumes: []spec.Volume{
			{Source: "/var/run/docker.sock", Target: "/var/run/docker.sock", ReadOnly: true},
			{Name: "data", Target: "/var/lib/vector"},
		},
		Files: []spec.File{{Target: "/etc/vector/vector.yaml", Content: logs.VectorConfig(c, storeURL), Secret: c.Password != ""}},
	})
	if err != nil {
		return err
	}
	started = append(started, op)
	b, _ := json.Marshal(c)
	if err := s.st.SetSetting(ctx, logsKey, b); err != nil {
		return err
	}
	s.log.Info("log history set up", "store", c.Store, "managed", c.Managed(), "by", actor(r))
	writeJSON(w, 202, map[string]any{"operations": started})
	return nil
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
