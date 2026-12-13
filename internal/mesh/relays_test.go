package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func TestLoadKeyCreatesThenReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wg.key")
	k1, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v %v, want mode 0600", fi, err)
	}
	k2, err := LoadKey(path)
	if err != nil || k1 != k2 {
		t.Fatalf("second load %v %v, want the same key", k2, err)
	}
	if err := os.WriteFile(path, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKey(path); err == nil {
		t.Error("a garbled key file loaded")
	}
	// A folder that can't be read is an error, not a new key.
	if _, err := LoadKey(t.TempDir()); err == nil {
		t.Error("a folder loaded as a key")
	}
}

func TestNewControlKey(t *testing.T) {
	a, b := NewControlKey(), NewControlKey()
	if !strings.HasPrefix(a, "pfc_") || len(a) != 4+43 || a == b {
		t.Fatalf("keys %q %q", a, b)
	}
}

func TestJoinHostPort(t *testing.T) {
	for _, c := range []struct {
		host string
		port int
		want string
	}{
		{"", 51820, ""},
		{"203.0.113.7", 0, ""},
		{"203.0.113.7", 51820, "203.0.113.7:51820"},
		{"2001:db8::1", 51820, "[2001:db8::1]:51820"},
	} {
		if got := JoinHostPort(c.host, c.port); got != c.want {
			t.Errorf("JoinHostPort(%q, %d) = %q, want %q", c.host, c.port, got, c.want)
		}
	}
}

// The machine's own addresses: never loopback, the mesh, link-local or
// carrier-grade NAT; LAN ones are private IPv4.
func TestHostAddresses(t *testing.T) {
	v4, v6 := PublicAddrs()
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	for _, s := range append(append([]string{}, v4...), v6...) {
		a, err := netip.ParseAddr(s)
		if err != nil || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || Prefix.Contains(a) || cgnat.Contains(a) {
			t.Errorf("public address %q", s)
		}
	}
	for _, s := range LANAddrs() {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.Is4() || !a.IsPrivate() || Prefix.Contains(a) {
			t.Errorf("LAN address %q", s)
		}
	}
}

func TestProbe(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer ts.Close()
	if code, err := Probe(context.Background(), ts.URL+"/health"); err != nil || code != http.StatusTeapot {
		t.Fatalf("probe: %d %v", code, err)
	}
	for _, bad := range []string{"https://example.com", "file:///etc/passwd", "::"} {
		if _, err := Probe(context.Background(), bad); err == nil {
			t.Errorf("%q probed", bad)
		}
	}
	// Nothing listening: an error, no code.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	if code, err := Probe(context.Background(), "http://"+addr); err == nil || code != 0 {
		t.Errorf("closed port: %d %v", code, err)
	}

	// Through the control API.
	c := &Control{Key: func() string { return "pfc_k" }}
	api := httptest.NewServer(c)
	defer api.Close()
	get := func(u string) map[string]any {
		req, _ := http.NewRequest("GET", api.URL+"/passify/probe?url="+u, nil)
		req.Header.Set("Authorization", "Bearer pfc_k")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return out
	}
	if got := get(ts.URL); got["code"] != float64(http.StatusTeapot) || got["error"] != nil {
		t.Errorf("probe via control: %v", got)
	}
	if got := get("https://x"); got["code"] != float64(0) || got["error"] == nil {
		t.Errorf("bad probe via control: %v", got)
	}
}

func TestControlStateApplyFails(t *testing.T) {
	c := &Control{Key: func() string { return "pfc_k" }, Apply: func([]string, []Relay) error { return fmt.Errorf("no interface") }}
	ts := httptest.NewServer(c)
	defer ts.Close()
	for body, want := range map[string]int{`{"addrs":[]}`: 500, `not json`: 400} {
		req, _ := http.NewRequest("PUT", ts.URL+"/passify/state", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer pfc_k")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s: %d %s, want %d", body, res.StatusCode, b, want)
		}
	}
}

func TestDockerSocket(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	if got := DockerSocket(); got != "/var/run/docker.sock" {
		t.Errorf("default %q", got)
	}
	t.Setenv("DOCKER_HOST", "tcp://10.0.0.1:2375")
	if got := DockerSocket(); got != "/var/run/docker.sock" {
		t.Errorf("tcp host %q", got)
	}
	t.Setenv("DOCKER_HOST", "unix:///run/user/1000/docker.sock")
	if got := DockerSocket(); got != "/run/user/1000/docker.sock" {
		t.Errorf("rootless %q", got)
	}
}

