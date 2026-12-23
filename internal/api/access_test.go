package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"passify/internal/proxy"
	"passify/internal/store"
)

// visit is a request as the proxy passes it on: from the proxy, for a
// host, with the visitor's address and what they asked for.
type visit struct {
	host, path, uri, method, ip string
	form                        url.Values
	cookies                     []*http.Cookie
}

func (f *full) visit(v visit) *http.Response {
	f.t.Helper()
	method, body := "GET", ""
	if v.form != nil {
		method, body = "POST", v.form.Encode()
	}
	r := httptest.NewRequest(method, "http://"+v.host+v.path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:40000"
	if v.ip == "" {
		v.ip = "198.51.100.9"
	}
	r.Header.Set("X-Forwarded-For", v.ip)
	r.Header.Set("X-Forwarded-Uri", v.uri)
	r.Header.Set("X-Forwarded-Method", v.method)
	if v.form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range v.cookies {
		r.AddCookie(c)
	}
	return serve(f.h, r).Result()
}

// protectedApp is a deployed app at web.acme.dev with a generated address.
func protectedApp(t *testing.T, f *full, domain map[string]any, more ...map[string]any) string {
	t.Helper()
	f.want(200, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "apps.test"}, nil)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	d := map[string]any{"host": "web.acme.dev", "port": 80}
	for k, v := range domain {
		d[k] = v
	}
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "domains": append([]map[string]any{d}, more...)}}, &c)
	if op := f.waitOp(c.Operation.ID); op.State != "succeeded" {
		t.Fatalf("deploy: %s", op.Error)
	}
	return c.Service.ID
}

func routesOf(t *testing.T, f *full) map[string]proxy.Route {
	t.Helper()
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]proxy.Route{}
	for _, r := range rs {
		if r.ServiceID != PreviewRouteID {
			out[r.Host+strings.Join(r.Paths, ",")] = r
		}
	}
	return out
}

const generatedHost = "web-production-acme.apps.test"

// Every address of a protected service has the check in front of it, the
// generated ones included; a service that isn't protected has none.
func TestProtectionCoversEveryAddress(t *testing.T) {
	for name, more := range map[string][]map[string]any{
		"alias of the custom host": nil,
		"generated address listed": {{"port": 80}},
		"with a redirect":          {{"host": "www.acme.dev", "redirect": map[string]any{"to": "web.acme.dev"}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := fullServer(t)
			id := protectedApp(t, f, map[string]any{"access": "password"}, more...)
			rs := routesOf(t, f)
			for _, h := range []string{"web.acme.dev", generatedHost} {
				r, ok := rs[h]
				if !ok || r.Guard == nil || len(r.Before) != 1 {
					t.Fatalf("%s is not protected: %+v", h, r)
				}
				b, _ := json.Marshal(r.Before)
				if !strings.Contains(string(b), accessPath+"/"+id+"/check") {
					t.Errorf("%s asks %s", h, b)
				}
			}
			if r, ok := rs["www.acme.dev"]; ok != (name == "with a redirect") || ok && (r.Redirect == nil || r.Redirect.URL != "https://web.acme.dev" || r.Upstream != "") {
				t.Errorf("redirect: %+v", r)
			}
		})
	}
	f := fullServer(t)
	protectedApp(t, f, nil)
	for h, r := range routesOf(t, f) {
		if r.Guard != nil || len(r.Before) > 0 || r.Handle != nil {
			t.Errorf("%s of an open service: %+v", h, r)
		}
	}
	// Set on purpose, the generated address can be public.
	f = fullServer(t)
	protectedApp(t, f, map[string]any{"access": "password"}, map[string]any{"port": 80, "access": "public"})
	if r := routesOf(t, f)[generatedHost]; r.Guard != nil {
		t.Errorf("an address set to public: %+v", r)
	}
}

