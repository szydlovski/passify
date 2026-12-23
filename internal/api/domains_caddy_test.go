package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/proxy"
)

// stored puts a certificate where Caddy keeps the ones it got itself.
func (r *caddyRig) stored(host string) {
	r.t.Helper()
	c := testCert(r.t, host)
	dir := filepath.Join(r.data, "caddy", "certificates", "acme-v02.api.letsencrypt.org-directory", host)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	for ext, b := range map[string]string{".crt": c.Cert, ".key": c.Key, ".json": `{"sans":["` + host + `"],"issuer_data":{}}`} {
		if err := os.WriteFile(filepath.Join(dir, host+ext), []byte(b), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
}

// Hosts under someone's wildcard domain keep certificates of their own.
func TestCaddyWildcardLeavesOtherHostsTheirHTTPS(t *testing.T) {
	r := newRig(t, nil, "", nil)
	hosts := []string{"web.acme.dev", "new.acme.dev", "deep.er.acme.dev"}
	for _, h := range hosts {
		r.stored(h)
	}
	web := proxy.Route{Host: hosts[0], TLS: true, Upstream: "x:80", ServiceID: "a"}
	wild := proxy.Route{Host: "*.acme.dev", TLS: true, Upstream: "x:80", ServiceID: "b"}
	r.load([]proxy.Route{web})
	r.load([]proxy.Route{web, wild, {Host: hosts[1], TLS: true, Upstream: "x:80", ServiceID: "a"}, {Host: hosts[2], TLS: true, Upstream: "x:80", ServiceID: "a"}})
	for _, h := range hosts {
		if got := r.get(h, "/"); !strings.HasPrefix(got, "200") {
			t.Errorf("%s: %s", h, got)
		}
	}
}

// Header values are text: Caddy must not fill in its placeholders.
func TestCaddyHeadersAreText(t *testing.T) {
	dir := t.TempDir()
	key, site := filepath.Join(dir, "other.key"), filepath.Join(dir, "site")
	if err := os.Mkdir(site, 0o755); err != nil {
		t.Fatal(err)
	}
	for f, b := range map[string]string{key: "PRIVATE", filepath.Join(site, "index.html"): "hi"} {
		if err := os.WriteFile(f, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	values := map[string]string{
		"X-Plain": "{file." + key + "}", "X-Escaped": `\{file.` + key + "}", "X-Twice": `\\{file.` + key + "}",
		"X-Nested": "{{file." + key + "}}", "X-Env": "{env.HOME}", "X-Json": `{"a":"b"}`,
	}
	r := newRig(t, nil, "", []proxy.Route{
		{Host: "site.test", ServiceID: "s", Static: &proxy.StaticSite{Root: site, Headers: values}},
		{Host: "app.test", ServiceID: "a", Upstream: "x:80", Headers: values},
	})
	for _, host := range []string{"site.test", "app.test"} {
		q, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", r.http), nil)
		q.Host = host
		res, err := http.DefaultTransport.RoundTrip(q)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		for k, want := range values {
			if got := res.Header.Get(k); got != want {
				t.Errorf("%s %s: %q, want %q", host, k, got, want)
			}
		}
	}
}

// Plain HTTP on a host served over HTTPS goes to HTTPS, whichever way its
// certificate came and whatever wildcard covers it.
func TestCaddyPlainHTTPGoesToHTTPS(t *testing.T) {
	web := proxy.Route{Host: "web.acme.dev", TLS: true, Upstream: "x:80", ServiceID: "a"}
	gen := proxy.Route{Host: "web-production-acme.apps.test", TLS: true, Upstream: "x:80", ServiceID: "a", Generated: true}
	for name, c := range map[string]struct {
		certs string
		rs    []proxy.Route
	}{
		"Caddy's own certificate":         {"", []proxy.Route{web}},
		"a loaded certificate":            {"web.acme.dev", []proxy.Route{web}},
		"only generated addresses":        {"*.apps.test", []proxy.Route{gen}},
		"next to a generated address":     {"*.apps.test", []proxy.Route{web, gen}},
		"another service's HTTP wildcard": {"", []proxy.Route{web, {Host: "*.acme.dev", Upstream: "x:80", ServiceID: "b"}}},
		"a path over plain HTTP":          {"", []proxy.Route{web, {Host: "web.acme.dev", Paths: []string{"/hook"}, Upstream: "x:80", ServiceID: "b"}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil, c.certs, c.rs)
			host := c.rs[0].Host
			if got := r.plain(host, "/a?b"); !strings.HasPrefix(got, "308 https://"+host+"/a?b ") {
				t.Errorf("%s", got)
			}
			if name == "a path over plain HTTP" {
				if got := r.plain(host, "/hook"); !strings.HasPrefix(got, "200") {
					t.Errorf("/hook: %s", got)
				}
			}
			if got := r.plain("unknown.test", "/"); !strings.HasPrefix(got, "404") {
				t.Errorf("an unknown host: %s", got)
			}
		})
	}
}

// The longest path that matches wins, whatever else a route lists.
func TestCaddyLongestPathWins(t *testing.T) {
	web, api := echoApp(t, "WEB"), echoApp(t, "API")
	r := newRig(t, nil, "", []proxy.Route{
		{Host: "x.test", Paths: []string{"/", "/dashboard"}, Upstream: web, ServiceID: "web"},
		{Host: "x.test", Paths: []string{"/api"}, Upstream: api, ServiceID: "api"},
		{Host: "y.test", Paths: []string{"/app", "/static-files"}, Upstream: web, ServiceID: "web"},
		{Host: "y.test", Paths: []string{"/app/api/"}, Upstream: api, ServiceID: "api"},
	})
	for _, c := range [][3]string{{"x.test", "/api/users", "API"}, {"x.test", "/dashboard", "WEB"}, {"x.test", "/apiary", "WEB"},
		{"y.test", "/app/api/users", "API"}, {"y.test", "/app/x", "WEB"}, {"y.test", "/static-files", "WEB"}} {
		if got := r.plain(c[0], c[1]); !strings.Contains(got, c[2]) {
			t.Errorf("%s%s: %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

// A protected domain with a path longer than Passify's own can be signed in to.
func TestCaddySigninPageWithLongPaths(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "password", "paths": []string{"/", "/administration"}})
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "letmein123"}, nil)
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, f.h, "web.acme.dev", rs)
	if got := r.get("web.acme.dev", accessPath+"/"+id+"/auth"); !strings.HasPrefix(got, "200") || !strings.Contains(got, `type="password"`) {
		t.Errorf("%.200s", got)
	}
}

// A change to one service leaves the websockets of the others open.
func TestCaddyWebsocketOutlivesAChange(t *testing.T) {
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, b, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprint(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_, _ = io.Copy(c, b)
	}))
	t.Cleanup(ws.Close)
	app := proxy.Route{Host: "ws.test", Upstream: strings.TrimPrefix(ws.URL, "http://"), ServiceID: "a"}
	r := newRig(t, nil, "", []proxy.Route{app})
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.http))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: ws.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	br := bufio.NewReader(c)
	if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != 101 {
		t.Fatalf("%v %v", res, err)
	}
	echo := func() error {
		fmt.Fprint(c, "ping\n")
		_, err := br.ReadString('\n')
		return err
	}
	if err := echo(); err != nil {
		t.Fatal(err)
	}
	r.load([]proxy.Route{app, {Host: "new.test", Upstream: "x:80", ServiceID: "b"}})
	time.Sleep(300 * time.Millisecond)
	if err := echo(); err != nil {
		t.Errorf("after a change to another service: %v", err)
	}
}

