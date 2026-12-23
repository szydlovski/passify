package api

import (
	"strings"
	"testing"

	"passify/internal/store"
)

type obj = map[string]any

func domain(host string) []obj { return []obj{{"host": host, "port": 80}} }

// The services of a file are checked against each other, as they will be.
func TestApplyChecksTheFileAsAWhole(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", obj{"name": "acme"}, nil)
	if raw := f.apply(422, obj{"a": obj{"image": "nginx", "domains": domain("x.acme.dev")}, "b": obj{"image": "nginx", "domains": domain("x.acme.dev")}}); !strings.Contains(raw, "acme.production.b") {
		t.Errorf("two services on one address: %s", raw)
	}
	port := func(n int) []obj { return []obj{{"port": 5432, "public": n}} }
	if raw := f.apply(422, obj{"a": obj{"image": "nginx", "ports": port(15555)}, "b": obj{"image": "nginx", "ports": port(15555)}}); !strings.Contains(raw, "15555 is used by") {
		t.Errorf("two services on one port: %s", raw)
	}
	loop := func(host, to string) []obj { return []obj{{"host": host, "redirect": obj{"to": to}}} }
	f.apply(422, obj{"a": obj{"image": "nginx", "domains": loop("a.dev", "b.dev")}, "b": obj{"image": "nginx", "domains": loop("b.dev", "a.dev")}})
	if all, _ := f.st.Services(t.Context(), store.ServiceFilter{}); len(all) != 0 {
		t.Fatalf("a refused file created %d services", len(all))
	}

	// Ports left to Passify differ, and stay on the next apply.
	auto := obj{"a": obj{"image": "nginx", "ports": port(0)}, "b": obj{"image": "nginx", "ports": port(0)}}
	public := func(name string) int {
		v, err := f.s.loadService(t.Context(), "acme.production."+name)
		if err != nil {
			t.Fatal(err)
		}
		return v.Spec.Ports[0].Public
	}
	f.apply(200, auto)
	a, b := public("a"), public("b")
	if a == b || a == 0 || b == 0 {
		t.Errorf("Passify picked %d and %d", a, b)
	}
	if f.apply(200, auto); public("a") != a || public("b") != b {
		t.Errorf("the ports moved from %d, %d to %d, %d", a, b, public("a"), public("b"))
	}

	// One commit hands an address on, or swaps two.
	f.apply(200, obj{"a": obj{"image": "nginx", "domains": domain("x.acme.dev")}, "b": obj{"image": "nginx", "domains": domain("y.acme.dev")}})
	f.apply(200, obj{"a": obj{"image": "nginx", "domains": domain("y.acme.dev")}, "b": obj{"image": "nginx", "domains": domain("x.acme.dev")}})
	f.apply(200, obj{"a": obj{"image": "nginx", "domains": []obj{}}, "b": obj{"image": "nginx", "domains": domain("x.acme.dev")}})
	// An address of a service the file doesn't name is still taken.
	f.apply(422, obj{"c": obj{"image": "nginx", "domains": domain("x.acme.dev")}})
}

func TestMisspelledSettingsInTheFile(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", obj{"name": "acme"}, nil)
	for word, svc := range map[string]obj{
		"shard":      {"bucket": obj{"shard": true}},
		"conections": {"database": obj{"engine": "postgres", "conections": 5}},
		"mem":        {"image": "nginx", "limits": obj{"mem": 512}},
		"readonly_":  {"image": "nginx", "volumes": []obj{{"name": "d", "target": "/d", "readonly_": true}}},
		"pth":        {"image": "nginx", "health": obj{"pth": "/x"}},
		"publc":      {"image": "nginx", "ports": []obj{{"port": 99, "publc": 1234}}},
	} {
		if raw := f.apply(422, obj{"web": svc}); !strings.Contains(raw, word) {
			t.Errorf("%s isn't named: %s", word, raw)
		}
	}
}