func TestPasswordProtectedDomain(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "password", "open": []string{"/api/webhooks"}})
	base := accessPath + "/" + id
	check := func(host, uri string, cookies ...*http.Cookie) int {
		return f.visit(visit{host: host, path: base + "/check", uri: uri, method: "GET", cookies: cookies}).StatusCode
	}
	auth := func(pw, ip string) *http.Response {
		return f.visit(visit{host: "web.acme.dev", path: base + "/auth", ip: ip, form: url.Values{"password": {pw}, "return": {"/a?b=1"}}})
	}
	routesOf(t, f)

	// With no password set nobody gets in, not even with an empty one.
	if res := auth("", "10.1.1.1"); res.StatusCode != 401 || len(res.Cookies()) != 0 {
		t.Fatalf("no password set: %d %v", res.StatusCode, res.Cookies())
	}
	var v accessView
	f.want(200, "GET", "/api/v1/services/"+id+"/access", nil, &v)
	if v.PasswordSet || len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], "no password is set") {
		t.Fatalf("%+v", v)
	}
	f.want(422, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "short"}, nil)
	f.want(422, "PUT", "/api/v1/services/"+id+"/access", map[string]any{}, nil)
	v = accessView{}
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "letmein123"}, &v)
	if !v.PasswordSet || len(v.Warnings) != 0 {
		t.Fatalf("%+v", v)
	}

	// A stranger is sent to the password page, on both addresses.
	for _, h := range []string{"web.acme.dev", generatedHost} {
		res := f.visit(visit{host: h, path: base + "/check", uri: "/a?b=1", method: "GET"})
		if res.StatusCode != 302 || res.Header.Get("Location") != "https://"+h+base+"/auth?return=%2Fa%3Fb%3D1" {
			t.Fatalf("%s: %d %s", h, res.StatusCode, res.Header.Get("Location"))
		}
	}
	if res := f.visit(visit{host: "web.acme.dev", path: base + "/check", uri: "/", method: "POST"}); res.StatusCode != 401 {
		t.Errorf("a POST without a cookie: %d", res.StatusCode)
	}
	if res := auth("wrong-password", "10.1.1.2"); res.StatusCode != 401 || len(res.Cookies()) != 0 {
		t.Fatalf("wrong password: %d", res.StatusCode)
	}
	res := auth("letmein123", "10.1.1.2")
	if res.StatusCode != 303 || len(res.Cookies()) != 1 || res.Header.Get("Location") != "/a?b=1" {
		t.Fatalf("right password: %d %v", res.StatusCode, res.Header)
	}
	good := res.Cookies()[0]
	if !good.Secure || !good.HttpOnly || good.Domain != "" {
		t.Errorf("cookie %+v", good)
	}
	if c := check("web.acme.dev", "/", good); c != 204 {
		t.Fatalf("the cookie Passify set: %d", c)
	}
	scope := func(s string) *http.Cookie { return &http.Cookie{Name: good.Name, Value: s} }
	ctx := context.Background()
	sec, _ := f.s.accessSecret(ctx, id)
	mine := "access:" + id + ":password:" + sec.Version + "@web.acme.dev"
	for name, c := range map[string]*http.Cookie{
		"expired":           scope(f.s.gateToken(ctx, mine, time.Now().Add(-time.Minute))),
		"another service's": scope(f.s.gateToken(ctx, "access:svc_other:password:"+sec.Version+"@web.acme.dev", time.Now().Add(time.Hour))),
		"another host's":    scope(f.s.gateToken(ctx, "access:"+id+":password:"+sec.Version+"@app.acme.dev", time.Now().Add(time.Hour))),
		"an old password's": scope(f.s.gateToken(ctx, "access:"+id+":password:old@web.acme.dev", time.Now().Add(time.Hour))),
		"another mode's":    scope(f.s.gateToken(ctx, "access:"+id+":signin@web.acme.dev", time.Now().Add(time.Hour))),
		"a preview's":       scope(f.s.gateToken(ctx, id+"@web.acme.dev", time.Now().Add(time.Hour))),
		"unsigned":          scope(strings.Split(good.Value, ".")[0] + "."),
		"a probe's name":    {Name: probeCookie, Value: good.Value},
		"an expired probe":  {Name: probeCookie, Value: f.s.gateToken(ctx, probeScope(id, "web.acme.dev"), time.Now().Add(-time.Second))},
		"another's probe":   {Name: probeCookie, Value: f.s.ProbeToken(ctx, "svc_other", "web.acme.dev")},
	} {
		if code := check("web.acme.dev", "/", c); code != 302 {
			t.Errorf("%s cookie: %d, want 302", name, code)
		}
	}
	if c := check("web.acme.dev", "/", scope("junk"), good); c != 204 {
		t.Errorf("a second cookie of the same name shuts the visitor out: %d", c)
	}
	if c := check("web.acme.dev", "/", &http.Cookie{Name: probeCookie, Value: f.s.ProbeToken(ctx, id, "web.acme.dev")}); c != 204 {
		t.Errorf("the uptime check: %d", c)
	}

	// Open paths, and the ways to write a path that only looks open.
	for uri, want := range map[string]int{
		"/api/webhooks": 204, "/api/webhooks/stripe?x=..": 204, "/api/webhooksx": 302, "/api": 302, "/API/webhooks": 302,
		"/api/webhooks/../admin": 302, "/api/webhooks/%2e%2e/admin": 302, "/api/webhooks/..%2fadmin": 302, `/api/webhooks/..\admin`: 302,
		"/api/webhooks/%252e%252e/admin": 302, "/api/webhooks//admin": 302, "/api/webhooks/;/admin": 302, "": 302,
	} {
		if c := check("web.acme.dev", uri); c != want {
			t.Errorf("%q: %d, want %d", uri, c, want)
		}
	}

	// A new password ends the old sign-ins; none at all lets nobody in.
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "another-one"}, nil)
	if c := check("web.acme.dev", "/", good); c != 302 {
		t.Errorf("a cookie from before the password changed: %d", c)
	}
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": ""}, nil)
	if res := auth("another-one", "10.1.1.3"); res.StatusCode != 401 {
		t.Errorf("a removed password: %d", res.StatusCode)
	}
	// Guessing slows down.
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "letmein123"}, nil)
	for range 6 {
		auth("guess", "10.9.9.9")
	}
	if res := auth("letmein123", "10.9.9.9"); res.StatusCode != 429 {
		t.Errorf("after six wrong guesses: %d", res.StatusCode)
	}
}

