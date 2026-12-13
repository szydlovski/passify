package engine

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

// TestE2ECaddyAdminIsPrivate: Caddy's admin API can rewrite every route,
// so an app on the edge network must not reach it; the daemon reaches it
// over the socket in its data directory.
func TestE2ECaddyAdminIsPrivate(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if _, err := e.docker.ContainerInspect(ctx, CaddyName, client.ContainerInspectOptions{}); err == nil {
		t.Skip("a passify-caddy container already runs on this Docker; not touching it")
	}
	if _, err := e.docker.VolumeInspect(ctx, "passify_caddy_data", client.VolumeInspectOptions{}); err == nil {
		t.Skip("passify_caddy_data exists on this Docker; not touching it")
	}
	image(t, "caddy:2")
	image(t, "curlimages/curl:latest")
	adminDir := filepath.Join(t.TempDir(), "caddy-admin")
	e.cfg.CaddyImage, e.cfg.HTTPPort, e.cfg.HTTPSPort = "caddy:2", 18480, 18443
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = e.docker.ContainerRemove(bg, CaddyName, client.ContainerRemoveOptions{Force: true})
		for _, v := range []string{"passify_caddy_data", "passify_caddy_config"} {
			_, _ = e.docker.VolumeRemove(bg, v, client.VolumeRemoveOptions{Force: true})
		}
	})
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		t.Fatal(err)
	}
	// First as an older Passify ran it: admin on TCP, saved by --resume.
	e.cfg.AdminDir, e.cfg.AdminPort = "", 12019
	e.caddy = proxy.New(proxy.Config{AdminURL: "http://127.0.0.1:12019", HTTPPort: 18480, HTTPSPort: 18443})
	if err := e.ensureCaddy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.caddy.Load(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// Then upgraded: the container is recreated with the socket.
	e.cfg.AdminDir = adminDir
	e.caddy = proxy.New(proxy.Config{AdminSocket: proxy.AdminSocketPath(adminDir), HTTPPort: 18480, HTTPSPort: 18443})
	if err := e.ensureCaddy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.caddy.Load(ctx, []proxy.Route{{Host: "example.test", Upstream: "127.0.0.1:1"}}); err != nil {
		t.Fatalf("the daemon can't load routes over the socket: %v", err)
	}
	// A neighbour app, on the same network as the proxy, tries both ways
	// Caddy's old TCP admin accepted.
	for _, host := range []string{"passify-caddy:2019", "localhost:2019"} {
		out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", EdgeNetwork, "curlimages/curl:latest",
			"-s", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}", "-H", "Host: "+host, "http://"+CaddyName+":2019/config/").CombinedOutput()
		if err == nil || strings.TrimSpace(string(out)) == "200" {
			t.Fatalf("an app on the edge network reached Caddy's admin API (Host %s): %s", host, out)
		}
	}
	// The socket survives a restart of the container (Caddy --resume).
	if _, err := e.docker.ContainerRestart(ctx, CaddyName, client.ContainerRestartOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.waitCaddy(ctx); err != nil {
		t.Fatalf("admin socket after restart: %v", err)
	}
}

// TestE2EEdgeNetworkSync: syncEdge takes containers an older Passify put
// on the shared edge network off it, on a live Docker.
func TestE2EEdgeNetworkSync(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	image(t, "busybox:latest")
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		t.Fatal(err)
	}
	envID := "e2eedge" + suffix()
	envNet := envNetwork(envID)
	if err := e.ensureNetwork(ctx, envNet); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", envNet).Run() })
	run := func(id string, edge bool, extra ...string) string {
		args := append([]string{"run", "-d", "--label", LabelService + "=" + id, "--label", LabelManaged + "=true"}, extra...)
		if edge {
			args = append(args, "--network", EdgeNetwork)
		}
		out, err := exec.CommandContext(ctx, "docker", append(args, "busybox:latest", "sleep", "300")...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker run: %v %s", err, out)
		}
		cid := strings.TrimSpace(string(out))
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", cid).Run() })
		return cid
	}
	dbID, webID := "e2eedgedb"+suffix(), "e2eedgeweb"+suffix()
	dbC, webC := run(dbID, true), run(webID, true)
	// A compose target an older Passify deployed: its proxy alias was on
	// the edge network, not on its environment's.
	stackID := "e2eedgestack" + suffix()
	frontC := run(stackID, true, "--label", composeServiceLabel+"=front")
	if out, err := exec.CommandContext(ctx, "docker", "network", "connect", "--alias", "stack", envNet, frontC).CombinedOutput(); err != nil {
		t.Fatalf("connect: %v %s", err, out)
	}
	e.syncEdge(ctx, []store.Service{
		{ID: dbID, EnvID: envID, Kind: spec.KindDatabase, Spec: &spec.Service{Kind: spec.KindDatabase}},
		{ID: webID, EnvID: envID, Kind: spec.KindApp, Spec: &spec.Service{Kind: spec.KindApp, Domains: []spec.Domain{{Host: "x.test", Port: 80}}}},
		{ID: stackID, EnvID: envID, Kind: spec.KindCompose, Spec: &spec.Service{Kind: spec.KindCompose, Domains: []spec.Domain{{Host: "s.test", Port: 80, Target: "front"}}}},
	})
	in, err := e.docker.ContainerInspect(ctx, frontC, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ep := in.Container.NetworkSettings.Networks[envNet]; ep == nil ||
		!slices.Contains(ep.Aliases, composeAlias(stackID, "front")) || !slices.Contains(ep.Aliases, "stack") {
		t.Errorf("the compose target's environment network endpoint: %+v (want its old aliases and the proxy's)", ep)
	}
	if in.Container.NetworkSettings.Networks[EdgeNetwork] != nil {
		t.Error("the compose target is still on the shared edge network")
	}
	onEdge := func(cid string) bool {
		in, err := e.docker.ContainerInspect(ctx, cid, client.ContainerInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return in.Container.NetworkSettings.Networks[EdgeNetwork] != nil
	}
	if onEdge(dbC) {
		t.Error("the database is still on the edge network")
	}
	if onEdge(webC) {
		t.Error("the routed app is still on the shared edge network (the proxy reaches it on its environment network)")
	}
}
