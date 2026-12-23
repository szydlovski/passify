package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"passify/internal/mesh"
)

// fakeLink stands in for the WireGuard interface.
type fakeLink struct {
	mu      sync.Mutex
	applied []mesh.Node
	fail    error
	closed  bool
}

func (f *fakeLink) Mode() string { return "fake" }
func (f *fakeLink) Handshakes() map[string]int64 {
	return map[string]int64{"peer": 3}
}
func (f *fakeLink) Apply(n mesh.Node) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.applied = append(f.applied, n)
	return nil
}
func (f *fakeLink) Close() { f.mu.Lock(); f.closed = true; f.mu.Unlock() }
func (f *fakeLink) last() mesh.Node {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applied[len(f.applied)-1]
}
func (f *fakeLink) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.applied) }

// meshTest swaps in a fake link and a loopback control port, and points
// the registry forwarder at a free local port.
func meshTest(t *testing.T) (*fakeLink, *string) {
	t.Helper()
	link := &fakeLink{}
	oldUp, oldListen, oldReg := upLink, listenControl, mesh.Registry
	var ctlAddr string
	var mu sync.Mutex
	upLink = func(wgtypes.Key, *slog.Logger) (meshLink, error) { return link, nil }
	listenControl = func(addr string) (net.Listener, error) {
		if !strings.HasPrefix(addr, "10.209.") {
			return nil, fmt.Errorf("not a mesh address: %s", addr)
		}
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err == nil {
			mu.Lock()
			ctlAddr = ln.Addr().String()
			mu.Unlock()
		}
		return ln, err
	}
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	mesh.Registry = ln.Addr().String()
	ln.Close()
	t.Cleanup(func() { upLink, listenControl, mesh.Registry = oldUp, oldListen, oldReg })
	return link, &ctlAddr
}

// noDocker is a Docker client whose daemon isn't there: relays can be
// made, containers just never answer.
func noDocker(t *testing.T) *client.Client {
	dc, err := client.New(client.WithHost("unix://"+filepath.Join(t.TempDir(), "none.sock")), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return dc
}

// meshMain is a main server that answers reports with a mesh
// configuration, and a registry that records pulls.
type meshMain struct {
	mu      sync.Mutex
	cfg     mesh.AgentConfig
	reports []Report
	pulls   []string // Authorization headers at the registry
}

func (m *meshMain) report(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var rep Report
	_ = json.NewDecoder(r.Body).Decode(&rep)
	m.reports = append(m.reports, rep)
	_ = json.NewEncoder(w).Encode(m.cfg)
}

func (m *meshMain) lastInfo() *mesh.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reports[len(m.reports)-1].Info.Mesh
}

