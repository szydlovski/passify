package api

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/fleet"
	"passify/internal/store"
)

// deadServer adds a server to f that takes connections over the mesh and
// never answers, with a service deployed on it.
func deadServer(t *testing.T, f *full) (srv store.RemoteServer, svc store.Service) {
	t.Helper()
	ctx := context.Background()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	restore := fleet.SetDial(func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	})
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
		restore()
	})
	srv, err = f.st.CreateServer(ctx, "node2", "hash")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.st.SetServerControlKey(ctx, srv.ID, "ctl")
	_ = f.st.TouchServer(ctx, srv.ID, []byte(`{"hostname":"node2","mesh":{"publicKey":"k"}}`))
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var out struct {
		Service store.Service `json:"service"`
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "far",
		"spec": map[string]any{"kind": "app", "image": "busybox", "server": "node2"}}, &out)
	if err := f.st.MarkDeployed(ctx, out.Service.ID, 1, "busybox"); err != nil {
		t.Fatal(err)
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "near",
		"spec": map[string]any{"kind": "app", "image": "busybox"}}, nil)
	_ = f.eng.Boot(ctx) // learns where services run; the fake Docker has no proxy to start
	if got := f.eng.Placement(out.Service.ID); got != srv.ID {
		t.Fatalf("placed on %q", got)
	}
	return srv, out.Service
}

// A server that stopped answering never holds up a page, from the first
// request on; it shows as unreachable although its reports arrive.
func TestUnreachableServerDoesNotBlock(t *testing.T) {
	f := fullServer(t)
	srv, svc := deadServer(t, f)
	type page struct {
		Services []struct {
			ID     string `json:"id"`
			Status struct {
				State string `json:"state"`
			} `json:"status"`
		} `json:"services"`
	}
	var wg sync.WaitGroup
	start := time.Now()
	for range 8 { // a page and its neighbours, at once
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.want(200, "GET", "/api/v1/projects/acme", nil, nil)
		}()
	}
	wg.Wait()
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("project page took %s with an unreachable server", took)
	}
	start = time.Now()
	var p page
	f.want(200, "GET", "/api/v1/projects/acme", nil, &p)
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Errorf("the next page waited %s again", took)
	}
	for _, s := range p.Services {
		if want := map[bool]string{true: "unreachable", false: "new"}[s.ID == svc.ID]; s.Status.State != want {
			t.Errorf("%s: state %s, want %s", s.ID, s.Status.State, want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.s.fleet.Watch(ctx)
	deadline := time.Now().Add(20 * time.Second)
	for !f.s.fleet.Reach(srv.ID).Known && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	var list []serverView
	f.want(200, "GET", "/api/v1/servers", nil, &list)
	if list[1].Status != "unreachable" || list[1].Problem == "" {
		t.Errorf("server: %s %q", list[1].Status, list[1].Problem)
	}
	start = time.Now()
	f.want(503, "GET", "/api/v1/services/"+svc.ID+"/stats", nil, nil)
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Errorf("stats of a service there took %s", took)
	}

	// Deleting: refused with a way out, then let go and noted for later.
	if body := f.want(409, "DELETE", "/api/v1/services/"+svc.ID, nil, nil); !strings.Contains(body, "server_unreachable") {
		t.Errorf("delete: %s", body)
	}
	f.want(409, "DELETE", "/api/v1/projects/acme?services=1", nil, nil)
	f.want(409, "DELETE", "/api/v1/servers/"+srv.ID, nil, nil)
	start = time.Now()
	if op := f.start("DELETE", "/api/v1/services/"+svc.ID+"?force=1&purge=1", nil); op.State != "succeeded" {
		t.Fatalf("forced delete: %s %s", op.State, op.Error)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("forced delete took %s", took)
	}
	if l := f.eng.Leftovers(ctx, srv.ID); len(l) != 1 || l[0].ServiceID != svc.ID {
		t.Errorf("leftovers %+v", l)
	}
	if body := f.want(409, "DELETE", "/api/v1/servers/"+srv.ID, nil, nil); !strings.Contains(body, "leftovers") {
		t.Errorf("remove with leftovers: %s", body)
	}
	f.want(204, "DELETE", "/api/v1/servers/"+srv.ID+"?force=1", nil, nil)
	if l := f.eng.Leftovers(ctx, ""); len(l) != 0 {
		t.Errorf("leftovers of a removed server: %+v", l)
	}
}

// A server can't be removed while a live deployment is on it, also when
// the spec already says another one.
func TestRemoveServerWithLiveDeployment(t *testing.T) {
	f := fullServer(t)
	srv, svc := deadServer(t, f)
	f.want(200, "PUT", "/api/v1/services/"+svc.ID+"/spec", map[string]any{"revision": 1,
		"spec": map[string]any{"kind": "app", "image": "busybox"}}, nil)
	if body := f.want(409, "DELETE", "/api/v1/servers/"+srv.ID, nil, nil); !strings.Contains(body, "acme.production.far") {
		t.Errorf("remove: %s", body)
	}
	// Left by an older Passify: the server is gone, the service still
	// placed on it. It can be deleted.
	if err := f.st.DeleteServer(context.Background(), srv.ID); err != nil {
		t.Fatal(err)
	}
	if op := f.start("DELETE", "/api/v1/services/"+svc.ID, nil); op.State != "succeeded" {
		t.Fatalf("delete: %s %s", op.State, op.Error)
	}
}

// A project goes with its services when asked to.
func TestDeleteProjectWithServices(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	for _, n := range []string{"a", "b"} {
		f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": n,
			"spec": map[string]any{"kind": "app", "image": "busybox"}}, nil)
	}
	if body := f.want(409, "DELETE", "/api/v1/projects/acme/environments/production", nil, nil); !strings.Contains(body, "services=1") {
		t.Errorf("the only environment: %s", body)
	}
	if body := f.want(409, "DELETE", "/api/v1/projects/acme", nil, nil); !strings.Contains(body, "services=1") {
		t.Errorf("project with services: %s", body)
	}
	f.want(202, "DELETE", "/api/v1/projects/acme?services=1&purge=1", nil, nil)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, _ := f.do("GET", "/api/v1/projects/acme", nil, nil); code == http.StatusNotFound {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the project is still there")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
