package spec

import (
	"strings"
	"testing"
)

func TestValidateExistingVolumesAndNetworks(t *testing.T) {
	app := func(f func(*Service)) Service {
		s := Service{Kind: KindApp, Image: "x"}
		f(&s)
		return s
	}
	stack := func(project string) Service {
		return Service{Kind: KindCompose, Compose: &Compose{Inline: "services: {}", Project: project}}
	}
	cases := []struct {
		name string
		sp   Service
		want string // "" = valid
	}{
		{"external volume", app(func(s *Service) { s.Volumes = []Volume{{External: "app_data", Target: "/data"}} }), ""},
		{"external and name", app(func(s *Service) { s.Volumes = []Volume{{External: "app_data", Name: "data", Target: "/data"}} }), "exactly one"},
		{"external as a path", app(func(s *Service) { s.Volumes = []Volume{{External: "/etc", Target: "/data"}} }), "not a Docker volume name"},
		{"aliases", app(func(s *Service) { s.Aliases = []string{"shop-api-k3x9", "api.internal"} }), ""},
		{"bad alias", app(func(s *Service) { s.Aliases = []string{"a b"} }), "not a host name"},
		{"networks", app(func(s *Service) { s.Networks = []string{"dokploy-network"} }), ""},
		{"host network", app(func(s *Service) { s.Networks = []string{"host"} }), "can't be joined"},
		{"another environment", app(func(s *Service) { s.Networks = []string{"pfy-env_2"} }), "can't be joined"},
		{"compose project", stack("shop-ab12cd"), ""},
		{"bad compose project", stack("Shop Web"), "compose.project"},
		{"aliases on a stack", func() Service { s := stack(""); s.Aliases = []string{"a"}; return s }(), "compose file"},
	}
	for _, c := range cases {
		err := c.sp.Validate()
		if c.want == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
}

func TestDatabaseOnExistingVolume(t *testing.T) {
	s := Service{Kind: KindDatabase, Database: &DB{Engine: EnginePostgres, Version: "17"},
		Volumes: []Volume{{External: "old_pgdata", Target: "/var/lib/postgresql/data"}}}
	s.Normalize("db")
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(s.Volumes) != 1 || s.Volumes[0].External != "old_pgdata" {
		t.Fatalf("volumes = %+v: a fresh one was added next to the existing one", s.Volumes)
	}
	if !s.Stateful() {
		t.Fatal("a database on an existing volume must never overlap with itself")
	}
}
