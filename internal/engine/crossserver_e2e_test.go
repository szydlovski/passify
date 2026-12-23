package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// useCaddy lets e start a proxy, and removes what it left: a container that
// couldn't start makes the tests after it think a Passify runs here.
func useCaddy(t *testing.T, e *Engine) {
	e.cfg.CaddyImage = "caddy:2"
	if exec.Command("docker", "container", "inspect", CaddyName).Run() == nil {
		return
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", CaddyName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", "passify_caddy_data", "passify_caddy_config").Run()
	})
}

// TestE2ECrossServerNames: an app on another server knows the shared
// Postgres server and a compose stack on the main server by name, each at
// its mesh address, and the main server relays them; a relay carries a
// port its container listens on without anyone declaring it.
func TestE2ECrossServerNames(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, name := range []string{SharedPGName, registryName} {
		if exec.Command("docker", "container", "inspect", name).Run() == nil {
			t.Skipf("a %s already runs on this Docker; not touching it", name)
		}
	}
	for _, img := range []string{"caddy:2", "nginx:alpine", RegistryImage, sharedPGImage()} {
		image(t, img)
	}
	useCaddy(t, e)
	fleet := &oneDockerFleet{dc: e.docker, relays: map[string][]mesh.Relay{}}
	e.SetFleet(fleet)
	st := e.st
	p, err := st.CreateProject(ctx, "across")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	envID := envs[0].ID
	node2, err := st.CreateServer(ctx, "node2", "hash-node2")
	if err != nil {
		t.Fatal(err)
	}
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+LabelProject+"=across").Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
		_ = exec.Command("docker", "rm", "-f", registryName, SharedPGName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", sharedPGVolume).Run()
		nets, _ := exec.Command("docker", "network", "ls", "-q", "--filter", "name=pfy-").Output()
		for _, n := range strings.Fields(string(nets)) {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
		_ = exec.Command("docker", "network", "rm", SharedPGNetwork).Run()
	})
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		t.Fatal(err)
	}
	create := func(name string, sp *spec.Service) store.Service {
		t.Helper()
		sp.Normalize(name)
		sp.Upgrade()
		if err := sp.Validate(); err != nil {
			t.Fatal(err)
		}
		s, err := st.CreateService(ctx, envID, name, "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	deploy := func(s store.Service) {
		t.Helper()
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
	}

	// On the main server: a shared database and a compose stack.
	db := create("db", &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true, Password: "pw"}})
	deploy(db)
	pgAddr, ok := e.meshAddrs(ctx)[SharedPGMeshID]
	if !ok || pgAddr.Server != "" || !slices.Equal(pgAddr.Ports, []int{5432}) {
		t.Fatalf("shared Postgres mesh address: %+v %v", pgAddr, ok)
	}
	cache := create("cache", &spec.Service{Kind: spec.KindCompose,
		Compose: &spec.Compose{Inline: "services:\n  web:\n    image: nginx:alpine\n"},
		Domains: []spec.Domain{{Host: "cache.test", Port: 80, Target: "web"}}})
	deploy(cache)
	stackAddr, ok := e.meshAddrs(ctx)[cache.ID]
	if !ok || stackAddr.Server != "" {
		t.Fatalf("stack on the main server has no mesh address: %+v", stackAddr)
	}

	// On node2: an app that uses both.
	app := create("app", &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine", Server: "node2",
		Env: map[string]string{"DATABASE_URL": "${{db.url}}", "CACHE": "http://cache"}})
	deploy(app)
	if e.Placement(app.ID) != node2.ID {
		t.Fatalf("app placed on %q", e.Placement(app.ID))
	}
	in, err := e.docker.ContainerInspect(ctx, e.Live(app.ID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hosts := in.Container.HostConfig.ExtraHosts
	for _, want := range []string{spec.SharedPostgresHost + ":" + pgAddr.Addr, "cache:" + stackAddr.Addr, "cache-web:" + stackAddr.Addr} {
		if !slices.Contains(hosts, want) {
			t.Errorf("app's hosts %v lack %s", hosts, want)
		}
	}
	if slices.ContainsFunc(hosts, func(h string) bool { return strings.HasPrefix(h, "db:") }) {
		t.Errorf("a shared database got its own address: %v", hosts)
	}

	// The main server relays both to their containers.
	svcs, _ := st.AllDeployed(ctx)
	e.syncMesh(ctx, svcs)
	fleet.mu.Lock()
	mainRelays := fleet.relays[""]
	fleet.mu.Unlock()
	var pgOK, stackOK bool
	for _, r := range mainRelays {
		pgOK = pgOK || (r.Addr == pgAddr.Addr && r.Container == SharedPGName && slices.Equal(r.Ports, []int{5432}))
		stackOK = stackOK || (r.Addr == stackAddr.Addr && r.Container != "" && slices.Equal(r.Ports, []int{80}))
	}
	if !pgOK || !stackOK {
		t.Fatalf("main server relays %+v (postgres %s, stack %s)", mainRelays, pgAddr.Addr, stackAddr.Addr)
	}

	// A relay with no ports named still carries what its container
	// listens on (nginx: 80). Port 80 needs root (or a low
	// ip_unprivileged_port_start); CI runners without it skip this part.
	relays := mesh.NewRelays(e.docker, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer relays.Close()
	var last error
	if ln, err := net.Listen("tcp4", "127.0.0.77:80"); err != nil {
		t.Logf("skipping the listening-port relay check: %v", err)
	} else {
		ln.Close()
		relays.Set([]mesh.Relay{{Addr: "127.0.0.77", Container: e.Live(app.ID), Label: app.ID}})
		last = errors.New("not tried")
	}
	for i := 0; last != nil && i < 60; i++ {
		res, err := http.Get("http://127.0.0.77:80/")
		if err == nil {
			res.Body.Close()
			last = nil
			break
		}
		last = err
		time.Sleep(250 * time.Millisecond)
	}
	if last != nil {
		t.Fatalf("relay never carried the listening port: %v (%s)", last, fmt.Sprint(relays.Statuses()))
	}

	// Through the relay, the shared server takes the database's login.
	relays.Set([]mesh.Relay{{Addr: "127.0.0.78", Ports: []int{5432}, Container: SharedPGName, Label: SharedPGMeshID}})
	d := db.Spec.Database
	url := fmt.Sprintf("postgres://%s:%s@127.0.0.78:5432/%s", d.User, d.Password, d.Database)
	out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "host", sharedPGImage(),
		"psql", url, "-qAt", "-c", "SELECT current_database()").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != d.Database {
		t.Fatalf("psql through the relay: %s %v", out, err)
	}
}
