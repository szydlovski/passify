package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
