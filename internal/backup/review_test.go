package backup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A storage that breaks off or answers 503 once has not lost the copy.
func TestBlipIsNoLostCopy(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	var bad atomic.Value
	bad.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/b/")
		if r.URL.Query().Get("list-type") != "" {
			io.WriteString(rw, "<ListBucketResult>")
			objs, _ := w.cloud.List(ctx)
			for _, o := range objs {
				b, _ := json.Marshal(o.Size)
				io.WriteString(rw, "<Contents><Key>"+o.Key+"</Key><Size>"+string(b)+"</Size></Contents>")
			}
			io.WriteString(rw, "</ListBucketResult>")
			return
		}
		b := w.cloud.files[name]
		switch bad.Swap("") {
		case "503":
			rw.WriteHeader(503)
			return
		case "cut":
			rw.Header().Set("Content-Length", "100000")
			rw.Write(b[:len(b)/2])
			return
		}
		rw.Write(b)
	}))
	defer srv.Close()
	w.m.openTarget = func(l Location) (target, error) {
		if l.ID == w.nasID {
			return w.nas, nil
		}
		return newS3(S3Config{Endpoint: srv.URL, Region: "x", Bucket: "b", AccessKeyID: "a", SecretAccessKey: "s"}), nil
	}
	for _, how := range []string{"503", "cut"} {
		bad.Store(how)
		d, err := w.m.RunDrill(ctx, "test")
		if err != nil || d.Copies[1].State != "unreachable" || w.last(t).State != "succeeded" {
			t.Fatalf("%s: %v %+v", how, err, d.Copies)
		}
		bad.Store(how)
		if _, src := readAll(t, w.m, run, run.Items[0].Name, w.cloudID); src.Name != "fake" {
			t.Fatalf("%s: a restore didn't try again", how)
		}
	}
	// It answers again: the problem ends, though no copy waited.
	w.m.retryDue(ctx, time.Now().Add(time.Hour))
	eventually(t, "the problem to end", func() bool { return w.m.TargetStatuses(ctx)[w.cloudID].FailingSince.IsZero() })
}

// A copy that was missing and is back counts again, once it was read.
func TestCopyComesBack(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	os.RemoveAll(w.m.runDir(Apps, run.ID))
	away := w.nas.files
	w.nas.files = map[string][]byte{}
	if _, err := w.m.RunDrill(ctx, "test"); err == nil {
		t.Fatal("didn't notice")
	}
	w.nas.files = away
	for range 2 {
		if d, err := w.m.RunDrill(ctx, "test"); err != nil {
			t.Fatalf("%v %+v", err, d)
		}
	}
	if r := w.last(t); r.State != "succeeded" {
		t.Fatalf("%s %s", r.State, r.Error)
	}
}

// After a month without backups this server lets go of its last file only
// when that very backup is surely elsewhere.
func TestInactiveKeepsUnsentFile(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	now := time.Now()
	put := func(days int, copies ...Copy) string {
		id := now.UTC().AddDate(0, 0, -days).Format(runIDFormat)
		w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "partial", Items: []Item{{Name: "x.pfyb", Verified: true, Copies: copies}}})
		os.MkdirAll(w.m.runDir(Apps, id), 0o700)
		p := filepath.Join(w.m.runDir(Apps, id), "x.pfyb")
		os.WriteFile(p, []byte("x"), 0o600)
		return p
	}
	there := func(p string) bool { _, err := os.Stat(p); return err == nil }
	old := put(60, Copy{Storage: w.nasID, OK: true})
	last := put(31, Copy{Storage: w.nasID})
	newer := filepath.Join(w.m.runDir(Apps, "29990101-000000"), ".y.pfyb.partial")
	os.MkdirAll(filepath.Dir(newer), 0o700)
	os.WriteFile(newer, []byte("x"), 0o600)
	upTo := now.UTC().Format(runIDFormat)
	w.m.pruneLocal(ctx, Apps, upTo, 2, now)
	if there(old) || !there(last) || !there(newer) {
		t.Fatalf("old %v, last %v, of a newer run %v", there(old), there(last), there(newer))
	}
	id := filepath.Base(filepath.Dir(last))
	w.m.updateRun(ctx, Apps, id, func(r *Run) { r.Items[0].Copies[0] = Copy{Storage: w.nasID, OK: true, Assumed: true} })
	if w.m.pruneLocal(ctx, Apps, upTo, 2, now); !there(last) {
		t.Fatal("trusted a copy nobody has seen")
	}
	w.m.updateRun(ctx, Apps, id, func(r *Run) { r.Items[0].Copies[0].Assumed = false })
	if w.m.pruneLocal(ctx, Apps, upTo, 2, now); there(last) {
		t.Fatal("kept a file of a service that is gone and stored elsewhere")
	}
}

