package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/alert"
	"passify/internal/backup"
	"passify/internal/dns"
	"passify/internal/engine"
	"passify/internal/fleet"
	"passify/internal/github"
	"passify/internal/mesh"
	"passify/internal/metrics"
	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/store"
	"passify/internal/traffic"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// fakeDockerd is a Docker API with nothing running: lists are empty,
// lookups are "no such …", and every call is recorded.
type fakeDockerd struct {
	mu    sync.Mutex
	calls []string
	// answers overrides by "METHOD path-suffix".
	answers map[string]string
	// creates are the bodies of POST /containers/create, in order.
	creates []containerCreate
	// slow is how long a call takes, by path; nil: no time.
	slow func(path string) time.Duration
}

// containerCreate is what Passify asked Docker to create.
type containerCreate struct {
	Name   string
	Image  string   `json:"Image"`
	Env    []string `json:"Env"`
	Labels map[string]string
}

// lastCreate is the last container Passify created whose name starts
// with prefix.
func (f *fakeDockerd) lastCreate(prefix string) (containerCreate, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.creates) - 1; i >= 0; i-- {
		if strings.HasPrefix(f.creates[i].Name, prefix) {
			return f.creates[i], true
		}
	}
	return containerCreate{}, false
}

func (f *fakeDockerd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if i := strings.Index(path[1:], "/"); strings.HasPrefix(path, "/v1.") && i > 0 {
		path = path[i+1:]
	}
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+path)
	if r.Method == "POST" && path == "/containers/create" {
		var c containerCreate
		_ = json.NewDecoder(r.Body).Decode(&c)
		c.Name = r.URL.Query().Get("name")
		f.creates = append(f.creates, c)
	}
	ans, ok := f.answers[r.Method+" "+path]
	slow := f.slow
	f.mu.Unlock()
	if slow != nil {
		time.Sleep(slow(path))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Api-Version", "1.47")
	switch {
	case ok:
		_, _ = io.WriteString(w, ans)
	case path == "/_ping":
		_, _ = io.WriteString(w, "OK")
	case r.Method == "POST" && path == "/images/create":
		_, _ = io.WriteString(w, `{"status":"Pulled"}`+"\n")
	case r.Method == "GET" && path != "/images/json" && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		_, _ = io.WriteString(w, `{"Id":"sha256:1111","RepoTags":["img"],"Config":{"ExposedPorts":{"80/tcp":{}}}}`)
	case r.Method == "POST" && path == "/containers/create":
		_, _ = io.WriteString(w, `{"Id":"ctr1","Warnings":[]}`)
	case r.Method == "POST" && strings.HasPrefix(path, "/containers/") && (strings.HasSuffix(path, "/start") || strings.HasSuffix(path, "/stop") || strings.HasSuffix(path, "/restart") || strings.HasSuffix(path, "/kill")):
		w.WriteHeader(204)
	case r.Method == "DELETE" && strings.HasPrefix(path, "/containers/"):
		w.WriteHeader(204)
	case r.Method == "GET" && path != "/containers/json" && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		_, _ = io.WriteString(w, `{"Id":"ctr1","Name":"/ctr1","State":{"Status":"running","Running":true,"Pid":1,"Health":{"Status":"healthy"}},"Config":{"Labels":{}},"NetworkSettings":{"Networks":{"passify":{"IPAddress":"172.18.0.5"}}},"HostConfig":{}}`)
	case r.Method == "POST" && (strings.HasPrefix(path, "/networks/") || path == "/networks/create"):
		_, _ = io.WriteString(w, `{"Id":"net1"}`)
	case r.Method == "GET" && (path == "/containers/json" || path == "/networks" || path == "/images/json"):
		_, _ = io.WriteString(w, "[]")
	case r.Method == "GET" && path == "/volumes":
		_, _ = io.WriteString(w, `{"Volumes":[]}`)
	case r.Method == "GET" && path == "/info":
		_, _ = io.WriteString(w, `{"ServerVersion":"29.0.0","NCPU":4,"MemTotal":8589934592,"OperatingSystem":"Ubuntu"}`)
	case r.Method == "GET" && path == "/system/df":
		_, _ = io.WriteString(w, `{"Images":[],"Containers":[],"Volumes":[],"BuildCache":[]}`)
	default:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"no such object"}`)
	}
}

// fakeGitHub is GitHub's API for one App (id 42, installed for acme as
// installation 7) and the repository acme/web: pull requests, their
// files, deployments and comments. Calls are recorded.
type fakeGitHub struct {
	mu       sync.Mutex
	calls    []string
	pulls    map[int]map[string]any
	files    map[int][]string
	comments map[int64]string
	statuses []string // deployment states, in order
	srv      *httptest.Server
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	enc := json.NewEncoder(w)
	p := r.URL.Path
	switch {
	case p == "/app/installations":
		_ = enc.Encode([]map[string]any{{"id": 7, "account": map[string]any{"login": "acme", "type": "Organization"},
			"permissions": map[string]string{"pull_requests": "write", "deployments": "write", "contents": "read"}}})
	case p == "/app/installations/7/access_tokens":
		_ = enc.Encode(map[string]any{"token": "ghs_acme", "expires_at": time.Now().Add(time.Hour)})
	case p == "/app":
		_ = enc.Encode(map[string]any{"permissions": map[string]string{"pull_requests": "write", "deployments": "write"},
			"events": []string{"push", "pull_request"}})
	case p == "/app/hook/config":
		_ = enc.Encode(map[string]any{"url": "https://panel.acme.dev/api/v1/hooks/github", "content_type": "json"})
	case p == "/app/hook/deliveries":
		_, _ = io.WriteString(w, "[]")
	case p == "/installation/repositories":
		_ = enc.Encode(map[string]any{"repositories": []map[string]any{{"full_name": "acme/web", "default_branch": "main"}}})
	case strings.HasPrefix(p, "/repos/acme/web/pulls/") && strings.HasSuffix(p, "/files"):
		var n int
		_, _ = fmt.Sscanf(strings.TrimPrefix(p, "/repos/acme/web/pulls/"), "%d", &n)
		var out []map[string]any
		for _, f := range g.files[n] {
			out = append(out, map[string]any{"filename": f})
		}
		if out == nil {
			out = []map[string]any{}
		}
		_ = enc.Encode(out)
	case strings.HasPrefix(p, "/repos/acme/web/pulls/"):
		var n int
		_, _ = fmt.Sscanf(strings.TrimPrefix(p, "/repos/acme/web/pulls/"), "%d", &n)
		pr, ok := g.pulls[n]
		if !ok {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_ = enc.Encode(pr)
	case r.Method == "POST" && p == "/repos/acme/web/deployments":
		_ = enc.Encode(map[string]any{"id": 99})
	case r.Method == "POST" && strings.HasPrefix(p, "/repos/acme/web/deployments/"):
		g.statuses = append(g.statuses, fmt.Sprint(body["state"]))
		_, _ = io.WriteString(w, "{}")
	case r.Method == "POST" && strings.HasPrefix(p, "/repos/acme/web/issues/"):
		id := int64(500 + len(g.comments))
		g.comments[id] = fmt.Sprint(body["body"])
		_ = enc.Encode(map[string]any{"id": id})
	case r.Method == "PATCH" && strings.HasPrefix(p, "/repos/acme/web/issues/comments/"):
		var id int64
		_, _ = fmt.Sscanf(strings.TrimPrefix(p, "/repos/acme/web/issues/comments/"), "%d", &id)
		g.comments[id] = fmt.Sprint(body["body"])
		_ = enc.Encode(map[string]any{"id": id})
	default:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

// pr makes an open pull request #n from branch into acme/web.
func (g *fakeGitHub) pr(n int, branch string, files ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	repo := map[string]any{"full_name": "acme/web"}
	g.pulls[n] = map[string]any{"number": n, "state": "open", "title": "Change " + branch, "html_url": "https://github.com/acme/web/pull/" + fmt.Sprint(n),
		"user": map[string]any{"login": "dev"}, "head": map[string]any{"ref": branch, "sha": "abcdef0123456789", "repo": repo},
		"base": map[string]any{"ref": "main", "repo": repo}}
	g.files[n] = files
}

// connectGitHub stores a GitHub App whose API is the fake, as connecting
// it in Settings would.
func (f *full) connectGitHub() *fakeGitHub {
	f.t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		f.t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	g := &fakeGitHub{pulls: map[int]map[string]any{}, files: map[int][]string{}, comments: map[int64]string{}}
	g.srv = httptest.NewServer(g)
	f.t.Cleanup(g.srv.Close)
	f.gh.SetAPIBase(g.srv.URL)
	raw, _ := json.Marshal(github.App{ID: 42, Slug: "passify-acme", Name: "Passify", Owner: "acme", PEM: pemKey,
		WebhookSecret: "whsec", Webhooks: true})
	if err := f.st.SetSetting(context.Background(), "github.app", raw); err != nil {
		f.t.Fatal(err)
	}
	return g
}

// full is a whole API (store, engine, runner, backups, alerts, metrics,
// traffic, fleet) over a Docker that has nothing in it.
type full struct {
	t      *testing.T
	s      *Server
	st     *store.Store
	eng    *engine.Engine
	runner *ops.Runner
	docker *fakeDockerd
	link   *fakeLink
	gh     *github.Client
	h      http.Handler
}

// fakeLink stands in for the main server's WireGuard interface.
type fakeLink struct {
	mu      sync.Mutex
	applied []mesh.Node
	removed bool
}

func (l *fakeLink) Mode() string                 { return "fake" }
func (l *fakeLink) Handshakes() map[string]int64 { return map[string]int64{} }
func (l *fakeLink) Apply(n mesh.Node) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.applied = append(l.applied, n)
	return nil
}
func (l *fakeLink) Close()  {}
func (l *fakeLink) Remove() { l.mu.Lock(); l.removed = true; l.mu.Unlock() }

// Operations finish in milliseconds against the fake Docker; set before
// any server starts, so no goroutine reads it while it changes.
func init() { opPoll = 20 * time.Millisecond }

func fullServer(t *testing.T) *full {
	t.Helper()
	link := &fakeLink{}
	oldUp := fleet.Up
	fleet.Up = func(wgtypes.Key, *slog.Logger) (fleet.Link, error) { return link, nil }
	t.Cleanup(func() { fleet.Up = oldUp })
	dir := t.TempDir()
	d := &fakeDockerd{answers: map[string]string{}}
	sock := filepath.Join(dir, "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	dsrv := &http.Server{Handler: d}
	go func() { _ = dsrv.Serve(ln) }()
	t.Cleanup(func() { _ = dsrv.Close() })
	t.Setenv("DOCKER_HOST", "unix://"+sock)
	t.Setenv("DOCKER_API_VERSION", "1.47")

	// Caddy's admin API: takes every configuration.
	adminDir := filepath.Join(dir, "caddy-admin")
	caddySock := proxy.AdminSocketPath(adminDir)
	_ = os.MkdirAll(filepath.Dir(caddySock), 0o700)
	cln, err := net.Listen("unix", caddySock)
	if err != nil {
		t.Fatal(err)
	}
	csrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	})}
	go func() { _ = csrv.Serve(cln) }()
	t.Cleanup(func() { _ = csrv.Close() })

	st := testStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dnsm := dns.New(st, log)
	gh := github.New(st)
	gh.SetAPIBase("http://127.0.0.1:1") // nothing leaves the test
	eng, err := engine.New(engine.Config{DataDir: dir, Listen: "127.0.0.1:7171", ProxyListen: "172.17.0.1:7171", DNS: dnsm, GitHubTokens: gh.TokenFor, AdminDir: adminDir, Drain: time.Millisecond},
		st, proxy.New(proxy.Config{AdminSocket: caddySock}), log)
	if err != nil {
		t.Fatal(err)
	}
	fl := fleet.New(st, eng.Docker(), dir, log)
	t.Cleanup(fl.Close)
	eng.SetFleet(fl)
	hub := ops.NewHub()
	runner := ops.NewRunner(st, hub, log)
	t.Cleanup(runner.Wait)
	backups, err := backup.New(st, eng, dir, log)
	if err != nil {
		t.Fatal(err)
	}
	tc, err := traffic.New(st.DB(), func() traffic.Resolver { return nil }, log)
	if err != nil {
		t.Fatal(err)
	}
	mc := metrics.New()
	mc.Store, mc.Log = st, log
	s := New(st, eng, runner, hub, gh, log, "tok_full", "hook-secret").With(Options{
		DNS: dnsm, Version: "1.4.0", Backups: backups, Alerts: alert.New(st, log),
		Metrics: mc, Traffic: tc, Fleet: fl,
	})
	return &full{t: t, s: s, st: st, eng: eng, runner: runner, docker: d, link: link, gh: gh, h: s.Handler()}
}

// do calls the API with the admin token and decodes the answer into out
// (when given); it returns the status and the raw body.
func (f *full) do(method, path string, body any, out any) (int, string) {
	f.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Authorization", "Bearer tok_full")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	raw := rec.Body.String()
	if out != nil && rec.Code < 300 {
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			f.t.Fatalf("%s %s: %d %s: %v", method, path, rec.Code, raw, err)
		}
	}
	return rec.Code, raw
}

// raw calls with any token (or none) and headers.
func (f *full) raw(method, path, token string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// want calls and fails unless the status is code.
func (f *full) want(code int, method, path string, body any, out any) string {
	f.t.Helper()
	got, raw := f.do(method, path, body, out)
	if got != code {
		f.t.Fatalf("%s %s: %d, want %d: %s", method, path, got, code, raw)
	}
	return raw
}

// start wants 202 with an operation and follows it to its end.
func (f *full) start(method, path string, body any) store.Operation {
	f.t.Helper()
	var op store.Operation
	f.want(202, method, path, body, &op)
	return f.waitOp(op.ID)
}

// waitOp follows an operation to its end.
func (f *full) waitOp(id string) store.Operation {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		op, err := f.st.Op(context.Background(), id)
		if err == nil && op.State != "queued" && op.State != "running" {
			return op
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("operation %s didn't finish", id)
	return store.Operation{}
}

// TestProbeRoutes reads every list and detail route once.
func TestProbeRoutes(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var web struct {
		Service struct{ ID string } `json:"service"`
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web",
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "domains": []map[string]any{{"host": "web.acme.dev", "port": 80}}}}, &web)
	id := web.Service.ID
	for _, p := range []string{
		"/api/v1/projects", "/api/v1/projects/acme", "/api/v1/projects/acme/activity", "/api/v1/projects/acme/previews",
		"/api/v1/projects/acme/traffic", "/api/v1/projects/acme/environments/production/stack", "/api/v1/projects/acme/environments/production/stack/export",
		"/api/v1/services", "/api/v1/services/" + id, "/api/v1/services/" + id + "/revisions", "/api/v1/services/" + id + "/deployments",
		"/api/v1/services/" + id + "/env", "/api/v1/services/" + id + "/references", "/api/v1/services/" + id + "/stats",
		"/api/v1/services/" + id + "/traffic", "/api/v1/services/" + id + "/volumes", "/api/v1/services/" + id + "/containers",
		"/api/v1/services/" + id + "/jobs", "/api/v1/services/" + id + "/logs/history", "/api/v1/services/" + id + "/compose",
		"/api/v1/services/" + id + "/databases",
		"/api/v1/operations", "/api/v1/routes", "/api/v1/certificates", "/api/v1/servers", "/api/v1/system", "/api/v1/system/ports",
		"/api/v1/system/shared-postgres", "/api/v1/system/shared-storage", "/api/v1/system/auto-update", "/api/v1/system/platform-domain", "/api/v1/system/alerts",
		"/api/v1/system/traffic", "/api/v1/backups", "/api/v1/backups/key", "/api/v1/backups/drills", "/api/v1/logs", "/api/v1/storage",
		"/api/v1/templates", "/api/v1/dns", "/api/v1/dns/tunnel", "/api/v1/github",
	} {
		// Every read answers; the few that don't apply to an image app
		// say so with a 4xx, never a 5xx.
		if code, raw := f.do("GET", p, nil, nil); code >= 500 || (code >= 300 && !strings.HasSuffix(p, "/logs/history") && !strings.HasSuffix(p, "/compose") && !strings.HasSuffix(p, "/databases")) {
			t.Errorf("GET %s: %d %.200s", p, code, raw)
		}
	}
}
