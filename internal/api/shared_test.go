package api

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/stack"
)

func TestSharedDatabaseSpec(t *testing.T) {
	s, _ := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	s.runner = ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	create := func(env string) (int, map[string]any) {
		return call(t, s, func(s *Server) handler { return s.createService }, "POST", "/",
			`{"project":"shop","environment":"`+env+`","name":"db","spec":{"kind":"database","database":{"engine":"postgres","shared":true,"database":"mine","user":"postgres"}}}`, nil)
	}
	if code, out := create("production"); code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	if code, out := create("development"); code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	prod, _ := s.loadService(ctx, "shop.production.db")
	dev, _ := s.loadService(ctx, "shop.development.db")
	d := prod.Spec.Database
	// Passify names it, whatever was asked, uniquely per service.
	if !strings.HasPrefix(d.Database, "db_") || d.User != d.Database || d.Database == dev.Spec.Database.Database {
		t.Fatalf("names: %+v / %+v", d, dev.Spec.Database)
	}
	if d.Version != spec.SharedPostgresVersion || d.Connections != spec.SharedConnections || d.Password == "" || len(prod.Spec.Volumes) != 0 {
		t.Fatalf("defaults: %+v volumes %v", d, prod.Spec.Volumes)
	}
	view := s.view(prod, nil)
	if !strings.Contains(view.Connection, "@"+spec.SharedPostgresHost+":5432/"+d.Database) {
		t.Fatalf("connection %q", view.Connection)
	}
	put := func(body string) (int, map[string]any) {
		return call(t, s, func(s *Server) handler { return s.putSpec }, "PUT", "/", body, map[string]string{"id": prod.ID})
	}
	// Edits keep the names; the cap can change.
	if code, out := put(`{"spec":{"kind":"database","database":{"engine":"postgres","shared":true,"database":"other","connections":5}}}`); code != 200 {
		t.Fatalf("update: %d %v", code, out)
	}
	prod, _ = s.loadService(ctx, prod.ID)
	if prod.Spec.Database.Database != d.Database || prod.Spec.Database.Connections != 5 || prod.Spec.Database.Password != d.Password {
		t.Fatalf("after update: %+v", prod.Spec.Database)
	}
	// It can't turn dedicated, or the other way round.
	if code, _ := put(`{"spec":{"kind":"database","database":{"engine":"postgres","version":"17"}}}`); code != 422 {
		t.Fatalf("switch to dedicated: %d", code)
	}
	for _, bad := range []string{
		`{"engine":"mysql","shared":true,"version":"8.4"}`,
		`{"engine":"postgres","shared":true,"databases":[{"name":"crm"}]}`,
	} {
		code, _ := call(t, s, func(s *Server) handler { return s.createService }, "POST", "/",
			`{"project":"shop","name":"bad","spec":{"kind":"database","database":`+bad+`}}`, nil)
		if code != 422 {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	// A stack file leaves out what Passify picks.
	f, _ := stack.Export("shop", []stack.Named{{Name: "db", Spec: prod.Spec}}, nil)
	raw := string(f.Services["db"])
	if strings.Contains(raw, d.Database) || !strings.Contains(raw, `"shared":true`) {
		t.Fatalf("exported %s", raw)
	}
}
