package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP over HTTP against a real Passify, with full and with read-only
// access; and the CLI with read-only access.

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

type assistant struct {
	t    *testing.T
	s    *sdk.ClientSession
	used map[string]bool
	seen strings.Builder
}

func connect(t *testing.T, url, tok string) *assistant {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "e2e", Version: "1"}, nil)
	s, err := c.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: url + "/mcp", HTTPClient: &http.Client{Transport: bearer(tok)}}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return &assistant{t: t, s: s, used: map[string]bool{}}
}

type args = map[string]any

func (a *assistant) call(tool string, in args) (string, bool) {
	a.t.Helper()
	a.used[tool] = true
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := a.s.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: in})
	if err != nil {
		return err.Error(), false
	}
	var out strings.Builder
	for _, c := range res.Content {
		if x, ok := c.(*sdk.TextContent); ok {
			out.WriteString(x.Text)
		}
	}
	a.seen.WriteString(out.String())
	return out.String(), !res.IsError
}

func (a *assistant) ok(tool string, in args, want ...string) string {
	a.t.Helper()
	out, ok := a.call(tool, in)
	if !ok {
		a.t.Errorf("%s %v failed: %s", tool, in, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			a.t.Errorf("%s %v doesn't say %q: %.1500s", tool, in, w, out)
		}
	}
	return out
}

func (a *assistant) no(tool string, in args, want string) {
	a.t.Helper()
	if out, ok := a.call(tool, in); ok || !strings.Contains(out, want) {
		a.t.Errorf("%s %v should be refused with %q: ok=%v %.800s", tool, in, want, ok, out)
	}
}

// Secrets planted in the services below. Neither an assistant nor anyone
// with read-only access may see one.
var planted = []string{"planted-env-4417", "planted-shared-9020", "planted-file-5533", "planted-registry-7781"}

// loginOnly is a registry that knows one login and nothing else.
func loginOnly(t *testing.T, user, password string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != user || p != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="e2e"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte("{}"))
	}))
	t.Cleanup(ts.Close)
	return strings.TrimPrefix(ts.URL, "http://")
}

func plant(t *testing.T, d *daemon) (registry string) {
	t.Helper()
	d.call("POST", "/api/v1/projects", args{"name": "e2e"}, nil)
	if code := d.call("PUT", "/api/v1/projects/e2e/variables", args{"values": args{"production": args{"SHARED_SECRET": planted[1]}}}, nil); code != 200 {
		t.Fatalf("set variables: %d", code)
	}
	registry = loginOnly(t, "ci", planted[3])
	if code := d.call("PUT", "/api/v1/registries/"+registry, args{"username": "ci", "password": planted[3]}, nil); code >= 300 {
		t.Fatalf("save a registry login: %d", code)
	}
	var c created
	d.call("POST", "/api/v1/services", args{"project": "e2e", "name": "kept", "deploy": true, "spec": args{"kind": "app", "image": "nginx:alpine",
		"env":   args{"API_SECRET": planted[0], "SHARED": "${{env.SHARED_SECRET}}"},
		"files": []args{{"target": "/etc/secret.conf", "content": planted[2], "secret": true}}}}, &c)
	d.wait(c.Operation, "succeeded")
	return registry
}

func noSecrets(t *testing.T, who, seen string) {
	t.Helper()
	for _, s := range planted {
		if i := strings.Index(seen, s); i >= 0 {
			t.Errorf("%s saw %q: …%s", who, s, seen[max(0, i-200):i+len(s)])
		}
	}
}

