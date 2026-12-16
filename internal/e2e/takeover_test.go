package e2e

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/store"
)

// TestE2ETakeOver puts services on what was on the server before them: a
// database on an existing volume, reachable under its old name on an
// existing network, and a compose stack under its old project name.
func TestE2ETakeOver(t *testing.T) {
	d := start(t)
	const vol, net = "e2e_old_pgdata", "e2e-old-net"
	cleanup := func() {
		for _, args := range [][]string{{"rm", "-f", "e2e-old-db", "e2e-client"}, {"compose", "-p", "e2e-old-ab12", "down", "-v"},
			{"volume", "rm", "-f", vol}, {"network", "rm", net}} {
			_ = exec.Command("docker", args...).Run()
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	pull(t, "postgres:17-alpine")
	docker(t, "network", "create", net)
	docker(t, "volume", "create", vol)
	docker(t, "run", "-d", "--name", "e2e-old-db", "--network", net, "-e", "POSTGRES_PASSWORD=old", "-e", "POSTGRES_USER=shop",
		"-v", vol+":/var/lib/postgresql/data", "postgres:17-alpine")
	psql := func(args ...string) (string, error) {
		out, err := exec.Command("docker", append([]string{"exec", "e2e-client", "psql", "postgres://shop:old@old-db-x1:5432/shop", "-Atc"}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	ready := false
	for range 60 {
		if exec.Command("docker", "exec", "e2e-old-db", "psql", "-h", "127.0.0.1", "-U", "shop", "-c", "create table orders as select 42 as n").Run() == nil {
			ready = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !ready {
		t.Fatal("the old database never came up")
	}

	d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil)
	spec := map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine", "user": "shop", "password": "old", "database": "shop"},
		"volumes": []map[string]any{{"external": vol, "target": "/var/lib/postgresql/data"}},
		"aliases": []string{"old-db-x1"}, "networks": []string{net}}
	var db created
	if code := d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "db", "deploy": true, "spec": spec}, &db); code >= 300 {
		t.Fatalf("create: %d", code)
	}
	// Two servers on one data directory would destroy it.
	if op := d.wait(db.Operation, "failed"); !strings.Contains(op.Error, "in use by e2e-old-db") {
		t.Fatalf("deployed next to the old database: %q", op.Error)
	}
	if out := docker(t, "inspect", "-f", "{{.State.Running}}", "e2e-old-db"); out != "true" {
		t.Fatal("the refused deploy touched the old database")
	}
	docker(t, "stop", "e2e-old-db")
	var op store.Operation
	d.call("POST", "/api/v1/services/"+db.Service.ID+"/deploy", nil, &op)
	d.wait(op, "succeeded")

	// The data is there, under the old name on the old network.
	docker(t, "run", "-d", "--name", "e2e-client", "--network", net, "postgres:17-alpine", "sleep", "300")
	if out, err := psql("select n from orders"); err != nil || out != "42" {
		t.Fatalf("the old data through the old name: %q %v", out, err)
	}

	// Stopped, it doesn't start next to the old database either.
	d.call("POST", "/api/v1/services/"+db.Service.ID+"/stop", nil, &op)
	d.wait(op, "succeeded")
	docker(t, "start", "e2e-old-db")
	d.call("POST", "/api/v1/services/"+db.Service.ID+"/start", nil, &op)
	if op := d.wait(op, "failed"); !strings.Contains(op.Error, "in use by e2e-old-db") {
		t.Fatalf("started next to the old database: %q", op.Error)
	}
	docker(t, "stop", "e2e-old-db")
	d.call("POST", "/api/v1/services/"+db.Service.ID+"/start", nil, &op)
	d.wait(op, "succeeded")

	// Purging the service keeps a volume it didn't make.
	d.call("DELETE", "/api/v1/services/"+db.Service.ID+"?purge=1", nil, &op)
	d.wait(op, "succeeded")
	docker(t, "volume", "inspect", vol)

	// A stack under its old project name replaces the running containers
	// and keeps the volume.
	compose := "services:\n  web:\n    image: nginx:alpine\n    volumes: [html:/usr/share/nginx/html]\nvolumes:\n  html:\n"
	up := exec.Command("docker", "compose", "-p", "e2e-old-ab12", "-f", "-", "up", "-d")
	up.Stdin = strings.NewReader(compose)
	if out, err := up.CombinedOutput(); err != nil {
		t.Fatalf("compose up: %v %s", err, out)
	}
	docker(t, "exec", "e2e-old-ab12-web-1", "sh", "-c", "echo kept > /usr/share/nginx/html/index.html")
	var st created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "stack", "deploy": true,
		"spec": map[string]any{"kind": "compose", "compose": map[string]any{"inline": compose, "project": "e2e-old-ab12"},
			"domains": []map[string]any{{"host": "stack.e2e.localhost", "port": 80, "target": "web", "https": false}}}}, &st)
	d.wait(st.Operation, "succeeded")
	eventually(t, "stack.e2e.localhost", 200, "kept")
	if n := len(strings.Fields(docker(t, "ps", "-q", "--filter", "label=com.docker.compose.project=e2e-old-ab12"))); n != 1 {
		t.Errorf("%d containers of the stack run, want the replaced one", n)
	}
	if docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+st.Service.ID) == "" {
		t.Error("the stack's container doesn't carry the service's label")
	}

	// Its project name is fixed from now on.
	var svc struct {
		Revision int            `json:"revision"`
		Spec     map[string]any `json:"spec"`
	}
	d.call("GET", "/api/v1/services/"+st.Service.ID, nil, &svc)
	delete(svc.Spec["compose"].(map[string]any), "project")
	var put struct {
		Operation store.Operation `json:"operation"`
	}
	d.call("PUT", "/api/v1/services/"+st.Service.ID+"/spec?deploy=1", map[string]any{"revision": svc.Revision, "spec": svc.Spec}, &put)
	if op := d.wait(put.Operation, "failed"); !strings.Contains(op.Error, "can't change once it is deployed") {
		t.Errorf("renaming the project: %q", op.Error)
	}
	eventually(t, "stack.e2e.localhost", 200, "kept")
	d.call("DELETE", "/api/v1/services/"+st.Service.ID, nil, &op)
	d.wait(op, "succeeded")
}
