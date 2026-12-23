package proxy

import (
	"bytes"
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

// Routes that use none of the newer domain options must give the proxy
// exactly the bytes they did in 1.6.4: testdata/routes.json was written by
// that version. If this fails, an update would change how every existing
// domain is served. Don't regenerate the file to make it pass.
func TestExistingRoutesRenderTheSameBytes(t *testing.T) {
	c := New(Config{HTTPPort: 80, HTTPSPort: 443, ACMEEmail: "ops@example.com"})
	c.SetTrustedProxies([]string{"172.18.0.5/32"})
	c.SetCertificates([]PEMCert{{Cert: "cert", Key: "key", Names: []string{"*.apps.example.com"}}})
	got, err := json.Marshal(c.Render(goldenRoutes()))
	if err != nil {
		t.Fatal(err)
	}
	const file = "testdata/routes.json"
	if os.Getenv("WRITE_GOLDEN") != "" {
		_ = os.WriteFile(file, got, 0o644)
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the proxy config of existing routes changed:\n got %s\nwant %s", got, want)
	}
}
