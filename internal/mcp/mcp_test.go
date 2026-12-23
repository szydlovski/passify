package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"passify/internal/spec"
)

// fakeAPI records requests and answers a tiny slice of Passify's API.
type fakeAPI struct {
	mu      sync.Mutex
	reqs    []string          // "METHOD path?query"
	bodies  map[string]string // last body per "METHOD path"
	actors  []string
	opPolls int
}

const svcJSON = `{"id":"svc_1","project":"demos","environment":"production","name":"redis","kind":"app",
 "revision":3,"deployedRevision":3,"desired":"running","pendingChanges":false,
 "status":{"state":"running","running":1,"total":1},
 "connection":"postgres://app:s3cretpw@db:5432/app",
 "spec":{"kind":"app","image":"redis:7","env":{"REDIS_PASSWORD":"hunter2","MODE":"x"},
  "build":{"args":{"NPM_TOKEN":"abc"}},"domains":[{"host":"r.example.dev","port":6379}]}}`

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	key := r.Method + " " + r.URL.Path
	f.reqs = append(f.reqs, key+"?"+r.URL.RawQuery)
	if f.bodies == nil {
		f.bodies = map[string]string{}
	}
	f.bodies[key] = string(b)
	f.actors = append(f.actors, r.Header.Get("X-Passify-Actor"))
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer test-token" {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"code":"unauthorized","message":"not signed in","hint":"send Authorization: Bearer <token>"}}`)
		return
	}
	switch key {
	case "GET /api/v1/services":
		io.WriteString(w, "["+svcJSON+"]")
	case "GET /api/v1/projects":
		io.WriteString(w, `[{"id":"prj_1","name":"demos","environments":[{"name":"production"}]}]`)
	case "GET /api/v1/projects/demos/variables":
		io.WriteString(w, `{"environments":["production"],"variables":[],"needed":[{"environment":"production","name":"STRIPE_KEY"}]}`)
	case "GET /api/v1/operations":
		io.WriteString(w, `[]`)
	case "GET /api/v1/services/demos.production.redis", "GET /api/v1/services/svc_1":
		io.WriteString(w, svcJSON)
	case "GET /api/v1/services/demos.production.missing":
		w.WriteHeader(404)
		io.WriteString(w, `{"error":{"code":"not_found","message":"not found","hint":"list services first"}}`)
	case "POST /api/v1/services/demos.production.redis/plan":
		io.WriteString(w, `{"effect":"restart","changes":[{"path":"env.MODE","from":"••••","to":"••••","op":"change"}]}`)
	case "POST /api/v1/services/demos.production.redis/restart":
		w.WriteHeader(202)
		io.WriteString(w, `{"id":"op_1","kind":"restart","state":"queued","actor":"Claude via MCP"}`)
	case "GET /api/v1/operations/op_1":
		f.mu.Lock()
		f.opPolls++
		state := "running"
		if f.opPolls >= 2 {
			state = "succeeded"
		}
		f.mu.Unlock()
		io.WriteString(w, `{"id":"op_1","kind":"restart","state":"`+state+`","actor":"Claude via MCP"}`)
	case "GET /api/v1/operations/op_2":
		io.WriteString(w, `{"id":"op_2","kind":"deploy","state":"running","steps":[{"name":"Fetch source","state":"succeeded"},{"name":"Build image","state":"running"},{"name":"Health check","state":"pending"}]}`)
	case "GET /api/v1/operations/op_2/logs":
		io.WriteString(w, `[{"seq":1,"ts":"t","line":"#5 RUN npm ci"}]`)
	case "GET /api/v1/operations/op_1/logs":
		io.WriteString(w, `[{"seq":1,"ts":"t","line":"stopping"},{"seq":2,"ts":"t","line":"started"}]`)
	case "PUT /api/v1/projects/demos/variables":
		io.WriteString(w, `{"environments":["production"],"variables":[]}`)
	case "GET /api/v1/projects/demos":
		io.WriteString(w, `{"project":{"name":"demos","environments":[{"name":"production"}]}}`)
	case "POST /api/v1/services":
		w.WriteHeader(201)
		io.WriteString(w, `{"service":{"id":"svc_9","name":"cms"}}`)
	case "PUT /api/v1/services/demos.production.redis/spec":
		io.WriteString(w, `{"service":{"id":"svc_1","project":"demos","environment":"production","name":"redis"}}`)
	case "GET /api/v1/backups":
		io.WriteString(w, `{"apps":{"running":"20261223-030000","services":[{"serviceId":"svc_1","service":"demos.production.redis","kind":"database","policy":null}]}}`)
	case "GET /api/v1/storage":
		io.WriteString(w, `{"locations":[{"id":"st_1","name":"NAS"},{"id":"st_2","name":"Cloud"}]}`)
	case "GET /api/v1/dns":
		io.WriteString(w, `{"connections":[],"address":{"ipv4":"1.2.3.4"},"hosts":[{"host":"r.example.dev","serviceId":"svc_1","state":"ok"},{"host":"other.dev","serviceId":"svc_2","state":"conflict"}]}`)
	default:
		w.WriteHeader(404)
		io.WriteString(w, `{"error":{"code":"not_found","message":"no route `+key+`"}}`)
	}
}

