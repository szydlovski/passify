package proxy

import (
	"encoding/json"
	"os"
	"testing"
)

// goldenRoutes is one route of every kind that existed before domains could
// redirect, be protected or send headers.
func goldenRoutes() []Route {
	return append(previewRoutes(),
		Route{Host: "crm.example.dev", Upstream: "spa:8080", TLS: true, ServiceID: "a"},
		Route{Host: "crm.example.dev", Paths: []string{"/api", "/auth/"}, Upstream: "api:7600", TLS: true, ServiceID: "b", AccessLog: true},
		Route{Host: "plain.localhost", Upstream: "web:80", ServiceID: "c"},
		Route{Host: "edge.example.com", Upstream: "web:80", ServiceID: "d", Edge: true},
		Route{Host: "off.example.com", Upstream: "stopped:80", ServiceID: "e", Stopped: true, TLS: true},
		Route{Host: "site.example.com", Upstream: "static:80", ServiceID: "f", TLS: true,
			Static: &StaticSite{Root: "/srv/sites/f/1", SPA: true, AssetsDir: "assets", Headers: map[string]string{"X-Frame-Options": "DENY"}}},
		Route{Host: "docs.example.com", Upstream: "static:80", ServiceID: "g", Edge: true, Static: &StaticSite{Root: "/srv/sites/g/1"}},
	)
}

// Routes that use none of the newer domain options must be served as they
// were in 1.6.4: testdata/routes.json was written by that version. What 2.0
// changes for every domain on purpose is taken out by sameAs164; anything
// else that differs would change how existing domains are served. Don't
// regenerate the file to make it pass.
func TestExistingRoutesRenderAsBefore(t *testing.T) {
	c := New(Config{HTTPPort: 80, HTTPSPort: 443, ACMEEmail: "ops@example.com"})
	c.SetTrustedProxies([]string{"172.18.0.5/32"})
	c.SetCertificates([]PEMCert{{Cert: "cert", Key: "key", Names: []string{"*.apps.example.com"}}})
	raw, err := json.Marshal(c.Render(goldenRoutes()))
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile("testdata/routes.json")
	if err != nil {
		t.Fatal(err)
	}
	got, want := sameAs164(t, raw), sameAs164(t, old)
	if got != want {
		t.Fatalf("the proxy config of existing routes changed:\n got %s\nwant %s", got, want)
	}
}

// sameAs164 takes out the redirects to HTTPS that Passify now makes itself,
// the time websockets stay open, and the split into one route per path.
func sameAs164(t *testing.T, raw []byte) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	if auto, ok := servers["https"].(map[string]any)["automatic_https"].(map[string]any); ok {
		delete(auto, "disable_redirects")
	}
	for _, srv := range servers {
		srv := srv.(map[string]any)
		var routes []any
		for _, r := range srv["routes"].([]any) {
			r := r.(map[string]any)
			for _, h := range r["handle"].([]any) {
				delete(h.(map[string]any), "stream_close_delay")
			}
			ms, _ := r["match"].([]any)
			if len(ms) == 0 {
				routes = append(routes, r)
				continue
			}
			m := ms[0].(map[string]any)
			paths, _ := m["path"].([]any)
			if h := r["handle"].([]any)[0].(map[string]any); m["header"] == nil && paths == nil && h["status_code"] == float64(308) {
				continue
			}
			if len(paths) == 0 {
				routes = append(routes, r)
				continue
			}
			var split []string
			for i := 0; i < len(paths); i += 2 {
				b, _ := json.Marshal([]any{m["host"], paths[i : i+2], r["handle"], r["terminal"]})
				split = append(split, string(b))
			}
			for _, s := range split {
				routes = append(routes, s)
			}
		}
		// Paths of one host are now in order of length; none here overlap.
		for i := 1; i < len(routes); i++ {
			a, ok1 := routes[i-1].(string)
			b, ok2 := routes[i].(string)
			if ok1 && ok2 && a > b {
				routes[i-1], routes[i] = b, a
			}
		}
		srv["routes"] = routes
	}
	b, _ := json.Marshal(doc)
	return string(b)
}
