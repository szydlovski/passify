// Package e2e runs a whole Passify (store, engine, proxy, API) against a
// real Docker and drives it over HTTP the way the panel, CLI and MCP do.
// It runs only with PASSIFY_E2E_DOCKER=1 (make e2e, CI and the release
// gate), and refuses to touch a Docker that already runs a Passify proxy.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/alert"
	"passify/internal/api"
	"passify/internal/backup"
	"passify/internal/dns"
	"passify/internal/engine"
	"passify/internal/github"
	"passify/internal/mcp"
	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/secret"
	"passify/internal/store"
)

const (
	token     = "tok_e2e_0123456789"
	httpPort  = 18580
	httpsPort = 18543
)

type daemon struct {
	t   *testing.T
	url string
	dir string
	eng *engine.Engine
	srv *api.Server
}

func (d *daemon) call(method, path string, body any, out any) int {
	d.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, d.url+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			d.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
		}
	}
	if res.StatusCode >= 400 {
		d.t.Logf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	return res.StatusCode
}

// wait follows an operation to its end and fails the test unless it
// ends as want.
func (d *daemon) wait(op store.Operation, want string) store.Operation {
	d.t.Helper()
	if op.ID == "" {
		d.t.Fatal("no operation was started")
	}
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) {
		var cur store.Operation
		d.call("GET", "/api/v1/operations/"+op.ID, nil, &cur)
		if cur.State == "succeeded" || cur.State == "failed" {
			if cur.State != want {
				var logs any
				d.call("GET", "/api/v1/operations/"+op.ID+"/logs", nil, &logs)
				d.t.Fatalf("%s %s ended %s (%s), want %s; logs: %v", cur.Kind, cur.Target, cur.State, cur.Error, want, logs)
			}
			return cur
		}
		time.Sleep(500 * time.Millisecond)
	}
	d.t.Fatalf("operation %s did not finish", op.ID)
	return op
}

// proxyGet asks the proxy for host and returns the status and body.
func proxyGet(t *testing.T, host string) (int, string) {
	t.Helper()
	return proxyGetPath(t, host, "/")
}

