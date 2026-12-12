package api

import (
	"context"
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
	"passify/internal/fleet"
	"passify/internal/mesh"
	"passify/internal/metrics"
	"passify/internal/spec"
	"passify/internal/store"
)

// Servers: this one ("local"), plus remote servers whose passifyd runs as
// an agent (passifyd agent). Agents report metrics here and join the
// WireGuard mesh, over which services run on them (spec.server).

// offlineAfter is how long without a report before a server shows offline.
const offlineAfter = time.Minute

// serverView is engine.ServerInfo plus what remote servers add.
type serverView struct {
	engine.ServerInfo
	Remote   bool      `json:"remote,omitempty"`
	LastSeen time.Time `json:"lastSeen,omitzero"`
	Hostname string    `json:"hostname,omitempty"`
	Version  string    `json:"version,omitempty"`
	Mesh     *meshView `json:"mesh,omitempty"`
	// Services placed on the server (deployed or not).
	Services int `json:"services"`
}

// meshView is a server's side of the WireGuard mesh.
type meshView struct {
	Address   string             `json:"address"`
	Settings  store.MeshSettings `json:"settings"`
	Endpoint4 string             `json:"endpoint4,omitempty"`
	Endpoint6 string             `json:"endpoint6,omitempty"`
	Mode      string             `json:"mode,omitempty"`
	Error     string             `json:"error,omitempty"`
	PublicKey string             `json:"publicKey,omitempty"`
	// Handshake: seconds since the main server last shook hands with it
	// (-1 never; absent: not a peer yet).
	Handshake *int64 `json:"handshake,omitempty"`
	// Joined: the agent takes part in the mesh (v0.9 agent, not -no-mesh).
	Joined bool `json:"joined"`
}

func remoteView(r store.RemoteServer, now time.Time) serverView {
	var in agent.Info
	_ = json.Unmarshal(r.Info, &in)
	m := &meshView{Address: mesh.NodeAddr(r.MeshIndex).String(), Settings: r.Mesh}
	m.Endpoint4, m.Endpoint6 = fleet.Endpoints(r)
	if in.Mesh != nil {
		m.Mode, m.Error, m.PublicKey = in.Mesh.Mode, in.Mesh.Error, in.Mesh.PublicKey
		m.Joined = in.Mesh.PublicKey != "" && r.ControlKey != ""
	}
	v := serverView{Remote: true, LastSeen: r.LastSeen, Hostname: in.Hostname, Version: in.Version, Mesh: m,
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
	local := serverView{ServerInfo: info}
	remotes, err := s.st.RemoteServers(r.Context())
	if err != nil {
		return err
	}
	placed := s.placedCounts(r.Context())
	var st fleet.Status
	if s.fleet != nil {
		st = s.fleet.Status(r.Context())
		local.Mesh = &meshView{Address: st.Address, Settings: st.Settings, Endpoint4: st.Endpoint4, Endpoint6: st.Endpoint6,
			Mode: st.Mode, Error: st.Error, PublicKey: st.PublicKey, Joined: st.Active}
	}
	local.Services = placed[""]
	out := []serverView{local}
	now := time.Now()
	for _, x := range remotes {
		v := remoteView(x, now)
		v.Services = placed[x.Name]
		if h, ok := st.Peers[x.ID]; ok {
			v.Mesh.Handshake = &h
		}
		out = append(out, v)
	}
	writeJSON(w, 200, out)
	return nil
}

// placedCounts counts services by the server their latest spec names.
func (s *Server) placedCounts(ctx context.Context) map[string]int {
	out := map[string]int{}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return out
	}
	for _, v := range svcs {
		full, err := s.st.Service(ctx, v.ID)
		if err != nil || full.Spec == nil {
			continue
		}
		out[full.Spec.Server]++
	}
	return out
}

