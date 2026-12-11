package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

func varsServer(t *testing.T) (*Server, store.Project) {
	t.Helper()
	s := testServer(t)
	s.hub = ops.NewHub()
	ctx := context.Background()
	p, err := s.st.CreateProject(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.CreateEnvironment(ctx, p.ID, "development"); err != nil {
		t.Fatal(err)
	}
	p, _ = s.st.Project(ctx, p.ID)
	prod := p.Environments[0]
	for _, e := range p.Environments {
		if e.Name == "production" {
			prod = e
		}
	}
	_, err = s.st.CreateService(ctx, prod.ID, "web", "t", &spec.Service{Kind: spec.KindApp, Image: "nginx",
		Env: map[string]string{"STRIPE_KEY": "${{env.STRIPE_KEY}}", "LOCAL": "sk_live_1"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, p
}

func call(t *testing.T, s *Server, fn func(*Server) handler, method, path, body string, vals map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range vals {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	s.wrap(fn(s)).ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

type handler = func(http.ResponseWriter, *http.Request) error

func TestRequiredInputsBlockDeploy(t *testing.T) {
	s, p := varsServer(t)
	ctx := context.Background()
	ref := map[string]string{"ref": "shop"}

	code, _ := call(t, s, func(s *Server) handler { return s.putInput }, "PUT", "/", `{"description":"Stripe secret key"}`, map[string]string{"ref": "shop", "name": "STRIPE_KEY"})
	if code != 200 {
		t.Fatalf("putInput: %d", code)
	}
	_, grid := call(t, s, func(s *Server) handler { return s.getProjectVars }, "GET", "/", "", ref)
	needed := grid["needed"].([]any)
	if len(needed) != 1 || needed[0].(map[string]any)["name"] != "STRIPE_KEY" || needed[0].(map[string]any)["environment"] != "production" {
		t.Fatalf("needed = %v", needed)
	}

	v, _ := s.loadService(ctx, "shop.production.web")
	sp, _ := s.st.Spec(ctx, v.ID, v.Revision)
	missing, err := s.missingInputs(ctx, v, sp)
	if err != nil || len(missing) != 1 || missing[0] != "STRIPE_KEY" {
		t.Fatalf("missing = %v, %v", missing, err)
	}

	code, out := call(t, s, func(s *Server) handler { return s.putProjectVars }, "PUT", "/", `{"values":{"production":{"STRIPE_KEY":"sk_live_secret"}}}`, ref)
	if code != 200 {
		t.Fatalf("putProjectVars: %d %v", code, out)
	}
	if rd := out["redeploy"].([]any); len(rd) != 1 || rd[0] != "shop.production.web" {
		t.Fatalf("redeploy = %v", rd)
	}
	if missing, _ := s.missingInputs(ctx, v, sp); len(missing) != 0 {
		t.Fatalf("still missing %v", missing)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "sk_live_secret") {
		t.Fatal("answer reveals a value")
	}
	_ = p
}

func TestTransferVars(t *testing.T) {
	s, _ := varsServer(t)
	ctx := context.Background()
	ref := map[string]string{"ref": "shop"}
	transfer := func(body string) (int, map[string]any) {
		return call(t, s, func(s *Server) handler { return s.transferVars }, "POST", "/", body, ref)
	}

	// promote: the value moves up, the service keeps a reference.
	if code, out := transfer(`{"mode":"promote","from":{"environment":"production","service":"web"},"names":["LOCAL"]}`); code != 200 {
		t.Fatalf("promote: %d %v", code, out)
	}
	v, _ := s.loadService(ctx, "shop.production.web")
	if v.Spec.Env["LOCAL"] != "${{env.LOCAL}}" {
		t.Fatalf("service kept %q", v.Spec.Env["LOCAL"])
	}
	p, _ := s.st.Project(ctx, "shop")
	var prod, dev store.Environment
	for _, e := range p.Environments {
		if e.Name == "production" {
			prod = e
		} else {
			dev = e
		}
	}
	ev, _ := s.st.EnvVars(ctx, prod.ID)
	if ev.Vars["LOCAL"] != "sk_live_1" {
		t.Fatalf("shared = %v", ev.Vars)
	}

	// copy between environments, and names only as inputs.
	if code, out := transfer(`{"mode":"copy","from":{"environment":"production"},"to":{"environment":"development"}}`); code != 200 {
		t.Fatalf("copy: %d %v", code, out)
	}
	ev, _ = s.st.EnvVars(ctx, dev.ID)
	if ev.Vars["LOCAL"] != "sk_live_1" {
		t.Fatalf("dev = %v", ev.Vars)
	}
	_, out := call(t, s, func(s *Server) handler { return s.getProjectVars }, "GET", "/", "", ref)
	for _, row := range out["variables"].([]any) {
		r := row.(map[string]any)
		if r["name"] == "LOCAL" {
			c := r["cells"].(map[string]any)
			if c["production"].(map[string]any)["fingerprint"] != c["development"].(map[string]any)["fingerprint"] {
				t.Fatal("equal values must share a fingerprint")
			}
		}
	}

	// copy refuses to overwrite a different value unless asked.
	_, _ = call(t, s, func(s *Server) handler { return s.putProjectVars }, "PUT", "/", `{"values":{"development":{"LOCAL":"sk_test"}}}`, ref)
	_, out = transfer(`{"mode":"copy","from":{"environment":"production"},"to":{"environment":"development"},"names":["LOCAL"]}`)
	if res := out["result"].(map[string]any); len(res["done"].([]any)) != 0 {
		t.Fatalf("overwrote: %v", res)
	}

	// link adds a reference to a service.
	if code, out := transfer(`{"mode":"link","to":{"environment":"production","service":"web"},"names":["LOCAL"],"rename":"API_KEY"}`); code != 200 {
		t.Fatalf("link: %d %v", code, out)
	}
	v, _ = s.loadService(ctx, "shop.production.web")
	if v.Spec.Env["API_KEY"] != "${{env.LOCAL}}" {
		t.Fatalf("link wrote %q", v.Spec.Env["API_KEY"])
	}

	// move between services removes it from the source.
	_, _ = s.st.CreateService(ctx, dev.ID, "web", "t", &spec.Service{Kind: spec.KindApp, Image: "nginx"})
	if code, out := transfer(`{"mode":"move","from":{"environment":"production","service":"web"},"to":{"environment":"development","service":"web"},"names":["API_KEY"]}`); code != 200 {
		t.Fatalf("move: %d %v", code, out)
	}
	v, _ = s.loadService(ctx, "shop.production.web")
	w, _ := s.loadService(ctx, "shop.development.web")
	if _, ok := v.Spec.Env["API_KEY"]; ok || w.Spec.Env["API_KEY"] != "${{env.LOCAL}}" {
		t.Fatalf("move: prod=%v dev=%v", v.Spec.Env, w.Spec.Env)
	}

	if code, _ := transfer(`{"mode":"promote","from":{"environment":"production"},"to":{"environment":"production","service":"web"},"names":["X"]}`); code != 422 {
		t.Fatalf("bad promote: %d", code)
	}
}
