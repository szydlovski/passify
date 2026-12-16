package stack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"passify/internal/spec"
)

const sample = `{
  "name": "acme",
  "inputs": {"STRIPE_KEY": "Stripe dashboard → API keys", "SESSION": {"description": "cookie key", "generate": true}},
  "services": {
    "web": {"kind": "static", "domains": [{"host": "acme.example.com", "port": 0}]},
    "api": {"build": {"builder": "railpack", "context": "api"}, "git": {"watchPaths": ["api/**"]},
            "env": {"DATABASE_URL": "${{db.url}}", "STRIPE_KEY": "${{env.STRIPE_KEY}}"},
            "domains": [{"host": "acme.example.com", "paths": ["/api"], "port": 8080}]},
    "db": {"database": {"engine": "postgres", "version": "17"}}
  }
}`

func TestParse(t *testing.T) {
	f, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Names(); !slices.Equal(got, []string{"db", "api", "web"}) {
		t.Fatalf("names %v", got)
	}
	if !f.Inputs["SESSION"].Generate || f.Inputs["STRIPE_KEY"].Description == "" {
		t.Fatalf("inputs %+v", f.Inputs)
	}
	for _, bad := range []string{
		`{"services": {}}`,
		`{"services": {"API": {"image": "x"}}}`,
		`{"services": {"api": {"imag": "x"}}}`,
		`{"services": {"api": {"image": "x"}}, "extra": 1}`,
		`{"services": {"db": {"database": {"version": ""}}}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%s) passed", bad)
		}
	}
}

func TestOverlay(t *testing.T) {
	f, _ := Parse([]byte(sample))
	src := Source{Repo: "acme/app", Branch: "main"}

	sp, fields, err := Overlay(nil, f.Services["api"], src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Kind != spec.KindApp || sp.Git.Repo != "acme/app" || sp.Git.Branch != "main" || sp.Git.WatchPaths[0] != "api/**" {
		t.Fatalf("api %+v git %+v", sp, sp.Git)
	}
	if !slices.Equal(fields, []string{"build", "domains", "env", "git"}) {
		t.Fatalf("fields %v", fields)
	}

	// The panel's own variables and fields the file doesn't name survive.
	cur := *sp
	cur.Env = map[string]string{"STRIPE_KEY": "old", "EXTRA": "kept"}
	cur.StopGrace = 30
	sp2, _, err := Overlay(&cur, f.Services["api"], src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sp2.Env["EXTRA"] != "kept" || sp2.Env["STRIPE_KEY"] != "${{env.STRIPE_KEY}}" || sp2.StopGrace != 30 {
		t.Fatalf("merge %+v", sp2)
	}

	// Kind can't change.
	db := &spec.Service{Kind: spec.KindApp, Image: "x"}
	if _, _, err := Overlay(db, f.Services["db"], src, nil); err == nil {
		t.Fatal("kind change allowed")
	}

	// Source-built services need a repository.
	if _, _, err := Overlay(nil, f.Services["web"], Source{}, nil); err == nil {
		t.Fatal("no repo allowed")
	}

	// An image in the file replaces a git source.
	img, _, err := Overlay(sp, json.RawMessage(`{"image":"nginx"}`), src, nil)
	if err != nil || img.Git != nil || img.Build != nil || img.Image != "nginx" {
		t.Fatalf("image overlay %+v %v", img, err)
	}

	// Previews map custom hosts.
	pv, _, err := Overlay(nil, f.Services["api"], src, func(h string) string { return "" })
	if err != nil || pv.Domains[0].Host != "" || pv.Domains[0].Paths[0] != "/api" {
		t.Fatalf("mapped %+v %v", pv.Domains, err)
	}
}

func TestExport(t *testing.T) {
	f, _ := Parse([]byte(sample))
	src := Source{Repo: "https://github.com/Acme/App.git", Branch: "main"}
	var svcs []Named
	for _, n := range f.Names() {
		sp, _, err := Overlay(nil, f.Services[n], src, nil)
		if err != nil {
			t.Fatal(err)
		}
		sp.Normalize(n)
		if n == "api" {
			sp.Env["LOG_LEVEL"] = "debug"
			sp.Build.Secrets = map[string]string{"NPM_TOKEN": "s3cret"}
		}
		if n == "db" {
			sp.Database.Password = "hunter2"
		}
		svcs = append(svcs, Named{n, sp})
	}
	out, notes := Export("acme", svcs, map[string]string{"STRIPE_KEY": "Stripe"})
	b := string(out.Marshal())
	for _, leak := range []string{"hunter2", "s3cret", "debug", "Acme/App", "acme/app"} {
		if strings.Contains(b, leak) {
			t.Errorf("export leaks %q:\n%s", leak, b)
		}
	}
	if len(notes) != 2 {
		t.Errorf("notes %v", notes)
	}
	// What it exports parses and applies back to the same services.
	back, err := Parse([]byte(b))
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	for _, n := range svcs {
		sp, _, err := Overlay(n.Spec, back.Services[n.Name], src, nil)
		if err != nil {
			t.Fatal(err)
		}
		sp.Normalize(n.Name)
		if p := spec.Diff(n.Spec, sp); p.Effect != "none" {
			t.Errorf("%s round trip: %+v", n.Name, p.Changes)
		}
	}
}

func TestBuiltIn(t *testing.T) {
	ts := BuiltIn()
	if len(ts) < 5 {
		t.Fatalf("%d templates", len(ts))
	}
	for _, tp := range ts {
		if tp.Name == "" || tp.Description == "" || len(tp.Services) == 0 {
			t.Errorf("%s: %+v", tp.ID, tp)
		}
	}
}

func TestFileCantMountHostPaths(t *testing.T) {
	for _, raw := range []string{
		`{"image":"x","volumes":[{"source":"/var/run/docker.sock","target":"/var/run/docker.sock"}]}`,
		`{"image":"x","volumes":[{"name":"data","target":"/data"},{"source":"/","target":"/host"}]}`,
	} {
		if _, _, err := Overlay(nil, json.RawMessage(raw), Source{}, nil); err == nil || !strings.Contains(err.Error(), "host path") {
			t.Errorf("%s: got %v, want a host path refusal", raw, err)
		}
	}
	// A mount added in the panel survives a file that names other volumes.
	cur := &spec.Service{Kind: spec.KindApp, Image: "x", Volumes: []spec.Volume{{Source: "/srv/media", Target: "/media"}}}
	sp, _, err := Overlay(cur, json.RawMessage(`{"volumes":[{"name":"data","target":"/data"}]}`), Source{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Volumes) != 2 || sp.Volumes[1].Source != "/srv/media" {
		t.Fatalf("volumes = %+v", sp.Volumes)
	}
	// And export leaves it out, so the file can be applied again.
	f, notes := Export("p", []Named{{Name: "web", Spec: sp}}, nil)
	if strings.Contains(string(f.Services["web"]), "/srv/media") || len(notes) == 0 {
		t.Fatalf("export: %s %v", f.Services["web"], notes)
	}
}

func TestFileCantAllowComposeHostAccess(t *testing.T) {
	if _, _, err := Overlay(nil, json.RawMessage(`{"compose":{"path":"compose.yml","host":true}}`), Source{Repo: "a/b", Branch: "main"}, nil); err == nil {
		t.Fatal("a stack file turned on compose host access")
	}
	cur := &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Path: "compose.yml", Host: true}, Git: &spec.Git{Repo: "a/b", Branch: "main"}}
	sp, _, err := Overlay(cur, json.RawMessage(`{"compose":{"path":"deploy/compose.yml"}}`), Source{Repo: "a/b", Branch: "main"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !sp.Compose.Host || sp.Compose.Path != "deploy/compose.yml" {
		t.Fatalf("compose = %+v: the panel's choice must survive the file", sp.Compose)
	}
}

// A stack file comes from a repository: it can't reach volumes, networks or
// compose projects that were on the server before it.
func TestFileCantReachExistingThings(t *testing.T) {
	src := Source{Repo: "a/b", Branch: "main"}
	for raw, want := range map[string]string{
		`{"image":"x","volumes":[{"external":"other_data","target":"/d"}]}`: "existing volume",
		`{"image":"x","networks":["other-network"]}`:                        "networks",
		`{"compose":{"path":"c.yml","project":"other"}}`:                    "compose.project",
	} {
		if _, _, err := Overlay(nil, json.RawMessage(raw), src, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want a refusal naming %s", raw, err, want)
		}
	}
	// What was set on the service survives the file, also where the file
	// names a volume of its own at the same path: the data is in the old one.
	cur := &spec.Service{Kind: spec.KindApp, Image: "x", Networks: []string{"old-net"}, Aliases: []string{"old-name"},
		Volumes: []spec.Volume{{External: "old_data", Target: "/data"}}}
	sp, _, err := Overlay(cur, json.RawMessage(`{"volumes":[{"name":"data","target":"/data"},{"name":"tmp","target":"/tmp"}]}`), Source{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sp.Volumes) != 2 || sp.Volumes[0].Name != "tmp" || sp.Volumes[1].External != "old_data" || !slices.Equal(sp.Networks, cur.Networks) {
		t.Fatalf("got %+v %v", sp.Volumes, sp.Networks)
	}
	f, notes := Export("p", []Named{{Name: "web", Spec: sp}}, nil)
	if out := string(f.Services["web"]); strings.Contains(out, "old_data") || strings.Contains(out, "old-net") || len(notes) < 2 {
		t.Fatalf("export: %s %v", out, notes)
	}
	cs := &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Path: "c.yml", Project: "old-ab12"}, Git: &spec.Git{Repo: "a/b", Branch: "main"}}
	if sp, _, err = Overlay(cs, json.RawMessage(`{"compose":{"path":"d.yml"}}`), src, nil); err != nil || sp.Compose.Project != "old-ab12" {
		t.Fatalf("compose = %+v %v", sp, err)
	}
}