// proxyGetPath asks the proxy for path on host.
func proxyGetPath(t *testing.T, host, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", httpPort, path), nil)
	req.Host = host
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// eventually retries proxyGet until it answers want (Caddy loads routes
// asynchronously from the deploy's point of view).
func eventually(t *testing.T, host string, want int, contains string) {
	t.Helper()
	var code int
	var body string
	for range 40 {
		if code, body = proxyGet(t, host); code == want && strings.Contains(body, contains) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s through the proxy: %d %q, want %d containing %q", host, code, body, want, contains)
}

func sleepQuarter() { time.Sleep(250 * time.Millisecond) }

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// pull makes sure ref is present, through Google's Docker Hub mirror
// where Docker Hub rate-limits.
func pull(t *testing.T, ref string) {
	t.Helper()
	if exec.Command("docker", "image", "inspect", ref).Run() == nil || exec.Command("docker", "pull", "-q", ref).Run() == nil {
		return
	}
	docker(t, "pull", "-q", "mirror.gcr.io/library/"+ref)
	docker(t, "tag", "mirror.gcr.io/library/"+ref, ref)
}

func start(t *testing.T) *daemon {
	t.Helper()
	if os.Getenv("PASSIFY_E2E_DOCKER") == "" {
		t.Skip("set PASSIFY_E2E_DOCKER=1 to run against Docker")
	}
	if exec.Command("docker", "container", "inspect", engine.CaddyName).Run() == nil ||
		exec.Command("docker", "volume", "inspect", "passify_caddy_data").Run() == nil {
		t.Skip("this Docker already runs a Passify proxy; not touching it")
	}
	for _, img := range []string{"caddy:2", "nginx:alpine", "redis:7-alpine"} {
		pull(t, img)
	}
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}
	adminDir := filepath.Join(dir, "caddy-admin")
	caddy := proxy.New(proxy.Config{AdminSocket: proxy.AdminSocketPath(adminDir), HTTPPort: httpPort, HTTPSPort: httpsPort})
	dnsm := dns.New(st, log)
	eng, err := engine.New(engine.Config{DNS: dnsm, DataDir: dir, CaddyImage: "caddy:2", HTTPPort: httpPort, HTTPSPort: httpsPort,
		AdminDir: adminDir, Listen: "127.0.0.1:0", ProbeDirect: true}, st, caddy, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		// Whatever the test left: its services' containers and volumes, the
		// proxy, the networks. Every container of this harness is "e2e-…".
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+engine.LabelProject, "--filter", "name=^e2e-").Output()
		for _, id := range strings.Fields(string(ids)) {
			vols, _ := exec.Command("docker", "inspect", "-f", "{{range .Mounts}}{{if eq .Type \"volume\"}}{{.Name}} {{end}}{{end}}", id).Output()
			_ = exec.Command("docker", "rm", "-f", id).Run()
			for _, v := range strings.Fields(string(vols)) {
				_ = exec.Command("docker", "volume", "rm", "-f", v).Run()
			}
		}
		_ = exec.Command("docker", "rm", "-f", engine.CaddyName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", "passify_caddy_data", "passify_caddy_config").Run()
		nets, _ := exec.Command("docker", "network", "ls", "-q", "--filter", "name=pfy-").Output()
		for _, n := range strings.Fields(string(nets)) {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
		st.Close()
	})
	bctx, bcancel := context.WithTimeout(ctx, 3*time.Minute)
	defer bcancel()
	if err := eng.Boot(bctx); err != nil {
		t.Fatalf("boot: %v", err)
	}
	hub := ops.NewHub()
	runner := ops.NewRunner(st, hub, log)
	backups, err := backup.New(st, eng, dir, log)
	if err != nil {
		t.Fatal(err)
	}
	gh := github.New(st)
	nowhere := httptest.NewServer(http.NotFoundHandler()) // GitHub, without the internet
	t.Cleanup(nowhere.Close)
	gh.SetAPIBase(nowhere.URL)
	srv := api.New(st, eng, runner, hub, gh, log, token, "").With(api.Options{Version: "e2e", DNS: dnsm, Backups: backups, Alerts: alert.New(st, log), MCP: mcp.HTTPHandler})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &daemon{t: t, url: ts.URL, dir: dir, eng: eng, srv: srv}
}

type created struct {
	Service   api.ServiceView `json:"service"`
	Operation store.Operation `json:"operation"`
}

func onEdge(t *testing.T, serviceID string) bool {
	t.Helper()
	id := docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+serviceID)
	if id == "" {
		t.Fatalf("no running container for %s", serviceID)
	}
	return docker(t, "inspect", "-f", "{{if index .NetworkSettings.Networks \""+engine.EdgeNetwork+"\"}}yes{{end}}", strings.Fields(id)[0]) == "yes"
}

