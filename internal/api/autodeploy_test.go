package api

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
)

// A service first made from an upload (no Git) that is later pointed at a
// repository deploys on push, as a service created from Git does, unless
// the change says autoDeploy:false. A Git service whose auto-deploy was
// turned off keeps it off on later edits.
func TestSwitchToGitTurnsOnAutoDeploy(t *testing.T) {
	s, p := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	s.runner = ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	env := p.Environments[0]
	mk := func(name string, sp *spec.Service) string {
		t.Helper()
		sp.Normalize(name)
		v, err := s.st.CreateService(ctx, env.ID, name, "t", sp)
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	put := func(id, body string) {
		t.Helper()
		if code, out := call(t, s, func(s *Server) handler { return s.putSpec }, "PUT", "/", body, map[string]string{"id": id}); code != 200 {
			t.Fatalf("put %s: %d %v", body, code, out)
		}
	}
	autoDeploy := func(id string) bool {
		v, err := s.loadService(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return v.Spec.AutoDeploy
	}
	gitSite := `{"spec":{"kind":"static","git":{"repo":"o/site","branch":"main"}}}`

	up := mk("site", &spec.Service{Kind: spec.KindStatic, Build: &spec.Build{Builder: spec.BuilderNone}})
	code, out := call(t, s, func(s *Server) handler { return s.planService }, "POST", "/", gitSite, map[string]string{"id": up})
	if code != 200 {
		t.Fatalf("plan: %d %v", code, out)
	}
	found := false
	for _, c := range out["changes"].([]any) {
		if c.(map[string]any)["path"] == "autoDeploy" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan doesn't show auto-deploy turning on: %v", out)
	}
	put(up, gitSite)
	if !autoDeploy(up) {
		t.Fatal("switching an uploaded site to Git left auto-deploy off")
	}

	img := mk("api", &spec.Service{Kind: spec.KindApp, Image: "x:1"})
	put(img, `{"spec":{"kind":"app","git":{"repo":"o/api"},"autoDeploy":false}}`)
	if autoDeploy(img) {
		t.Fatal("an explicit autoDeploy:false was overridden")
	}

	off := mk("www", &spec.Service{Kind: spec.KindStatic, Git: &spec.Git{Repo: "o/www"}})
	put(off, `{"spec":{"kind":"static","git":{"repo":"o/www","branch":"dev"}}}`)
	if autoDeploy(off) {
		t.Fatal("editing a Git service turned its auto-deploy back on")
	}
}
