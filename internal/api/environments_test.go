package api

import (
	"testing"

	"passify/internal/spec"
	"passify/internal/store"
)

func TestRewriteHosts(t *testing.T) {
	m := map[string]string{
		"id.pipeville.dev":        "id-pr-3-pv.x.dev",
		"analytics.pipeville.dev": "analytics-web-pr-3-pv.x.dev",
	}
	for in, want := range map[string]string{
		"https://id.pipeville.dev":                              "https://id-pr-3-pv.x.dev",
		"https://analytics.pipeville.dev/api/auth/callback":     "https://analytics-web-pr-3-pv.x.dev/api/auth/callback",
		"id.pipeville.dev":                                      "id-pr-3-pv.x.dev",
		"https://paid.pipeville.dev":                            "https://paid.pipeville.dev",
		"a=https://id.pipeville.dev,b=https://id.pipeville.dev": "a=https://id-pr-3-pv.x.dev,b=https://id-pr-3-pv.x.dev",
		"https://id.pipeville.dev.evil.com":                     "https://id.pipeville.dev.evil.com",
	} {
		if got := rewriteHosts(in, m); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}

func TestHostMapAndMainURL(t *testing.T) {
	mk := func(name string, ds ...spec.Domain) store.Service {
		return store.Service{Name: name, Spec: &spec.Service{Kind: spec.KindApp, Image: "x", Domains: ds}}
	}
	base := []store.Service{
		mk("crm-api", spec.Domain{Host: "crm.example.dev", Paths: []string{"/api"}, Port: 1}),
		mk("crm-web", spec.Domain{Host: "crm.example.dev", Port: 2}),
		mk("worker"),
	}
	hosts, dropped := hostMap(base, "pr-7", "pv", "x.dev")
	if hosts["crm.example.dev"] != "crm-web-pr-7-pv.x.dev" || len(dropped) != 0 {
		t.Fatalf("hosts %v dropped %v", hosts, dropped)
	}
	if u := mainURL(base, hosts, "pr-7", "pv", "x.dev"); u != "https://crm-web-pr-7-pv.x.dev" {
		t.Fatal(u)
	}
	if _, dropped := hostMap(base, "pr-7", "pv", ""); len(dropped) != 1 {
		t.Fatal("without a platform domain custom hosts are dropped")
	}
}
