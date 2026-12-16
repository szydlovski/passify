package spec

import (
	"strings"
	"testing"
)

func TestValidateReportsEveryProblem(t *testing.T) {
	s := &Service{Kind: KindApp, Domains: []Domain{{Host: "bad host", Port: 0}}, Volumes: []Volume{{Target: "data"}}}
	err := s.Validate()
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"exactly one of image or git", "not a host name", "port must be", "absolute path", "name, source or external"} {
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
		// The pre-engine form still loads, as a database with engine postgres.
		s := &Service{Kind: KindPostgres, Postgres: &DB{Version: v}}
		s.Normalize("neptune-db")
		if s.Kind != KindDatabase || s.Postgres != nil || s.Database.Engine != EnginePostgres || s.Database.User != "postgres" {
			t.Fatalf("%s: not upgraded: %+v", v, s)
		}
		if s.Volumes[0].Target != dir {
			t.Errorf("%s: data dir %s, want %s", v, s.Volumes[0].Target, dir)
		}
		if s.Database.Database != "neptune_db" || !s.Stateful() {
			t.Errorf("%s: bad defaults %+v", v, s.Database)
		}
	}
}

func TestDatabaseEngines(t *testing.T) {
	cases := []struct {
		engine, version, image, dir, user, url string
	}{
		{EngineMySQL, "8.4", "mysql:8.4", "/var/lib/mysql", "root", "mysql://root:pw@shop-db:3306/shop_db"},
		{EngineMariaDB, "11", "mariadb:11", "/var/lib/mysql", "root", "mysql://root:pw@shop-db:3306/shop_db"},
		{EngineMongo, "8.0", "mongo:8.0", "/data/db", "root", "mongodb://root:pw@shop-db:27017/shop_db?authSource=admin"},
		{EngineRedis, "7-alpine", "redis:7-alpine", "/data", "", "redis://default:pw@shop-db:6379"},
	}
	for _, c := range cases {
		s := &Service{Kind: KindDatabase, Database: &DB{Engine: c.engine, Version: c.version, Password: "pw"}}
		s.Normalize("shop-db")
		if err := s.Validate(); err != nil {
			t.Fatalf("%s: %v", c.engine, err)
		}
		d := s.Database
		if d.Image() != c.image || s.Volumes[0].Target != c.dir || d.User != c.user {
			t.Errorf("%s: image %s dir %s user %q", c.engine, d.Image(), s.Volumes[0].Target, d.User)
		}
		if u := d.URL("shop-db", d.Database, d.User, d.Password); u != c.url {
			t.Errorf("%s: url %s, want %s", c.engine, u, c.url)
		}
	}
	bad := &Service{Kind: KindDatabase, Database: &DB{Engine: "oracle", Version: "23"}}
	if bad.Validate() == nil {
		t.Error("accepted an unknown engine")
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

func TestDumpFamily(t *testing.T) {
	for _, e := range Engines {
		if e == EngineRedis {
			continue
		}
		d := &DB{Engine: e}
		_, name := d.Dump("p.e.s", "app")
		if DumpFamily(name) != d.Family() {
			t.Errorf("%s: %s is %q, engine family %q", e, name, DumpFamily(name), d.Family())
		}
	}
	if DumpFamily("vol-p.e.s-data.tar.gz.pfyb") != "" {
		t.Error("a volume archive counted as a dump")
	}
}

func TestPlatformDomain(t *testing.T) {
	s := &Service{Kind: KindApp, Image: "nginx", Domains: []Domain{{Port: 80}, {Host: "a.dev", Port: 80}}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if !s.Domains[0].Platform() || s.Domains[1].Platform() {
		t.Fatal("platform flag")
	}
}

func TestStaticSites(t *testing.T) {
	s := &Service{Kind: KindStatic, Git: &Git{Repo: "o/site"}, Static: &Static{Output: "./dist/"}, Domains: []Domain{{Host: "Site.dev"}}}
	s.Normalize("site")
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Static.Output != "dist" || s.Domains[0].Port != 80 || s.Build.Dockerfile != "Dockerfile" || s.Stateful() {
		t.Fatalf("normalized %+v %+v", s.Static, s.Domains)
	}
	bad := &Service{Kind: KindStatic, Image: "nginx", Volumes: []Volume{{Name: "x", Target: "/x"}},
		Build: &Build{Builder: BuilderDockerfile}, Static: &Static{Headers: map[string]string{"Bad Header": "x"}}}
	err := bad.Validate()
	for _, want := range []string{"git is required", "image, compose", "volumes, files", "static.output is required", "not a header name"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in %v", want, err)
		}
	}
	if err := (&Service{Kind: KindApp, Image: "x", Build: &Build{Builder: "nixpacks"}}).Validate(); err == nil || !strings.Contains(err.Error(), "build.builder") {
		t.Errorf("unknown builder: %v", err)
	}
}

func TestDiffStaticEffects(t *testing.T) {
	base := func() *Service {
		return &Service{Kind: KindStatic, Git: &Git{Repo: "o/r", Branch: "main"}, Env: map[string]string{"A": "1"},
			Static: &Static{}, Domains: []Domain{{Host: "x.dev", Port: 80}}}
	}
	yes := true
	cases := []struct {
		name   string
		edit   func(*Service)
		effect string
	}{
		{"spa", func(s *Service) { s.Static.SPA = &yes }, "routes"},
		{"headers", func(s *Service) { s.Static.Headers = map[string]string{"X-A": "1"} }, "routes"},
		{"domain", func(s *Service) { s.Domains[0].Host = "y.dev" }, "routes"},
		{"env is baked in", func(s *Service) { s.Env["A"] = "2" }, "rebuild"},
		{"output", func(s *Service) { s.Static.Output = "build" }, "rebuild"},
		{"watch", func(s *Service) { s.Git.WatchPaths = []string{"web/**"} }, "routes"},
	}
	for _, c := range cases {
		n := base()
		c.edit(n)
		if p := Diff(base(), n); p.Effect != c.effect {
			t.Errorf("%s: effect %s, want %s (%+v)", c.name, p.Effect, c.effect, p.Changes)
		}
	}
}

func TestBuilderNone(t *testing.T) {
	s := &Service{Kind: KindStatic, Git: &Git{Repo: "upload:waiting"}, Build: &Build{Builder: BuilderNone}}
	s.Normalize("site")
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	app := &Service{Kind: KindApp, Git: &Git{Repo: "o/app"}, Build: &Build{Builder: BuilderNone}}
	app.Normalize("app")
	if err := app.Validate(); err == nil || !strings.Contains(err.Error(), "static sites only") {
		t.Fatalf("app with builder none: %v", err)
	}
	abs := &Service{Kind: KindStatic, Git: &Git{Repo: "o/site"}, Build: &Build{Builder: BuilderNone}, Static: &Static{Output: "/app/dist"}}
	abs.Normalize("site")
	if err := abs.Validate(); err == nil {
		t.Fatal("absolute output with builder none passed")
	}
}
