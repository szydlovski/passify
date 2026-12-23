package api

import (
	"encoding/json"
	"strings"
	"testing"

	"passify/internal/backup"
	"passify/internal/ops"
	"passify/internal/store"
)

func createService(t *testing.T, f *full, name string, sp map[string]any) store.Service {
	t.Helper()
	var out struct {
		Service store.Service `json:"service"`
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": name, "spec": sp}, &out)
	return out.Service
}

// A move with data says why it can't be done before anything stops.
func TestMoveWithDataRefused(t *testing.T) {
	f := fullServer(t)
	srv, _ := deadServer(t, f) // makes the project acme and a server that hangs
	vol := map[string]any{"kind": "app", "image": "nginx", "volumes": []any{map[string]any{"name": "data", "target": "/d"}}}
	app := createService(t, f, "app", vol)
	path := func(v store.Service) string { return "/api/v1/services/" + v.ID + "/move" }
	refused := func(v store.Service, server, code, says string) {
		t.Helper()
		e := f.want(422, "POST", path(v), map[string]any{"server": server, "plan": true}, nil)
		if !strings.Contains(e, `"`+code+`"`) || !strings.Contains(e, says) {
			t.Errorf("%s to %q: %s", v.Name, server, e)
		}
	}
	refused(app, srv.Name, "cannot_move", "isn't deployed yet")
	if err := f.st.MarkDeployed(t.Context(), app.ID, app.Revision, "nginx"); err != nil {
		t.Fatal(err)
	}
	refused(app, "", "cannot_move", "runs on the main server already")
	if e := f.want(422, "POST", path(app), map[string]any{"server": "nowhere"}, nil); !strings.Contains(e, "nowhere") {
		t.Errorf("a server that doesn't exist: %s", e)
	}
	if err := f.st.SetDesired(t.Context(), app.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	refused(app, srv.Name, "cannot_move", "it is stopped")

	shared := createService(t, f, "db", map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "shared": true}})
	if e := f.want(422, "POST", path(shared), map[string]any{"server": srv.Name, "plan": true}, nil); !strings.Contains(e, "shared") {
		t.Errorf("a shared database: %s", e)
	}
	if op, _ := f.st.Ops(t.Context(), store.OpFilter{ServiceID: app.ID}, 5); len(op) != 0 {
		t.Errorf("a refused move started %v", op)
	}
}

// A database that leaves its stack takes the hour, the on/off switch and
// the places of the stack's backups along.
func TestMovedDatabaseKeepsItsBackups(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var nas storageView
	f.want(200, "POST", "/api/v1/storage", map[string]any{"name": "NAS", "type": "folder", "folder": map[string]any{"path": t.TempDir(), "sameDisk": true}}, &nas)
	stack := createService(t, f, "shop", map[string]any{"kind": "compose", "compose": map[string]any{"inline": "services:\n  web:\n    image: nginx\n"}})
	for _, enabled := range []bool{true, false} {
		name := map[bool]string{true: "on", false: "off"}[enabled]
		db := createService(t, f, "db-"+name, map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine"}})
		if err := f.st.SetSetting(t.Context(), "compose.adopted."+stack.ID, []byte(`["pg"]`)); err != nil {
			t.Fatal(err)
		}
		targets := []backup.Target{{Storage: nas.ID, KeepDays: 9}}
		// Stored as it is: SetPolicy would look for the stack's containers.
		cfg, _ := json.Marshal(backup.AppConfig{Destination: backup.DefaultAppConfig().Destination,
			Policies: []backup.Policy{{ServiceID: stack.ID, Enabled: enabled, Hour: 5, Databases: []string{"pg/app"}, Targets: targets}}})
		if err := f.st.SetSetting(t.Context(), "backup.apps.config", cfg); err != nil {
			t.Fatal(err)
		}
		if err := f.s.moveDatabasePolicy(t.Context(), stack.ID, "pg", db.ID); err != nil {
			t.Fatal(err)
		}
		p, ok, err := f.s.policyOf(t.Context(), db.ID)
		if err != nil || !ok || p.Hour != 5 || p.Enabled != enabled || len(p.Targets) != 1 || p.Targets[0] != targets[0] || len(p.Databases) != 1 {
			t.Errorf("%s: the database's policy %+v %v %v", name, p, ok, err)
		}
		if p, _, _ := f.s.policyOf(t.Context(), stack.ID); len(p.Databases) != 0 {
			t.Errorf("%s: the stack still dumps %v", name, p.Databases)
		}
		if got := f.s.eng.Adopted(t.Context(), stack.ID); len(got) != 0 {
			t.Errorf("%s: adopted %v", name, got)
		}
	}
}

// Nothing else starts on a service whose move is not finished; deleting it
// still works, and other services aren't held up.
func TestNothingStartsDuringAMove(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	app := createService(t, f, "app", map[string]any{"kind": "app", "image": "nginx",
		"cron": []any{map[string]any{"name": "tidy", "schedule": "@hourly", "command": "true"}}})
	other := createService(t, f, "other", map[string]any{"kind": "app", "image": "nginx"})
	for _, v := range []store.Service{app, other} {
		if err := f.st.MarkDeployed(t.Context(), v.ID, v.Revision, "nginx"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.st.SetSetting(t.Context(), "engine.moves", []byte(`{"`+app.ID+`":{"serviceId":"`+app.ID+`","to":"srv_x","revision":1}}`)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/deploy", "/stop", "/restart", "/jobs/tidy/run"} {
		if e := f.want(409, "POST", "/api/v1/services/"+app.ID+path, nil, nil); !strings.Contains(e, `"moving"`) {
			t.Errorf("%s: %s", path, e)
		}
	}
	if err := f.s.refuseWhileMoving(t.Context(), ops.Request{ServiceID: other.ID, Kind: "deploy"}); err != nil {
		t.Errorf("another service: %v", err)
	}
	if err := f.s.refuseWhileMoving(t.Context(), ops.Request{ServiceID: app.ID, Kind: "delete"}); err != nil {
		t.Errorf("deleting it: %v", err)
	}
}
