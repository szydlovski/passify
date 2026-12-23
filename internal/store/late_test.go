package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/spec"
)

// noRoom makes writing to the tables fail, as on a full disk, until the
// returned function is called.
func noRoom(t *testing.T, file string, tables ...string) (room func()) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	each := func(f func(name, table, what string) string) {
		for _, table := range tables {
			for _, what := range []string{"INSERT", "UPDATE", "DELETE"} {
				if _, err := db.Exec(f("full_"+table+"_"+what, table, what)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	each(func(name, table, what string) string {
		return `CREATE TRIGGER ` + name + ` BEFORE ` + what + ` ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`
	})
	return func() { each(func(name, _, _ string) string { return `DROP TRIGGER ` + name }) }
}

func openAt(t *testing.T, dir string) *Store {
	t.Helper()
	box, err := secret.Open(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func (s *Store) waitSaved(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		s.late.mu.Lock()
		left := len(s.late.again) + len(s.late.ops) + len(s.late.runs) + len(s.late.settings)
		s.late.mu.Unlock()
		if left == 0 {
			return
		}
	}
	t.Fatal("still not written, though there is room")
}

// An operation that ended while nothing could be written has ended for
// everyone who asks, and is written down once there is room.
func TestOpEndsOnFullDisk(t *testing.T) {
	lateEvery = 50 * time.Millisecond
	ctx, dir := context.Background(), t.TempDir()
	st := openAt(t, dir)
	o, _, err := st.InsertOp(ctx, Operation{ID: "op_a", ServiceID: "svc_a", Kind: "deploy", State: "running", CreatedAt: now()}, "key")
	if err != nil {
		t.Fatal(err)
	}
	room := noRoom(t, filepath.Join(dir, "db"), "operations")
	o.StartedAt = now()
	if st.SaveOp(ctx, o) == nil {
		t.Fatal("the disk isn't full")
	}
	o.State, o.Error, o.FinishedAt = "failed", "no space left on device", now()
	if st.SaveOp(ctx, o) == nil {
		t.Fatal("the disk isn't full")
	}
	check := func(st *Store) {
		t.Helper()
		if got, err := st.Op(ctx, "op_a"); err != nil || got.State != "failed" || got.Error != o.Error || got.FinishedAt != o.FinishedAt {
			t.Errorf("Op = %+v, %v", got, err)
		}
		if got, err := st.OpByIdemKey(ctx, "key"); err != nil || got.State != "failed" {
			t.Errorf("OpByIdemKey = %+v, %v", got, err)
		}
		if got, created, err := st.InsertOp(ctx, o, "key"); err != nil || created || got.State != "failed" {
			t.Errorf("InsertOp again = %+v, %v, %v", got, created, err)
		}
		for state, want := range map[string]int{"": 1, "failed": 1, "running": 0} {
			if got, err := st.Ops(ctx, OpFilter{State: state}, 0); err != nil || len(got) != want {
				t.Errorf("Ops(%q) = %+v, %v", state, got, err)
			}
		}
	}
	check(st)
	time.Sleep(200 * time.Millisecond) // retries that fail lose nothing
	check(st)
	room()
	st.waitSaved(t)
	check(st)
	st.Close()
	check(openAt(t, dir))
}

// Closing the store writes what is left, and doesn't wait for room.
func TestCloseOnFullDisk(t *testing.T) {
	lateEvery = time.Hour
	defer func() { lateEvery = 50 * time.Millisecond }()
	ctx, dir := context.Background(), t.TempDir()
	st := openAt(t, dir)
	if _, _, err := st.InsertOp(ctx, Operation{ID: "op_a", Kind: "deploy", State: "running", CreatedAt: now()}, ""); err != nil {
		t.Fatal(err)
	}
	room := noRoom(t, filepath.Join(dir, "db"), "operations")
	o := Operation{ID: "op_a", State: "failed", Error: "no space", FinishedAt: now()}
	_ = st.SaveOp(ctx, o)
	room()
	st.Close()
	st = openAt(t, dir)
	if got, _ := st.Op(ctx, "op_a"); got.Error != "no space" {
		t.Errorf("after closing: %+v", got)
	}

	noRoom(t, filepath.Join(dir, "db"), "operations")
	_ = st.SaveOp(ctx, o)
	start := time.Now()
	st.Close()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("closing took %s", d)
	}
}

// A start on a disk that is still full ends what the last run left running.
func TestStartOnFullDisk(t *testing.T) {
	lateEvery = 50 * time.Millisecond
	ctx, dir := context.Background(), t.TempDir()
	st := openAt(t, dir)
	p, err := st.CreateProject(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	s, err := st.CreateService(ctx, p.Environments[0].ID, "web", "app", &spec.Service{Kind: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.InsertOp(ctx, Operation{ID: "op_a", ServiceID: s.ID, Target: "x", Kind: "deploy", State: "running", CreatedAt: now()}, ""); err != nil {
		t.Fatal(err)
	}
	st.Close()
	room := noRoom(t, filepath.Join(dir, "db"), "operations")
	st = openAt(t, dir)
	check := func() {
		t.Helper()
		if got, err := st.Op(ctx, "op_a"); err != nil || got.State != "failed" || got.Error != interrupted {
			t.Errorf("Op = %+v, %v", got, err)
		}
		if got, err := st.InterruptedOps(ctx, "none"); err != nil || len(got) != 1 {
			t.Errorf("InterruptedOps = %+v, %v", got, err)
		}
	}
	check()
	room()
	st.waitSaved(t)
	check()
}

// The same for backup runs, new ones and changed ones, and for settings.
func TestBackupRunsOnFullDisk(t *testing.T) {
	lateEvery = 50 * time.Millisecond
	ctx, dir := context.Background(), t.TempDir()
	st := openAt(t, dir)
	for _, id := range []string{"1", "2"} {
		if err := st.SaveBackupRun(ctx, "apps", id, []byte("running "+id)); err != nil {
			t.Fatal(err)
		}
	}
	room := noRoom(t, filepath.Join(dir, "db"), "backup_runs", "settings")
	_ = st.SaveBackupRun(ctx, "apps", "2", []byte("failed 2"))
	_ = st.SaveBackupRun(ctx, "apps", "3", []byte("running 3"))
	_ = st.SaveBackupRun(ctx, "apps", "3", []byte("failed 3"))
	_ = st.KeepSetting(ctx, "drills", []byte("failed"))
	if st.SetSetting(ctx, "drills", []byte("other")) == nil {
		t.Fatal("the disk isn't full")
	}
	list := func(kind, before string, limit int, want ...string) {
		t.Helper()
		got, err := st.BackupRuns(ctx, kind, before, limit)
		if err != nil || len(got) != len(want) {
			t.Fatalf("BackupRuns(%s, %q, %d) = %q, %v; want %q", kind, before, limit, got, err, want)
		}
		for i := range want {
			if string(got[i]) != want[i] {
				t.Errorf("BackupRuns(%s, %q, %d) = %q; want %q", kind, before, limit, got, want)
			}
		}
	}
	check := func() {
		t.Helper()
		list("apps", "", 0, "failed 3", "failed 2", "running 1")
		list("apps", "", 2, "failed 3", "failed 2")
		list("apps", "3", 1, "failed 2")
		list("system", "", 0)
		if b, err := st.BackupRun(ctx, "apps", "3"); err != nil || string(b) != "failed 3" {
			t.Errorf("BackupRun = %q, %v", b, err)
		}
		if b, err := st.Setting(ctx, "drills"); err != nil || string(b) != "failed" {
			t.Errorf("Setting = %q, %v", b, err)
		}
	}
	check()
	room()
	st.waitSaved(t)
	check()
	// What is written now replaces what was kept, and a deleted run stays gone.
	room = noRoom(t, filepath.Join(dir, "db"), "backup_runs")
	_ = st.SaveBackupRun(ctx, "apps", "4", []byte("failed 4"))
	room()
	if err := st.DeleteBackupRun(ctx, "apps", "4"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	list("apps", "", 1, "failed 3")
}
