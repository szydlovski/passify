package spec

import (
	"strings"
	"testing"
)

func TestValidateReportsEveryProblem(t *testing.T) {
	s := &Service{Kind: KindApp, Domains: []Domain{{Host: "", Port: 0}}, Volumes: []Volume{{Target: "data"}}}
	err := s.Validate()
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"exactly one of image or git", "host is required", "port must be", "absolute path", "name or source"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestDuplicateRoute(t *testing.T) {
	s := &Service{Kind: KindApp, Image: "nginx", Domains: []Domain{
		{Host: "a.dev", Paths: []string{"/api"}, Port: 80},
		{Host: "a.dev", Paths: []string{"/api"}, Port: 81},
	}}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Fatalf("want duplicate error, got %v", err)
	}
}

func TestPostgresDefaults(t *testing.T) {
	for v, dir := range map[string]string{"16-alpine": "/var/lib/postgresql/data", "17": "/var/lib/postgresql/data", "18": "/var/lib/postgresql/18/docker"} {
		s := &Service{Kind: KindPostgres, Postgres: &Postgres{Version: v}}
		s.Normalize("neptune-db")
		if s.Volumes[0].Target != dir {
			t.Errorf("%s: data dir %s, want %s", v, s.Volumes[0].Target, dir)
		}
		if s.Postgres.Database != "neptune_db" || !s.Stateful() {
			t.Errorf("%s: bad defaults %+v", v, s.Postgres)
		}
	}
}

func TestDiffEffects(t *testing.T) {
	base := func() *Service {
		return &Service{Kind: KindApp, Git: &Git{Repo: "o/r", Branch: "main"}, Env: map[string]string{"A": "1"},
			Domains: []Domain{{Host: "x.dev", Port: 80}}}
	}
	cases := []struct {
		name   string
		edit   func(*Service)
		effect string
	}{
		{"same", func(*Service) {}, "none"},
		{"domain", func(s *Service) { s.Domains[0].Host = "y.dev" }, "routes"},
		{"env", func(s *Service) { s.Env["A"] = "2" }, "redeploy"},
		{"branch", func(s *Service) { s.Git.Branch = "dev" }, "rebuild"},
		{"watch", func(s *Service) { s.Git.WatchPaths = []string{"apps/**"} }, "routes"},
	}
	for _, c := range cases {
		n := base()
		c.edit(n)
		p := Diff(base(), n)
		if p.Effect != c.effect {
			t.Errorf("%s: effect %s, want %s (%+v)", c.name, p.Effect, c.effect, p.Changes)
		}
	}
	p := Diff(base(), func() *Service { s := base(); s.Env["A"] = "secret"; return s }())
	if p.Changes[0].To == "secret" {
		t.Error("env values must be masked in plans")
	}
}

func TestDiffComposeLines(t *testing.T) {
	a := &Service{Kind: KindCompose, Compose: &Compose{Inline: "services:\n  web:\n    image: nginx:1\n" + strings.Repeat("# pad\n", 10)}}
	b := &Service{Kind: KindCompose, Compose: &Compose{Inline: "# note\nservices:\n  web:\n    image: nginx:2\n" + strings.Repeat("# pad\n", 10) + "# end\n"}}
	p := Diff(a, b)
	if len(p.Changes) != 4 || p.Changes[3].Path != "compose.inline:15" {
		t.Fatalf("want 3 line changes, got %+v", p.Changes)
	}
	if p.Changes[0].Path != "compose.inline:1" || p.Changes[0].To != "# note" {
		t.Fatalf("first change: %+v", p.Changes[0])
	}
	if p.Effect != "redeploy" {
		t.Fatalf("effect %s", p.Effect)
	}
}
