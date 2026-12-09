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
