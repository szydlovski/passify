package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI is a scripted Passify API: each "METHOD /path" answers with a
// handler, and every request is recorded.
type fakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	seen   []string          // "METHOD /path?query"
	bodies map[string]string // "METHOD /path" → last body
	srv    *httptest.Server
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, routes: map[string]http.HandlerFunc{}, bodies: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok_fake" {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":"bad token"}}`)
			return
		}
		key := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, key+"?"+r.URL.RawQuery)
		f.bodies[key] = string(b)
		h := f.routes[key]
		f.mu.Unlock()
		if h == nil {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"no route `+key+`"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	t.Setenv("PASSIFY_CONFIG", filepath.Join(t.TempDir(), "cli.json"))
	t.Setenv("PASSIFY_SERVER", f.srv.URL)
	t.Setenv("PASSIFY_TOKEN", "tok_fake")
	return f
}

func (f *fakeAPI) on(route, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

func (f *fakeAPI) handle(route string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = h
}

func (f *fakeAPI) saw(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.seen {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func (f *fakeAPI) body(route string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var m map[string]any
	_ = json.Unmarshal([]byte(f.bodies[route]), &m)
	return m
}

// op makes /operations/<id> run once, then end as state, with lines in
// its log.
func (f *fakeAPI) op(id, kind, target, state, errMsg string, lines ...string) string {
	polls := 0
	f.handle("GET /operations/"+id, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		polls++
		st := "running"
		if polls > 1 {
			st = state
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "kind": kind, "target": target, "state": st, "error": errMsg})
	})
	f.handle("GET /operations/"+id+"/logs", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		if r.URL.Query().Get("after") == "0" {
			for i, l := range lines {
				out = append(out, map[string]any{"seq": i + 1, "line": l})
			}
		}
		if out == nil {
			out = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	b, _ := json.Marshal(map[string]any{"id": id, "kind": kind, "target": target, "state": "queued"})
	return string(b)
}

// cli runs the command and returns stdout, stderr and the error.
func cli(args ...string) (string, string, error) {
	var out, errOut bytes.Buffer
	a := newApp(nil)
	a.out, a.err = &out, &errOut
	err := a.main(context.Background(), args)
	return out.String(), errOut.String(), err
}

func mustCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, err := cli(args...)
	if err != nil {
		t.Fatalf("passify %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr)
	}
	return out
}

func contains(t *testing.T, what, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, out)
		}
	}
}

func TestStatusAndVersion(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /services", `[]`)
	if out := mustCLI(t, "status"); out != "No services.\n" {
		t.Errorf("empty status %q", out)
	}
	f.on("GET /system/release", `{"current":"1.4.0","latest":"1.5.0","available":true}`)
	f.on("GET /services", `[
	 {"project":"acme","environment":"production","name":"web","kind":"app","revision":3,"deployedRevision":2,"desired":"running","pendingChanges":true,
	  "status":{"state":"running","health":"unhealthy"},"spec":{"git":{"Repo":"acme/web","Branch":"main"},"server":"node2"},"urls":["https://web.acme.dev"]},
	 {"project":"acme","environment":"production","name":"db","kind":"database","revision":1,"deployedRevision":1,"desired":"running",
	  "status":{"state":"exited"},"spec":{"database":{"Engine":"postgres","Version":"17","Shared":true}}},
	 {"project":"acme","environment":"production","name":"cache","kind":"database","revision":1,"deployedRevision":1,
	  "status":{"state":"running","health":"healthy"},"spec":{"database":{"Engine":"redis","Version":"7"},"domains":[{"host":"redis.acme.dev"}]}},
	 {"project":"acme","environment":"production","name":"site","kind":"static","revision":1,"spec":{"git":{"Repo":"upload:abcdef0123","Branch":""}}},
	 {"project":"acme","environment":"production","name":"img","kind":"app","revision":1,"spec":{"image":"nginx:alpine"}}
	]`)
	out, stderr, err := cli("status", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if !f.saw("GET /services?project=acme") {
		t.Error("status didn't filter by project")
	}
	contains(t, "status", out,
		"acme.production.web", "running (unhealthy)", "2→3", "acme/web@main @ node2", "web.acme.dev",
		"postgres 17 (shared)", "redis 7", "redis.acme.dev", "folder abcdef0", "nginx:alpine", "new",
		"! acme.production.web has changes that aren't deployed", "! acme.production.db is exited")
	if strings.Index(out, "acme.production.cache") > strings.Index(out, "acme.production.web") {
		t.Error("services not sorted")
	}
	contains(t, "stderr", stderr, "Passify 1.4.0 at "+f.srv.URL+" (1.5.0 is out)")
	if out := mustCLI(t, "--json", "status"); !strings.Contains(out, `"name": "web"`) {
		t.Errorf("json status %s", out)
	}
	if out := mustCLI(t, "version"); !strings.Contains(out, "Passify 1.4.0 at") {
		t.Errorf("version %q", out)
	}
	for _, help := range [][]string{nil, {"help"}} {
		if out := mustCLI(t, help...); !strings.Contains(out, "passify login") && !strings.Contains(out, "op --list") {
			t.Errorf("help %q", out)
		}
	}
	if _, _, err := cli("frobnicate"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unknown command: %v", err)
	}
}

func TestDeployFollowsTheOperation(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST /services/acme.production.web/deploy", f.op("op_1", "deploy", "acme.production.web", "succeeded", "", "▸ Build image", "done"))
	out, stderr, err := cli("deploy", "acme.production.web", "--rebuild")
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	if !f.saw("POST /services/acme.production.web/deploy?rebuild=1") {
		t.Error("--rebuild not passed")
	}
	contains(t, "deploy log", out, "▸ Build image\ndone\n")
	contains(t, "stderr", stderr, "deploy acme.production.web (op_1)", "Done: deploy succeeded")

	// --no-wait prints the operation and returns.
	if out := mustCLI(t, "deploy", "--no-wait", "acme.production.web"); out != "deploy acme.production.web started: op_1\n" {
		t.Errorf("no-wait %q", out)
	}
	if out := mustCLI(t, "--json", "deploy", "--no-wait", "acme.production.web"); !strings.Contains(out, `"id": "op_1"`) {
		t.Errorf("json no-wait %q", out)
	}
	if _, _, err := cli("deploy"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("deploy without a service: %v", err)
	}

	// A failed operation is an error naming why.
	f.on("POST /services/acme.production.web/restart", f.op("op_2", "restart", "acme.production.web", "failed", "health check failed", "starting"))
	if _, _, err := cli("restart", "acme.production.web"); err == nil || !strings.Contains(err.Error(), "health check failed") {
		t.Errorf("failed restart: %v", err)
	}
	for _, verb := range []string{"stop", "start"} {
		f.on("POST /services/acme.production.web/"+verb, f.op("op_"+verb, verb, "acme.production.web", "succeeded", ""))
		mustCLI(t, verb, "acme.production.web")
	}
	// --json prints the finished operation.
	if out := mustCLI(t, "--json", "stop", "acme.production.web"); !strings.Contains(out, `"state": "succeeded"`) {
		t.Errorf("json follow %q", out)
	}

	f.on("POST /services/acme.production.web/rollback", f.op("op_3", "deploy", "acme.production.web", "succeeded", ""))
	mustCLI(t, "rollback", "acme.production.web", "--to", "4")
	if got := f.body("POST /services/acme.production.web/rollback"); got["revision"] != float64(4) {
		t.Errorf("rollback body %v", got)
	}
}

func TestLogsAndOps(t *testing.T) {
	f := newFakeAPI(t)
	f.handle("GET /services/acme.production.web/logs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "line 1\nline 2\n")
	})
	if out := mustCLI(t, "logs", "acme.production.web", "-n", "5", "-f"); out != "line 1\nline 2\n" {
		t.Errorf("logs %q", out)
	}
	if !f.saw("GET /services/acme.production.web/logs?follow=1&tail=5") {
		t.Errorf("logs query: %v", f.seen)
	}
	if _, _, err := cli("logs", "acme.production.nope"); err == nil || !strings.Contains(err.Error(), "no route") {
		t.Errorf("logs of a missing service: %v", err)
	}

	now := time.Now().UTC()
	f.on("GET /operations", `[
	 {"id":"op_a","kind":"deploy","target":"acme.production.web","state":"failed","actor":"cli","error":"`+strings.Repeat("x", 80)+`","createdAt":"`+now.Add(-30*time.Second).Format(time.RFC3339Nano)+`"},
	 {"id":"op_b","kind":"restart","target":"acme.production.web","state":"succeeded","actor":"panel","createdAt":"`+now.Add(-5*time.Minute).Format(time.RFC3339Nano)+`"},
	 {"id":"op_c","kind":"backup","target":"acme.production.db","state":"succeeded","createdAt":"`+now.Add(-3*time.Hour).Format(time.RFC3339Nano)+`"},
	 {"id":"op_d","kind":"backup","target":"acme.production.db","state":"succeeded","createdAt":"`+now.Add(-72*time.Hour).Format(time.RFC3339Nano)+`"},
	 {"id":"op_e","kind":"backup","target":"acme.production.db","state":"succeeded","createdAt":"yesterday"}
	]`)
	out := mustCLI(t, "ops", "acme.production.web", "-n", "5")
	if !f.saw("GET /operations?limit=5&service=acme.production.web") {
		t.Error("ops query")
	}
	contains(t, "ops", out, "ID", "op_a", "failed: xxxx", "…", "just now", "5 min ago", "3 h ago", "3 d ago", "yesterday")
	if out := mustCLI(t, "--json", "ops"); !strings.Contains(out, `"id": "op_e"`) {
		t.Errorf("json ops %s", out)
	}
}

func TestJobs(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /services/acme.production.web/jobs", `{"jobs":[],"timezone":"UTC"}`)
	if out := mustCLI(t, "jobs", "acme.production.web"); !strings.Contains(out, "No cron jobs") {
		t.Errorf("no jobs %q", out)
	}
	recent := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
	f.on("GET /services/acme.production.web/jobs", `{"timezone":"Europe/Warsaw","jobs":[
	 {"name":"cleanup","schedule":"@daily","command":"rm -rf /tmp/*","next":"2026-12-14T00:00:00Z","deployed":true,"last":[{"state":"succeeded","createdAt":"`+recent+`"}]},
	 {"name":"report","schedule":"0 * * * *","command":"report","paused":true,"deployed":true},
	 {"name":"new","schedule":"@hourly","command":"x","deployed":false},
	 {"name":"busy","schedule":"@hourly","command":"`+strings.Repeat("y", 60)+`","deployed":true,"running":"op_r"}
	]}`)
	out := mustCLI(t, "jobs", "acme.production.web")
	contains(t, "jobs", out, "SCHEDULE (Europe/Warsaw)", "cleanup", "Dec 14", "succeeded 2 min ago", "paused", "not deployed", "running op_r", "never", "yyy…")
	if out := mustCLI(t, "--json", "jobs", "acme.production.web"); !strings.Contains(out, `"cleanup"`) {
		t.Errorf("json jobs %s", out)
	}
	f.on("POST /services/acme.production.web/jobs/cleanup/run", f.op("op_j", "job", "acme.production.web", "succeeded", "", "removed 3 files"))
	if out := mustCLI(t, "jobs", "run", "acme.production.web", "cleanup"); !strings.Contains(out, "removed 3 files") {
		t.Errorf("job run %q", out)
	}
	if _, _, err := cli("jobs", "run", "acme.production.web"); err == nil {
		t.Error("jobs run without a job name")
	}
}

func TestDomainsCommand(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /services/acme.production.web", `{"revision":7,"urls":[],"spec":{"kind":"app","image":"nginx"}}`)
	if out := mustCLI(t, "domains", "acme.production.web"); !strings.Contains(out, "has no domains") {
		t.Errorf("no domains %q", out)
	}
	// The first domain of an app needs a port.
	if _, _, err := cli("domains", "add", "acme.production.web", "web.acme.dev"); err == nil || !strings.Contains(err.Error(), "--port") {
		t.Errorf("add without a port: %v", err)
	}

	f.on("GET /services/acme.production.web", `{"revision":7,"urls":["https://web.acme.dev","https://web-production-acme.example.net"],
	 "spec":{"kind":"app","image":"nginx","domains":[{"host":"web.acme.dev","port":8080},{"host":"","port":8080,"paths":["/api","/v2"],"https":false}]}}`)
	out := mustCLI(t, "domains", "acme.production.web")
	contains(t, "domains", out, "web.acme.dev", "8080", "(platform address)", "/api,/v2", "no", "https://web-production-acme.example.net")
	if out := mustCLI(t, "--json", "domains", "acme.production.web"); !strings.Contains(out, `"urls"`) {
		t.Errorf("json domains %s", out)
	}

	// Changing one: options go on, come off, and what else is set stays.
	f.on("PUT /services/acme.production.web/spec", `{}`)
	sent := func() []any {
		t.Helper()
		return f.body("PUT /services/acme.production.web/spec")["spec"].(map[string]any)["domains"].([]any)
	}
	mustCLI(t, "domains", "set", "acme.production.web", "web.acme.dev", "--access", "password", "--allow", "203.0.113.0/24, 2001:db8::/32",
		"--open", "/api/webhooks", "--header", "X-Robots-Tag: noindex", "--strict-https", "--check", "/health", "--check-status", "204")
	if got, want := fmt.Sprint(sent()[0]), "map[access:password allow:[203.0.113.0/24 2001:db8::/32] headers:map[X-Robots-Tag:noindex] host:web.acme.dev open:[/api/webhooks] port:8080 strictHttps:true uptime:map[path:/health status:204]]"; got != want {
		t.Errorf("set sent\n%s, want\n%s", got, want)
	}
	mustCLI(t, "domains", "add", "acme.production.web", "www.acme.dev", "--redirect", "https://web.acme.dev/", "--permanent")
	if got, want := fmt.Sprint(sent()[2]), "map[host:www.acme.dev redirect:map[permanent:true to:web.acme.dev]]"; got != want {
		t.Errorf("redirect sent %s, want %s", got, want)
	}
	for _, bad := range [][]string{{"--access", "secret"}, {"--permanent"}, {"--header", "nonsense"}, {}} {
		if _, _, err := cli(append([]string{"domains", "set", "acme.production.web", "web.acme.dev"}, bad...)...); err == nil {
			t.Errorf("set %v went through", bad)
		}
	}
	f.on("GET /services/acme.production.web", `{"revision":7,"urls":[],"spec":{"kind":"app","domains":[
	 {"host":"web.acme.dev","port":80,"access":"signin","allow":["10.0.0.1"],"headers":{"x-a":"1"},"uptime":{}},{"host":"www.acme.dev","redirect":{"to":"web.acme.dev"}}]}}`)
	contains(t, "options listed", mustCLI(t, "domains", "acme.production.web"), "Passify sign-in · 1 allowed address · 1 header · uptime check", "redirects to web.acme.dev")
	mustCLI(t, "domains", "set", "acme.production.web", "web.acme.dev", "--access", "", "--allow", "", "--header", "X-A:", "--no-check")
	if got, want := fmt.Sprint(sent()[0]), "map[host:web.acme.dev port:80]"; got != want {
		t.Errorf("cleared sent %s, want %s", got, want)
	}
	f.on("GET /services/acme.production.web", `{"revision":7,"urls":["https://web.acme.dev","https://web-production-acme.example.net"],
	 "spec":{"kind":"app","image":"nginx","domains":[{"host":"web.acme.dev","port":8080},{"host":"","port":8080,"paths":["/api","/v2"],"https":false}]}}`)

	// A host has one protection, whatever its paths.
	f.on("GET /services/acme.production.web", `{"revision":7,"urls":[],"spec":{"kind":"app","domains":[
	 {"host":"web.acme.dev","port":80},{"host":"web.acme.dev","paths":["/api"],"port":81},{"host":"b.dev","port":80}]}}`)
	mustCLI(t, "domains", "set", "acme.production.web", "web.acme.dev", "--path", "/api", "--access", "password")
	if d := sent(); d[0].(map[string]any)["access"] != "password" || d[1].(map[string]any)["access"] != "password" || d[2].(map[string]any)["access"] != nil {
		t.Errorf("one host, two protections: %v", d)
	}
	f.on("GET /services/acme.production.web", `{"revision":7,"urls":[],"spec":{"kind":"app","domains":[{"host":"web.acme.dev","port":80,"access":"password"}]}}`)
	mustCLI(t, "domains", "add", "acme.production.web", "web.acme.dev", "--path", "/api", "--port", "81")
	if d := sent(); d[1].(map[string]any)["access"] != "password" {
		t.Errorf("a new path of a protected host: %v", d)
	}
	f.on("GET /services/acme.production.web", `{"revision":7,"urls":["https://web.acme.dev","https://web-production-acme.example.net"],
	 "spec":{"kind":"app","image":"nginx","domains":[{"host":"web.acme.dev","port":8080},{"host":"","port":8080,"paths":["/api","/v2"],"https":false}]}}`)

	// Adding one that is there already changes nothing.
	if out := mustCLI(t, "domains", "add", "acme.production.web", "https://WEB.acme.dev/"); !strings.Contains(out, "already answers") {
		t.Errorf("duplicate add %q", out)
	}
	// A new host takes the port the service already uses and deploys.
	f.on("PUT /services/acme.production.web/spec", `{"operation":`+f.op("op_d", "deploy", "acme.production.web", "succeeded", "", "routes updated")+`}`)
	out = mustCLI(t, "domains", "add", "acme.production.web", "shop.acme.dev", "--path", "/shop", "--target", "api", "--no-https")
	contains(t, "add", out, "routes updated", "once shop.acme.dev points at the server")
	body := f.body("PUT /services/acme.production.web/spec")
	doms := body["spec"].(map[string]any)["domains"].([]any)
	added := doms[len(doms)-1].(map[string]any)
	if body["revision"] != float64(7) || added["host"] != "shop.acme.dev" || added["port"] != float64(8080) || added["https"] != false ||
		added["target"] != "api" || added["paths"].([]any)[0] != "/shop" {
		t.Errorf("spec sent %v", body)
	}
	if !f.saw("PUT /services/acme.production.web/spec?deploy=1") {
		t.Error("not deployed")
	}

	// Removing: by host and path; the last one drops the list.
	if _, _, err := cli("domains", "rm", "acme.production.web", "nope.acme.dev"); err == nil || !strings.Contains(err.Error(), "has no domain") {
		t.Errorf("remove a missing domain: %v", err)
	}
	f.on("PUT /services/acme.production.web/spec", `{}`)
	if out := mustCLI(t, "domains", "remove", "acme.production.web", "platform", "--path", "/api"); !strings.Contains(out, "nothing to deploy") {
		t.Errorf("remove %q", out)
	}
	if doms := f.body("PUT /services/acme.production.web/spec")["spec"].(map[string]any)["domains"].([]any); len(doms) != 1 {
		t.Errorf("after remove %v", doms)
	}
	f.on("GET /services/acme.production.web", `{"revision":8,"spec":{"kind":"static","domains":[{"host":"web.acme.dev"}]}}`)
	f.on("PUT /services/acme.production.web/spec", `{"operation":{"id":"op_q","kind":"deploy","target":"acme.production.web","state":"queued"}}`)
	if out := mustCLI(t, "domains", "remove", "acme.production.web", "web.acme.dev", "--no-wait"); !strings.Contains(out, "started: op_q") {
		t.Errorf("no-wait remove %q", out)
	}
	if _, ok := f.body("PUT /services/acme.production.web/spec")["spec"].(map[string]any)["domains"]; ok {
		t.Error("an empty domain list was sent")
	}
	for _, bad := range [][]string{{"domains"}, {"domains", "add", "x"}, {"domains", "a", "b"}} {
		if _, _, err := cli(bad...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func TestMachinesAndMove(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /servers", `[
	 {"id":"srv_main","name":"vps","status":"online","services":4,"mesh":{"address":"10.209.0.1"}},
	 {"id":"srv_2","name":"node2","status":"online","remote":true,"services":2,"mesh":{"address":"10.209.1.1","endpoint4":"203.0.113.9:51820","handshake":12,"joined":true}},
	 {"id":"srv_3","name":"node3","status":"offline","remote":true,"mesh":{"address":"10.209.2.1","endpoint6":"[2001:db8::3]:51820","handshake":900,"joined":true}},
	 {"id":"srv_4","name":"node4","status":"online","remote":true,"mesh":{"joined":true,"handshake":-1}},
	 {"id":"srv_5","name":"node5","status":"new","remote":true,"mesh":{"joined":false}},
	 {"id":"srv_6","name":"node6","status":"online","remote":true,"mesh":{"error":"no /dev/net/tun"}},
	 {"id":"srv_7","name":"node7","status":"online","remote":true}
	]`)
	out := mustCLI(t, "machines")
	contains(t, "machines", out, "vps (main)", "up", "connected", "203.0.113.9:51820", "last handshake 15 min ago", "[2001:db8::3]:51820",
		"no handshake", "not joined", "error: no /dev/net/tun")
	if out := mustCLI(t, "--json", "machines"); !strings.Contains(out, `"srv_7"`) {
		t.Errorf("json machines %s", out)
	}

	f.on("PATCH /servers/srv_main", `{"name":"edge","services":4,"warning":"DNS still says vps"}`)
	out = mustCLI(t, "machines", "rename", "main", "edge")
	contains(t, "rename", out, "main is now edge; 4 service(s) there follow the new name", "warning: DNS still says vps")
	f.on("PATCH /servers/srv_2", `{"name":""}`)
	if out := mustCLI(t, "machines", "rename", "node2", ""); !strings.Contains(out, "shown by its host name") {
		t.Errorf("rename to nothing %q", out)
	}
	if out := mustCLI(t, "--json", "machines", "rename", "node2", ""); !strings.Contains(out, `"services"`) {
		t.Errorf("json rename %q", out)
	}
	if _, _, err := cli("machines", "rename", "ghost", "x"); err == nil || !strings.Contains(err.Error(), "no server called ghost") {
		t.Errorf("rename a missing server: %v", err)
	}
	if _, _, err := cli("machines", "rename", "x"); err == nil {
		t.Error("rename without a new name")
	}

	// move: warnings stop it until --yes.
	f.on("GET /services/acme.production.db", `{"revision":2,"spec":{"kind":"database","server":"node2"}}`)
	if out := mustCLI(t, "move", "acme.production.db", "node2"); !strings.Contains(out, "already runs on node2") {
		t.Errorf("move to the same server %q", out)
	}
	f.on("POST /services/acme.production.db/plan", `{"warnings":["the data volume stays on node2"]}`)
	out, _, err := cli("move", "acme.production.db", "main")
	if err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(out, "warning: the data volume stays on node2") {
		t.Errorf("move with warnings: %v %q", err, out)
	}
	if f.saw("PUT /services/acme.production.db/spec") {
		t.Fatal("moved despite the warning")
	}
	f.on("PUT /services/acme.production.db/spec", `{"operation":`+f.op("op_m", "deploy", "acme.production.db", "succeeded", "", "started on vps")+`}`)
	if out := mustCLI(t, "move", "acme.production.db", "main", "--yes"); !strings.Contains(out, "started on vps") {
		t.Errorf("move --yes %q", out)
	}
	if _, ok := f.body("PUT /services/acme.production.db/spec")["spec"].(map[string]any)["server"]; ok {
		t.Error("moving to main kept spec.server")
	}
	f.on("POST /services/acme.production.db/plan", `{}`)
	f.on("PUT /services/acme.production.db/spec", `{"operation":{"id":"op_n","kind":"deploy","target":"acme.production.db"}}`)
	if out := mustCLI(t, "move", "acme.production.db", "node3", "--no-wait"); !strings.Contains(out, "started: op_n") {
		t.Errorf("move --no-wait %q", out)
	}
	if got := f.body("PUT /services/acme.production.db/spec")["spec"].(map[string]any)["server"]; got != "node3" {
		t.Errorf("server sent %v", got)
	}
	f.on("PUT /services/acme.production.db/spec", `{}`)
	if out := mustCLI(t, "move", "acme.production.db", "node3"); !strings.Contains(out, "nothing to deploy") {
		t.Errorf("move saved only %q", out)
	}
	if _, _, err := cli("move", "acme.production.db"); err == nil {
		t.Error("move without a server")
	}

	// With its data: the plan first, and older data there needs --replace.
	const path = "POST /services/acme.production.db/move"
	f.on(path, `{"bytes":2048,"free":1048576,"volumes":[{"name":"data","bytes":2048}],"callers":["web"],"replaces":["data"]}`)
	out, _, err = cli("move", "acme.production.db", "main", "--with-data", "--yes")
	if err == nil || !strings.Contains(err.Error(), "--replace") || f.body(path)["plan"] != true {
		t.Errorf("older data there: %v %v", err, f.body(path))
	}
	contains(t, "plan of a move", out, "to the main server with", "data", "deployed again afterwards: web", "data from before there is deleted")
	if _, _, err := cli("move", "acme.production.db", "main", "--with-data", "--replace"); err == nil || f.body(path)["plan"] != true {
		t.Errorf("moved without --yes: %v", err)
	}
	mustCLI(t, "move", "acme.production.db", "main", "--with-data", "--replace", "--yes", "--no-wait")
	if b := f.body(path); b["plan"] != nil || b["replace"] != true || b["server"] != "" {
		t.Errorf("move sent %v", b)
	}
	if _, _, err := cli("move", "acme.production.db", "main", "--replace"); err == nil {
		t.Error("--replace without --with-data")
	}
}

func TestTraffic(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /services/acme.production.web/traffic", `{"enabled":false,"totals":{}}`)
	out := mustCLI(t, "traffic", "acme.production.web", "--range", "7d")
	contains(t, "traffic off", out, "analytics are off", "No requests in the last 7d.")
	if !f.saw("GET /services/acme.production.web/traffic?range=7d") {
		t.Error("range not passed")
	}
	paths := []string{}
	for i := range 12 {
		paths = append(paths, `{"path":"/p`+itoaCLI(i)+`","requests":`+itoaCLI(100-i)+`,"errors":1,"avgMs":12.5}`)
	}
	refs := []string{}
	for i := range 7 {
		refs = append(refs, `{"host":"ref`+itoaCLI(i)+`.example","requests":`+itoaCLI(10-i)+`}`)
	}
	f.on("GET /services/acme.production.web/traffic", `{"enabled":true,"totals":{"Requests":1500,"S2xx":1400,"S3xx":50,"S4xx":40,"S5xx":10,
	 "Bytes":3221225472,"Bots":20,"Visitors":300,"ErrorRate":0.0066,"P50Ms":12,"P95Ms":80,"P99Ms":250,"AvgMs":20.25},
	 "paths":[`+strings.Join(paths, ",")+`],"referrers":[`+strings.Join(refs, ",")+`]}`)
	out = mustCLI(t, "traffic", "acme.production.web")
	contains(t, "traffic", out, "Last 24h: 1500 requests (20 from bots), 300 visitors, 3.0 GB sent",
		"5xx 10 (0.66% server errors)", "p99 250 ms", "/p9", "Referrers: ref0.example (10)", "ref4.example (6)")
	if strings.Contains(out, "/p10") || strings.Contains(out, "ref5.example") {
		t.Error("more than the top 10 paths or 5 referrers")
	}
	for n, want := range map[int64]string{5: "5 B", 2048: "2.0 KB", 5 << 20: "5.0 MB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %q", n, got)
		}
	}
	if out := mustCLI(t, "--json", "traffic", "acme.production.web"); !strings.Contains(out, `"enabled": true`) {
		t.Errorf("json traffic %s", out)
	}
}

func TestDrillCommand(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /backups/drills", `{"drills":[],"gate":{"ok":true}}`)
	if out := mustCLI(t, "drill"); !strings.Contains(out, "No restore drill has run yet") {
		t.Errorf("no drills %q", out)
	}
	started := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	drills := `[{"id":"dr_2","state":"failed","startedAt":"` + started + `","checks":[
	  {"kind":"database","file":"acme/db/2026-12-13.dump","source":"local","state":"passed","result":"12 tables"},
	  {"kind":"volume","file":"acme/web/data.tar.gz","source":"s3","state":"failed","error":"archive is cut short"}]},
	 {"id":"dr_1","state":"passed","startedAt":"` + started + `","checks":[]}]`
	f.on("GET /backups/drills", `{"drills":`+drills+`,"gate":{"ok":false,"why":"the last drill failed"}}`)
	out, _, err := cli("drill")
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("a failed drill exits %v", err)
	}
	contains(t, "drill", out, "Restore drill dr_2 (10 min ago): failed", "12 tables", "archive is cut short", "Automatic updates wait: the last drill failed")

	// drill run follows the new drill until it is no longer running.
	f.on("POST /backups/drills/run", `{"id":"dr_1"}`)
	polls := 0
	f.handle("GET /backups/drills", func(w http.ResponseWriter, r *http.Request) {
		polls++
		running := ""
		if polls < 3 {
			running = "dr_1"
		}
		_, _ = io.WriteString(w, `{"drills":`+drills+`,"running":"`+running+`","gate":{"ok":true}}`)
	})
	out, stderr, err := cli("drill", "run")
	if err != nil || polls != 3 || !strings.Contains(out, "dr_1") || !strings.Contains(stderr, "Restoring every backup") {
		t.Errorf("drill run: %v polls=%d %q %q", err, polls, out, stderr)
	}
	if out := mustCLI(t, "drill", "run", "--no-wait"); out != "Restore drill dr_1 started.\n" {
		t.Errorf("no-wait %q", out)
	}
	if out := mustCLI(t, "--json", "drill"); !strings.Contains(out, `"id": "dr_2"`) {
		t.Errorf("json drill %s", out)
	}
	if _, _, err := cli("drill", "nonsense"); err == nil {
		t.Error("drill nonsense")
	}
}

func TestNewFromTemplate(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST /templates/ghost/use", `{"project":"blog","environment":"production","services":["ghost","db"],"deploying":["ghost","db"],"waiting":{"mailer":["SMTP_URL"]}}`)
	soon := time.Now().UTC().Format(time.RFC3339Nano)
	old := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	f.on("GET /operations", `[
	 {"id":"op_g","kind":"deploy","target":"blog.production.ghost","state":"succeeded","createdAt":"`+soon+`"},
	 {"id":"op_d","kind":"deploy","target":"blog.production.db","state":"succeeded","createdAt":"`+soon+`"},
	 {"id":"op_old","kind":"deploy","target":"blog.production.db","state":"failed","createdAt":"`+old+`"},
	 {"id":"op_x","kind":"restart","target":"blog.production.ghost","state":"succeeded","createdAt":"`+soon+`"}
	]`)
	f.on("GET /operations/op_g/logs", `[]`)
	f.handle("GET /operations/op_d/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "0" {
			_, _ = io.WriteString(w, `[{"seq":1,"line":"database ready"}]`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	})
	f.on("GET /services", `[{"name":"ghost","urls":["https://blog.example"]},{"name":"db"}]`)
	out, stderr, err := cli("new", "ghost", "blog", "TITLE=My blog", "--env", "production")
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	if got := f.body("POST /templates/ghost/use"); got["values"].(map[string]any)["TITLE"] != "My blog" || got["environment"] != "production" {
		t.Errorf("template body %v", got)
	}
	contains(t, "stderr", stderr, "Created ghost, db in blog.production", "mailer waits for SMTP_URL", "Deployed.")
	contains(t, "new", out, "db           database ready", "ghost        https://blog.example")
	if strings.Contains(out, "op_old") {
		t.Error("followed an older deploy")
	}

	// A deploy that fails is reported.
	f.on("GET /operations", `[{"id":"op_d","kind":"deploy","target":"blog.production.db","state":"failed","error":"pull denied","createdAt":"`+soon+`"},
	 {"id":"op_g","kind":"deploy","target":"blog.production.ghost","state":"succeeded","createdAt":"`+soon+`"}]`)
	if _, _, err := cli("new", "ghost", "blog"); err == nil || !strings.Contains(err.Error(), "blog.production.db: pull denied") {
		t.Errorf("failed template deploy: %v", err)
	}
	if out := mustCLI(t, "new", "ghost", "blog", "--no-wait"); !strings.Contains(out, "https://blog.example") {
		t.Errorf("no-wait %q", out)
	}
	for _, bad := range [][]string{{"new", "ghost"}, {"new", "ghost", "blog", "NOEQUALS"}} {
		if _, _, err := cli(bad...); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// Main maps errors to exit codes and suggests signing in again on 401.
func TestMainExitCodes(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /services", `[]`)
	var out, errOut bytes.Buffer
	if code := Main([]string{"status"}, strings.NewReader(""), &out, &errOut); code != 0 || out.String() != "No services.\n" {
		t.Errorf("status: %d %q %q", code, out.String(), errOut.String())
	}
	errOut.Reset()
	if code := Main([]string{"nope"}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "passify: unknown command") {
		t.Errorf("unknown: %d %q", code, errOut.String())
	}
	f.on("GET /backups/drills", `{"drills":[{"id":"d","state":"failed","checks":[]}],"gate":{"ok":true}}`)
	if code := Main([]string{"drill"}, strings.NewReader(""), io.Discard, io.Discard); code != 1 {
		t.Errorf("failed drill exit %d", code)
	}
	if code := Main([]string{"--bogus-flag"}, strings.NewReader(""), io.Discard, io.Discard); code != 1 {
		t.Errorf("bad flag exit %d", code)
	}
	if code := Main([]string{"-h"}, strings.NewReader(""), io.Discard, io.Discard); code != 0 {
		t.Errorf("-h exit %d", code)
	}

	// A sign-in the server no longer accepts.
	t.Setenv("PASSIFY_TOKEN", "")
	t.Setenv("PASSIFY_SERVER", "")
	cfg, _ := loadConfig()
	cfg.Servers[f.srv.URL] = &Server{URL: f.srv.URL, Token: "tok_revoked"}
	cfg.Current = f.srv.URL
	if err := cfg.save(); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := Main([]string{"status"}, strings.NewReader(""), io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "Sign in again: passify login "+f.srv.URL) {
		t.Errorf("revoked: %d %q", code, errOut.String())
	}
	// use switches between saved sign-ins.
	other := "https://other.example"
	cfg.Servers[other] = &Server{URL: other, Token: "t"}
	_ = cfg.save()
	mustCLI(t, "use", other)
	if cfg, _ := loadConfig(); cfg.Current != other {
		t.Errorf("current %q", cfg.Current)
	}
	if _, _, err := cli("use", "https://never.example"); err == nil {
		t.Error("use of a server never signed in to")
	}
	if out := mustCLI(t, "servers"); !strings.Contains(out, "* "+other) || !strings.Contains(out, "API token") {
		t.Errorf("servers %q", out)
	}
	t.Setenv("PASSIFY_TOKEN", "tok_fake")
	if _, _, err := cli("status"); err == nil || !strings.Contains(err.Error(), "PASSIFY_SERVER") {
		t.Errorf("token without a server: %v", err)
	}
}

func itoaCLI(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestDatabases(t *testing.T) {
	f := newFakeAPI(t)
	f.on("POST /services/acme.production.db/database/upgrade", f.op("op_u", "upgrade database", "acme.production.db", "succeeded", ""))
	f.on("DELETE /services/acme.production.db/kept/k1", `{}`)
	for _, args := range [][]string{{"db", "upgrade", "acme.production.db", "18"}, {"db", "forget", "acme.production.db", "k1"}} {
		if _, _, err := cli(args...); err == nil || !strings.Contains(err.Error(), "--yes") || f.saw("POST") || f.saw("DELETE") {
			t.Errorf("%v without --yes: %v", args, err)
		}
		mustCLI(t, append(args, "--yes")...)
		f.seen = nil
	}
	if got := f.body("POST /services/acme.production.db/database/upgrade"); got["version"] != "18" {
		t.Errorf("upgrade body %v", got)
	}
	f.on("GET /services/acme.production.db/kept", `[
		{"id": "k1", "label": "Postgres 16", "since": "2026-01-01T10:00:00Z", "until": "2026-01-08T10:00:00Z"},
		{"id": "k2", "label": "Postgres 17", "since": "2026-01-03T10:00:00Z", "until": "2026-01-10T10:00:00Z"}]`)
	if out := mustCLI(t, "db", "old", "acme.production.db"); !strings.Contains(out, "Postgres 16") || !strings.Contains(out, "k2") {
		t.Errorf("old copies: %s", out)
	}
	f.on("POST /services/acme.production.db/kept/k2/restore", f.op("op_b", "go back to Postgres 17", "acme.production.db", "succeeded", ""))
	if _, _, err := cli("db", "back", "acme.production.db"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("going back without --yes: %v", err)
	}
	mustCLI(t, "db", "back", "acme.production.db", "--yes")
}

func TestDomainPasswordAndUptime(t *testing.T) {
	f := newFakeAPI(t)
	f.on("PUT /services/acme.production.web/access", `{"passwordSet":true,"warnings":["no domain of web asks for it"]}`)
	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		a := newApp(nil)
		a.in, a.out, a.err = strings.NewReader(stdin), &out, io.Discard
		err := a.main(context.Background(), args)
		return out.String(), err
	}
	out, err := run("open sesame \n", "domains", "password", "acme.production.web")
	if err != nil || f.body("PUT /services/acme.production.web/access")["password"] != "open sesame " {
		t.Errorf("%v %v", err, f.body("PUT /services/acme.production.web/access"))
	}
	contains(t, "password", out, "no domain of web asks for it")
	if strings.Contains(out, "sesame") {
		t.Error("the password is printed")
	}
	if _, err := run("\n", "domains", "password", "acme.production.web"); err == nil {
		t.Error("an empty password went through")
	}
	if _, err := run("", "domains", "password", "acme.production.web", "--remove"); err != nil || f.body("PUT /services/acme.production.web/access")["password"] != "" {
		t.Errorf("remove: %v", err)
	}

	f.on("GET /services/acme.production.web/uptime", `{"range":"7d","targets":[]}`)
	contains(t, "nothing checked", mustCLI(t, "uptime", "acme.production.web"), "--check /")
	f.on("GET /services/acme.production.web/uptime", `{"range":"7d","targets":[{"target":"web.acme.dev/health","state":"up","checks":10080,"percent":99.95,"averageMs":41,"buckets":[],
	 "incidents":[{"from":"2026-12-20T10:00:00Z","to":"2026-12-20T10:05:00Z","error":"answered 502"}]}]}`)
	contains(t, "uptime", mustCLI(t, "uptime", "acme.production.web", "--range", "7d"), "web.acme.dev/health", "99.95%", "41 ms", "for 5m0s: answered 502")
	if !f.saw("GET /services/acme.production.web/uptime?range=7d") {
		t.Error("the range isn't sent")
	}
}

func TestMoveDatabase(t *testing.T) {
	f := newFakeAPI(t)
	const path = "POST /services/acme.production.shop/databases/db/move"
	f.on(path, `{"service":"db","name":"shop-db","engine":"postgres","version":"16","host":"shop-db","inline":true,"edit":{"file":"services: {}","changes":["service db is taken out"],"check":["service web: command"]}}`)
	out, _, err := cli("db", "move", "acme.production.shop", "db")
	if err == nil || !strings.Contains(err.Error(), "--yes") || f.body(path)["plan"] != true {
		t.Errorf("%v %v", err, f.body(path))
	}
	contains(t, "plan", out, "shop-db", "service db is taken out", "check by hand: service web: command")
	f.on("DELETE /services/acme.production.shop/databases/db/move", f.op("op_c", "cancel moving db", "acme.production.shop", "succeeded", ""))
	mustCLI(t, "db", "move", "acme.production.shop", "db", "--cancel")
}

func TestDomainsShowsWarnings(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /services/acme.production.web", `{"revision":1,"spec":{"kind":"app","image":"nginx"}}`)
	f.on("PUT /services/acme.production.web/spec", `{"plan":{"warnings":["no password is set"]}}`)
	out := mustCLI(t, "domains", "add", "acme.production.web", "web.acme.dev", "--port", "80", "--access", "password")
	contains(t, "domains add", out, "Note: no password is set")
}

// A script that checks a file with the plan has to see it fail.
func TestStackPlanFailsForABadFile(t *testing.T) {
	f := newFakeAPI(t)
	const route = "POST /projects/acme/environments/production/stack/plan"
	plan := func(more ...string) (string, string, error) {
		return cli(append(more, "stack", "plan", "--project", "acme", "--env", "production")...)
	}
	f.on(route, `{"changes":[{"service":"web","action":"update","plan":{"summary":"new image","warnings":["the data stays behind"]}}]}`)
	if _, errOut, err := plan(); err != nil || !strings.Contains(errOut, "! web: the data stays behind") {
		t.Errorf("a good file: %v\n%s", err, errOut)
	}
	for _, bad := range []string{
		`{"problems":["unknown input X"],"changes":[]}`,
		`{"changes":[{"service":"web","action":"error","error":"unknown input X"}]}`,
	} {
		f.on(route, bad)
		if _, errOut, err := plan(); err == nil || !strings.Contains(errOut, "unknown input X") {
			t.Errorf("%s: %v\n%s", bad, err, errOut)
		}
		if out, _, err := plan("--json"); err == nil || !strings.Contains(out, "unknown input X") {
			t.Errorf("--json %s: %v\n%s", bad, err, out)
		}
	}

	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "passify.json"), []byte(`{"services":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.on("GET /projects/acme", `{"name":"acme","environments":[{"name":"production"}]}`)
	f.on("POST /uploads", `{"id":"up_1"}`)
	if _, errOut, err := cli("up", folder, "--plan", "--project", "acme", "--env", "production"); err == nil || !strings.Contains(errOut, "unknown input X") {
		t.Errorf("up --plan: %v\n%s", err, errOut)
	}
}

// An apply whose deploy never comes ends with an error; one that waits for
// another operation says so.
func TestApplyDoesNotHang(t *testing.T) {
	old := quietWait
	quietWait = 100 * time.Millisecond
	t.Cleanup(func() { quietWait = old })
	f := newFakeAPI(t)
	f.on("POST /projects/acme/environments/production/stack/plan", `{"changes":[{"service":"web","action":"update"}]}`)
	f.on("POST /projects/acme/environments/production/stack/apply", `{"plan":{"changes":[{"service":"web","action":"update"}]},"deploying":["web"]}`)
	polls := 0
	f.handle("GET /operations", func(w http.ResponseWriter, _ *http.Request) {
		if polls++; polls > 2 {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = io.WriteString(w, `[{"id":"op_1","kind":"restart","state":"running","target":"acme.production.web","createdAt":"2026-01-01T00:00:00Z"}]`)
	})
	_, stderr, err := cli("stack", "apply", "--project", "acme", "--env", "production")
	if err == nil || !strings.Contains(err.Error(), "no deploy finished") {
		t.Errorf("ended with %v", err)
	}
	if !strings.Contains(stderr, "(restart) has finished") {
		t.Errorf("doesn't say what it waits for: %s", stderr)
	}
}
