package engine

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// oneDockerFleet pretends the local Docker is another server: views of
// it drive the same daemon, and the relays it is given are recorded.
type oneDockerFleet struct {
	dc     *client.Client
	mu     sync.Mutex
	relays map[string][]mesh.Relay
}

func (f *oneDockerFleet) Active(context.Context) bool { return true }
func (f *oneDockerFleet) Docker(context.Context, string) (*client.Client, error) {
	return f.dc, nil
}
func (f *oneDockerFleet) DockerEnv(context.Context, string) ([]string, error) { return []string{}, nil }
func (f *oneDockerFleet) Probe(ctx context.Context, _, url string) (int, error) {
	return httpGet(ctx, url)
}
func (f *oneDockerFleet) SetState(_ context.Context, id string, _ []string, relays []mesh.Relay, _ mesh.EgressPolicy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relays[id] = relays
	return nil
}

// run a job as an operation and wait for it.
func runOp(t *testing.T, r *ops.Runner, st *store.Store, svc string, job ops.Job) {
	t.Helper()
	op, err := r.Start(context.Background(), ops.Request{ServiceID: svc, Kind: "deploy"}, job)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	got, _ := st.Op(context.Background(), op.ID)
	lines, _ := st.Logs(context.Background(), op.ID, 0)
	var log []string
	for _, l := range lines {
		log = append(log, l.Line)
	}
	if got.State != "succeeded" {
		t.Fatalf("operation %s: %s\n%s", got.State, got.Error, strings.Join(log, "\n"))
	}
	if testing.Verbose() {
		t.Log(strings.Join(log, "\n"))
	}
}

