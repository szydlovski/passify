package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// addApp deploys one more app next to protectedApp's.
func addApp(t *testing.T, f *full, name string, domain map[string]any) string {
	t.Helper()
	if _, ok := domain["port"]; !ok {
		domain["port"] = 80
	}
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": name, "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "domains": []map[string]any{domain}}}, &c)
	if op := f.waitOp(c.Operation.ID); op.State != "succeeded" {
		t.Fatalf("deploy: %s", op.Error)
	}
	return c.Service.ID
}

func (f *full) check(id, host string, cookies []*http.Cookie) int {
	return f.visit(visit{host: host, path: accessPath + "/" + id + "/check", uri: "/", method: "GET", cookies: cookies}).StatusCode
}

// The panel's sign-in code only goes to hosts the protected service itself
// answers, and what it is traded for opens that host alone.
func TestSigninStaysOnTheServicesHosts(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"host": "*.acme.dev", "access": "signin"})
	addApp(t, f, "all", map[string]any{"host": "all.acme.dev"})
	addApp(t, f, "part", map[string]any{"host": "part.acme.dev", "paths": []string{"/blog"}})
	addApp(t, f, "sly", map[string]any{"host": "sly.acme.dev", "paths": []string{"/__passify"}})
	addApp(t, f, "glob", map[string]any{"host": "glob.acme.dev", "paths": []string{"/*/access"}})
	if err := f.st.SetSetting(context.Background(), "system.panelHost", []byte("panel.acme.dev")); err != nil {
		t.Fatal(err)
	}
	routesOf(t, f)
	hop := func(host string) (int, string) {
		rec := f.raw("GET", "/api/v1/previews/signin?host="+host+"&return=/&service="+id, "tok_full", nil, nil)
		return rec.Code, rec.Header().Get("Location")
	}
	for _, h := range []string{"all.acme.dev", "ALL.acme.dev", "sly.acme.dev", "glob.acme.dev", "panel.acme.dev"} {
		if code, loc := hop(h); code != 404 || loc != "" {
			t.Errorf("%s, another service's host: %d %s", h, code, loc)
		}
	}
	for _, h := range []string{"shop.acme.dev", "part.acme.dev"} {
		code, loc := hop(h)
		if code != 302 || !strings.HasPrefix(loc, "https://"+h+accessPath) {
			t.Fatalf("%s: %d %s", h, code, loc)
		}
		u, _ := url.Parse(loc)
		res := f.visit(visit{host: h, path: u.RequestURI()})
		if len(res.Cookies()) != 1 {
			t.Fatalf("%s: no cookie, %d", h, res.StatusCode)
		}
		if got := f.check(id, h, res.Cookies()); got != 204 {
			t.Errorf("%s: signed in, %d", h, got)
		}
		if got := f.check(id, "other.acme.dev", res.Cookies()); got == 204 {
			t.Errorf("the cookie of %s opens other.acme.dev", h)
		}
	}
	if got := f.check(id, "all.acme.dev", nil); got != 503 {
		t.Errorf("a check for another service's host: %d", got)
	}
}

// On a host two services share, nobody but Passify answers /__passify.
func TestCaddyGatePagesBelongToPassify(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"paths": []string{"/admin"}, "access": "password"})
	addApp(t, f, "other", map[string]any{"host": "web.acme.dev", "paths": []string{"/", accessPath + "/" + id + "/auth"}})
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, f.h, "web.acme.dev", rs)
	if got := r.get("web.acme.dev", accessPath+"/"+id+"/auth"); strings.Contains(got, "APP uri") || !strings.Contains(got, "Passify") {
		t.Errorf("sign-in page: %.200s", got)
	}
	if got := r.get("web.acme.dev", "/"); !strings.Contains(got, "APP") {
		t.Errorf("the other service: %.200s", got)
	}
}
