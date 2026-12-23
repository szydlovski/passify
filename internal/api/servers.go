package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"passify/internal/agent"
	"passify/internal/engine"
	"passify/internal/fleet"
	"passify/internal/mesh"
	"passify/internal/metrics"
	"passify/internal/spec"
	"passify/internal/store"
	"passify/scripts"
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
	// Problem says why an unreachable server can't be driven, ReachedAt
	// when it last answered over the mesh.
	Problem   string    `json:"problem,omitempty"`
	ReachedAt time.Time `json:"reachedAt,omitzero"`
	// SharedHost names the container technology (lxc, openvz) when the
	// server is one of several on a shared host: its load, CPU and disk
	// activity may include the others.
	SharedHost string `json:"sharedHost,omitempty"`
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
	v := serverView{Remote: true, LastSeen: r.LastSeen, Hostname: in.Hostname, Version: in.Version, Mesh: m, SharedHost: in.SharedHost,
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

// reach corrects a server's status with whether it answers over the mesh:
// its reports arrive on another path, so they alone don't make it online.
func (v *serverView) reach(r fleet.Reach) {
	v.ReachedAt = r.LastOK
	if v.Status == "online" && r.Known && !r.OK && v.Mesh != nil && v.Mesh.Joined {
		v.Status = "unreachable"
		v.Problem = "it reports, but doesn't answer over the mesh: " + r.Err
	}
}

// servers lists the local server first, then the remote ones.
func (s *Server) servers(w http.ResponseWriter, r *http.Request) error {
	info, err := s.eng.ServerInfo(r.Context())
	if err != nil {
		return err
	}
	if name, err := s.st.Setting(r.Context(), mainServerNameKey); err == nil && len(name) > 0 {
		info.Name = string(name) // renamed in the panel; otherwise Docker's host name
	}
	local := serverView{ServerInfo: info, SharedHost: metrics.SharedHost()}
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
		if s.fleet != nil {
			v.reach(s.fleet.Reach(x.ID))
		}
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

// serverCheck: a spec's server must exist.
func (s *Server) serverCheck(ctx context.Context, sp *spec.Service) error {
	if sp.Server == "" {
		return nil
	}
	if _, err := s.st.ServerByName(ctx, sp.Server); errors.Is(err, store.ErrNotFound) {
		return errf(422, "invalid_spec", "add it under Servers first, or leave server empty for the main server", "there is no server called %s", sp.Server)
	} else if err != nil {
		return err
	}
	if s.fleet == nil {
		return errf(422, "invalid_spec", "", "this Passify runs services on its own server only")
	}
	return nil
}

// moveWarnings: a deployed service that changes server starts fresh on
// the new one; say what it leaves behind.
func (s *Server) moveWarnings(ctx context.Context, v store.Service, sp *spec.Service) []string {
	out := s.domainWarnings(ctx, v.Spec, sp)
	if v.Spec != nil && sp != nil && !reflect.DeepEqual(v.Spec.Domains, sp.Domains) {
		out = append(out, s.accessWarnings(ctx, v.ID, sp)...)
	}
	if w := s.serverMoveWarning(ctx, v, sp); w != "" {
		out = append(out, w)
	}
	return out
}

// domainWarnings: new custom domains that won't reach this server (a
// Cloudflare Tunnel can't serve zones in another account).
func (s *Server) domainWarnings(ctx context.Context, old, sp *spec.Service) []string {
	if s.dns == nil || sp == nil {
		return nil
	}
	had := map[string]bool{}
	if old != nil {
		for _, d := range old.Domains {
			had[strings.ToLower(d.Host)] = true
		}
	}
	var out []string
	for _, d := range sp.Domains {
		h := strings.ToLower(d.Host)
		if h == "" || had[h] {
			continue
		}
		had[h] = true
		if w := s.dns.HostWarning(ctx, h); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func (s *Server) serverMoveWarning(ctx context.Context, v store.Service, sp *spec.Service) string {
	if v.DeployedRevision == 0 {
		return ""
	}
	old, err := s.st.Spec(ctx, v.ID, v.DeployedRevision)
	if err != nil {
		return ""
	}
	return s.eng.MoveWarning(ctx, v, old, sp)
}

// mainServerNameKey holds the main server's name, when it was renamed.
const mainServerNameKey = "server.mainName"

// renameServer: PATCH /api/v1/servers/{id} {"name"}. Services that run on
// a remote server name it in their specs; those (every revision) follow
// the new name. The main server ("local") only changes how it is shown:
// specs name it by leaving server empty.
func (s *Server) renameServer(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	name := strings.TrimSpace(body.Name)
	id := r.PathValue("id")
	if id == metrics.Local {
		if len(name) > 63 {
			return errf(400, "invalid_name", "use at most 63 characters", "name too long")
		}
		if err := s.st.SetSetting(r.Context(), mainServerNameKey, []byte(name)); err != nil {
			return err
		}
		s.log.Info("main server renamed", "name", name, "by", actor(r))
		writeJSON(w, 200, map[string]any{"id": id, "name": name, "services": 0})
		return nil
	}
	if !spec.ValidName(name) || name == metrics.Local || name == "main" {
		return errf(400, "invalid_name", "use lowercase letters, digits and dashes", "invalid server name %q", name)
	}
	srv, err := s.st.RemoteServer(r.Context(), id)
	if err != nil {
		return err
	}
	if srv.Name == name {
		writeJSON(w, 200, map[string]any{"id": id, "name": name, "services": 0})
		return nil
	}
	if s.eng.Moving(r.Context(), id) {
		return errf(409, "busy", "rename it when the move is done", "a service is being moved from or to %s with its data", srv.Name)
	}
	n, err := s.st.RenameServer(r.Context(), id, name)
	if errors.Is(err, store.ErrConflict) {
		return errf(409, "conflict", "pick another name", "a server is already called %s", name)
	}
	if err != nil {
		return err
	}
	s.log.Info("server renamed", "server", id, "from", srv.Name, "to", name, "services", n, "by", actor(r))
	out := map[string]any{"id": id, "name": name, "services": n}
	if stacks := s.stacksNaming(r.Context(), name); len(stacks) > 0 {
		out["warning"] = fmt.Sprintf("stack files (passify.json) of %s still say \"server\": %q: change them to %q, or their next apply moves services to a server that no longer exists", strings.Join(stacks, ", "), srv.Name, name)
	}
	writeJSON(w, 200, out)
	return nil
}

// stacksNaming lists the environments (project/environment) whose stack
// file sets server for a service that runs on the server called name.
func (s *Server) stacksNaming(ctx context.Context, name string) []string {
	var out []string
	projects, err := s.st.Projects(ctx)
	if err != nil {
		return nil
	}
	for _, p := range projects {
		envs, err := s.st.Environments(ctx, p.ID)
		if err != nil {
			continue
		}
		for _, env := range envs {
			if env.Stack == nil {
				continue
			}
			svcs, err := s.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
			if err != nil {
				continue
			}
			for _, v := range svcs {
				if !slices.Contains(env.Stack.Managed[v.Name], "server") {
					continue
				}
				if full, err := s.st.Service(ctx, v.ID); err == nil && full.Spec != nil && full.Spec.Server == name {
					out = append(out, p.Name+"/"+env.Name)
					break
				}
			}
		}
	}
	return out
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

// agentInstall is the one-liner that installs an agent on another server:
// this Passify's own install.sh, which downloads passifyd from here too
// (the very build running here, see agentBinary).
func (s *Server) agentInstall(_ context.Context, base, token string) string {
	return "curl -fsSL " + base + "/install.sh | sudo bash -s -- --agent " + base + " " + token
}

// installScript: GET /install.sh, no sign-in (it holds no secrets).
func (s *Server) installScript(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	_, err := w.Write(scripts.Install)
	return err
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
			return errf(400, "invalid", err.Error(), "invalid endpoint %q", e)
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

// servicesOn names the services a server can't be removed under: those
// its spec places there, and those whose live deployment is still there
// (moved in the spec, not deployed yet). The log shipper leaves with the
// server and doesn't count.
func (s *Server) servicesOn(ctx context.Context, srv store.RemoteServer) ([]string, error) {
	shipper, _ := s.logShipper(ctx, srv.Name)
	live := map[string]bool{}
	for _, id := range s.eng.ServicesOn(srv.ID) {
		live[id] = true
	}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range svcs {
		if v.ID == shipper.ID {
			continue
		}
		on := live[v.ID]
		for _, rev := range []int{v.Revision, v.DeployedRevision} {
			if on || rev == 0 {
				continue
			}
			sp, err := s.st.Spec(ctx, v.ID, rev)
			on = err == nil && sp.Server == srv.Name
		}
		if on {
			out = append(out, target(v))
		}
	}
	return out, nil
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
	on, err := s.servicesOn(r.Context(), srv)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("force") == "1" {
		// A cut-off move that waits for a server that is gone for good
		// ends on the new one.
		for _, sid := range s.eng.MovingFrom(r.Context(), id) {
			if v, err := s.st.Service(r.Context(), sid); err == nil {
				on = slices.DeleteFunc(on, func(n string) bool { return n == target(v) })
			}
		}
	}
	if n := len(on); n > 0 {
		names := on[:min(n, 5)]
		more := ""
		if n > len(names) {
			more = fmt.Sprintf(" and %d more", n-len(names))
		}
		return errf(409, "in_use", "move them (save and deploy) or delete them first; delete with force=1 when the server is gone for good",
			"%d service(s) run on %s: %s%s", n, srv.Name, strings.Join(names, ", "), more)
	}
	if r.URL.Query().Get("force") != "1" {
		if left := s.eng.Leftovers(r.Context(), id); len(left) > 0 {
			return errf(409, "leftovers", "wait until the server answers again, or remove it with force=1 and clean it up by hand",
				"%s still has containers or data of %d deleted or moved service(s), such as %s", srv.Name, len(left), left[0].Name)
		}
	}
	s.removeLogShipper(r, srv.Name)
	if err := s.st.DeleteServer(r.Context(), id); err != nil {
		return err
	}
	s.eng.ForgetServer(r.Context(), id)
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
	// Agents follow this version (see agent/update.go).
	w.Header().Set(agent.VersionHeader, s.version)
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
			go s.ensureLogShipper(srv)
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

// agentBinary serves passifyd to an agent updating itself:
// GET /api/v1/agent/binary?arch=amd64&version=x.y.z (agent token). The
// same architecture gets this server's own binary; another one the
// release asset of this version.
func (s *Server) agentBinary(w http.ResponseWriter, r *http.Request) error {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(tok, agent.TokenPrefix) {
		return errf(401, "unauthorized", "", "an agent token is required")
	}
	if _, err := s.st.ServerByToken(r.Context(), hashAgentToken(tok)); err != nil {
		return errf(401, "unauthorized", "", "unknown agent token")
	}
	arch := r.URL.Query().Get("arch")
	if arch != "amd64" && arch != "arm64" {
		return errf(400, "invalid", "", "arch must be amd64 or arm64")
	}
	if v := r.URL.Query().Get("version"); v != "" && v != s.version {
		return errf(409, "version", "", "this server runs %s, not %s", s.version, v)
	}
	if arch == runtime.GOARCH {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		f, err := os.Open(exe)
		if err != nil {
			return err
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		_, err = io.Copy(w, f)
		return err
	}
	if _, ok := semver(s.version); !ok {
		return errf(409, "dev_build", "", "a development build can only serve its own architecture (%s)", runtime.GOARCH)
	}
	rc, _, sum, err := s.releaseSourceFor(r.Context(), s.version, arch)
	if err != nil {
		return errf(502, "release", "", "%s", err)
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Checksum-Sha256", sum)
	_, err = io.Copy(w, rc)
	return err
}