// TestE2EDeployLifecycle deploys a database and a web app through the API,
// reaches the app through the proxy, and walks it through a domain
// change, stop, start, rollback and delete.
func TestE2EDeployLifecycle(t *testing.T) {
	d := start(t)
	if code := d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil); code != 201 {
		t.Fatalf("create project: %d", code)
	}

	var db created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "cache", "deploy": true,
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "redis", "version": "7-alpine"}}}, &db)
	d.wait(db.Operation, "succeeded")

	var web created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine",
			"domains": []map[string]any{{"host": "web.e2e.localhost", "port": 80, "https": false}},
			"env":     map[string]string{"CACHE_URL": "${{cache.url}}", "MODE": "e2e"}}}, &web)
	d.wait(web.Operation, "succeeded")
	eventually(t, "web.e2e.localhost", 200, "nginx")

	// Isolation: nothing joins the shared edge network; the proxy reaches
	// the web app on its environment's network.
	if onEdge(t, db.Service.ID) {
		t.Error("the database joined the shared edge network")
	}
	if onEdge(t, web.Service.ID) {
		t.Error("the routed app joined the shared edge network")
	}

	// References resolve to the database in the same environment.
	var env struct {
		Env map[string]string `json:"env"`
	}
	d.call("GET", "/api/v1/services/"+web.Service.ID+"/env", nil, &env)
	if !strings.HasPrefix(env.Env["CACHE_URL"], "redis://") || env.Env["MODE"] != "e2e" {
		t.Errorf("resolved env: %v", env.Env)
	}

	// A domain-only change applies without a new container.
	var svc struct {
		api.ServiceView
	}
	d.call("GET", "/api/v1/services/"+web.Service.ID, nil, &svc)
	sp := svc.Spec
	sp.Domains = append(sp.Domains, sp.Domains[0])
	sp.Domains[1].Host = "www.e2e.localhost"
	var put struct {
		Plan struct {
			Effect string `json:"effect"`
		} `json:"plan"`
		Operation store.Operation `json:"operation"`
	}
	d.call("PUT", "/api/v1/services/"+web.Service.ID+"/spec?deploy=1", map[string]any{"revision": svc.Revision, "spec": sp}, &put)
	if put.Plan.Effect != "routes" {
		t.Errorf("adding a domain planned %q, want routes", put.Plan.Effect)
	}
	d.wait(put.Operation, "succeeded")
	eventually(t, "www.e2e.localhost", 200, "nginx")

	// Stop answers 503 from the proxy; start brings it back.
	var op store.Operation
	d.call("POST", "/api/v1/services/"+web.Service.ID+"/stop", nil, &op)
	d.wait(op, "succeeded")
	eventually(t, "web.e2e.localhost", 503, "stopped")
	d.call("POST", "/api/v1/services/"+web.Service.ID+"/start", nil, &op)
	d.wait(op, "succeeded")
	eventually(t, "web.e2e.localhost", 200, "nginx")

	// Rollback to the first revision drops the second domain again.
	d.call("POST", "/api/v1/services/"+web.Service.ID+"/rollback", map[string]any{"revision": 1}, &op)
	d.wait(op, "succeeded")
	eventually(t, "www.e2e.localhost", 404, "")
	eventually(t, "web.e2e.localhost", 200, "nginx")

	// A deploy whose container never becomes healthy fails and keeps the
	// running version.
	d.call("GET", "/api/v1/services/"+web.Service.ID, nil, &svc)
	bad := svc.Spec
	bad.Health = nil
	bad.Command = []string{"sh", "-c", "exit 3"}
	d.call("PUT", "/api/v1/services/"+web.Service.ID+"/spec?deploy=1", map[string]any{"revision": svc.Revision, "spec": bad}, &put)
	d.wait(put.Operation, "failed")
	eventually(t, "web.e2e.localhost", 200, "nginx")

	// Logs come back for a running service.
	req, _ := http.NewRequest("GET", d.url+"/api/v1/services/"+web.Service.ID+"/logs?tail=20", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 200 {
		t.Errorf("logs: %v %v", res, err)
	} else {
		res.Body.Close()
	}

	// Taking the last domain away leaves no request hanging. (Caddy may cut a
	// connection that arrives in the instant it reloads; that isn't checked.)
	d.call("GET", "/api/v1/services/"+web.Service.ID, nil, &svc)
	bare := svc.Spec
	bare.Domains, bare.Command = nil, nil
	stop, hung := make(chan struct{}), make(chan error, 4)
	for range cap(hung) {
		go func() {
			c := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			for {
				select {
				case <-stop:
					hung <- nil
					return
				default:
				}
				req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", httpPort), nil)
				req.Host = "web.e2e.localhost"
				res, err := c.Do(req)
				if os.IsTimeout(err) {
					hung <- err
					return
				}
				if err == nil {
					res.Body.Close()
				}
			}
		}()
	}
	d.call("PUT", "/api/v1/services/"+web.Service.ID+"/spec?deploy=1", map[string]any{"revision": svc.Revision, "spec": bare}, &put)
	d.wait(put.Operation, "succeeded")
	eventually(t, "web.e2e.localhost", 404, "")
	close(stop)
	for range cap(hung) {
		if err := <-hung; err != nil {
			t.Errorf("a request while the last domain was removed: %v", err)
		}
	}

	// Deleting removes the containers and the routes.
	for _, id := range []string{web.Service.ID, db.Service.ID} {
		d.call("DELETE", "/api/v1/services/"+id+"?purge=1", nil, &op)
		d.wait(op, "succeeded")
		if out := docker(t, "ps", "-aq", "--filter", "label="+engine.LabelService+"="+id); out != "" {
			t.Errorf("containers of %s left after delete: %s", id, out)
		}
	}
	eventually(t, "web.e2e.localhost", 404, "")
	if code := d.call("DELETE", "/api/v1/projects/e2e", nil, nil); code != 204 {
		t.Errorf("delete project: %d", code)
	}
}
