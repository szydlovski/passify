package engine

import (
	"context"
	"strings"
	"testing"

	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

func TestPlatformHost(t *testing.T) {
	if h := PlatformHost("web", "production", "shop", "apps.example.com"); h != "web-production-shop.apps.example.com" {
		t.Fatal(h)
	}
	long := PlatformHost(strings.Repeat("a", 40), "pr-123", strings.Repeat("b", 40), "x.dev")
	label, _, _ := strings.Cut(long, ".")
	if len(label) > 63 || long == PlatformHost(strings.Repeat("a", 40), "pr-124", strings.Repeat("b", 40), "x.dev") {
		t.Fatalf("long label %q", long)
	}
	if !UnderPlatform("a-b-c.x.dev", "x.dev") || UnderPlatform("a.b.x.dev", "x.dev") || UnderPlatform("x.dev", "x.dev") {
		t.Fatal("UnderPlatform")
	}
}

func svc(id, env, name string, ds ...spec.Domain) store.Service {
	return store.Service{ID: id, EnvID: env, Environment: env, Project: "pv", Name: name,
		Spec: &spec.Service{Kind: spec.KindApp, Image: "x", Domains: ds}}
}

func TestPlatformRoutesKeepPathSharing(t *testing.T) {
	// analytics.example.com: the SPA serves /, the API serves /api.
	web := svc("s1", "production", "analytics-web", spec.Domain{Host: "analytics.example.com", Port: 80})
	api := svc("s2", "production", "analytics-api", spec.Domain{Host: "analytics.example.com", Paths: []string{"/api"}, Port: 3000},
		spec.Domain{Port: 3000})
	owners := HostOwners([]store.Service{api, web})
	if owners["analytics.example.com"] != "analytics-web" {
		t.Fatalf("owner %v", owners)
	}
	routes := []proxy.Route{
		{Host: "analytics.example.com", ServiceID: "s1", Upstream: "web:80", TLS: true},
		{Host: "analytics.example.com", Paths: []string{"/api"}, ServiceID: "s2", Upstream: "api:3000", TLS: true},
		{Host: "analytics-api-production-pv.x.dev", ServiceID: "s2", Upstream: "api:3000", TLS: true, Generated: true},
	}
	e := &Engine{}
	out := e.platformRoutes(context.Background(), []store.Service{web, api}, routes, "x.dev")
	got := map[string]string{}
	for _, r := range out {
		got[r.Host+strings.Join(r.Paths, ",")] = r.Upstream
	}
	want := map[string]string{
		"analytics-web-production-pv.x.dev":     "web:80",
		"analytics-web-production-pv.x.dev/api": "api:3000",
		"analytics-api-production-pv.x.dev":     "api:3000",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s → %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if len(out) != 5 {
		t.Errorf("want 5 routes, got %d", len(out))
	}
}

func TestRoutedDomainsAndShadowing(t *testing.T) {
	site := store.Service{ID: "s1", Name: "site", Kind: spec.KindStatic, Spec: &spec.Service{Kind: spec.KindStatic}}
	if ds := routedDomains(site); len(ds) != 1 || !ds[0].Platform() {
		t.Fatalf("a static site with no domains gets its platform address: %+v", ds)
	}
	worker := store.Service{ID: "s2", Name: "worker", Kind: spec.KindApp, Spec: &spec.Service{Kind: spec.KindApp, Image: "x"}}
	if ds := routedDomains(worker); len(ds) != 0 {
		t.Fatalf("a worker stays unrouted: %+v", ds)
	}
	routes := []proxy.Route{
		{Host: "web-production-shop.x.dev", ServiceID: "s1", Generated: true},
		{Host: "web-production-shop.x.dev", ServiceID: "s3"},
		{Host: "api-production-shop.x.dev", ServiceID: "s4", Generated: true},
	}
	out := dropShadowed(routes)
	if len(out) != 2 || out[0].ServiceID != "s3" || out[1].ServiceID != "s4" {
		t.Fatalf("custom domain wins over a generated host: %+v", out)
	}
}