// What an export writes can be applied where it came from, host access too.
func TestExportWithHostAccessApplies(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", obj{"name": "acme"}, nil)
	v := createService(t, f, "st", obj{"kind": "compose", "compose": obj{"inline": "services:\n  web:\n    image: nginx\n", "host": true}})
	var exp struct {
		Text  string
		Notes []string
	}
	f.want(200, "GET", "/api/v1/projects/acme/environments/production/stack/export", nil, &exp)
	if !strings.Contains(strings.Join(exp.Notes, "\n"), "st: host access stays in Passify") {
		t.Errorf("notes: %q", exp.Notes)
	}
	f.want(200, "POST", "/api/v1/projects/acme/environments/production/stack/apply", obj{"file": exp.Text, "deploy": false}, nil)
	if after, _ := f.st.Service(t.Context(), v.ID); !after.Spec.Compose.Host || after.Revision != v.Revision {
		t.Errorf("applying the export changed the stack: r%d, host %v", after.Revision, after.Spec.Compose.Host)
	}
}

// Where a repository's file is in charge, no other file is applied, and
// data can't move away from what the file says.
func TestFollowedFileIsTheOnlyOne(t *testing.T) {
	f := fullServer(t)
	srv, _ := deadServer(t, f)
	web := createService(t, f, "web", obj{"kind": "app", "image": "nginx:1", "volumes": []obj{{"name": "data", "target": "/d"}}})
	shop := createService(t, f, "shop", obj{"kind": "compose", "compose": obj{"inline": "services:\n  pg:\n    image: postgres:17\n"}})
	if err := f.st.SetStack(t.Context(), web.EnvID, &store.Stack{Repo: "acme/web", Branch: "main", Auto: true, SyncedAt: "2026-01-01T00:00:00Z",
		Managed: map[string][]string{"web": {"image"}, "shop": {"compose"}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		body obj
	}{
		{"/projects/acme/environments/production/stack/apply", obj{"file": obj{"services": obj{"web": obj{"image": "nginx:2"}}}}},
		{"/services/" + web.ID + "/move", obj{"server": srv.Name}},
		{"/services/" + shop.ID + "/databases/pg/move", obj{"name": "db"}},
	} {
		if raw := f.want(409, "POST", "/api/v1"+c.path, c.body, nil); !strings.Contains(raw, fileLockCode) {
			t.Errorf("%s: %s", c.path, raw)
		}
	}
	var plan struct{ Problems []string }
	f.want(200, "POST", "/api/v1/projects/acme/environments/production/stack/plan", obj{"file": obj{"services": obj{"web": obj{"image": "nginx:2"}}}}, &plan)
	if len(plan.Problems) != 1 || !strings.Contains(plan.Problems[0], "acme/web@main") {
		t.Errorf("the plan doesn't say it can't be applied: %q", plan.Problems)
	}
	if v, _ := f.st.Service(t.Context(), web.ID); v.Revision != web.Revision {
		t.Error("the service changed")
	}
}

// A refused request changes nothing, and a plan refuses what saving would.
func TestRefusedMeansUnchanged(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", obj{"name": "acme"}, nil)
	web := createService(t, f, "web", obj{"kind": "app", "image": "nginx:1"})
	f.want(409, "POST", "/api/v1/services", obj{"project": "acme", "name": "web", "spec": obj{"kind": "app", "image": "x"}, "inputs": obj{"LEFT": "over"}}, nil)
	if raw := f.want(200, "GET", "/api/v1/projects/acme/variables", nil, nil); strings.Contains(raw, "LEFT") {
		t.Error("a refused service left its inputs behind")
	}
	other := obj{"spec": obj{"kind": "bucket", "bucket": obj{}}}
	f.want(422, "PUT", "/api/v1/services/"+web.ID+"/spec", other, nil)
	f.want(422, "POST", "/api/v1/services/"+web.ID+"/plan", other, nil)

	// Saved, but not deployed: the answer says so.
	f.want(200, "PUT", "/api/v1/projects/acme/inputs/NOPE", obj{"description": "x"}, nil)
	raw := f.want(422, "PUT", "/api/v1/services/"+web.ID+"/spec?deploy=1", obj{"spec": obj{"kind": "app", "image": "nginx:2", "env": obj{"K": "${{env.NOPE}}"}}}, nil)
	if !strings.Contains(raw, "missing_inputs") || !strings.Contains(raw, "saved as r2") {
		t.Errorf("a refused deploy: %s", raw)
	}
}
