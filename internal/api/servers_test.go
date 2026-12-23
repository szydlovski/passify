package api

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"passify/internal/agent"
	"passify/internal/mesh"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// A server is added with a one-time agent token; its agent reports with
// that token, gets the mesh configuration once it has a key, and the
// server shows up joined. Renames, mesh settings and removal follow.
func TestServersLifecycle(t *testing.T) {
	f := fullServer(t)
	var list []serverView
	f.want(200, "GET", "/api/v1/servers", nil, &list)
	if len(list) != 1 || list[0].ID != "local" || list[0].Mesh == nil {
		t.Fatalf("servers %+v", list)
	}

	for _, bad := range []string{"", "Node 2", "local"} {
		if code, _ := f.do("POST", "/api/v1/servers", map[string]any{"name": bad}, nil); code != 400 {
			t.Errorf("add %q: %d", bad, code)
		}
	}
	var added struct {
		Server  serverView `json:"server"`
		Token   string     `json:"token"`
		Command string     `json:"command"`
		Install string     `json:"install"`
	}
	f.want(201, "POST", "/api/v1/servers", map[string]any{"name": "node2"}, &added)
	if !strings.HasPrefix(added.Token, agent.TokenPrefix) || !strings.Contains(added.Install, "--agent") || !strings.Contains(added.Command, added.Token) {
		t.Fatalf("added %+v", added)
	}
	if code, _ := f.do("POST", "/api/v1/servers", map[string]any{"name": "node2"}, nil); code != 409 {
		t.Errorf("same name again: %d", code)
	}
	id := added.Server.ID

	// The install script needs no sign-in.
	if rec := f.raw("GET", "/install.sh", "", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "#!") {
		t.Errorf("install.sh %d", rec.Code)
	}

	// Reports: only with the agent token.
	report := func(tok string, rep agent.Report) (int, string, string) {
		b, _ := json.Marshal(rep)
		rec := f.raw("POST", "/api/v1/agent/report", tok, strings.NewReader(string(b)), nil)
		return rec.Code, rec.Body.String(), rec.Header().Get(agent.VersionHeader)
	}
	if code, _, _ := report("tok_full", agent.Report{}); code != 401 {
		t.Errorf("report with the admin token: %d", code)
	}
	if code, _, _ := report(agent.TokenPrefix+"forged", agent.Report{}); code != 401 {
		t.Errorf("report with an unknown token: %d", code)
	}
	if rec := f.raw("POST", "/api/v1/agent/report", added.Token, strings.NewReader("{"), nil); rec.Code != 400 {
		t.Errorf("garbled report: %d", rec.Code)
	}
	now := time.Now()
	sample := func(ts time.Time, cpu int) agent.Sample {
		return agent.Sample{Res: 15, TS: ts.Unix(), Data: json.RawMessage(fmt.Sprintf(`{"t":%d,"cpu":%d}`, ts.Unix(), cpu))}
	}
	odd := sample(now, 99)
	odd.Res = 7
	code, _, ver := report(added.Token, agent.Report{Info: agent.Info{Hostname: "node2-host", Version: "1.4.0"},
		Samples: []agent.Sample{sample(now.Add(-15*time.Second), 12), odd, sample(now.Add(time.Hour), 99)}})
	if code != 204 || ver != "1.4.0" {
		t.Fatalf("report without mesh: %d version %q", code, ver)
	}
	key, _ := wgtypes.GeneratePrivateKey()
	code, body, _ := report(added.Token, agent.Report{Info: agent.Info{Hostname: "node2-host", Version: "1.4.0",
		Mesh: &mesh.Info{PublicKey: key.PublicKey().String(), ListenPort: 51820, LAN4: []string{"192.168.1.20"}, ServerAddr: "192.0.2.1"}}})
	if code != 200 {
		t.Fatalf("report with a key: %d %s", code, body)
	}
	var cfg mesh.AgentConfig
	if err := json.Unmarshal([]byte(body), &cfg); err != nil || cfg.Mesh == nil || cfg.ControlKey == "" || cfg.Mesh.Index == 0 {
		t.Fatalf("agent config %s", body)
	}
	if len(cfg.Mesh.Peers) != 1 {
		t.Errorf("the agent's peers: %+v", cfg.Mesh.Peers)
	}
	f.link.mu.Lock()
	applied := len(f.link.applied)
	f.link.mu.Unlock()
	if applied == 0 {
		t.Error("the main server's interface was never configured")
	}

	f.want(200, "GET", "/api/v1/servers", nil, &list)
	if len(list) != 2 || list[1].Name != "node2" || list[1].Hostname != "node2-host" || list[1].Mesh == nil || !list[1].Mesh.Joined {
		t.Fatalf("after the report %+v", list[1])
	}

	// Metrics: the samples within range were kept.
	var m struct {
		Range  string `json:"range"`
		Points []struct {
			CPU float64 `json:"cpu"`
		} `json:"points"`
	}
	f.want(200, "GET", "/api/v1/servers/"+id+"/metrics?range=1h", nil, &m)
	// Only the 15 s sample from the last hour was kept: not the one at a
	// resolution Passify doesn't store, nor the one from the future.
	if m.Range != "1h" || len(m.Points) != 1 || m.Points[0].CPU != 12 {
		t.Errorf("metrics %+v, want the one sample at 12%% CPU", m)
	}
	f.want(200, "GET", "/api/v1/servers/local/metrics", nil, nil)
	f.want(400, "GET", "/api/v1/servers/"+id+"/metrics?range=1y", nil, nil)
	f.want(404, "GET", "/api/v1/servers/srv_none/metrics", nil, nil)

	// The agent binary: the agent's token, a known architecture, this version.
	bin := func(q, tok string) int {
		return f.raw("GET", "/api/v1/agent/binary?"+q, tok, nil, nil).Code
	}
	if c := bin("arch=amd64", "tok_full"); c != 401 {
		t.Errorf("binary with the admin token: %d", c)
	}
	if c := bin("arch=amd64", agent.TokenPrefix+"x"); c != 401 {
		t.Errorf("binary with an unknown token: %d", c)
	}
	if c := bin("arch=mips", added.Token); c != 400 {
		t.Errorf("binary for mips: %d", c)
	}
	if c := bin("arch=amd64&version=9.9.9", added.Token); c != 409 {
		t.Errorf("binary of another version: %d", c)
	}
	if c := bin("arch="+runtime.GOARCH, added.Token); c != 200 {
		t.Errorf("own binary: %d", c)
	}

	// Mesh settings.
	for _, bad := range []map[string]any{{"listenPort": 70000}, {"endpoint4": "203.0.113.9"}} {
		if code, _ := f.do("PUT", "/api/v1/servers/"+id+"/mesh", bad, nil); code != 400 {
			t.Errorf("mesh %v: %d", bad, code)
		}
	}
	f.want(204, "PUT", "/api/v1/servers/"+id+"/mesh", map[string]any{"endpoint4": "203.0.113.9:51820"}, nil)
	f.want(204, "PUT", "/api/v1/servers/local/mesh", map[string]any{"listenPort": 51821}, nil)
	f.want(200, "GET", "/api/v1/servers", nil, &list)
	if list[1].Mesh.Endpoint4 != "203.0.113.9:51820" || list[0].Mesh.Settings.ListenPort != 51821 {
		t.Errorf("mesh settings not kept: %+v %+v", list[0].Mesh, list[1].Mesh)
	}

	// Renames.
	for _, bad := range []string{"main", "local", "Bad Name"} {
		if code, _ := f.do("PATCH", "/api/v1/servers/"+id, map[string]any{"name": bad}, nil); code != 400 {
			t.Errorf("rename to %q: %d", bad, code)
		}
	}
	var ren map[string]any
	f.want(200, "PATCH", "/api/v1/servers/"+id, map[string]any{"name": "node2"}, &ren)
	f.want(201, "POST", "/api/v1/servers", map[string]any{"name": "node3"}, nil)
	f.want(409, "PATCH", "/api/v1/servers/"+id, map[string]any{"name": "node3"}, nil)
	// Not while a service is on its way there with its data.
	if err := f.st.SetSetting(t.Context(), "engine.moves", []byte(`{"svc_x":{"serviceId":"svc_x","to":"`+id+`"}}`)); err != nil {
		t.Fatal(err)
	}
	f.want(409, "PATCH", "/api/v1/servers/"+id, map[string]any{"name": "edge"}, nil)
	if err := f.st.SetSetting(t.Context(), "engine.moves", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	f.want(200, "PATCH", "/api/v1/servers/"+id, map[string]any{"name": "edge"}, &ren)
	if ren["name"] != "edge" {
		t.Errorf("rename %v", ren)
	}
	f.want(400, "PATCH", "/api/v1/servers/local", map[string]any{"name": strings.Repeat("x", 64)}, nil)
	f.want(200, "PATCH", "/api/v1/servers/local", map[string]any{"name": "vps"}, nil)
	f.want(200, "GET", "/api/v1/servers", nil, &list)
	if list[0].Name != "vps" || list[1].Name != "edge" {
		t.Errorf("names %q %q", list[0].Name, list[1].Name)
	}

	// A server with services on it stays.
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var svc struct {
		Service struct{ ID string } `json:"service"`
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "worker",
		"spec": map[string]any{"kind": "app", "image": "busybox", "server": "edge"}}, &svc)
	if code, body := f.do("POST", "/api/v1/services", map[string]any{"project": "acme", "name": "lost",
		"spec": map[string]any{"kind": "app", "image": "busybox", "server": "nowhere"}}, nil); code != 400 && code != 422 {
		t.Errorf("a service on an unknown server: %d %s", code, body)
	}
	f.want(409, "DELETE", "/api/v1/servers/"+id, nil, nil)
	f.want(400, "DELETE", "/api/v1/servers/local", nil, nil)
	if op := f.start("DELETE", "/api/v1/services/"+svc.Service.ID+"?purge=1", nil); op.State != "succeeded" {
		t.Fatalf("delete: %s %s", op.State, op.Error)
	}
	f.want(204, "DELETE", "/api/v1/servers/"+id, nil, nil)
	f.want(404, "DELETE", "/api/v1/servers/"+id, nil, nil)
}