// Behind another proxy the visitor's address is the one it passes on, once
// it is named in PASSIFY_TRUSTED_PROXIES; nobody else can claim one.
func TestCaddyFrontProxyAddress(t *testing.T) {
	f := fullServer(t)
	protectedApp(t, f, map[string]any{"allow": []string{"203.0.113.0/24"}})
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, f.h, "web.acme.dev", rs)
	in, out := "X-Forwarded-For: 203.0.113.9", "X-Forwarded-For: 203.0.113.9, 198.51.100.1"
	if got := r.get("web.acme.dev", "/", in); !strings.HasPrefix(got, "403") {
		t.Errorf("an address from nobody known: %.80s", got)
	}
	r.caddy.SetFrontProxies([]string{"127.0.0.1/32"})
	r.load(rs)
	if got := r.get("web.acme.dev", "/", in); !strings.HasPrefix(got, "200") {
		t.Errorf("a visitor in the range: %.80s", got)
	}
	if got := r.get("web.acme.dev", "/", out); !strings.HasPrefix(got, "403") {
		t.Errorf("a visitor who claims an address: %.80s", got)
	}
}

// Passify's own cookies on a host stay between the browser and Passify.
func TestCaddyKeepsPassifysCookies(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"paths": []string{"/admin"}, "access": "password"})
	addApp(t, f, "blog", map[string]any{"host": "web.acme.dev", "paths": []string{"/blog"}})
	addApp(t, f, "rest", map[string]any{"host": "*.acme.dev"})
	f.want(200, "PUT", "/api/v1/services/"+id+"/access", map[string]any{"password": "letmein123"}, nil)
	res := f.visit(visit{host: "web.acme.dev", path: accessPath + "/" + id + "/auth", form: url.Values{"password": {"letmein123"}}})
	if len(res.Cookies()) != 1 {
		t.Fatalf("sign in: %d", res.StatusCode)
	}
	own := res.Cookies()[0]
	rs, err := f.eng.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, f.h, "web.acme.dev", rs)
	header := "Cookie: passify_probe=x; a=1; my-passify_preview=1; " + own.Name + "=" + own.Value + "; " + probeCookie + "=x.y; passify_preview=z; b=2"
	for _, path := range []string{"/admin", "/blog", "/"} {
		if got := r.get("web.acme.dev", path, header); !strings.Contains(got, `APP uri=`+path+` cookie="a=1; my-passify_preview=1; b=2"`) {
			t.Errorf("%s: %s", path, got)
		}
	}
}