// A removed location's copies no longer count.
func TestDeleteLocationForgetsCopies(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	w.m.RunNow(ctx, Apps, "test", nil)
	if _, err := w.m.SetAppDestination(ctx, Destination{Local: true, Targets: []Target{{Storage: w.nasID}}}); err != nil {
		t.Fatal(err)
	}
	if err := w.m.DeleteLocation(ctx, w.cloudID); err != nil {
		t.Fatal(err)
	}
	if got := copiesOf(w.last(t).Items[0]); got != "NAS ok" {
		t.Fatal(got)
	}
}

// Version 1.6.4 knows days only, one number per bucket; going back to it
// must not delete monthly copies.
func TestDowngradeKeepsLongRules(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	legacy := func() int {
		var c struct{ KeepDays int }
		b, _ := w.st.Setting(ctx, "backup.apps.config")
		json.Unmarshal(b, &c)
		return c.KeepDays
	}
	w.m.SetAppDestination(ctx, Destination{Local: true, Targets: []Target{{Storage: w.cloudID, KeepDays: 7, KeepMonths: 12}}})
	if legacy() != 372 {
		t.Errorf("%d", legacy())
	}
	w.m.SetPolicy(ctx, Policy{ServiceID: w.db, Enabled: true, Databases: []string{"db"}, Targets: []Target{{Storage: w.cloudID, KeepDays: 900}}})
	if legacy() != 900 {
		t.Errorf("%d", legacy())
	}
	if c, _ := w.m.AppConfig(ctx); c.Targets[0].KeepDays != 7 {
		t.Errorf("%+v", c.Targets)
	}
}