func TestClientsMCP(t *testing.T) {
	d := start(t)
	plant(t, d)
	a := connect(t, d.url, token)
	const web, kept = "e2e.production.web", "e2e.production.kept"

	a.ok("overview", nil, "e2e", "kept")
	a.ok("find_operations", args{"topic": "specs"}, "image")
	a.ok("find_operations", args{"query": "volumes"}, "services.volumes")
	a.ok("create_service", args{"project": "e2e", "name": "web", "deploy": true, "wait": true, "generate": args{"SESSION": "hex:32"},
		"spec": args{"kind": "app", "image": "nginx:alpine", "env": args{"MODE": "one"},
			"volumes": []args{{"name": "data", "target": "/data"}},
			"domains": []args{{"host": "mcp.e2e.localhost", "port": 80, "https": false}}}}, "succeeded", "SESSION")
	eventually(t, "mcp.e2e.localhost", 200, "nginx")
	a.ok("get_service", args{"service": web, "revisions": true}, "running", "hidden")

	// A plan changes nothing; applying does, and rolling back undoes it.
	a.ok("update_spec", args{"service": web, "patch": args{"env": args{"MODE": "two"}}}, "MODE")
	a.ok("call_operation", args{"operation": "services.get", "args": args{"id": web}}, `"revision": 1`)
	a.ok("update_spec", args{"service": web, "patch": args{"env": args{"MODE": "two"}}, "apply": true, "deploy": true, "wait": true}, "succeeded")
	a.ok("call_operation", args{"operation": "services.get", "args": args{"id": web}}, `"revision": 2`)
	a.no("update_spec", args{"service": web, "patch": args{"image": ""}, "apply": true}, "image")
	a.no("update_spec", args{"service": web, "patch": args{"env": args{"MODE": "x"}}, "apply": true, "revision": 1}, "")
	a.ok("service_action", args{"service": web, "action": "rollback", "revision": 1, "wait": true}, "succeeded")
	a.ok("deploy", args{"service": web, "wait": true}, "succeeded")
	a.ok("service_action", args{"service": web, "action": "restart", "wait": true}, "succeeded")
	a.ok("get_operation", args{"service": web}, "restart")
	a.ok("service_logs", args{"service": web, "tail": 20, "stats": true}, "nginx")
	a.ok("domains", args{"service": web}, "mcp.e2e.localhost")

	a.ok("variables", args{"project": "e2e", "generate": args{"production": args{"MADE": "base64:32"}}, "require": args{"FROM_KAMIL": "the mail"}}, "MADE", "FROM_KAMIL")
	a.ok("backups", args{"service": web, "enabled": true, "hour": 3}, "data")
	a.ok("backups", args{"service": web, "runNow": true})
	a.ok("run_script", args{"script": `return api.call("services.list").map(s => s.name).sort().join("+")`}, "kept+web")
	a.no("run_script", args{"script": `api.call("services.delete", {id: "e2e.production.kept"})`}, "destructive")

	// Uploading a site: the answer carries the command to run in a shell.
	site := args{"project": "e2e", "name": "site", "upload": true, "output": ".",
		"spec": args{"kind": "static", "domains": []args{{"host": "up.e2e.localhost", "https": false}}}}
	a.no("create_service", site, "no_public_url") // the shell may be anywhere
	if code := d.call("GET", "/api/v1/services/e2e.production.site", nil, nil); code != 404 {
		t.Fatalf("a refused create left a service behind: %d", code)
	}
	d.eng.SetProxyListen("172.17.0.1:1") // the panel's own domain isn't asked for here
	d.call("PUT", "/api/v1/system/panel-domain", args{"host": "panel.e2e.test"}, nil)
	out := a.ok("create_service", site, "curl", "https://panel.e2e.test/")
	var made struct {
		Upload struct {
			Command string `json:"command"`
		} `json:"upload"`
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil || made.Upload.Command == "" {
		t.Fatalf("no upload command: %v %.1500s", err, out)
	}
	upload := strings.ReplaceAll(made.Upload.Command, "https://panel.e2e.test/", d.url+"/")
	upload = strings.Replace(upload, "<folder>", ".", 1)
	dir := t.TempDir()
	write(t, dir, map[string]string{"index.html": "mcp-upload", ".env": planted[0]})
	cmd := exec.Command("bash", "-c", upload)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", made.Upload.Command, err, b)
	}
	eventually(t, "up.e2e.localhost", 200, "mcp-upload")
	if code, _ := proxyGetPath(t, "up.e2e.localhost", "/.env"); code == 200 {
		t.Error("the uploaded site serves .env")
	}
	if b, err := exec.Command("bash", "-c", "cd "+dir+" && "+upload).CombinedOutput(); err == nil && !strings.Contains(string(b), "error") {
		t.Errorf("the single-use upload URL worked twice: %s", b)
	}

	// Refusals: no confirmation, a wrong one, an environment that follows
	// its file.
	a.no("delete_service", args{"service": web, "confirm": "yes"}, "confirm must be")
	a.no("call_operation", args{"operation": "services.delete", "args": args{"id": web}}, "destructive")
	dir = t.TempDir()
	write(t, dir, map[string]string{"passify.json": `{"name":"locked","services":{"app":{"image":"nginx:alpine"}}}`})
	c := newCLI(t, buildCLI(t), d.url, token)
	c.dir = dir
	c.ok(words("up . --project e2e-locked --env production"))
	a.no("update_spec", args{"service": "e2e-locked.production.app", "patch": args{"env": args{"A": "b"}}, "apply": true}, "passify.json")
	a.no("delete_service", args{"service": "e2e-locked.production.app", "confirm": "e2e-locked.production.app"}, "passify.json")
	a.ok("overview", nil, "managedByFile")
	a.ok("service_action", args{"service": "e2e-locked.production.app", "action": "restart", "wait": true}, "succeeded")

	a.ok("get_service", args{"service": kept, "revisions": true})
	a.ok("delete_service", args{"service": web, "confirm": web, "purgeVolumes": true})
	eventually(t, "mcp.e2e.localhost", 404, "")
	noSecrets(t, "an assistant", a.seen.String())

	tools, err := a.s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 15 {
		t.Errorf("%d tools, the limit is 15", len(tools.Tools))
	}
	for _, x := range tools.Tools {
		if !a.used[x.Name] {
			t.Errorf("no test calls the tool %s against a real Passify", x.Name)
		}
	}
}

