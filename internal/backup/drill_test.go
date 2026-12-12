package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/spec"
)

func (f *fakeEngine) DrillDatabase(_ context.Context, d *spec.DB, r io.Reader, _ io.Writer) (engine.DrillResult, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return engine.DrillResult{}, err
	}
	if !bytes.HasPrefix(b, []byte("PGDMP ")) {
		return engine.DrillResult{}, errors.New("pg_restore: not an archive")
	}
	if d == nil || d.Version != "17" {
		return engine.DrillResult{}, errors.New("wrong version")
	}
	return engine.DrillResult{Tables: 3, Rows: 42}, nil
}

func (f *fakeEngine) DrillVolume(_ context.Context, r io.Reader) (engine.DrillResult, error) {
	if err := verifyTarGz(r); err != nil {
		return engine.DrillResult{}, err
	}
	return engine.DrillResult{Files: 1, Bytes: 4096}, nil
}

func TestRestoreDrill(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	// Nothing backed up yet: nothing to drill, and updates aren't held up.
	d, err := e.m.RunDrill(ctx, "test")
	if d.State != "empty" {
		t.Fatalf("empty drill: %+v %v", d, err)
	}
	if ok, why := e.m.DrillGate(ctx); !ok {
		t.Fatalf("gate closed with nothing to drill: %s", why)
	}

	if _, err := e.m.RunNow(ctx, System, "test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, Volumes: []string{"uploads"}}); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err = e.m.RunDrill(ctx, "test")
	if err != nil {
		t.Fatalf("drill: %v %+v", err, d)
	}
	if len(d.Checks) != 3 {
		t.Fatalf("checks %+v", d.Checks)
	}
	for _, c := range d.Checks {
		if c.State != "passed" || c.Source != "local" || c.Result == "" {
			t.Fatalf("check %+v", c)
		}
	}
	if !strings.Contains(d.Checks[0].Result, "1 projects, 2 services") {
		t.Fatalf("data check: %q", d.Checks[0].Result)
	}
	if ok, why := e.m.DrillGate(ctx); !ok {
		t.Fatalf("gate closed after a pass: %s", why)
	}

	// A damaged copy fails the drill, and the gate closes.
	var dump string
	for _, it := range run.Items {
		if it.Kind == "postgres" {
			dump = filepath.Join(e.m.runDir(Apps, run.ID), it.Name)
		}
	}
	b, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(dump, b, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err = e.m.RunDrill(ctx, "test")
	if err == nil || d.State != "failed" {
		t.Fatalf("damaged dump passed: %+v", d)
	}
	if ok, _ := e.m.DrillGate(ctx); ok {
		t.Fatal("gate open after a failed drill")
	}
	drills, _ := e.m.Drills(ctx)
	if len(drills) != 3 || drills[0].ID < drills[1].ID {
		t.Fatalf("history %+v", drills)
	}
}

func TestDrillGateExpires(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.saveDrill(ctx, Drill{ID: "20200101-000000", State: "passed", FinishedAt: time.Now().Add(-9 * 24 * time.Hour)})
	if ok, why := e.m.DrillGate(ctx); ok || !strings.Contains(why, "9 days") {
		t.Fatalf("stale pass: %v %q", ok, why)
	}
}

func TestDrillDue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sun5 := time.Date(2026, 12, 13, 5, 10, 0, 0, time.Local) // a Sunday
	if !e.m.drillDue(ctx, sun5) {
		t.Fatal("not due on Sunday 05:00")
	}
	if e.m.drillDue(ctx, sun5.Add(time.Hour)) || e.m.drillDue(ctx, sun5.Add(-24*time.Hour)) {
		t.Fatal("due at the wrong time")
	}
	e.m.saveDrill(ctx, Drill{ID: "x", Trigger: "schedule", State: "passed", StartedAt: sun5})
	if e.m.drillDue(ctx, sun5.Add(10*time.Minute)) {
		t.Fatal("due twice in a day")
	}
	if _, err := e.m.SetDrillConfig(ctx, DrillConfig{Weekday: 7}); err == nil {
		t.Fatal("accepted weekday 7")
	}
}
