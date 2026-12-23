package backup

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// A backup and a drill that end while Passify's own disk is full are in the
// history at once, with the reason.
func TestHistoryOnFullDisk(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.dir, "passify.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"backup_runs", "settings"} {
		if _, err := db.Exec(`CREATE TRIGGER full_` + table + ` BEFORE INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
			t.Fatal(err)
		}
	}
	e.m.Explain = func(why string) string { return why + " (disk full)" }
	r, _ := e.m.RunNow(ctx, Apps, "test", []string{"svc_gone"})
	if r.State != "failed" {
		t.Fatalf("%+v", r)
	}
	runs, err := e.m.Runs(ctx, Apps)
	if err != nil || len(runs) != 1 || runs[0].ID != r.ID || runs[0].State != "failed" || !strings.Contains(runs[0].Error, "(disk full)") {
		t.Errorf("history: %+v, %v", runs, err)
	}
	d := e.m.finishDrill(ctx, Drill{ID: "20261223-000000"}, context.DeadlineExceeded)
	drills, err := e.m.Drills(ctx)
	if err != nil || len(drills) != 1 || drills[0].State != "failed" || drills[0].Error != d.Error || !strings.Contains(d.Error, "(disk full)") {
		t.Errorf("drills: %+v, %v", drills, err)
	}
}
