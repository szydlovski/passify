package engine

import (
	"testing"

	"passify/internal/spec"
)

func TestMoveBlocked(t *testing.T) {
	app := &spec.Service{Kind: spec.KindApp, Image: "x"}
	moved := *app
	moved.Server = "edge"
	if MoveBlocked(app, &moved) != "" {
		t.Error("a stateless app moves")
	}
	withVol := &spec.Service{Kind: spec.KindApp, Image: "x", Volumes: []spec.Volume{{Name: "data", Target: "/data"}}}
	v2 := *withVol
	v2.Server = "edge"
	if MoveBlocked(withVol, &v2) == "" {
		t.Error("an app with a volume must not move by itself")
	}
	db := &spec.Service{Kind: spec.KindDatabase}
	db2 := *db
	db2.Server = "edge"
	if MoveBlocked(db, &db2) == "" || MoveBlocked(nil, &db2) != "" {
		t.Error("databases move only before their first deploy")
	}
}

func TestVolumeService(t *testing.T) {
	if got := volumeService(volumeName("svc_abc123defg", "data")); got != "svc_abc123defg" {
		t.Errorf("got %q", got)
	}
	if got := volumeService("myproject_pgdata"); got != "" {
		t.Errorf("compose volume: %q", got)
	}
}

func TestRegistryRef(t *testing.T) {
	if got := registryRef("passify/a-b-c:123-r4"); got != "127.0.0.1:7175/passify/a-b-c:123-r4" {
		t.Errorf("got %s", got)
	}
	if got := registryRef("127.0.0.1:7175/passify/x:1"); got != "127.0.0.1:7175/passify/x:1" {
		t.Errorf("double prefix: %s", got)
	}
}