// The check fails closed: a host or service Passify doesn't know (it just
// started, or the proxy has an older config) is refused, never answered by
// the panel's page.
func TestUnknownChecksAreRefused(t *testing.T) {
	f := fullServer(t)
	f.s.panel = fstest.MapFS{"index.html": {Data: []byte("panel")}}
	f.h = f.s.Handler()
	for _, p := range []string{accessPath + "/svc_x/check", accessPath + "/svc_x/auth", accessPath + "/", gatePath + "/check", gatePath, gatePath + "/x"} {
		if res := f.visit(visit{host: "web.acme.dev", path: p, uri: "/", method: "GET"}); res.StatusCode != 503 {
			t.Errorf("%s: %d, want 503", p, res.StatusCode)
		}
	}
}

func TestSigninProtectedDomain(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "signin"})
	base := accessPath + "/" + id
	routesOf(t, f)
	stranger := visit{host: "web.acme.dev", path: base + "/check", uri: "/x", method: "GET"}
	if res := f.visit(stranger); res.StatusCode != 401 {
		t.Fatalf("with no panel domain to sign in at: %d", res.StatusCode)
	}
	if err := f.st.SetSetting(context.Background(), "system.panelHost", []byte("panel.test")); err != nil {
		t.Fatal(err)
	}
	res := f.visit(stranger)
	loc, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 302 || loc.Host != "panel.test" || loc.Path != "/api/v1/previews/signin" {
		t.Fatalf("%d %s", res.StatusCode, loc)
	}
	// Not signed in to the panel: sign in there first.
	if rec := f.raw("GET", loc.RequestURI(), "", nil, nil); rec.Code != 302 || !strings.HasPrefix(rec.Header().Get("Location"), "/preview-signin?") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Location"))
	}
	hop := func() *url.URL {
		rec := f.raw("GET", loc.RequestURI(), "tok_full", nil, nil)
		u, _ := url.Parse(rec.Header().Get("Location"))
		if rec.Code != 302 || u.Host != "web.acme.dev" || u.Path != base+"/auth" {
			t.Fatalf("signed in: %d %s", rec.Code, u)
		}
		return u
	}
	u := hop()
	// The code works once, on its own host.
	if res := f.visit(visit{host: generatedHost, path: u.RequestURI()}); res.StatusCode != 401 {
		t.Errorf("a code for another host: %d", res.StatusCode)
	}
	u = hop()
	res = f.visit(visit{host: "web.acme.dev", path: u.RequestURI()})
	if res.StatusCode != 302 || res.Header.Get("Location") != "/x" || len(res.Cookies()) != 1 {
		t.Fatalf("code: %d %v", res.StatusCode, res.Header)
	}
	stranger.cookies = res.Cookies()
	if res := f.visit(stranger); res.StatusCode != 204 {
		t.Errorf("signed in: %d", res.StatusCode)
	}
	if res := f.visit(visit{host: "web.acme.dev", path: u.RequestURI()}); res.StatusCode != 401 {
		t.Errorf("a used code: %d", res.StatusCode)
	}
	if rec := f.raw("GET", "/api/v1/previews/signin?host=evil.test&service="+id, "tok_full", nil, nil); rec.Code != 404 {
		t.Errorf("a host that isn't protected: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

// The visitor's address is the one the trusted proxy vouches for; what a
// visitor writes in X-Forwarded-For themselves doesn't count.
func TestAddressLists(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"allow": []string{"203.0.113.0/24", "2001:db8::7"}, "open": []string{"/hook"}})
	routesOf(t, f)
	base := accessPath + "/" + id
	for ip, want := range map[string]int{
		"203.0.113.9": 204, "2001:db8::7": 204, "::ffff:203.0.113.9": 204, "198.51.100.1": 403, "2001:db8::8": 403,
		"203.0.113.9, 198.51.100.1": 403, // the visitor claims an allowed address; the proxy appended the real one
		"garbage":                   403,
	} {
		if res := f.visit(visit{host: "web.acme.dev", path: base + "/check", uri: "/", method: "GET", ip: ip}); res.StatusCode != want {
			t.Errorf("%s: %d, want %d", ip, res.StatusCode, want)
		}
	}
	if res := f.visit(visit{host: "web.acme.dev", path: base + "/check", uri: "/hook", method: "POST", ip: "198.51.100.1"}); res.StatusCode != 204 {
		t.Errorf("an open path from anywhere: %d", res.StatusCode)
	}
	// Straight to passifyd, past the proxy: the header means nothing.
	r := httptest.NewRequest("GET", "http://web.acme.dev"+base+"/check", nil)
	r.RemoteAddr = "198.51.100.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	r.Header.Set("X-Forwarded-Uri", "/")
	if rec := serve(f.h, r); rec.Code != 403 {
		t.Errorf("a forged header: %d", rec.Code)
	}
}

