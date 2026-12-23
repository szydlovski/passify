package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/store"
)

func deployedService(t *testing.T, f *full, name string, sp map[string]any) string {
	t.Helper()
	f.do("POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": name, "deploy": true, "spec": sp}, &c)
	if op := f.waitOp(c.Operation.ID); op.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", op.State, op.Error)
	}
	return c.Service.ID
}

// A rename that is refused because the service is busy changes nothing.
func TestRenameWhileBusy(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:alpine"})
	release := make(chan struct{})
	op, err := f.runner.Start(context.Background(), ops.Request{ServiceID: id, Kind: "deploy"},
		func(context.Context, *ops.Reporter) error { <-release; return nil })
	if err != nil {
		t.Fatal(err)
	}
	rename := map[string]any{"name": "site"}
	f.want(409, "POST", "/api/v1/services/"+id+"/rename", rename, nil)
	if v, _ := f.st.Service(t.Context(), id); v.Name != "web" {
		t.Errorf("refused, yet it is called %s", v.Name)
	}
	close(release)
	f.waitOp(op.ID)

	// The same when it can't start for another reason.
	if err := f.runner.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.want(503, "POST", "/api/v1/services/"+id+"/rename", rename, nil)
	if v, _ := f.st.Service(t.Context(), id); v.Name != "web" {
		t.Errorf("not started, yet it is called %s", v.Name)
	}
	f.runner.Reopen()
	var out struct{ Operation store.Operation }
	f.want(200, "POST", "/api/v1/services/"+id+"/rename", rename, &out)
	if op := f.waitOp(out.Operation.ID); op.State != "succeeded" {
		t.Errorf("rename: %s", op.Error)
	}
}

// A deploy cancelled while the old container of a database stops starts
// that one again.
func TestCancelWhileStopping(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "db", map[string]any{"kind": "database", "database": map[string]any{"engine": "redis", "version": "7-alpine"}})
	f.docker.mu.Lock()
	f.docker.slow = func(p string) time.Duration {
		if strings.HasSuffix(p, "/stop") {
			return time.Second
		}
		return 0
	}
	from := len(f.docker.calls)
	f.docker.mu.Unlock()
	called := func(what string) bool {
		f.docker.mu.Lock()
		defer f.docker.mu.Unlock()
		for _, c := range f.docker.calls[from:] {
			if strings.HasSuffix(c, what) {
				return true
			}
		}
		return false
	}
	var op store.Operation
	f.want(202, "POST", "/api/v1/services/"+id+"/deploy", nil, &op)
	for i := 0; !called("/stop"); i++ {
		if i > 2000 {
			t.Fatal("the old container was never stopped")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// From then on it is down, as it is once Docker has stopped it.
	f.docker.mu.Lock()
	for _, c := range f.docker.calls[from:] {
		if name, ok := strings.CutSuffix(strings.TrimPrefix(c, "POST /containers/"), "/stop"); ok {
			f.docker.answers["GET /containers/"+name+"/json"] = `{"Id":"ctr1","Name":"/` + name + `","State":{"Status":"exited","Running":false},"Config":{"Labels":{}},"HostConfig":{}}`
		}
	}
	f.docker.mu.Unlock()
	f.want(202, "POST", "/api/v1/operations/"+op.ID+"/cancel", nil, nil)
	f.waitOp(op.ID)
	if !called("/start") {
		t.Error("nothing starts the old container again")
	}
}

// Deleting a service ends its running jobs, and no other starts.
func TestDeleteEndsJobs(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1", "volumes": []map[string]any{{"name": "data", "target": "/data"}}})
	job, err := f.runner.Start(context.Background(), ops.Request{ServiceID: id, Kind: "job:work", Lock: "job:" + id + ":work"},
		func(ctx context.Context, _ *ops.Reporter) error { <-ctx.Done(); return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.runner.Start(context.Background(), ops.Request{ServiceID: id + "2", Kind: "job:work", Lock: "job:" + id + "2:work"},
		func(ctx context.Context, _ *ops.Reporter) error { <-ctx.Done(); return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer f.runner.Cancel(other.ID)
	var op store.Operation
	f.want(202, "DELETE", "/api/v1/services/"+id+"?purge=1", nil, &op)
	if op = f.waitOp(op.ID); op.State != "succeeded" {
		t.Fatalf("delete: %s", op.Error)
	}
	f.waitOp(job.ID) // fails when the job outlived its service
	if j, _ := f.st.Op(t.Context(), other.ID); j.State != "running" {
		t.Error("another service's job was ended")
	}
}

// A rollback leaves a service on the server it runs on, whatever the earlier
// revision and later unsaved plans say.
func TestRollbackKeepsTheServer(t *testing.T) {
	f := fullServer(t)
	srv, _ := deadServer(t, f)
	ctx := t.Context()
	v := createService(t, f, "app", map[string]any{"kind": "app", "image": "nginx:1", "volumes": []any{map[string]any{"name": "data", "target": "/d"}}})
	step := func(server string, deployed bool) {
		t.Helper()
		cur, _ := f.st.Service(ctx, v.ID)
		next := *cur.Spec
		next.Server = server
		saved, err := f.st.UpdateSpec(ctx, v.ID, 0, "you", &next)
		if err == nil && deployed {
			err = f.st.MarkDeployed(ctx, v.ID, saved.Revision, "nginx:1")
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := f.st.MarkDeployed(ctx, v.ID, 1, "nginx:1"); err != nil {
		t.Fatal(err)
	}
	step(srv.Name, true) // what a move saves
	step("", false)      // saved, never deployed
	f.want(202, "POST", "/api/v1/services/"+v.ID+"/rollback", map[string]any{"revision": 1}, nil)
	if after, _ := f.st.Service(ctx, v.ID); after.Spec.Server != srv.Name || after.Revision != 4 {
		t.Errorf("revision %d is for server %q, it runs on %q", after.Revision, after.Spec.Server, srv.Name)
	}
}

// Where a file says which version a database has, an upgrade beside it would
// have the file refused from then on.
func TestUpgradeFollowsTheFile(t *testing.T) {
	f := fullServer(t)
	ctx := t.Context()
	f.do("POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	v := createService(t, f, "db", map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine"}})
	if err := f.st.MarkDeployed(ctx, v.ID, 1, "postgres:17-alpine"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetStack(ctx, v.EnvID, &store.Stack{Repo: "acme/web", Branch: "main", Path: "passify.json", Managed: map[string][]string{"db": {"database"}}}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetSetting(ctx, "engine.kept", []byte(`[{"id":"k1","serviceId":"`+v.ID+`","kind":"upgrade","label":"Postgres 16","revision":1}]`)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/database/upgrade", "/kept/k1/restore"} {
		if raw := f.want(409, "POST", "/api/v1/services/"+v.ID+path, map[string]any{"version": "18-alpine"}, nil); !strings.Contains(raw, "managed_by_file") {
			t.Errorf("%s: %s", path, raw)
		}
	}
}