// fetch GETs a container's port from the host.
func fetchContainer(t *testing.T, e *Engine, name string, port int) string {
	t.Helper()
	in, err := e.docker.ContainerInspect(context.Background(), name, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ip := containerIP(in.Container.NetworkSettings.Networks)
	var last error
	for i := 0; i < 50; i++ {
		res, err := http.Get(fmt.Sprintf("http://%s:%d/", ip, port))
		if err == nil {
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			return string(b)
		}
		last = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("%s:%d: %v", name, port, last)
	return ""
}

// TestE2EStaticAndComposeElsewhere: a static site and a compose stack
// run on "another server" (the same Docker, driven as a remote one): the
// site through its own file server, the stack with its files copied over,
// both routed through the mesh address; the site moves back to the proxy.
func TestE2EStaticAndComposeElsewhere(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if exec.Command("docker", "container", "inspect", registryName).Run() == nil {
		t.Skip("a passify-registry already runs on this Docker; not touching it")
	}
	for _, img := range []string{"caddy:2", "nginx:alpine", RegistryImage, volumeHelperImage} {
		image(t, img)
	}
	e.cfg.CaddyImage = "caddy:2"
	fleet := &oneDockerFleet{dc: e.docker, relays: map[string][]mesh.Relay{}}
	e.SetFleet(fleet)
	st := e.st
	p, err := st.CreateProject(ctx, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	envID := envs[0].ID
	if _, err := st.CreateServer(ctx, "node2", "hash-node2"); err != nil {
		t.Fatal(err)
	}
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+LabelProject+"=elsewhere").Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
		_ = exec.Command("docker", "rm", "-f", registryName).Run()
		nets, _ := exec.Command("docker", "network", "ls", "-q", "--filter", "name=pfy-").Output()
		for _, n := range strings.Fields(string(nets)) {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
	})
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		t.Fatal(err)
	}

	// ---- a static site on node2 ----
	siteSpec := &spec.Service{Kind: spec.KindStatic, Server: "node2", Git: &spec.Git{Repo: "upload:none"},
		Domains: []spec.Domain{{Host: "site.test"}}, Static: &spec.Static{Headers: map[string]string{"X-Where": "node2"}}}
	siteSpec.Upgrade()
	site, err := st.CreateService(ctx, envID, "site", "test", siteSpec)
	if err != nil {
		t.Fatal(err)
	}
	build := "r1-0123456789ab"
	root := filepath.Join(e.siteDir(site.ID, build), "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "index.html"), []byte("hello from the site\n"), 0o644)
	_ = os.WriteFile(filepath.Join(e.siteDir(site.ID, build), "site.json"), []byte(`{"files":1}`), 0o644)
	deploy := func(s store.Service, sp *spec.Service, rev int, reuse string) {
		t.Helper()
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			if reuse != "" {
				ctx = WithReuse(ctx, reuse)
			}
			return e.Deploy(ctx, rep, s, sp, rev)
		})
	}
	deploy(site, siteSpec, 1, SitePrefix+build)

	live := e.Live(site.ID)
	if live == "" || e.Placement(site.ID) == "" {
		t.Fatalf("no file server for the site: live %q placed %q", live, e.Placement(site.ID))
	}
	if got := fetchContainer(t, e, live, SiteServerPort); got != "hello from the site\n" {
		t.Errorf("file server answered %q", got)
	}
	s, _ := st.Service(ctx, site.ID)
	if s.LiveImage != SitePrefix+build {
		t.Errorf("live image %q", s.LiveImage)
	}
	addr := e.meshAddrs(ctx)[site.ID].Addr
	routes, err := e.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes[0].Static != nil || routes[0].Upstream != addr+":80" {
		t.Fatalf("site route %+v (mesh address %s)", routes, addr)
	}

	// Back to the main server: the proxy serves the files again and the
	// file server goes.
	back := *siteSpec
	back.Server = ""
	if _, err := st.UpdateSpec(ctx, site.ID, 1, "test", &back); err != nil {
		t.Fatal(err)
	}
	deploy(site, &back, 2, SitePrefix+build)
	if e.Placement(site.ID) != "" || e.Live(site.ID) != "" {
		t.Errorf("still placed on node2: %q %q", e.Placement(site.ID), e.Live(site.ID))
	}
	if out, _ := exec.Command("docker", "ps", "-q", "--filter", "label="+LabelService+"="+site.ID).Output(); strings.TrimSpace(string(out)) != "" {
		t.Errorf("file server left behind: %s", out)
	}
	routes, _ = e.Routes(ctx)
	if len(routes) != 1 || routes[0].Static == nil || routes[0].Static.Headers["X-Where"] != "node2" {
		t.Errorf("site route after moving back: %+v", routes)
	}

	// ---- a compose stack on node2 ----
	stackSpec := &spec.Service{Kind: spec.KindCompose, Server: "node2",
		Compose: &spec.Compose{Inline: "services:\n  web:\n    image: nginx:alpine\n  side:\n    image: nginx:alpine\n"},
		Domains: []spec.Domain{{Host: "stack.test", Port: 80, Target: "web"}},
		Ports:   []spec.Port{{Port: 8080, Target: "side"}},
		Files:   []spec.File{{Target: "/usr/share/nginx/html/index.html", Content: "hello from the stack\n", Service: "web"}}}
	stackSpec.Upgrade()
	stack, err := st.CreateService(ctx, envID, "stack", "test", stackSpec)
	if err != nil {
		t.Fatal(err)
	}
	deploy(stack, stackSpec, 1, "")
	e.mu.Lock()
	ctrs := e.stacks[stack.ID]
	e.mu.Unlock()
	if ctrs["web"] == "" || ctrs["side"] == "" {
		t.Fatalf("stack containers not known: %v", ctrs)
	}
	if got := fetchContainer(t, e, ctrs["web"], 80); got != "hello from the stack\n" {
		t.Errorf("stack's web answered %q: its file didn't arrive", got)
	}
	addr = e.meshAddrs(ctx)[stack.ID].Addr
	routes, _ = e.Routes(ctx)
	found := false
	for _, r := range routes {
		if r.Host == "stack.test" {
			found = r.Upstream == addr+":80"
		}
	}
	if !found {
		t.Errorf("stack route %+v (mesh address %s)", routes, addr)
	}
	svcs, _ := st.AllDeployed(ctx)
	e.syncMesh(ctx, svcs)
	fleet.mu.Lock()
	var relays []mesh.Relay
	for _, r := range fleet.relays[e.Placement(stack.ID)] {
		if r.Label == stack.ID {
			relays = append(relays, r)
		}
	}
	fleet.mu.Unlock()
	byPort := map[int]string{}
	for _, r := range relays {
		for _, p := range r.Ports {
			byPort[p] = r.Container
		}
	}
	if byPort[80] != ctrs["web"] || byPort[8080] != ctrs["side"] {
		t.Errorf("relays %+v, want 80→%s 8080→%s", relays, ctrs["web"], ctrs["side"])
	}

	// Removing it takes the stack down where it runs.
	stack, _ = st.Service(ctx, stack.ID)
	runOp(t, runner, st, stack.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return e.Remove(ctx, rep, stack, stackSpec, true, false)
	})
	if out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=com.docker.compose.project="+composeProject(stack)).Output(); strings.TrimSpace(string(out)) != "" {
		t.Errorf("stack containers left: %s", out)
	}
}