// fakeContainers is a Docker API that knows a few containers.
type fakeContainers struct {
	mu    sync.Mutex
	ctrs  map[string]map[string]any // name → inspect JSON
	calls map[string]int
}

var inspectPath = regexp.MustCompile(`^(?:/v[0-9.]+)?/containers/([^/]+)/json$`)

func (f *fakeContainers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/_ping" || strings.HasSuffix(r.URL.Path, "/_ping") {
		w.Header().Set("API-Version", "1.47")
		_, _ = io.WriteString(w, "OK")
		return
	}
	m := inspectPath.FindStringSubmatch(r.URL.Path)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	f.calls[m[1]]++
	c, ok := f.ctrs[m[1]]
	if !ok {
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"No such container: `+m[1]+`"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(c)
}

func (f *fakeContainers) set(name string, v map[string]any) {
	f.mu.Lock()
	f.ctrs[name] = v
	f.mu.Unlock()
}

func newFakeContainers(t *testing.T) (*fakeContainers, *client.Client) {
	t.Helper()
	f := &fakeContainers{ctrs: map[string]map[string]any{}, calls: map[string]int{}}
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	dc, err := client.New(client.WithHost("unix://"+sock), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return f, dc
}

// running is the inspect answer for a running container with ip on the
// edge network, whose processes are pid's.
func running(ip string, pid int, network string) map[string]any {
	return map[string]any{
		"Id":         "abc",
		"State":      map[string]any{"Running": true, "Pid": pid},
		"HostConfig": map[string]any{"NetworkMode": network},
		"NetworkSettings": map[string]any{"Networks": map[string]any{
			"other":     map[string]any{"IPAddress": "192.0.2.99"},
			EdgeNetwork: map[string]any{"IPAddress": ip},
		}},
	}
}

// localIPv4 is an address of this machine other than loopback, which a
// listener can bind and /proc reports as reachable.
func localIPv4(t *testing.T) string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() {
			return p.Addr().String()
		}
	}
	t.Skip("no non-loopback IPv4 address here")
	return ""
}

// echo listens on addr and answers each connection with tag.
func echo(t *testing.T, addr, tag string) int {
	t.Helper()
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, tag)
			c.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func dial(addr string) (string, error) {
	c, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(c)
	return string(b), err
}

