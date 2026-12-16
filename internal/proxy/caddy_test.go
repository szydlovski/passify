package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

// A host split between an SPA on "/" and an API on paths (crm.pipeville.dev)
// must match the API paths first.
func TestRenderPathPriority(t *testing.T) {
	c := New(Config{HTTPPort: 80, HTTPSPort: 443})
	doc := c.Render([]Route{
		{Host: "crm.example.dev", Upstream: "spa:8080", TLS: true},
		{Host: "crm.example.dev", Paths: []string{"/api", "/auth"}, Upstream: "api:7600", TLS: true},
		{Host: "web.localhost", Upstream: "web:80", TLS: false},
	})
	b, _ := json.Marshal(doc)
	s := string(b)
	if strings.Index(s, "api:7600") > strings.Index(s, "spa:8080") {
		t.Fatalf("path route must come before catch-all: %s", s)
	}
	if !strings.Contains(s, `"/api/*"`) || !strings.Contains(s, `"/api"`) {
		t.Fatalf("missing path matchers: %s", s)
	}
	servers := doc["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	if len(servers["http"].(map[string]any)["routes"].([]any)) != 2 { // route + 404 fallback
		t.Fatal("plain route must be on the http server")
	}
	if len(servers["https"].(map[string]any)["routes"].([]any)) != 3 {
		t.Fatal("tls routes must be on the https server")
	}
	if strings.Contains(s, "routed here") || !strings.Contains(s, `{"handler":"static_response","status_code":404}`) {
		t.Fatalf("unrouted hosts must get a bare 404: %s", s)
	}
}

func TestRenderEmpty(t *testing.T) {
	doc := New(Config{HTTPPort: 8080, HTTPSPort: 8443}).Render(nil)
	servers := doc["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	if _, ok := servers["https"]; ok {
		t.Fatal("no https server without tls routes")
	}
}

func TestEdgeRouteSaysHTTPS(t *testing.T) {
	doc := New(Config{HTTPPort: 80, HTTPSPort: 443}).Render([]Route{{Host: "a.example.com", Upstream: "x:80", Edge: true}})
	b, _ := json.Marshal(doc)
	if !strings.Contains(string(b), `"X-Forwarded-Proto":["https"]`) {
		t.Fatalf("edge route lacks X-Forwarded-Proto https: %s", b)
	}
}

// Only the tunnel agent may tell Caddy the visitor's address; with no
// tunnel, nobody can.
func TestTrustedProxies(t *testing.T) {
	c := New(Config{HTTPPort: 80, HTTPSPort: 443})
	routes := []Route{{Host: "a.example", Upstream: "a:80", Edge: true}}
	servers := func() map[string]any {
		return c.Render(routes)["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	}
	if _, ok := servers()["http"].(map[string]any)["trusted_proxies"]; ok {
		t.Fatal("trusted proxies without a tunnel")
	}
	c.SetTrustedProxies([]string{"172.18.0.3/32"})
	tp, ok := servers()["http"].(map[string]any)["trusted_proxies"].(map[string]any)
	if !ok || tp["source"] != "static" || len(tp["ranges"].([]string)) != 1 {
		t.Fatalf("trusted proxies %v", tp)
	}
	c.SetTrustedProxies(nil)
	if _, ok := servers()["http"].(map[string]any)["trusted_proxies"]; ok {
		t.Fatal("trusted proxies kept after the tunnel went away")
	}
}

func TestAdminIsASocketByDefault(t *testing.T) {
	c := New(Config{AdminSocket: "/data/caddy-admin/admin.sock"})
	admin := c.Render(nil)["admin"].(map[string]any)
	if admin["listen"] != "unix//run/passify-admin/admin.sock|0666" {
		t.Fatalf("admin listens on %v", admin["listen"])
	}
	if !c.UsesSocket() {
		t.Fatal("UsesSocket = false")
	}
	tcp := New(Config{AdminSocket: "/x", AdminURL: "http://127.0.0.1:2019"})
	if tcp.UsesSocket() || tcp.Render(nil)["admin"].(map[string]any)["listen"] != "0.0.0.0:2019" {
		t.Fatal("PASSIFY_CADDY_ADMIN must keep the TCP listener")
	}
}

func TestHeldHostsGetNoCertificate(t *testing.T) {
	c := New(Config{HTTPPort: 8080, HTTPSPort: 8443})
	routes := []Route{{Host: "old.example.com", Upstream: "a:80", TLS: true}, {Host: "new.example.com", Upstream: "b:80", TLS: true}}
	render := func() string {
		b, err := json.Marshal(c.Render(routes))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	c.HoldCertificates([]string{"old.example.com"})
	if s := render(); !strings.Contains(s, `"skip_certificates":["old.example.com"]`) {
		t.Errorf("a held host gets a certificate: %s", s)
	}
	c.HoldCertificates(nil)
	if s := render(); strings.Contains(s, "skip_certificates") {
		t.Errorf("still held: %s", s)
	}
}