func TestRedirectLoopAcrossServices(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	mk := func(name, host, to string) (int, string) {
		return f.do("POST", "/api/v1/services", map[string]any{"project": "acme", "name": name,
			"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "domains": []map[string]any{{"host": host, "redirect": map[string]any{"to": to}}}}}, nil)
	}
	if code, raw := mk("one", "a.dev", "b.dev"); code != 201 {
		t.Fatalf("%d %s", code, raw)
	}
	if code, raw := mk("two", "b.dev", "a.dev"); code != 409 || !strings.Contains(raw, "redirect_loop") {
		t.Fatalf("a circle through two services: %d %s", code, raw)
	}
	if code, raw := mk("two", "b.dev", "c.dev"); code != 201 {
		t.Fatalf("a chain: %d %s", code, raw)
	}
}

// A copy of a protected service keeps its password; a deleted one leaves
// none behind.
func TestAccessPasswordFollowsTheService(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "password"})
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "letmein123"}, nil)
	f.want(201, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "staging", "from": "production"}, nil)
	svcs, err := f.st.Services(context.Background(), store.ServiceFilter{})
	if err != nil || len(svcs) != 2 {
		t.Fatalf("%v %d", err, len(svcs))
	}
	for _, v := range svcs {
		if a, _ := f.s.accessSecret(context.Background(), v.ID); a.Hash == "" {
			t.Errorf("%s has no password", v.Environment)
		}
	}
	f.start("DELETE", "/api/v1/services/"+id, nil)
	if a, _ := f.s.accessSecret(context.Background(), id); a.Hash != "" {
		t.Error("the password outlives the service")
	}
}
