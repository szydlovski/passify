package engine

import (
	"testing"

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
