package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"passify/internal/agent"
	"passify/internal/engine"
	"passify/internal/metrics"
	"passify/internal/spec"
	"passify/internal/store"
)

// Servers: this one ("local"), plus remote servers whose passifyd runs as
// an agent (passifyd agent) and reports metrics here. Services still run on
// the local server only; remote servers are the groundwork for more.

// offlineAfter is how long without a report before a server shows offline.
const offlineAfter = time.Minute

// serverView is engine.ServerInfo plus what remote servers add.
type serverView struct {
	engine.ServerInfo
	Remote   bool      `json:"remote,omitempty"`
	LastSeen time.Time `json:"lastSeen,omitzero"`
	Hostname string    `json:"hostname,omitempty"`
	Version  string    `json:"version,omitempty"`
}

func remoteView(r store.RemoteServer, now time.Time) serverView {
	var in agent.Info
	_ = json.Unmarshal(r.Info, &in)
	v := serverView{Remote: true, LastSeen: r.LastSeen, Hostname: in.Hostname, Version: in.Version,
		ServerInfo: engine.ServerInfo{ID: r.ID, Name: r.Name, OS: in.OS, Docker: in.Docker, CPUs: in.CPUs, MemoryBytes: in.MemoryBytes,
			Containers: in.Containers, ContainersRunning: in.ContainersRunning, Images: in.Images, Status: "online"}}
	switch {
	case r.LastSeen.IsZero():
		v.Status = "waiting"
	case now.Sub(r.LastSeen) > offlineAfter:
		v.Status = "offline"
	}
	return v
}

// servers lists the local server first, then the remote ones.
func (s *Server) servers(w http.ResponseWriter, r *http.Request) error {
	info, err := s.eng.ServerInfo(r.Context())
	if err != nil {
		return err
	}
	out := []serverView{{ServerInfo: info}}
	remotes, err := s.st.RemoteServers(r.Context())
	if err != nil {
		return err
	}
	now := time.Now()
	for _, x := range remotes {
		out = append(out, remoteView(x, now))
	}
	writeJSON(w, 200, out)
	return nil
}

func hashAgentToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// addServer: POST /api/v1/servers {"name"}. The token is shown once.
func (s *Server) addServer(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	body.Name = strings.TrimSpace(body.Name)
	if !spec.ValidName(body.Name) || body.Name == metrics.Local {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid server name %q", body.Name)
	}
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := agent.TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	srv, err := s.st.CreateServer(r.Context(), body.Name, hashAgentToken(token))
	if errors.Is(err, store.ErrConflict) {
		return errf(409, "conflict", "pick another name", "a server is already called %s", body.Name)
	}
	if err != nil {
		return err
	}
	s.log.Info("server added", "server", srv.Name, "by", actor(r))
	base := s.publicOrigin(r)
	writeJSON(w, 201, map[string]any{
		"server": remoteView(srv, time.Now()), "token": token,
		"command": "passifyd agent -server " + base + " -token " + token,
	})
	return nil
}

func (s *Server) removeServer(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if id == metrics.Local {
		return errf(400, "invalid", "", "this server can't be removed")
	}
	if err := s.st.DeleteServer(r.Context(), id); err != nil {
		return err
	}
	s.log.Info("server removed", "server", id, "by", actor(r))
	w.WriteHeader(204)
	return nil
}

// agentReport: POST /api/v1/agent/report, authenticated by the server's
// agent token (and nothing else: it can only report).
func (s *Server) agentReport(w http.ResponseWriter, r *http.Request) error {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(tok, agent.TokenPrefix) {
		return errf(401, "unauthorized", "", "an agent token is required")
	}
	srv, err := s.st.ServerByToken(r.Context(), hashAgentToken(tok))
	if errors.Is(err, store.ErrNotFound) {
		return errf(401, "unauthorized", "add the server again in the panel", "unknown agent token")
	}
	if err != nil {
		return err
	}
	var rep agent.Report
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&rep); err != nil {
		return errf(400, "bad_request", "", "invalid report: %s", err)
	}
	now := time.Now()
	for _, x := range rep.Samples {
		ts := time.Unix(x.TS, 0)
		if (x.Res != 15 && x.Res != 300) || ts.After(now.Add(time.Minute)) || ts.Before(now.Add(-31*24*time.Hour)) {
			continue
		}
		if err := s.st.SaveMetric(r.Context(), srv.ID, x.Res, ts, x.Data); err != nil {
			return err
		}
	}
	info, _ := json.Marshal(rep.Info)
	if err := s.st.TouchServer(r.Context(), srv.ID, info); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// serverMetrics: GET /api/v1/servers/{id}/metrics?range=1h|6h|24h|7d|30d
func (s *Server) serverMetrics(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "1h"
	}
	now := time.Now()
	var pts []metrics.Sample
	var step time.Duration
	var latest *metrics.Sample
	var err error
	if id == metrics.Local {
		if s.metrics == nil {
			return errf(503, "metrics_unavailable", "", "metrics are not collected on this server")
		}
		pts, step, err = s.metrics.History(r.Context(), rng, now)
		latest = s.metrics.Latest()
	} else {
		if _, err := s.st.RemoteServer(r.Context(), id); err != nil {
			return err
		}
		pts, step, err = metrics.History(r.Context(), s.st, id, rng, now)
		if rows, _ := s.st.Metrics(r.Context(), id, 15, now.Add(-2*time.Minute), now); len(rows) > 0 {
			var x metrics.Sample
			if json.Unmarshal(rows[len(rows)-1], &x) == nil {
				latest = &x
			}
		}
	}
	if err != nil {
		return errf(400, "bad_range", "", "%s", err)
	}
	names := map[string]string{}
	if svcs, err := s.st.Services(r.Context(), store.ServiceFilter{}); err == nil {
		for _, v := range svcs {
			names[v.ID] = target(v)
		}
	}
	writeJSON(w, 200, map[string]any{"range": rng, "step": int(step.Seconds()), "points": pts,
		"latest": latest, "services": names})
	return nil
}
