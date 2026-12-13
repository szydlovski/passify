package fleet

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"passify/internal/agent"
	"passify/internal/mesh"
	"passify/internal/secret"
	"passify/internal/store"
)

// newFleet is a Fleet on a fresh store, without Docker or WireGuard: the
// parts that only read and write the store and files.
func newFleet(t *testing.T) (*Fleet, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, nil, dir, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

func withInfo(t *testing.T, st *store.Store, s store.RemoteServer, mi *mesh.Info) store.RemoteServer {
	t.Helper()
	b, _ := json.Marshal(agent.Info{Hostname: s.Name, Mesh: mi})
	if err := st.TouchServer(context.Background(), s.ID, b); err != nil {
		t.Fatal(err)
	}
	s, err := st.RemoteServer(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Calls to a server only go out when it is known, reporting, and has a
// control key: each refusal says which.
func TestServerGate(t *testing.T) {
	f, st := newFleet(t)
	ctx := context.Background()

	if _, err := f.Docker(ctx, "srv_nope"); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("unknown server: %v", err)
	}
	s, _ := st.CreateServer(ctx, "edge-1", "hash")
	if _, err := f.DockerEnv(ctx, s.ID); err == nil || !strings.Contains(err.Error(), "offline (last report never)") {
		t.Fatalf("never reported: %v", err)
	}
	withInfo(t, st, s, nil)
	if _, err := f.Probe(ctx, s.ID, "http://x"); err == nil || !strings.Contains(err.Error(), "hasn't joined the mesh") {
		t.Fatalf("no control key: %v", err)
	}
	if err := f.SetState(ctx, s.ID, []string{"10.209.1.10"}, nil, mesh.EgressPolicy{}); err == nil {
		t.Fatal("state pushed to a server without a control key")
	}

	_ = st.SetServerControlKey(ctx, s.ID, "ctl-key")
	env, err := f.DockerEnv(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if env[0] != "DOCKER_HOST=tcp://10.209.1.1:"+strconv.Itoa(mesh.ControlPort) {
		t.Fatalf("env = %v", env)
	}
	cfgPath := filepath.Join(strings.TrimPrefix(env[1], "DOCKER_CONFIG="), "config.json")
	fi, err := os.Stat(cfgPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("docker config holding the control key: %v %v", fi.Mode(), err)
	}
	if b, _ := os.ReadFile(cfgPath); !strings.Contains(string(b), "Bearer ctl-key") {
		t.Fatalf("config = %s", b)
	}
	c1, err := f.Docker(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := f.Docker(ctx, s.ID); c2 != c1 {
		t.Fatal("Docker client not reused")
	}
	// A new control key gets a new client.
	_ = st.SetServerControlKey(ctx, s.ID, "ctl-key-2")
	if c3, _ := f.Docker(ctx, s.ID); c3 == c1 {
		t.Fatal("client with an old control key reused")
	}
}

// An agent that doesn't join the mesh gets no configuration, and the
// report still reaches the engine.
func TestReportWithoutMesh(t *testing.T) {
	f, st := newFleet(t)
	ctx := context.Background()
	s, _ := st.CreateServer(ctx, "edge-1", "hash")
	s = withInfo(t, st, s, nil)
	got := make(chan string, 1)
	f.OnReport(func(id string) { got <- id })
	cfg, err := f.Report(ctx, s, "198.51.100.4")
	if err != nil || cfg != nil {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
	select {
	case id := <-got:
		if id != s.ID {
			t.Fatalf("reported %s", id)
		}
	case <-time.After(time.Second):
		t.Fatal("OnReport not called")
	}
}

func TestPeerOf(t *testing.T) {
	f, st := newFleet(t)
	ctx := context.Background()
	s, _ := st.CreateServer(ctx, "edge-1", "hash")
	if _, ok := peerOf(withInfo(t, st, s, &mesh.Info{}), false, false, nil); ok {
		t.Fatal("server without a public key is a peer")
	}
	s = withInfo(t, st, s, &mesh.Info{PublicKey: "pk", IPv4: []string{"203.0.113.9"}, IPv6: []string{"2001:db8::9"}})
	p, ok := peerOf(s, false, false, nil)
	if !ok || p.PublicKey != "pk" || p.Endpoint != "203.0.113.9:51820" || p.AllowedIPs[0] != "10.209.1.0/24" {
		t.Fatalf("peer = %+v", p)
	}
	if p, _ := peerOf(s, true, false, nil); p.Endpoint != "[2001:db8::9]:51820" {
		t.Fatalf("from IPv6: %s", p.Endpoint)
	}
	if v4, v6 := Endpoints(s); v4 == "" || v6 == "" {
		t.Fatalf("endpoints %q %q", v4, v6)
	}

	// With no remote servers the mesh stays down, settings still save.
	if f.Active(ctx) != true {
		t.Fatal("not active with a server")
	}
	_ = st.DeleteServer(ctx, s.ID)
	if err := f.SetSettings(ctx, store.MeshSettings{ListenPort: 40000}); err != nil {
		t.Fatal(err)
	}
	if f.Settings(ctx).ListenPort != 40000 {
		t.Fatal("settings not saved")
	}
	stt := f.Status(ctx)
	if stt.Active || stt.Mode != "" || stt.PublicKey == "" || stt.Address != "10.209.0.1" || stt.Settings.ListenPort != 40000 {
		t.Fatalf("status = %+v", stt)
	}
	f.Close()
}