// serverCheck: a spec's server must exist, and a service whose data is
// in volumes can't hop to another server by a spec edit.
func (s *Server) serverCheck(ctx context.Context, selfID string, sp *spec.Service) error {
	if sp.Server != "" {
		if _, err := s.st.ServerByName(ctx, sp.Server); errors.Is(err, store.ErrNotFound) {
			return errf(422, "invalid_spec", "add it under Servers first, or leave server empty for the main server", "there is no server called %s", sp.Server)
		} else if err != nil {
			return err
		}
		if s.fleet == nil {
			return errf(422, "invalid_spec", "", "this Passify runs services on its own server only")
		}
	}
	if selfID == "" {
		return nil
	}
	v, err := s.st.Service(ctx, selfID)
	if err != nil || v.DeployedRevision == 0 {
		return nil
	}
	old, err := s.st.Spec(ctx, selfID, v.DeployedRevision)
	if err != nil {
		return nil
	}
	if why := engine.MoveBlocked(old, sp); why != "" {
		return errf(409, "move_blocked", why, "%s can't move to another server by itself", v.Name)
	}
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
		"install": s.agentInstall(r.Context(), base, token),
	})
	return nil
}

// agentInstall is the one-liner that installs this Passify's release as
// an agent on another server.
func (s *Server) agentInstall(ctx context.Context, base, token string) string {
	repo := s.releaseRepo(ctx)
	ref, bin := "main", "https://github.com/"+repo+"/releases/latest/download/passifyd-linux-$(dpkg --print-architecture)"
	if strings.HasPrefix(s.version, "v") {
		ref, bin = s.version, "https://github.com/"+repo+"/releases/download/"+s.version+"/passifyd-linux-$(dpkg --print-architecture)"
	}
	return "curl -fsSL https://raw.githubusercontent.com/" + repo + "/" + ref + "/scripts/install.sh | sudo bash -s -- --agent " +
		base + " " + token + " " + bin
}

// setServerMesh: PUT /api/v1/servers/{id}/mesh — how other servers reach
// this one over WireGuard ("local" for the main server).
func (s *Server) setServerMesh(w http.ResponseWriter, r *http.Request) error {
	var m store.MeshSettings
	if err := readJSON(r, &m); err != nil {
		return err
	}
	m.Endpoint4, m.Endpoint6 = strings.TrimSpace(m.Endpoint4), strings.TrimSpace(m.Endpoint6)
	if m.ListenPort < 0 || m.ListenPort > 65535 {
		return errf(400, "invalid", "", "listenPort must be a UDP port")
	}
	for _, e := range []string{m.Endpoint4, m.Endpoint6} {
		if err := mesh.CheckEndpoint(e); err != nil {
			return errf(400, "invalid", err.Error(), "endpoint %q", e)
		}
	}
	if s.fleet == nil {
		return errf(400, "unavailable", "", "the mesh is off on this Passify")
	}
	id := r.PathValue("id")
	if id == metrics.Local {
		if err := s.fleet.SetSettings(r.Context(), m); err != nil {
			s.log.Warn("mesh", "err", err)
		}
	} else {
		if err := s.st.SetServerMesh(r.Context(), id, m); err != nil {
			return err
		}
		if err := s.fleet.Ensure(r.Context()); err != nil {
			s.log.Warn("mesh", "err", err)
		}
	}
	s.log.Info("mesh settings changed", "server", id, "by", actor(r))
	w.WriteHeader(204)
	return nil
}

func (s *Server) removeServer(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if id == metrics.Local {
		return errf(400, "invalid", "", "this server can't be removed")
	}
	srv, err := s.st.RemoteServer(r.Context(), id)
	if err != nil {
		return err
	}
	if n := s.placedCounts(r.Context())[srv.Name]; n > 0 {
		return errf(409, "in_use", "move or delete them first", "%d service(s) run on %s", n, srv.Name)
	}
	if err := s.st.DeleteServer(r.Context(), id); err != nil {
		return err
	}
	if s.fleet != nil {
		if err := s.fleet.Ensure(r.Context()); err != nil {
			s.log.Warn("mesh", "err", err)
		}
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
	if rep.Info.Mesh != nil {
		rep.Info.Mesh.Seen = s.clientIP(r)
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
	if s.fleet != nil {
		srv.Info, srv.LastSeen = info, now
		cfg, err := s.fleet.Report(r.Context(), srv, s.clientIP(r))
		if err != nil {
			return err
		}
		if cfg != nil {
			writeJSON(w, 200, cfg)
			return nil
		}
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
