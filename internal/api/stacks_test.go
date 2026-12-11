package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestStackApplyAndExport(t *testing.T) {
	s, _ := varsServer(t)
	ctx := context.Background()
	at := map[string]string{"ref": "shop", "env": "production"}
	file := `{"inputs": {"SESSION_KEY": {"description": "cookies", "generate": true}, "STRIPE_KEY": "Stripe → API keys"},
	  "services": {
	    "db": {"database": {"engine": "postgres", "version": "17"}},
	    "api": {"image": "ghcr.io/acme/api:1", "env": {"DATABASE_URL": "${{db.url}}", "SESSION_KEY": "${{env.SESSION_KEY}}"},
	            "domains": [{"host": "", "port": 8080}]}
	  }}`
	body, _ := json.Marshal(map[string]any{"file": file, "deploy": false})

	code, plan := call(t, s, func(s *Server) handler { return s.planStackHandler }, "POST", "/", string(body), at)
	if code != 200 {
		t.Fatalf("plan: %d %v", code, plan)
	}
	changes := plan["changes"].([]any)
	if len(changes) != 2 || changes[0].(map[string]any)["service"] != "db" || changes[1].(map[string]any)["action"] != "create" {
		t.Fatalf("changes %v", changes)
	}
	if un := plan["unmanaged"].([]any); len(un) != 1 || un[0] != "web" {
		t.Fatalf("unmanaged %v", un)
	}

	code, out := call(t, s, func(s *Server) handler { return s.applyStackHandler }, "POST", "/", string(body), at)
	if code != 200 {
		t.Fatalf("apply: %d %v", code, out)
	}
	_, env, _ := s.environment(ctx, "shop", "production")
	ev, _ := s.st.EnvVars(ctx, env.ID)
	if len(ev.Vars["SESSION_KEY"]) < 20 {
		t.Fatal("SESSION_KEY not generated")
	}
	if _, ok := ev.Vars["STRIPE_KEY"]; ok {
		t.Fatal("STRIPE_KEY has no value to set")
	}
	if env.Stack == nil || len(env.Stack.Managed["api"]) != 3 {
		t.Fatalf("stack %+v", env.Stack)
	}
	db, err := s.loadService(ctx, "shop.production.db")
	if err != nil || db.Spec.Database.Password == "" {
		t.Fatalf("db %v %v", db, err)
	}

	// A variable added in the panel survives the next apply; the file's
	// change lands.
	api, _ := s.loadService(ctx, "shop.production.api")
	sp := *api.Spec
	sp.Env = map[string]string{"DATABASE_URL": "${{db.url}}", "SESSION_KEY": "${{env.SESSION_KEY}}", "LOG": "debug"}
	if _, err := s.st.UpdateSpec(ctx, api.ID, api.Revision, "t", &sp); err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(map[string]any{"file": strings.Replace(file, "api:1", "api:2", 1), "deploy": false})
	if code, out := call(t, s, func(s *Server) handler { return s.applyStackHandler }, "POST", "/", string(body), at); code != 200 {
		t.Fatalf("apply 2: %d %v", code, out)
	}
	api, _ = s.loadService(ctx, "shop.production.api")
	if api.Spec.Image != "ghcr.io/acme/api:2" || api.Spec.Env["LOG"] != "debug" {
		t.Fatalf("api after apply %+v", api.Spec)
	}
	db2, _ := s.loadService(ctx, "shop.production.db")
	if db2.Revision != db.Revision || db2.Spec.Database.Password != db.Spec.Database.Password {
		t.Fatal("unchanged database got a new revision or password")
	}

	// Export: references and inputs, never values.
	code, exp := call(t, s, func(s *Server) handler { return s.exportStack }, "GET", "/", "", at)
	if code != 200 {
		t.Fatalf("export: %d", code)
	}
	text := exp["text"].(string)
	for _, leak := range []string{db.Spec.Database.Password, "sk_live_1", ev.Vars["SESSION_KEY"]} {
		if strings.Contains(text, leak) {
			t.Fatalf("export leaks %q:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "${{db.url}}") || !strings.Contains(text, "STRIPE_KEY") {
		t.Fatalf("export:\n%s", text)
	}

	// A bad file changes nothing.
	body, _ = json.Marshal(map[string]any{"file": `{"services":{"api":{"database":{"version":"17"}}}}`, "deploy": false})
	if code, _ := call(t, s, func(s *Server) handler { return s.applyStackHandler }, "POST", "/", string(body), at); code != 422 {
		t.Fatalf("kind change: %d", code)
	}
}

func TestUseTemplate(t *testing.T) {
	s, _ := varsServer(t)
	ctx := context.Background()
	code, out := call(t, s, func(s *Server) handler { return s.useTemplate }, "POST", "/",
		`{"project":"stats","deploy":false}`, map[string]string{"id": "umami"})
	if code != 201 {
		t.Fatalf("use: %d %v", code, out)
	}
	if _, err := s.loadService(ctx, "stats.production.umami"); err != nil {
		t.Fatal(err)
	}
	_, env, _ := s.environment(ctx, "stats", "production")
	if env.Stack != nil {
		t.Fatal("a template should not link the environment")
	}
	ev, _ := s.st.EnvVars(ctx, env.ID)
	if ev.Vars["APP_SECRET"] == "" {
		t.Fatal("APP_SECRET not generated")
	}
	// Twice into the same environment: the names are taken.
	code, _ = call(t, s, func(s *Server) handler { return s.useTemplate }, "POST", "/",
		`{"project":"stats","deploy":false}`, map[string]string{"id": "umami"})
	if code != 422 {
		t.Fatalf("second use: %d", code)
	}

	// Your own template.
	code, out = call(t, s, func(s *Server) handler { return s.saveTemplate }, "POST", "/",
		`{"file":{"name":"My Redis","services":{"cache":{"database":{"engine":"redis","version":"7-alpine"}}}}}`, nil)
	if code != 200 || out["id"] != "my-redis" {
		t.Fatalf("save: %d %v", code, out)
	}
	ts, _ := s.templates(ctx)
	if ts[0].ID != "my-redis" || ts[0].BuiltIn {
		t.Fatalf("templates %v", ts[0])
	}
}
