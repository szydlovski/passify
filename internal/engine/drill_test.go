package engine

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"passify/internal/spec"
)

func TestDrillServerUsesTheDatabasesImage(t *testing.T) {
	for _, tc := range []struct {
		db   spec.DB
		want string
	}{
		{spec.DB{Version: "17"}, "postgres:17"},
		{spec.DB{Version: "latest-pg17", CustomImage: "timescale/timescaledb:latest-pg17@sha256:5e9d"}, "timescale/timescaledb:latest-pg17@sha256:5e9d"},
		{spec.DB{Engine: spec.EngineMariaDB, Version: "11"}, "mariadb:11"},
	} {
		s, err := drillServer(&tc.db)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Image(); got != tc.want {
			t.Errorf("drill of %+v runs %s, want %s", tc.db, got, tc.want)
		}
	}
	if _, err := drillServer(&spec.DB{Engine: spec.EngineRedis, Version: "7"}); err == nil {
		t.Error("a redis drill started")
	}
}

func TestPgDrillRoles(t *testing.T) {
	sql := pgDrillRoles(&spec.DB{User: "pipeville", Databases: []spec.Database{{Name: "crm"}, {Name: "x", User: "pipeville"}, {Name: "o'k"}}})
	for _, want := range []string{"rolname = 'pipeville')", "rolname = 'crm')", "rolname = 'o''k')"} {
		if !strings.Contains(sql, want) {
			t.Errorf("roles SQL lacks %s:\n%s", want, sql)
		}
	}
	if strings.Count(sql, `\gexec`) != 3 {
		t.Errorf("want 3 roles, once each:\n%s", sql)
	}
	if pgDrillRoles(&spec.DB{User: "postgres"}) != "" {
		t.Error("postgres is created again")
	}
}

func TestInputReaderKeepsTheCut(t *testing.T) {
	in := &inputReader{r: io.MultiReader(strings.NewReader("PG"), iotest.ErrReader(errors.New("connection reset")))}
	_, _ = io.ReadAll(in)
	if in.err == nil || in.err.Error() != "connection reset" {
		t.Fatalf("kept %v", in.err)
	}
	ok := &inputReader{r: strings.NewReader("PGDMP")}
	_, _ = io.ReadAll(ok)
	if ok.err != nil {
		t.Fatalf("a clean end kept %v", ok.err)
	}
}
