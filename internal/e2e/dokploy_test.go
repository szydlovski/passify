package e2e

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/spec"
	"passify/internal/store"
)

// TestE2EDokploy moves services over from a Dokploy-shaped server and
// back: Swarm services and a stack on dokploy-network behind a Traefik that
// reads Dokploy's files. It needs a Swarm manager without a Dokploy, so it
// only runs where someone made one (docker swarm init in a throwaway
// Docker).
func TestE2EDokploy(t *testing.T) {
	if out, _ := exec.Command("docker", "info", "-f", "{{.Swarm.ControlAvailable}}").Output(); strings.TrimSpace(string(out)) != "true" {
		t.Skip("needs a Swarm manager")
	}
	const root = "/etc/dokploy"
	if _, err := os.Stat(root); err == nil {
		t.Skip("this server has a Dokploy")
	}
	const (
		web, db, stack = "acme-web-abc123", "acme-db-abc123", "acme-kv-abc123"
		net            = "dokploy-network"
	)
	run := func(args ...string) { _ = exec.Command("docker", args...).Run() }
	cleanup := func() {
		run("compose", "-p", stack, "down", "-v")
		run("service", "rm", web, db, "dokploy")
		run("rm", "-f", "dokploy-traefik", "e2e-client")
		for range 20 { // Swarm lets go of them in its own time
			if exec.Command("docker", "volume", "rm", "-f", "acme-db-data").Run() == nil {
				break
			}
			time.Sleep(time.Second)
		}
		_ = os.RemoveAll(root)
	}
	t.Cleanup(cleanup) // after Passify's own: its containers hold the volume
	d := start(t)
	for _, i := range []string{"postgres:17-alpine", "traefik/whoami:v1.11", "traefik:v3.5", "docker:29-cli", "redis:8-alpine"} {
		pull(t, i)
	}
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("traefik/dynamic/"+web+".yml", fmt.Sprintf(`
http:
  routers:
    web-router-1: {rule: "Host(%[2]sweb.acme.test%[2]s)", service: web-1, middlewares: [], entryPoints: [web]}
  services:
    web-1: {loadBalancer: {servers: [{url: "http://%[1]s:80"}], passHostHeader: true}}
`, web, "`"))
	write("compose/"+stack+"/code/docker-compose.yml", `
services:
  kv:
    image: redis:8-alpine
    command: ["redis-server", "--appendonly", "yes", "--requirepass", "${KV_PASSWORD}"]
    volumes: [data:/data]
    networks: [dokploy-network]
volumes: {data: {}}
networks: {dokploy-network: {external: true}}
`)
	write("compose/"+stack+"/code/.env", "KV_PASSWORD=\"k v\"\n")
	if exec.Command("docker", "network", "inspect", net).Run() != nil {
		docker(t, "network", "create", "-d", "overlay", "--attachable", net)
	}
	service := func(name string, args ...string) {
		docker(t, append([]string{"service", "create", "-q", "--name", name, "--network", net, "--endpoint-mode", "dnsrr"}, args...)...)
	}
	service("dokploy", "--mount", "type=bind,source="+root+",target="+root, "--mount", "type=bind,source=/var/run/docker.sock,target=/var/run/docker.sock", "docker:29-cli", "sleep", "infinity")
	service(web, "-e", "DATABASE_URL=postgres://shop:pw1@"+db+":5432/shop", "-e", "WHOAMI_NAME=old", "traefik/whoami:v1.11")
	service(db, "-e", "POSTGRES_USER=admin", "-e", "POSTGRES_PASSWORD=pw0", "-e", "POSTGRES_DB=main",
		"--mount", "type=volume,source=acme-db-data,target=/var/lib/postgresql/data", "postgres:17-alpine")
	docker(t, "compose", "-p", stack, "-f", root+"/compose/"+stack+"/code/docker-compose.yml", "up", "-d")
	docker(t, "run", "-d", "--name", "dokploy-traefik", "--network", net, "-p", "127.0.0.1:18080:80", "-v", root+"/traefik:/t:ro",
		"traefik:v3.5", "--entryPoints.web.address=:80", "--providers.file.directory=/t/dynamic")
	docker(t, "run", "-d", "--name", "e2e-client", "--network", net, "postgres:17-alpine", "sleep", "infinity")

	psql := func(login, dbname, q string) (string, error) {
		out, err := exec.Command("docker", "exec", "e2e-client", "psql", "postgres://"+login+"@"+db+":5432/"+dbname, "-Atc", q).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for range 80 {
			if ok() {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatal(what)
	}
	eventually("the old database never came up", func() bool { _, err := psql("admin:pw0", "main", "select 1"); return err == nil })
	for _, q := range []string{"create role shop login password 'pw1'", "create database shop owner shop"} {
		if out, err := psql("admin:pw0", "main", q); err != nil {
			t.Fatal(out)
		}
	}
	if out, err := psql("shop:pw1", "shop", "create table orders as select 42 as n"); err != nil {
		t.Fatal(out)
	}
	docker(t, "exec", stack+"-kv-1", "redis-cli", "-a", "k v", "set", "x", "kept")
	get := func() bool {
		r, _ := http.NewRequest("GET", "http://127.0.0.1:18080/", nil)
		r.Host = "web.acme.test"
		res, err := (&http.Client{Timeout: 3 * time.Second}).Do(r)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	}
	eventually("Traefik never routed to the app", get)

	type item struct {
		Name, State, Service, Blocked string
		Running                       bool
		Databases, Domains            []string
	}
	list := func() map[string]item {
		var out struct{ Items []item }
		if code := d.call("GET", "/api/v1/dokploy", nil, &out); code != 200 {
			t.Fatalf("list: %d", code)
		}
		m := map[string]item{}
		for _, i := range out.Items {
			m[i.Name] = i
		}
		return m
	}
	l := list()
	if len(l) != 3 || l[web].State != "dokploy" || strings.Join(l[db].Databases, ",") != "main,shop" || strings.Join(l[web].Domains, ",") != "web.acme.test" {
		t.Fatalf("list = %+v", l)
	}
	ids := map[string]string{}
	for from, name := range map[string]string{web: "web", db: "db", stack: "kv"} {
		var out struct{ Service store.Service }
		if code := d.call("POST", "/api/v1/dokploy/"+from+"/import", map[string]any{"project": "e2e", "name": name}, &out); code != 201 {
			t.Fatalf("import %s: %d", from, code)
		}
		ids[from] = out.Service.ID
	}
	replicas := func(name string) string {
		return docker(t, "service", "inspect", "-f", "{{.Spec.Mode.Replicated.Replicas}}", name)
	}
	// An ordinary deploy must not put a second server on the data.
	var op store.Operation
	d.call("POST", "/api/v1/services/"+ids[db]+"/deploy", nil, &op)
	if op = d.wait(op, "failed"); !strings.Contains(op.Error, "take it over first") || replicas(db) != "1" {
		t.Fatalf("deployed next to Dokploy's: %q", op.Error)
	}

	var asked, failed atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				asked.Add(1)
				if !get() {
					failed.Add(1)
				}
			}
		}
	}()
	move := func(name, how string) {
		t.Helper()
		var op store.Operation
		began := time.Now()
		if code := d.call("POST", "/api/v1/dokploy/"+name+"/"+how, nil, &op); code != 202 {
			t.Fatalf("%s %s: %d", how, name, code)
		}
		a, f := asked.Load(), failed.Load()
		d.wait(op, "succeeded")
		t.Logf("%s %s: %s; %d of %d requests to the app failed", how, name, time.Since(began).Round(time.Second), failed.Load()-f, asked.Load()-a)
	}
	checkData := func(when string) {
		t.Helper()
		eventually(when+": the app's database login stopped working", func() bool {
			out, err := psql("shop:pw1", "shop", "select n from orders")
			return err == nil && out == "42"
		})
		eventually(when+": the stack lost its data", func() bool {
			out, _ := exec.Command("docker", "exec", stack+"-kv-1", "redis-cli", "-a", "k v", "get", "x").Output()
			return strings.TrimSpace(string(out)) == "kept"
		})
		eventually(when+": the app is gone", get)
	}

	for _, n := range []string{web, db, stack} {
		move(n, "takeover")
	}
	checkData("taken over")
	if replicas(web) != "0" || replicas(db) != "0" {
		t.Error("Dokploy still runs them")
	}
	for n, i := range list() {
		if i.State != "passify" {
			t.Errorf("%s is %+v", n, i)
		}
	}
	if out := docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+ids[web]); out == "" {
		t.Error("Passify doesn't run the app")
	}

	for _, n := range []string{web, db, stack} {
		move(n, "giveback")
	}
	checkData("given back")
	if replicas(web) != "1" || replicas(db) != "1" {
		t.Error("Dokploy doesn't run them again")
	}

	// A takeover that can't work leaves Dokploy running it.
	var v store.Service
	d.call("GET", "/api/v1/services/"+ids[db], nil, &v)
	v.Spec.Limits = &spec.Limits{Memory: 8} // Postgres won't start in this
	d.call("PUT", "/api/v1/services/"+ids[db]+"/spec", map[string]any{"spec": v.Spec, "revision": v.Revision}, nil)
	d.call("POST", "/api/v1/dokploy/"+db+"/takeover", nil, &op)
	d.wait(op, "failed")
	checkData("after a failed takeover")
	if replicas(db) != "1" {
		t.Error("the database didn't come back in Dokploy")
	}
	close(stop)
	<-done
}
