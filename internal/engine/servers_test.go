package engine

import (
	"context"
	"strings"
	"testing"

	"passify/internal/spec"
	"passify/internal/store"
)

func TestMoveWarning(t *testing.T) {
	e := &Engine{}
	ctx := context.Background()
	svc := store.Service{Name: "web"}
	app := &spec.Service{Kind: spec.KindApp, Image: "x"}
	moved := *app
	moved.Server = "edge"
	if w := e.MoveWarning(ctx, svc, app, &moved); w != "" {
		t.Errorf("a stateless app moves quietly: %q", w)
	}
	withVol := &spec.Service{Kind: spec.KindApp, Image: "x", Volumes: []spec.Volume{{Name: "data", Target: "/data"}}}
	v2 := *withVol
	v2.Server = "edge"
	if w := e.MoveWarning(ctx, svc, withVol, &v2); !strings.Contains(w, "data") || !strings.Contains(w, "the main server") {
		t.Errorf("an app with a volume: %q", w)
	}
	db := &spec.Service{Kind: spec.KindDatabase}
	db2 := *db
	db2.Server = "edge"
	if w := e.MoveWarning(ctx, svc, db, &db2); !strings.Contains(w, "starts empty on edge") {
		t.Errorf("database: %q", w)
	}
	if e.MoveWarning(ctx, svc, nil, &db2) != "" || e.MoveWarning(ctx, svc, db, db) != "" {
		t.Error("no move, no warning")
	}
	site := &spec.Service{Kind: spec.KindStatic}
	site2 := *site
	site2.Server = "edge"
	if w := e.MoveWarning(ctx, svc, site, &site2); w != "" {
		t.Errorf("a static site has no data: %q", w)
	}
}

func TestStackPorts(t *testing.T) {
	sp := &spec.Service{Kind: spec.KindCompose,
		Domains: []spec.Domain{{Host: "a.test", Port: 80, Target: "web"}, {Host: "b.test", Port: 80, Target: "web"}},
		Ports:   []spec.Port{{Port: 5432, Target: "db"}}}
	if err := stackPortClash(sp); err != nil {
		t.Fatal(err)
	}
	if got := StackPorts(sp); got[80] != "web" || got[5432] != "db" {
		t.Errorf("got %v", got)
	}
	sp.Domains = append(sp.Domains, spec.Domain{Host: "c.test", Port: 80, Target: "admin"})
	if stackPortClash(sp) == nil {
		t.Error("two services on port 80 of one address")
	}
}

func TestStackRelays(t *testing.T) {
	e := &Engine{shared: &shared{stacks: map[string]map[string]string{"s1": {"web": "p-web-1", "db": "p-db-1"}}}}
	sp := &spec.Service{Kind: spec.KindCompose,
		Domains: []spec.Domain{{Host: "a.test", Port: 80, Target: "web"}},
		Ports:   []spec.Port{{Port: 5432, Target: "db"}}}
	rs := e.stackRelays(store.MeshAddr{ServiceID: "s1", Addr: "10.0.1.2", Ports: []int{80, 5432}}, sp, true)
	if len(rs) != 2 || rs[0].Container != "p-web-1" || rs[0].Ports[0] != 80 || rs[1].Container != "p-db-1" {
		t.Errorf("relays %+v", rs)
	}
	rs = e.stackRelays(store.MeshAddr{ServiceID: "s1", Addr: "10.0.1.2", Ports: []int{80, 5432}}, sp, false)
	if len(rs) != 1 || rs[0].Container != "" || len(rs[0].Ports) != 2 {
		t.Errorf("stopped: %+v", rs)
	}
}

func TestVolumeService(t *testing.T) {
	if got := volumeService(volumeName("svc_abc123defg", "data")); got != "svc_abc123defg" {
		t.Errorf("got %q", got)
	}
	if got := volumeService("myproject_pgdata"); got != "" {
		t.Errorf("compose volume: %q", got)
	}
}

func TestRegistryRef(t *testing.T) {
	if got := registryRef("passify/a-b-c:123-r4"); got != "127.0.0.1:7175/passify/a-b-c:123-r4" {
		t.Errorf("got %s", got)
	}
	if got := registryRef("127.0.0.1:7175/passify/x:1"); got != "127.0.0.1:7175/passify/x:1" {
		t.Errorf("double prefix: %s", got)
	}
}
