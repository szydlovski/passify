package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeAPI records requests and answers a tiny slice of Passify's API.
type fakeAPI struct {
	mu       sync.Mutex
	reqs     []string          // "METHOD path?query"
	bodies   map[string]string // last body per "METHOD path"
	actors   []string
	opPolls  int
	failAuth bool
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
	case "GET /api/v1/operations/op_1/logs":
		io.WriteString(w, `[{"seq":1,"ts":"t","line":"stopping"},{"seq":2,"ts":"t","line":"started"}]`)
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
	api := &fakeAPI{}
	hs := httptest.NewServer(api)
	t.Cleanup(hs.Close)

	srv := sdk.NewServer(&sdk.Implementation{Name: "passify", Version: Version}, nil)
	(&tools{c: &Client{BaseURL: hs.URL, Token: "test-token"}, poll: 5 * time.Millisecond}).register(srv)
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
	for _, n := range []string{"list_projects", "list_services", "get_service", "create_service", "update_spec", "deploy",
		"service_lifecycle", "rollback", "get_operation", "service_logs", "service_stats", "domains",
		"delete_service", "dns_takeover", "search_api", "call_api"} {
		if byName[n] == nil {
			t.Errorf("missing tool %s", n)
		}
	}
	for _, n := range []string{"delete_service", "dns_takeover", "call_api"} {
		tl := byName[n]
		if tl == nil || tl.Annotations == nil || tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint {
			t.Errorf("%s must carry destructiveHint", n)
		}
		if tl != nil && !strings.Contains(tl.Description, "DESTRUCTIVE") {
			t.Errorf("%s description must say it is destructive", n)
		}
	}
	if a := byName["get_service"].Annotations; a == nil || !a.ReadOnlyHint {
		t.Error("get_service should be read-only")
	}
}

func TestListServicesSendsActorAndToken(t *testing.T) {
	cs, api := setup(t)
	out, isErr := call(t, cs, "list_services", nil)
	if isErr {
		t.Fatal(out)
	}
	for _, want := range []string{`"service": "demos.production.redis"`, `"state": "running"`, `"source": "redis:7"`, "r.example.dev"} {
		if !strings.Contains(out, want) {
			t.Errorf("list_services output lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Error("list_services leaked an env value")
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
	out, isErr := call(t, cs, "service_lifecycle", map[string]any{"service": "demos.production.redis", "action": "restart", "wait": true})
	if isErr {
		t.Fatal(out)
	}
	if !strings.Contains(out, `"state": "succeeded"`) || !strings.Contains(out, "started") {
		t.Errorf("want final state and log tail:\n%s", out)
	}
	if api.opPolls < 2 {
		t.Errorf("polled %d times", api.opPolls)
	}
	if out, isErr := call(t, cs, "service_lifecycle", map[string]any{"service": "x.y.z", "action": "explode"}); !isErr {
		t.Errorf("bad action accepted: %s", out)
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

func TestCallRedactsAndBlocksStreams(t *testing.T) {
	cs, _ := setup(t)
	out, isErr := call(t, cs, "call_api", map[string]any{"method": "GET", "path": "/services/svc_1"})
	if isErr || strings.Contains(out, "hunter2") || !strings.Contains(out, Hidden) {
		t.Errorf("call_api: %v %s", isErr, out)
	}
	if _, isErr := call(t, cs, "call_api", map[string]any{"method": "GET", "path": "/api/v1/events"}); !isErr {
		t.Error("call_api should refuse the events stream")
	}
	if _, isErr := call(t, cs, "call_api", map[string]any{"method": "GET", "path": "/api/v1/../secrets"}); !isErr {
		t.Error("call_api should refuse '..'")
	}
}

func TestSearch(t *testing.T) {
	rs := SearchRoutes("rollback revision")
	if len(rs) == 0 || rs[0].Path != "/api/v1/services/{id}/rollback" {
		t.Errorf("rollback should rank first, got %+v", rs)
	}
	if len(SearchRoutes("")) != len(Routes) {
		t.Error("empty query should list every route")
	}
}

// TestRoutesMatchAPI keeps the search catalog in step with internal/api.
func TestRoutesMatchAPI(t *testing.T) {
	src, err := os.ReadFile("../api/api.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:h|m\.Handle|m\.HandleFunc)\("((?:GET|POST|PUT|DELETE|PATCH) /api/v1/[^"]*)"`)
	skip := map[string]bool{ // not for agents: webhooks and cookie sign-in
		"POST /api/v1/hooks/github": true, "POST /api/v1/auth/login": true, "POST /api/v1/auth/logout": true,
		"GET /api/v1/auth/oidc/start": true, "GET /api/v1/auth/oidc/callback": true,
	}
	api := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		if !skip[m[1]] {
			api[m[1]] = true
		}
	}
	ours := map[string]bool{}
	for _, r := range Routes {
		k := r.Method + " " + r.Path
		ours[k] = true
		if !api[k] {
			t.Errorf("catalog lists %s, which the API does not serve", k)
		}
	}
	for k := range api {
		if !ours[k] {
			t.Errorf("API route %s is missing from the search catalog", k)
		}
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