// TestClientsReadOnly: with read-only access, reading works in the CLI and MCP,
// no change goes through, and no secret is shown.
func TestClientsReadOnly(t *testing.T) {
	d := start(t)
	registry := plant(t, d)
	var v struct {
		Token string `json:"token"`
	}
	d.call("POST", "/api/v1/auth/viewer-token", nil, &v)
	if v.Token == "" {
		t.Fatal("no read-only token")
	}
	const kept = "e2e.production.kept"
	state := func() string {
		var all []map[string]any
		d.call("GET", "/api/v1/services", nil, &all)
		var ops []map[string]any
		d.call("GET", "/api/v1/operations?limit=200", nil, &ops)
		var ids []string
		for _, s := range all {
			b, _ := json.Marshal([]any{s["name"], s["revision"], s["desired"], s["deployedRevision"]})
			ids = append(ids, string(b))
		}
		for _, o := range ops {
			ids = append(ids, o["id"].(string))
		}
		return strings.Join(ids, "\n") + docker(t, "ps", "-q", "--no-trunc")
	}
	before := state()

	a := connect(t, d.url, v.Token)
	a.ok("overview", nil, "read-only", "kept")
	a.ok("get_service", args{"service": kept, "revisions": true}, "running")
	a.ok("service_logs", args{"service": kept, "stats": true})
	a.ok("get_operation", args{"service": kept}, "deploy")
	a.ok("variables", args{"project": "e2e"}, "SHARED_SECRET")
	a.ok("domains", args{"service": kept})
	a.ok("backups", nil)
	a.ok("find_operations", args{"query": "services"})
	a.ok("run_script", args{"script": `return api.call("services.list").length`}, "1")
	const denied = "read_only"
	a.no("create_service", args{"project": "e2e", "name": "new", "spec": args{"kind": "app", "image": "nginx:alpine"}}, denied)
	a.no("update_spec", args{"service": kept, "patch": args{"env": args{"A": "b"}}, "apply": true}, denied)
	a.no("deploy", args{"service": kept}, denied)
	a.no("deploy", args{"service": kept, "upload": true}, denied)
	a.no("service_action", args{"service": kept, "action": "stop"}, denied)
	a.no("variables", args{"project": "e2e", "set": args{"production": args{"A": "b"}}}, denied)
	a.no("backups", args{"runNow": true}, denied)
	a.no("delete_service", args{"service": kept, "confirm": kept}, denied)
	a.no("call_operation", args{"operation": "services.restart", "args": args{"id": kept}}, denied)
	a.no("run_script", args{"script": `api.call("services.stop", {id: "` + kept + `"})`}, denied)
	noSecrets(t, "a read-only assistant", a.seen.String())

	c := newCLI(t, buildCLI(t), d.url, v.Token)
	write(t, c.dir, map[string]string{"passify.json": `{"name":"e2e","services":{"x":{"image":"nginx:alpine"}}}`})
	c.ok(words("status"), "kept")
	c.ok(words("--json status"))
	for _, s := range []string{"logs " + kept, "ops", "domains " + kept, "vars e2e", "registries", "tokens", "machines", "templates",
		"op services.get id=" + kept, "op services.revisions id=" + kept, "api GET /services/" + kept, "api GET /projects/e2e", "drill"} {
		c.ok(words(s))
	}
	for _, s := range []string{"deploy " + kept, "restart " + kept, "stop " + kept, "start " + kept, "rollback " + kept,
		"domains add " + kept + " x.e2e.localhost --port 80", "vars set e2e production A=b", "vars unset e2e production SHARED_SECRET", "vars generate e2e production B",
		"tokens create ci " + kept, "registries remove " + registry, "drill run", "up . --project e2e --env production",
		"env pull -", "link e2e --service kept", "op services.delete id=" + kept + " --yes", "api DELETE /services/" + kept, "api GET /services/" + kept + "/env",
		"api GET /backups/key"} {
		if s == "link e2e --service kept" { // only writes a file here
			c.ok(words(s))
			continue
		}
		c.no(words(s), "read")
	}
	c.no([]string{"run", "--", "env"}, "read")
	noSecrets(t, "the CLI with read-only access", c.seen.String())

	// A signed-in browser with the token is as limited.
	for _, p := range []string{"/services/" + kept, "/services/" + kept + "/revisions", "/projects/e2e/environments/production/variables",
		"/projects/e2e/environments/production/stack/export", "/registries", "/operations"} {
		req, _ := http.NewRequest("GET", d.url+"/api/v1"+p, nil)
		req.Header.Set("Authorization", "Bearer "+v.Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		noSecrets(t, "read-only GET "+p, string(b))
	}
	if after := state(); after != before {
		t.Errorf("something changed:\n%s\nwas\n%s", after, before)
	}
	if !slices.Contains(strings.Fields(docker(t, "ps", "--format", "{{.Image}}")), "nginx:alpine") {
		t.Error("the app is gone")
	}
}