func (f *fakeAPI) did(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.reqs {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

func setup(t *testing.T) (*sdk.ClientSession, *fakeAPI) {
	t.Helper()
	return setupWait(t, 0)
}

func setupWait(t *testing.T, maxWait time.Duration) (*sdk.ClientSession, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{}
	hs := httptest.NewServer(api)
	t.Cleanup(hs.Close)

	srv := sdk.NewServer(&sdk.Implementation{Name: "passify", Version: Version}, nil)
	(&tools{c: &Client{BaseURL: hs.URL, Token: "test-token"}, poll: 5 * time.Millisecond, maxWait: maxWait}).register(srv)
	st, ct := sdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, api
}

func call(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestToolList(t *testing.T) {
	cs, _ := setup(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*sdk.Tool{}
	for _, tl := range res.Tools {
		byName[tl.Name] = tl
	}
	if len(res.Tools) > 15 {
		t.Errorf("%d tools; the plan caps the MCP at 15", len(res.Tools))
	}
	for _, n := range []string{"overview", "get_service", "create_service", "update_spec", "deploy", "service_action",
		"get_operation", "service_logs", "variables", "domains", "backups", "delete_service",
		"find_operations", "call_operation", "run_script"} {
		if byName[n] == nil {
			t.Errorf("missing tool %s", n)
		}
	}
	for _, n := range []string{"delete_service", "call_operation", "run_script"} {
		tl := byName[n]
		if tl == nil || tl.Annotations == nil || tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint {
			t.Errorf("%s must carry destructiveHint", n)
		}
	}
	if a := byName["get_service"].Annotations; a == nil || !a.ReadOnlyHint {
		t.Error("get_service should be read-only")
	}
}

func TestOverviewSendsActorAndToken(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "overview", nil)
	if isErr {
		t.Fatal(out)
	}
	for _, want := range []string{`"service": "demos.production.redis"`, `"state": "running"`, `"source": "redis:7"`, "r.example.dev", "needs input STRIPE_KEY"} {
		if !strings.Contains(out, want) {
			t.Errorf("overview output lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Error("overview leaked an env value")
	}
	for _, a := range api.actors {
		if a != DefaultActor {
			t.Errorf("actor header = %q", a)
		}
	}
}

func TestGetServiceHidesSecrets(t *testing.T) {
	cs, _ := setup(t)
	out, isErr := call(t, cs, "get_service", map[string]any{"service": "demos.production.redis"})
	if isErr {
		t.Fatal(out)
	}
	for _, leak := range []string{"hunter2", "s3cretpw", `"abc"`} {
		if strings.Contains(out, leak) {
			t.Errorf("secret %s leaked:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, `"REDIS_PASSWORD": "<hidden>"`) || !strings.Contains(out, "postgres://app:<hidden>@db") {
		t.Errorf("expected hidden markers:\n%s", out)
	}
}

func TestUpdateSpecPlansWithoutApplying(t *testing.T) {
	cs, api := setup(t)
	spec := map[string]any{"kind": "app", "image": "redis:7", "env": map[string]any{"REDIS_PASSWORD": Hidden, "MODE": "y"}}
	out, isErr := call(t, cs, "update_spec", map[string]any{"service": "demos.production.redis", "spec": spec})
	if isErr {
		t.Fatal(out)
	}
	if !strings.Contains(out, `"effect": "restart"`) || !strings.Contains(out, `"applied": false`) {
		t.Errorf("plan missing:\n%s", out)
	}
	if api.did("PUT ") {
		t.Error("update_spec without apply must not save")
	}
	// The stored secret went to the plan in place of <hidden>, and the
	// agent never saw it.
	var body struct {
		Spec struct {
			Env map[string]string `json:"env"`
		} `json:"spec"`
	}
	json.Unmarshal([]byte(api.bodies["POST /api/v1/services/demos.production.redis/plan"]), &body)
	if body.Spec.Env["REDIS_PASSWORD"] != "hunter2" || body.Spec.Env["MODE"] != "y" {
		t.Errorf("plan body env = %v", body.Spec.Env)
	}
}

func TestUpdateSpecRejectsUnknownHidden(t *testing.T) {
	cs, api := setup(t)
	spec := map[string]any{"kind": "app", "image": "redis:7", "env": map[string]any{"NEW_KEY": Hidden}}
	out, isErr := call(t, cs, "update_spec", map[string]any{"service": "demos.production.redis", "spec": spec})
	if !isErr || !strings.Contains(out, "env.NEW_KEY") {
		t.Errorf("want an error naming env.NEW_KEY, got %v %s", isErr, out)
	}
	if api.did("POST /api/v1/services/demos.production.redis/plan") {
		t.Error("must not plan with an unresolved <hidden>")
	}
}

func TestRestartAndWait(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "service_action", map[string]any{"service": "demos.production.redis", "action": "restart", "wait": true})
	if isErr {
		t.Fatal(out)
	}
	if !strings.Contains(out, `"state": "succeeded"`) || !strings.Contains(out, "started") {
		t.Errorf("want final state and log tail:\n%s", out)
	}
	if api.opPolls < 2 {
		t.Errorf("polled %d times", api.opPolls)
	}
	if out, isErr := call(t, cs, "service_action", map[string]any{"service": "x.y.z", "action": "explode"}); !isErr {
		t.Errorf("bad action accepted: %s", out)
	}
}

func TestWaitCapReturnsProgress(t *testing.T) {
	cs, _ := setupWait(t, 50*time.Millisecond)
	start := time.Now()
	out, isErr := call(t, cs, "get_operation", map[string]any{"operation": "op_2", "wait": true, "timeoutSeconds": 600})
	if isErr {
		t.Fatal(out)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("waited %s past the cap", time.Since(start))
	}
	for _, want := range []string{`"waitTimedOut": true`, "step 2 of 3: Build image", `operation=\"op_2\" and wait=true again`, "npm ci"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDeleteNeedsConfirmation(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "delete_service", map[string]any{"service": "svc_1", "confirm": "demos.production.other"})
	if !isErr || !strings.Contains(out, "demos.production.redis") {
		t.Errorf("want confirmation error, got %v %s", isErr, out)
	}
	if api.did("DELETE ") {
		t.Error("deleted without a matching confirmation")
	}
}

func TestAPIErrorsCarryHint(t *testing.T) {
	cs, _ := setup(t)
	out, isErr := call(t, cs, "get_service", map[string]any{"service": "demos.production.missing"})
	if !isErr || !strings.Contains(out, "not_found") || !strings.Contains(out, "list services first") {
		t.Errorf("got %v %s", isErr, out)
	}
}

func TestDomainsForService(t *testing.T) {
	cs, _ := setup(t)
	out, isErr := call(t, cs, "domains", map[string]any{"service": "demos.production.redis"})
	if isErr {
		t.Fatal(out)
	}
	if !strings.Contains(out, "r.example.dev") || strings.Contains(out, "other.dev") {
		t.Errorf("domains not filtered to the service:\n%s", out)
	}
}

func TestCallOperationRedactsAndBlocksStreams(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "call_operation", map[string]any{"operation": "services.get", "args": map[string]any{"id": "svc_1"}})
	if isErr || strings.Contains(out, "hunter2") || !strings.Contains(out, Hidden) {
		t.Errorf("call_operation: %v %s", isErr, out)
	}
	if out, isErr := call(t, cs, "call_operation", map[string]any{"operation": "events"}); !isErr {
		t.Errorf("call_operation should refuse the events stream: %s", out)
	}
	if out, isErr := call(t, cs, "call_operation", map[string]any{"operation": "services.logs"}); !isErr || !strings.Contains(out, "needs id") {
		t.Errorf("want missing parameter error, got %s", out)
	}
	// Path parameters are escaped, so "../" can't climb out of the route.
	call(t, cs, "call_operation", map[string]any{"operation": "services.get", "args": map[string]any{"id": "../system"}})
	if api.did("GET /api/v1/system") {
		t.Error("a path parameter escaped its route")
	}
	if out, isErr := call(t, cs, "call_operation", map[string]any{"operation": "dns.takeover", "body": map[string]any{"host": "x.dev"}}); !isErr || !strings.Contains(out, "confirm") {
		t.Errorf("destructive operation ran without confirm: %s", out)
	}
	if api.did("POST /api/v1/dns/takeover") {
		t.Error("takeover was sent")
	}
	call(t, cs, "call_operation", map[string]any{"operation": "services.logs", "args": map[string]any{"id": "svc_1", "tail": 5}})
	if !api.did("GET /api/v1/services/svc_1/logs?tail=5") {
		t.Errorf("args should become query parameters: %v", api.reqs)
	}
}

func TestRunScript(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "run_script", map[string]any{"script": `
		const s = api.call("services.get", {id: "demos.production.redis"});
		console.log("state", s.status.state);
		const op = api.call("services.restart", {id: s.id === "svc_1" ? "demos.production.redis" : "nope"});
		const done = api.wait(op);
		return {env: s.spec.env, final: done.state, ops: api.find("rollback").length > 0};`})
	if isErr {
		t.Fatal(out)
	}
	for _, want := range []string{`"state running"`, `"final": "succeeded"`, `"REDIS_PASSWORD": "<hidden>"`, `"ops": true`, `"calls": 3`} {
		if !strings.Contains(out, want) {
			t.Errorf("run_script output lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Error("a secret leaked through a script")
	}
	if !api.did("POST /api/v1/services/demos.production.redis/restart") {
		t.Error("restart not sent")
	}

	out, isErr = call(t, cs, "run_script", map[string]any{"script": `api.call("dns.takeover", {}, {host: "x.dev"})`})
	if !isErr || !strings.Contains(out, "destructive") {
		t.Errorf("destructive call in a script ran: %s", out)
	}
	out, isErr = call(t, cs, "run_script", map[string]any{"script": `while (true) {}`, "timeoutSeconds": 1})
	if !isErr || !strings.Contains(out, "time limit") {
		t.Errorf("endless script: %v %s", isErr, out)
	}
	out, isErr = call(t, cs, "run_script", map[string]any{"script": `api.call("services.get", {id: "demos.production.missing"})`})
	if !isErr || !strings.Contains(out, "not_found") {
		t.Errorf("API errors should throw: %s", out)
	}
}

func TestRedactKeepsShape(t *testing.T) {
	in := map[string]any{"spec": map[string]any{"env": map[string]any{"A": "1", "B": ""}, "build": map[string]any{"args": map[string]any{"X": "y"}}},
		"hasToken": true, "token": "zzz", "items": []any{map[string]any{"password": "p"}}}
	out, _ := json.Marshal(Redact(in))
	s := string(out)
	for _, leak := range []string{`"1"`, `"y"`, "zzz", `"p"`} {
		if strings.Contains(s, leak) {
			t.Errorf("leak %s in %s", leak, s)
		}
	}
	if !strings.Contains(s, `"B":""`) || !strings.Contains(s, `"hasToken":true`) {
		t.Errorf("shape changed: %s", s)
	}
}

func TestUpdateSpecPatchAndGenerate(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "update_spec", map[string]any{"service": "demos.production.redis", "apply": true,
		"patch":    map[string]any{"env": map[string]any{"MODE": "y", "NEW": "1"}, "build": nil},
		"generate": map[string]any{"SIGNING_KEY": "ed25519"}})
	if isErr {
		t.Fatal(out)
	}
	var body struct {
		Spec map[string]any `json:"spec"`
	}
	json.Unmarshal([]byte(api.bodies["PUT /api/v1/services/demos.production.redis/spec"]), &body)
	env, _ := body.Spec["env"].(map[string]any)
	want := map[string]any{"REDIS_PASSWORD": "hunter2", "MODE": "y", "NEW": "1",
		"SIGNING_KEY": "${{env.SIGNING_KEY}}", "SIGNING_KEY_PUBLIC": "${{env.SIGNING_KEY_PUBLIC}}"}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("env[%s] = %v, want %v", k, env[k], v)
		}
	}
	if _, ok := body.Spec["build"]; ok || body.Spec["image"] != "redis:7" {
		t.Errorf("patch: %v", body.Spec)
	}
	gen := api.bodies["PUT /api/v1/projects/demos/variables"]
	if !strings.Contains(gen, `"generate":{"production":{"SIGNING_KEY":"ed25519"}}`) {
		t.Errorf("generate body = %s", gen)
	}
	if !strings.Contains(out, "SIGNING_KEY_PUBLIC") || strings.Contains(out, "PRIVATE KEY") {
		t.Errorf("answer:\n%s", out)
	}
}

func TestCreateServiceGenerates(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "create_service", map[string]any{"project": "demos", "name": "cms",
		"spec":     map[string]any{"kind": "app", "image": "x:1", "env": map[string]any{"CMS_SECRET": "keep"}},
		"generate": map[string]any{"CMS_SECRET": "base64:32", "OTHER": "hex:64"}})
	if isErr {
		t.Fatal(out)
	}
	var body struct {
		Spec struct {
			Env map[string]string `json:"env"`
		} `json:"spec"`
	}
	json.Unmarshal([]byte(api.bodies["POST /api/v1/services"]), &body)
	if body.Spec.Env["CMS_SECRET"] != "keep" || body.Spec.Env["OTHER"] != "${{env.OTHER}}" {
		t.Errorf("env = %v", body.Spec.Env)
	}
	if out, isErr := call(t, cs, "create_service", map[string]any{"project": "demos", "name": "cms2",
		"spec": map[string]any{"kind": "app", "image": "x:1"}, "generate": map[string]any{"K": "rsa:1024"}}); !isErr {
		t.Errorf("bad recipe accepted: %s", out)
	}
}

func TestOverviewFlagsMissingBackups(t *testing.T) {
	cs, _ := setup(t)
	out, _ := call(t, cs, "overview", nil)
	if !strings.Contains(out, "demos.production.redis (database) has no backups") {
		t.Errorf("no backup nudge:\n%s", out)
	}
}

func TestGuideTopics(t *testing.T) {
	cs, _ := setup(t)
	out, _ := call(t, cs, "find_operations", map[string]any{"topic": "?"})
	if !strings.Contains(out, "variables") {
		t.Fatal(out)
	}
	out, _ = call(t, cs, "find_operations", map[string]any{"topic": "buckets"})
	if !strings.Contains(out, "secretAccessKey") {
		t.Fatal(out)
	}
	if len(instructions) > 2000 {
		t.Errorf("instructions are %d bytes; clients cut long ones off, move details to the guide", len(instructions))
	}
}

func TestMergePatch(t *testing.T) {
	got := MergePatch(map[string]any{"a": map[string]any{"b": 1, "c": 2}, "d": []any{1}, "e": 1},
		map[string]any{"a": map[string]any{"b": nil, "x": 3}, "d": []any{2}, "e": nil})
	b, _ := json.Marshal(got)
	if string(b) != `{"a":{"c":2,"x":3},"d":[2]}` {
		t.Fatal(string(b))
	}
}

// The backups tool takes storage locations by name, and keeps what a
// service's policy says about them.
func TestBackupStorageByName(t *testing.T) {
	cs, _ := setup(t)
	if out, bad := call(t, cs, "backups", nil); bad {
		t.Errorf("while a backup runs: %s", out)
	}
	hs := httptest.NewServer(&fakeAPI{})
	defer hs.Close()
	tl := &tools{c: &Client{BaseURL: hs.URL, Token: "test-token"}}
	got, err := tl.backupTargets(t.Context(), []string{"cloud", "NAS"}, map[string]any{"targets": []any{map[string]any{"storage": "st_1", "keepDays": 9}}})
	b, _ := json.Marshal(got)
	if err != nil || string(b) != `[{"storage":"st_2"},{"keepDays":9,"storage":"st_1"}]` {
		t.Errorf("%s %v", b, err)
	}
	for in, want := range map[string]string{"default": "null", "local": "[]"} {
		got, err := tl.backupTargets(t.Context(), []string{in}, nil)
		if b, _ := json.Marshal(got); err != nil || string(b) != want {
			t.Errorf("%s: %s %v", in, b, err)
		}
	}
	if _, err := tl.backupTargets(t.Context(), []string{"Tape"}, nil); err == nil || !strings.Contains(err.Error(), "NAS, Cloud") {
		t.Error(err)
	}
}

// Response headers aren't secret, whatever their name, and a placeholder is
// never saved as a value.
func TestHiddenNeverSaved(t *testing.T) {
	src := `{"kind":"static","domains":[{"host":"a.dev","headers":{"X-CSRF-Token-Mode":"strict"}}],"static":{"headers":{"X-Secret-Santa":"yes"}}}`
	if out := string(RedactJSON([]byte(src))); strings.Contains(out, Hidden) {
		t.Errorf("headers are hidden: %s", out)
	}
	var next map[string]any
	_ = json.Unmarshal([]byte(`{"domains":[{"host":"a.dev","headers":{"X-A":"<hidden>"}}]}`), &next)
	if err := RestoreHidden(next, map[string]any{}); err == nil || !strings.Contains(err.Error(), "domains[0].headers.X-A") {
		t.Errorf("a placeholder with nothing behind it: %v", err)
	}
	var seen map[string]any
	_ = json.Unmarshal([]byte(`{"env":{"A":"<hidden>"}}`), &next)
	_ = json.Unmarshal([]byte(`{"env":{"A":"<hidden>"},"domains":[{"headers":{"X-A":"<hidden>"}}]}`), &seen)
	if err := RestoreHidden(next, seen); err != nil {
		t.Errorf("a read-only sign-in's spec: %v", err)
	}
}

func TestGuideNamesRealEngines(t *testing.T) {
	list := regexp.MustCompile(`engine: ([a-z|]+), version`).FindStringSubmatch(guideTopics["databases"])
	if list == nil {
		t.Fatal("the guide lists no engines")
	}
	for _, e := range strings.Split(list[1], "|") {
		sp := spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: e, Version: "8"}}
		sp.Normalize("db")
		if err := sp.Validate(); err != nil {
			t.Errorf("%s: %v", e, err)
		}
	}
}