func TestMeshFollowsTheMainServer(t *testing.T) {
	link, ctlAddr := meshTest(t)
	m := &meshMain{}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.pulls = append(m.pulls, r.Header.Get("Authorization"))
		m.mu.Unlock()
		w.WriteHeader(200)
	}))
	defer registry.Close()
	main := httptest.NewServer(http.HandlerFunc(m.report))
	defer main.Close()
	m.cfg = mesh.AgentConfig{
		Mesh:       &mesh.Node{Index: 3, ListenPort: 51820, ServiceAddrs: []string{"10.209.3.4"}},
		ControlKey: "pfc_k",
		Registry:   strings.TrimPrefix(registry.URL, "http://"),
		Relays:     []mesh.Relay{{Addr: "127.0.0.6", Ports: []int{1}, Container: "web"}},
	}

	dir := t.TempDir()
	a := testAgent(main.URL)
	a.NoMesh, a.DataDir, a.docker = false, dir, noDocker(t)
	a.meshBoot()
	defer a.meshClose()
	if _, err := os.Stat(filepath.Join(dir, "wireguard.key")); err != nil {
		t.Fatalf("no key after boot: %v", err)
	}
	if link.count() != 0 {
		t.Fatal("the mesh came up with nothing saved")
	}

	ctx := context.Background()
	a.flush(ctx)
	if link.count() != 1 || link.last().Index != 3 || !slices.Equal(link.last().ServiceAddrs, []string{"10.209.3.4"}) {
		t.Fatalf("applied %+v", link.applied)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "mesh.json"))
	if err != nil || !strings.Contains(string(saved), "pfc_k") {
		t.Fatalf("configuration not saved: %s %v", saved, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "mesh.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mesh.json mode %v", fi.Mode().Perm())
	}
	if got := a.m.relays.Current(); len(got) != 1 || got[0].Container != "web" {
		t.Errorf("relays %v", got)
	}

	// The next report says what came up.
	a.flush(ctx)
	in := m.lastInfo()
	if in == nil || in.Mode != "fake" || in.ListenPort != 51820 || in.Handshakes["peer"] != 3 || in.Error != "" {
		t.Fatalf("mesh info %+v", in)
	}
	if in.ServerAddr != "127.0.0.1" {
		t.Errorf("server address %q", in.ServerAddr)
	}
	if k, err := wgtypes.ParseKey(in.PublicKey); err != nil || k == (wgtypes.Key{}) {
		t.Errorf("public key %q %v", in.PublicKey, err)
	}

	// The main server pushes newer addresses and relays over the control
	// API; a report reply made before that doesn't undo them.
	ctl := "http://" + *ctlAddr
	put := func(key, body string) int {
		req, _ := http.NewRequest("PUT", ctl+"/passify/state", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := put("pfc_wrong", `{}`); code != 401 {
		t.Fatalf("wrong key: %d", code)
	}
	if code := put("pfc_k", `{"addrs":["10.209.3.4","10.209.3.5"],"relays":[{"addr":"127.0.0.6","ports":[2],"container":"api"}]}`); code != 204 {
		t.Fatalf("push: %d", code)
	}
	if got := link.last().ServiceAddrs; !slices.Equal(got, []string{"10.209.3.4", "10.209.3.5"}) {
		t.Fatalf("pushed addresses %v", got)
	}
	a.flush(ctx) // the reply still has the old lists
	if got := link.last().ServiceAddrs; !slices.Equal(got, []string{"10.209.3.4", "10.209.3.5"}) {
		t.Errorf("a stale reply replaced pushed addresses: %v", got)
	}
	if got := a.m.relays.Current(); len(got) != 1 || got[0].Container != "api" {
		t.Errorf("a stale reply replaced pushed relays: %v", got)
	}

	// Pulls go to the main server's registry with the control key.
	res, err := http.Get("http://" + mesh.Registry + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	m.mu.Lock()
	pulls := slices.Clone(m.pulls)
	m.mu.Unlock()
	if len(pulls) != 1 || pulls[0] != "Bearer pfc_k" {
		t.Errorf("registry saw %v", pulls)
	}

	// A new index moves the control API to the new address.
	m.mu.Lock()
	m.cfg.Mesh = &mesh.Node{Index: 4}
	m.mu.Unlock()
	before := *ctlAddr
	a.flush(ctx)
	if a.m.ctlAddr != "10.209.4.1" || *ctlAddr == before {
		t.Errorf("control API on %s (%s), want the new address", a.m.ctlAddr, *ctlAddr)
	}
	if len(link.last().ServiceAddrs) != 0 {
		t.Errorf("addresses of the old index kept: %v", link.last().ServiceAddrs)
	}

	// After a restart the saved configuration brings the mesh back before
	// the main server answers.
	a.meshClose()
	if !link.closed {
		t.Error("link not closed")
	}
	link2, _ := meshTest(t)
	b := testAgent("http://127.0.0.1:1")
	b.NoMesh, b.DataDir, b.docker = false, dir, noDocker(t)
	b.meshBoot()
	defer b.meshClose()
	if link2.count() != 1 || link2.last().Index != 4 {
		t.Fatalf("restored %+v", link2.applied)
	}
}

// An agent that restarts right after it was given an address still has it,
// and what the main server says afterwards counts.
func TestPushedAddressesOutliveARestart(t *testing.T) {
	_, ctlAddr := meshTest(t)
	m := &meshMain{cfg: mesh.AgentConfig{Mesh: &mesh.Node{Index: 3, ServiceAddrs: []string{"10.209.3.4"}}, ControlKey: "pfc_k",
		Relays: []mesh.Relay{}, Egress: &mesh.EgressPolicy{}}}
	main := httptest.NewServer(http.HandlerFunc(m.report))
	defer main.Close()
	dir := t.TempDir()
	start := func() *Agent {
		a := testAgent(main.URL)
		a.NoMesh, a.DataDir, a.docker = false, dir, noDocker(t)
		a.meshBoot()
		return a
	}
	a := start()
	a.flush(t.Context())
	push := func() {
		t.Helper()
		req, _ := http.NewRequest("PUT", "http://"+*ctlAddr+"/passify/state",
			strings.NewReader(`{"addrs":["10.209.3.4","10.209.3.5"],"relays":[{"addr":"127.0.0.6","ports":[2],"container":"api"}]}`))
		req.Header.Set("Authorization", "Bearer pfc_k")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatal(res.Status)
		}
	}
	push()
	a.flush(t.Context()) // a reply made before the push
	a.meshClose()

	link, _ := meshTest(t)
	a = start()
	defer a.meshClose()
	if link.count() != 1 || !slices.Equal(link.last().ServiceAddrs, []string{"10.209.3.4", "10.209.3.5"}) {
		t.Fatalf("restored %+v", link.applied)
	}
	if got := a.m.relays.Current(); len(got) != 1 || got[0].Container != "api" {
		t.Errorf("restored relays %v", got)
	}
	// Another address came while it was away.
	m.mu.Lock()
	m.cfg.Mesh = &mesh.Node{Index: 3, ServiceAddrs: []string{"10.209.3.6"}}
	m.mu.Unlock()
	a.flush(t.Context())
	if got := link.last().ServiceAddrs; !slices.Equal(got, []string{"10.209.3.6"}) {
		t.Errorf("kept %v, the main server says 10.209.3.6", got)
	}
}

func TestMeshErrorsAreReported(t *testing.T) {
	link, _ := meshTest(t)
	cfg := mesh.AgentConfig{Mesh: &mesh.Node{Index: 2}, ControlKey: "k"}

	// No WireGuard.
	upLink = func(wgtypes.Key, *slog.Logger) (meshLink, error) { return nil, errors.New("no /dev/net/tun") }
	a := testAgent("http://127.0.0.1:1")
	a.NoMesh, a.DataDir = false, t.TempDir()
	a.meshBoot()
	a.meshApply(cfg, true)
	if in := a.meshInfo(); in.Error != "no /dev/net/tun" || in.Mode != "" {
		t.Errorf("info %+v", in)
	}

	// WireGuard, but configuring it fails.
	upLink = func(wgtypes.Key, *slog.Logger) (meshLink, error) { return link, nil }
	link.fail = errors.New("configure passify0: busy")
	a.meshApply(cfg, true)
	if in := a.meshInfo(); in.Error != "configure passify0: busy" || in.Mode != "fake" {
		t.Errorf("info %+v", in)
	}

	// Configured, but no Docker for the relays.
	link.fail = nil
	a.meshApply(cfg, true)
	if in := a.meshInfo(); !strings.Contains(in.Error, "Docker") {
		t.Errorf("info %+v", in)
	}
	a.meshClose()

	// A key that can't be read: reported, and nothing else is tried.
	d := testAgent("http://127.0.0.1:1")
	d.NoMesh, d.DataDir = false, t.TempDir()
	if err := os.Mkdir(filepath.Join(d.DataDir, "wireguard.key"), 0o700); err != nil {
		t.Fatal(err)
	}
	d.meshBoot()
	n := link.count()
	d.meshApply(cfg, true)
	if in := d.meshInfo(); in.Error == "" || in.PublicKey != "" || link.count() != n {
		t.Errorf("info %+v", in)
	}
	// A data folder that can't be made.
	e := testAgent("http://127.0.0.1:1")
	f := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(f, nil, 0o600)
	e.NoMesh, e.DataDir = false, filepath.Join(f, "sub")
	e.meshBoot()
	if in := e.meshInfo(); in.Error == "" {
		t.Errorf("info %+v", in)
	}

	// Without a mesh: no info, nothing applied.
	g := testAgent("http://127.0.0.1:1")
	if g.meshInfo() != nil {
		t.Error("NoMesh agent reported mesh info")
	}
	g.meshApply(cfg, true)
	g.meshClose()
}

func TestControlRefusesPushesBeforeTheMeshIsUp(t *testing.T) {
	_, ctlAddr := meshTest(t)
	a := testAgent("http://127.0.0.1:1")
	a.m.ctlKey = "pfc_k"
	a.serveControl("10.209.5.1")
	defer a.meshClose()
	a.serveControl("10.209.5.1") // same address: kept
	req, _ := http.NewRequest("PUT", "http://"+*ctlAddr+"/passify/state", strings.NewReader(`{"addrs":[]}`))
	req.Header.Set("Authorization", "Bearer pfc_k")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 500 || !strings.Contains(string(b), "not up") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	// A port that can't be opened is logged, not fatal.
	a.serveControl("192.0.2.1")
	if a.m.ctlAddr != "10.209.5.1" {
		t.Errorf("control moved to %s", a.m.ctlAddr)
	}
}

// Run reports right away, and once more on every tick, until stopped.
func TestRunReports(t *testing.T) {
	got := make(chan Report, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep Report
		_ = json.NewDecoder(r.Body).Decode(&rep)
		got <- rep
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "none.sock"))
	a := testAgent(srv.URL + "/")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- a.Run(ctx) }()
	select {
	case rep := <-got:
		if rep.Info.Version != "1.0.0" || rep.Info.CPUs < 1 || rep.Info.Docker != "" {
			t.Errorf("info %+v", rep.Info)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no report")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if a.Server != srv.URL {
		t.Errorf("server %q keeps its slash", a.Server)
	}
	if rows, err := a.Metrics(ctx, "local", 15, time.Time{}, time.Now()); rows != nil || err != nil {
		t.Error("agents keep no history")
	}
	if a.PruneMetrics(ctx, 15, time.Now()) != nil {
		t.Error("prune")
	}
}