// linuxOnly: relays listen on 127.0.0.x and read /proc, as on a server.
func linuxOnly(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A relay carries the ports it is told about, and once it has read the
// container's /proc, the ones the container listens on besides; a
// shared (compose) address keeps to its list.
func TestRelaysForwardDeclaredAndDiscoveredPorts(t *testing.T) {
	linuxOnly(t)
	ip := localIPv4(t)
	f, dc := newFakeContainers(t)
	declared := echo(t, ip+":0", "declared")
	extra := echo(t, ip+":0", "extra")
	// The test's own process stands in for the container: its /proc
	// shows the listeners above.
	f.set("app", running(ip, os.Getpid(), "bridge"))

	r := NewRelays(dc, quiet())
	defer r.Close()
	relay := Relay{Addr: "127.0.0.2", Ports: []int{declared}, Container: "app", Label: "acme.production.app"}
	r.Set([]Relay{relay})
	if got := r.Current(); len(got) != 1 || got[0].Container != "app" {
		t.Fatalf("current %v", got)
	}
	if got, err := dial(fmt.Sprintf("127.0.0.2:%d", declared)); err != nil || got != "declared" {
		t.Fatalf("declared port: %q %v", got, err)
	}
	if _, err := dial(fmt.Sprintf("127.0.0.2:%d", extra)); err == nil {
		t.Fatal("an undeclared port answered before the container was read")
	}

	if !r.refreshListening(context.Background()) {
		t.Fatal("the container's ports didn't register as a change")
	}
	r.sync()
	if got, err := dial(fmt.Sprintf("127.0.0.2:%d", extra)); err != nil || got != "extra" {
		t.Fatalf("discovered port: %q %v", got, err)
	}
	if r.refreshListening(context.Background()) {
		t.Error("nothing changed, yet a change was reported")
	}
	var listening []int
	for _, s := range r.Statuses() {
		if s.Listening && s.Host == "127.0.0.2" {
			listening = append(listening, s.Port)
		}
	}
	if !slices.Contains(listening, declared) || !slices.Contains(listening, extra) {
		t.Errorf("statuses %v, want %d and %d", r.Statuses(), declared, extra)
	}
	// The address is cached: a second connection doesn't ask Docker.
	f.mu.Lock()
	before := f.calls["app"]
	f.mu.Unlock()
	_, _ = dial(fmt.Sprintf("127.0.0.2:%d", declared))
	f.mu.Lock()
	after := f.calls["app"]
	f.mu.Unlock()
	if after != before {
		t.Errorf("Docker asked %d more times for a cached address", after-before)
	}

	// Two containers behind one address (a compose stack): only the ports
	// named.
	r.Set([]Relay{relay, {Addr: "127.0.0.2", Ports: []int{1}, Container: "app"}})
	r.refreshListening(context.Background())
	r.sync()
	if _, err := dial(fmt.Sprintf("127.0.0.2:%d", extra)); err == nil {
		t.Error("a shared address carried a port it wasn't given")
	}
}

func TestContainerListeningEdgeCases(t *testing.T) {
	f, dc := newFakeContainers(t)
	r := &Relays{docker: dc}
	ctx := context.Background()
	if _, err := (&Relays{}).containerListening(ctx, "x"); err == nil {
		t.Error("no Docker, no error")
	}
	if _, err := r.containerListening(ctx, "gone"); err == nil {
		t.Error("a missing container read")
	}
	f.set("stopped", map[string]any{"State": map[string]any{"Running": false}})
	if ports, err := r.containerListening(ctx, "stopped"); err != nil || ports != nil {
		t.Errorf("stopped: %v %v", ports, err)
	}
	f.set("hostnet", running("", os.Getpid(), "host"))
	if ports, err := r.containerListening(ctx, "hostnet"); err != nil || ports != nil {
		t.Errorf("host network: %v %v, want none of the host's ports", ports, err)
	}
	f.set("nopid", running("", 999_999_999, "bridge"))
	if _, err := r.containerListening(ctx, "nopid"); err == nil {
		t.Error("a process that isn't there read")
	}
	// What was known stays when a read fails.
	r.mu.Lock()
	r.cur = []Relay{{Addr: "127.0.0.3", Container: "nopid"}}
	r.listen = map[string][]int{"nopid": {8080}}
	r.mu.Unlock()
	if r.refreshListening(ctx) {
		t.Error("a failed read counted as a change")
	}
	if got := r.listen["nopid"]; !slices.Equal(got, []int{8080}) {
		t.Errorf("kept %v", got)
	}
}

func TestContainerIP(t *testing.T) {
	f, dc := newFakeContainers(t)
	r := &Relays{docker: dc, cache: map[string]cachedIP{}}
	ctx := context.Background()
	if _, err := r.containerIP(ctx, ""); err == nil {
		t.Error("no container, no error")
	}
	f.set("edge", running("172.20.0.5", 1, "bridge"))
	if ip, err := r.containerIP(ctx, "edge"); err != nil || ip != "172.20.0.5" {
		t.Errorf("edge network first: %q %v", ip, err)
	}
	f.set("other", map[string]any{"NetworkSettings": map[string]any{"Networks": map[string]any{"db": map[string]any{"IPAddress": "172.21.0.9"}}}})
	if ip, err := r.containerIP(ctx, "other"); err != nil || ip != "172.21.0.9" {
		t.Errorf("any network: %q %v", ip, err)
	}
	f.set("none", map[string]any{"NetworkSettings": map[string]any{"Networks": map[string]any{}}})
	if _, err := r.containerIP(ctx, "none"); err == nil || !strings.Contains(err.Error(), "no address") {
		t.Errorf("no address: %v", err)
	}
	if _, err := r.containerIP(ctx, "missing"); err == nil {
		t.Error("a missing container has an address")
	}
}

// A relay to a container that isn't running still listens, and drops
// the connection.
func TestRelayWithoutContainer(t *testing.T) {
	linuxOnly(t)
	r := NewRelays(nil, quiet())
	defer r.Close()
	ln, _ := net.Listen("tcp4", "127.0.0.4:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	r.Set([]Relay{{Addr: "127.0.0.4", Ports: []int{port}}})
	got, _ := dial(fmt.Sprintf("127.0.0.4:%d", port))
	if got != "" {
		t.Errorf("got %q from nowhere", got)
	}
	if r.refreshListening(context.Background()) {
		t.Error("no containers, yet a change")
	}
	r.Close()
	r.Close() // twice is fine
	if st := r.Statuses(); len(st) != 0 {
		t.Errorf("after close: %v", st)
	}
}