func TestStoreErrorDoesNotHang(t *testing.T) {
	e := setup(t)
	e.st.Close()
	done := make(chan error, 1)
	go func() { _, err := e.m.Start(System, "test", nil); done <- err }()
	select {
	case err := <-done:
		if err == nil || e.m.Busy() {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("hangs")
	}
}

// A local file that leaves while a drill runs is read from a copy.
func TestDrillWhileFilesLeave(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	ts, _, err := w.m.targets(ctx)
	if err != nil || !ts[0].item.Local {
		t.Fatal(err)
	}
	os.RemoveAll(w.m.runDir(Apps, run.ID))
	rc, src, err := w.m.openFor(ctx, ts[0])
	if err != nil || src.Name != "NAS" {
		t.Fatalf("%v %v", src, err)
	}
	rc.Close()
}

// An unreadable history of an older version is neither lost nor in the way.
func TestUnreadableOldHistory(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.st.SetSetting(ctx, "backup.runs", []byte("rubbish"))
	e.st.SetSetting(ctx, "backup.apps.runs", []byte(`[{"id":"20261221-020000","state":"failed","error":"disk full","items":[]}]`))
	e.reopen(t)
	if rs, _ := e.m.Runs(ctx, Apps); len(rs) != 1 || rs[0].Problem != "disk full" {
		t.Fatalf("%+v", rs)
	}
	e.m.saveRun(ctx, Run{ID: "20261223-020000", Kind: System})
	if b, _ := e.st.Setting(ctx, "backup.runs"); string(b) != "rubbish" {
		t.Fatalf("overwritten: %s", b)
	}
}

func TestFolderInsideDataDir(t *testing.T) {
	data := t.TempDir()
	for _, p := range []string{data, filepath.Join(data, "backups")} {
		os.MkdirAll(p, 0o700)
		tg := newFolder(FolderConfig{Path: p, SameDisk: true}, data)
		if err := tg.prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "own data folder") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if within(data+"-other", data) || within(filepath.Dir(data), data) || !within(data+"/..x", data) {
		t.Error("within")
	}
}

// Nights of backups that a dead place misses wait here, beyond the number
// kept, and all of them arrive.
func TestWaitingFilesOutliveKeepLocal(t *testing.T) {
	w := twoTargets(t, true) // keeps 2 here
	ctx := context.Background()
	if free, ok := freeSpace(w.m.Dir(Apps)); ok && free < waitRoom {
		t.Logf("only %s free: files are not kept for long here", human(free))
		return
	}
	w.nas.down = errDown
	for range 4 {
		w.m.RunNow(ctx, Apps, "test", nil)
	}
	w.nas.set(func() { w.nas.down = nil })
	eventually(t, "every night's copies", func() bool {
		w.m.RetryCopies(ctx, "")
		return len(w.nas.names()) == 8
	})
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	if ents, _ := os.ReadDir(w.m.Dir(Apps)); len(ents) != 2 {
		t.Fatalf("%d runs still here after %s", len(ents), run.ID)
	}
}

// A deleted service leaves no job behind that fails and holds a place.
func TestDeletedServiceLeavesNoJob(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{{Storage: w.cloudID}}})
	w.m.SetAppDestination(ctx, Destination{Local: true, Targets: []Target{{Storage: w.nasID}}})
	if err := w.st.DeleteService(ctx, w.app); err != nil {
		t.Fatal(err)
	}
	if run, err := w.m.RunNow(ctx, Apps, "test", nil); err != nil || len(run.Items) != 2 {
		t.Fatalf("%v %+v", err, run.Items)
	}
	if err := w.m.DeleteLocation(ctx, w.cloudID); err != nil {
		t.Fatal(err)
	}
}

// A kill leaves unpacked databases behind; the next start removes them, and
// backups and drills put theirs nowhere else.
func TestKilledBackupLeavesNoDatabase(t *testing.T) {
	sys := t.TempDir()
	t.Setenv("TMPDIR", sys)
	w := twoTargets(t, true)
	ctx := context.Background()
	dir := filepath.Join(w.m.dataDir, "backups")
	for _, d := range []string{".snap-1", ".snap-2", ".fetch"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, d, "passify.db"), []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.reopen(t)
	w.hook()
	clean := func(when string) {
		t.Helper()
		for _, g := range []string{".snap-*", ".fetch/*"} {
			if left, _ := filepath.Glob(filepath.Join(dir, g)); len(left) > 0 {
				t.Errorf("%s: %v", when, left)
			}
		}
	}
	clean("after the restart")

	if _, err := w.m.RunNow(ctx, System, "test", nil); err != nil {
		t.Fatal(err)
	}
	clean("after a backup")
	if ents, _ := os.ReadDir(sys); len(ents) != 0 {
		t.Errorf("in the system's folder: %v", ents)
	}
	if d, err := w.m.StartDrill("test"); err != nil {
		t.Fatal(d, err)
	}
	eventually(t, "the drill", func() bool {
		ds, _ := w.m.Drills(ctx)
		return len(ds) > 0 && ds[0].State != "running"
	})
	clean("after a drill")
	if ents, _ := os.ReadDir(sys); len(ents) != 0 {
		t.Errorf("in the system's folder after a drill: %v", ents)
	}
}
