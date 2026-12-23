package api

import (
	"context"
	"errors"
	"testing"

	"passify/internal/engine"
	"passify/internal/proxy"
	"passify/internal/spec"
)

func (f *full) moveHost(id, host string, deploy bool) {
	f.t.Helper()
	var sv struct {
		Spec     map[string]any
		Revision int
	}
	f.want(200, "GET", "/api/v1/services/"+id, nil, &sv)
	sv.Spec["domains"].([]any)[0].(map[string]any)["host"] = host
	path := "/api/v1/services/" + id + "/spec"
	if deploy {
		path += "?deploy=1"
	}
	var put struct{ Operation struct{ ID string } }
	f.want(200, "PUT", path, map[string]any{"spec": sv.Spec, "revision": sv.Revision}, &put)
	if deploy {
		if op := f.waitOp(put.Operation.ID); op.State != "succeeded" {
			f.t.Fatal(op.Error)
		}
	}
}

// A rollback can't take back a host that has gone to someone else since.
func TestRollbackLeavesTakenHosts(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, nil)
	f.moveHost(id, "moved.acme.dev", true)
	back := map[string]any{"revision": 1}
	other := addApp(t, f, "other", map[string]any{"host": "web.acme.dev"})
	f.want(409, "POST", "/api/v1/services/"+id+"/rollback", back, nil)
	f.moveHost(other, "other.acme.dev", true)
	f.want(200, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "web.acme.dev"}, nil)
	f.want(409, "POST", "/api/v1/services/"+id+"/rollback", back, nil)
	f.want(200, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": ""}, nil)
	var op struct{ ID string }
	f.want(202, "POST", "/api/v1/services/"+id+"/rollback", back, &op)
	if op := f.waitOp(op.ID); op.State != "succeeded" {
		t.Fatal(op.Error)
	}
}

// A host stays taken until the service that gives it up is deployed, and
// the panel's own is never free.
func TestHostStaysTakenWhileItIsServed(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, nil)
	want := func(status int, host string) {
		t.Helper()
		f.want(status, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "two",
			"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "domains": []map[string]any{{"host": host, "port": 80}}}}, nil)
	}
	f.moveHost(id, "moved.acme.dev", false)
	want(409, "web.acme.dev")
	want(409, "moved.acme.dev")
	// Not held against a service that serves the host already, as could
	// happen before, nor within one stack file.
	ctx := context.Background()
	two := &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine", Domains: []spec.Domain{{Host: "web.acme.dev", Port: 80}}}
	env, err := f.st.Service(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	old, err := f.st.CreateService(ctx, env.EnvID, "old", "test", two)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.domainClash(ctx, old.ID, two); err == nil {
		t.Error("a new service took a host that is still served")
	}
	if err := f.s.domainClash(context.WithValue(ctx, stackEnvKey{}, env.EnvID), old.ID, two); err != nil {
		t.Errorf("in the same stack file: %v", err)
	}
	if err := f.st.MarkDeployed(ctx, old.ID, 1, "nginx:alpine"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.domainClash(ctx, old.ID, two); err != nil {
		t.Errorf("a service that serves the host already: %v", err)
	}
	if err := f.st.DeleteService(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	want(409, "moved.acme.dev.") // the same name
	f.want(200, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "panel.acme.dev"}, nil)
	want(409, "panel.acme.dev")
	var op struct{ ID string }
	f.want(202, "POST", "/api/v1/services/"+id+"/deploy", map[string]any{}, &op)
	if op := f.waitOp(op.ID); op.State != "succeeded" {
		t.Fatal(op.Error)
	}
	want(201, "web.acme.dev")
}

// Nothing of a service comes before the panel on the panel's host.
func TestPanelRouteComesFirst(t *testing.T) {
	f := fullServer(t)
	protectedApp(t, f, nil)
	if err := f.st.SetSetting(context.Background(), "system.panelHost", []byte("web.acme.dev")); err != nil {
		t.Fatal(err)
	}
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.ServiceID == engine.PanelServiceID && r.First {
			return
		}
	}
	t.Errorf("%+v", rs)
}

// The generated address is protected when any of the service's domains is.
func TestGeneratedAddressOfAPartlyOpenService(t *testing.T) {
	f := fullServer(t)
	protectedApp(t, f, map[string]any{"host": "aaa.acme.dev"}, map[string]any{"host": "web.acme.dev", "port": 80, "access": "password"})
	r, ok := routesOf(t, f)[generatedHost]
	if !ok || r.Guard == nil || r.Guard.Mode != "password" {
		t.Errorf("%+v", r)
	}
}

// While it can't be told which hosts are previews, none of them is open.
func TestPreviewsShutWhenUnknown(t *testing.T) {
	f := fullServer(t)
	protectedApp(t, f, nil)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("the database is gone"))
	routes := []proxy.Route{{Host: generatedHost, ServiceID: "svc_x", Upstream: "x:80", Generated: true}}
	if got := f.s.previewRoutes(ctx, routes); got[0].Handle == nil {
		t.Errorf("open: %+v", got[0])
	}
}

// A preview's cookie stays from other services on its host.
func TestPreviewCookiesAreHidden(t *testing.T) {
	routes := []proxy.Route{{Host: "pr.apps.test", ServiceID: "a", Before: []map[string]any{{}}}, {Host: "pr.apps.test", Paths: []string{"/x"}, ServiceID: "b"}, {Host: "else.dev", ServiceID: "c"}}
	hideGateCookies(routes, nil)
	if !routes[0].HideCookies || !routes[1].HideCookies || routes[2].HideCookies {
		t.Errorf("%+v", routes)
	}
}
