package api

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"passify/internal/engine"
	"passify/internal/ops"
)

// 1.3.1: create_service reports references that don't resolve, bucket
// spec names work as reference fields, and key pairs are generated.
func TestCreateReportsBrokenReferences(t *testing.T) {
	s, p := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	s.runner = ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	create := func(body string) (int, map[string]any) {
		return call(t, s, func(s *Server) handler { return s.createService }, "POST", "/", body, nil)
	}
	if code, out := create(`{"project":"shop","name":"files","spec":{"kind":"bucket"}}`); code != 201 {
		t.Fatalf("bucket: %d %v", code, out)
	}
	code, out := create(`{"project":"shop","name":"cms","deploy":true,"spec":{"kind":"app","image":"x:1","env":{
		"A":"${{files.accessKey}}","B":"${{files.secretKey}}","C":"${{files.nope}}","D":"${{db.url}}"}}}`)
	if code != 201 {
		t.Fatalf("cms: %d %v", code, out)
	}
	broken, _ := out["brokenReferences"].([]any)
	if len(broken) != 2 || !strings.Contains(broken[0].(string), "C: ${{files.nope}}") || !strings.Contains(broken[1].(string), "no service \"db\"") {
		t.Fatalf("broken = %v", out["brokenReferences"])
	}
	if out["operation"] != nil || out["deploySkipped"] == nil {
		t.Fatalf("deployed with broken references: %v", out)
	}
	// Git services deploy on push unless the spec turns it off, and say so.
	if code, out := create(`{"project":"shop","name":"site","spec":{"kind":"app","git":{"repo":"o/r"}}}`); code != 201 || out["warnings"] != nil {
		t.Fatalf("git app: %d %v", code, out)
	}
	if v, _ := s.loadService(ctx, "shop.production.site"); !v.Spec.AutoDeploy {
		t.Fatal("autoDeploy not on by default")
	}
	code, out = create(`{"project":"shop","name":"site2","spec":{"kind":"app","git":{"repo":"o/r"},"autoDeploy":false}}`)
	if ws, _ := out["warnings"].([]any); code != 201 || len(ws) != 1 || !strings.Contains(ws[0].(string), "won't deploy") {
		t.Fatalf("autoDeploy off: %d %v", code, out)
	}
	v, _ := s.loadService(ctx, "shop.production.files")
	if got := v.Spec.RefFields(v.Name); len(got) == 0 || got[2] != "${{files.accessKeyId}}" {
		t.Fatalf("provides = %v", got)
	}
	ref := map[string]string{"ref": p.Name}
	if code, out := call(t, s, func(s *Server) handler { return s.putProjectVars }, "PUT", "/",
		`{"generate":{"production":{"JWT":"ed25519"}}}`, ref); code != 200 {
		t.Fatalf("keypair: %d %v", code, out)
	}
	ev, _ := s.st.EnvVars(ctx, p.Environments[0].ID)
	for _, e := range p.Environments {
		if e.Name == "production" {
			ev, _ = s.st.EnvVars(ctx, e.ID)
		}
	}
	if !strings.Contains(ev.Vars["JWT"], "PRIVATE KEY") || !strings.Contains(ev.Vars["JWT_PUBLIC"], "PUBLIC KEY") {
		t.Fatalf("keypair vars: %v", len(ev.Vars))
	}
}
