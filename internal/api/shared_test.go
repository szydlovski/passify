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

func TestSharedBucketSpec(t *testing.T) {
	s, _ := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng, s.runner = eng, ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	create := func(name, bucket, more string) int {
		code, _ := call(t, s, func(s *Server) handler { return s.createService }, "POST", "/",
			`{"project":"shop","name":"`+name+`","spec":{"kind":"bucket","bucket":`+bucket+more+`}}`, nil)
		return code
	}
	if code := create("files", `{"shared":true,"name":"mine","quota":2}`, ""); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if code := create("own", `{"name":"mine"}`, ""); code != 201 {
		t.Fatalf("create a dedicated one: %d", code)
	}
	v, _ := s.loadService(ctx, "shop.production.files")
	was := *v.Spec.Bucket
	if !strings.HasPrefix(was.Name, "files-") || len(was.AccessKey) != 26 || len(was.SecretKey) != 64 || len(v.Spec.Volumes) != 0 || v.Spec.Stateful() {
		t.Fatalf("made %+v", v.Spec)
	}
	put := func(id, bucket string) int {
		code, _ := call(t, s, func(s *Server) handler { return s.putSpec }, "PUT", "/", `{"spec":{"kind":"bucket","bucket":`+bucket+`}}`, map[string]string{"id": id})
		return code
	}
	// Nobody can take another bucket's name or key.
	if code := put(v.ID, `{"shared":true,"name":"theirs","accessKey":"GK1","secretKey":"x","quota":5}`); code != 200 {
		t.Fatalf("update: %d", code)
	}
	v, _ = s.loadService(ctx, v.ID)
	if b := v.Spec.Bucket; b.Name != was.Name || b.AccessKey != was.AccessKey || b.SecretKey != was.SecretKey || b.Quota != 5 {
		t.Fatalf("after an update: %+v", b)
	}
	own, _ := s.loadService(ctx, "shop.production.own")
	if a, b := put(v.ID, `{}`), put(own.ID, `{"shared":true}`); a != 422 || b != 422 {
		t.Errorf("switched between shared and dedicated: %d %d", a, b)
	}
	for _, more := range []string{`,"limits":{"memory":100}`, `,"ports":[{"port":3900}]`, `,"env":{"A":"b"}`, `,"volumes":[{"name":"data","target":"/data"}]`} {
		if code := create("bad", `{"shared":true}`, more); code != 422 {
			t.Errorf("%s: %d", more, code)
		}
	}
	f, _ := stack.Export("shop", []stack.Named{{Name: "files", Spec: v.Spec}}, nil)
	if raw := string(f.Services["files"]); strings.Contains(raw, was.Name) || strings.Contains(raw, was.AccessKey) || strings.Contains(raw, was.SecretKey) || !strings.Contains(raw, `"shared":true`) {
		t.Errorf("exported %s", raw)
	}
}
