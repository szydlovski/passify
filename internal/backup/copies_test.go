package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTarget is a storage location in memory that fails on demand.
type fakeTarget struct {
	mu    sync.Mutex
	files map[string][]byte
	puts  int
	down  error              // every call
	fail  func(string) error // Put of one file
	cut   int                // the next downloads break halfway
}

func (f *fakeTarget) Put(_ context.Context, name, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	if f.down != nil {
		return f.down
	}
	if f.fail != nil {
		if err := f.fail(name); err != nil {
			return err
		}
	}
	f.files[name] = b
	return nil
}

func (f *fakeTarget) Open(_ context.Context, name string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down != nil {
		return nil, f.down
	}
	b, ok := f.files[name]
	if !ok {
		return nil, errNotThere
	}
	if f.cut > 0 {
		f.cut--
		return io.NopCloser(io.MultiReader(bytes.NewReader(b[:len(b)/2]), brokenReader{})), nil
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) {
	return 0, &targetError{code: codeUnreachable, msg: "the connection broke"}
}

func (f *fakeTarget) Delete(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down != nil {
		return f.down
	}
	delete(f.files, name)
	return nil
}

func (f *fakeTarget) List(context.Context) ([]Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down != nil {
		return nil, f.down
	}
	var out []Object
	for k, b := range f.files {
		out = append(out, Object{Key: k, Size: int64(len(b))})
	}
	return out, nil
}

func (f *fakeTarget) Check(ctx context.Context) error { return probe(ctx, f) }
func (f *fakeTarget) Close() error                    { return nil }

func (f *fakeTarget) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeTarget) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.files {
		out = append(out, k)
	}
	return out
}

var errDown = &targetError{code: codeUnreachable, msg: "can't reach it"}

// two is a Passify whose app backups go to two locations, NAS first.
type two struct {
	env
	nas, cloud     *fakeTarget
	nasID, cloudID string
	events         *[]TargetEvent
	evMu           *sync.Mutex
}

func (w *two) eventStates() string {
	w.evMu.Lock()
	defer w.evMu.Unlock()
	var out []string
	for _, e := range *w.events {
		out = append(out, e.Name+" "+e.State)
	}
	return strings.Join(out, ", ")
}

func (w *two) hook() {
	w.m.pause = time.Millisecond
	w.m.OnTarget = func(e TargetEvent) {
		w.evMu.Lock()
		*w.events = append(*w.events, e)
		w.evMu.Unlock()
	}
	w.m.openTarget = func(l Location) (target, error) {
		if l.ID == w.nasID {
			return w.nas, nil
		}
		return w.cloud, nil
	}
}

func twoTargets(t *testing.T, local bool) *two {
	t.Helper()
	w := &two{env: setup(t), nas: &fakeTarget{files: map[string][]byte{}}, cloud: &fakeTarget{files: map[string][]byte{}},
		events: &[]TargetEvent{}, evMu: &sync.Mutex{}}
	ctx := context.Background()
	l, err := w.m.SaveLocation(ctx, Location{Name: "NAS", Type: TypeFolder, Folder: &FolderConfig{Path: "/mnt/nas"}})
	if err != nil {
		t.Fatal(err)
	}
	w.nasID = l.ID
	w.cloudID = testStorage(t, w.m, "http://127.0.0.1:1")
	w.hook()
	if _, err := w.m.SetAppDestination(ctx, Destination{Local: local, KeepLocal: 2, Targets: []Target{{Storage: w.nasID}, {Storage: w.cloudID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.db, Enabled: true, Databases: []string{"db", "extra"}}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *two) last(t *testing.T) Run {
	t.Helper()
	rs, err := w.m.Runs(context.Background(), Apps)
	if err != nil || len(rs) == 0 {
		t.Fatalf("runs %v %v", rs, err)
	}
	return rs[0]
}

func copiesOf(it Item) string {
	var out []string
	for _, c := range it.Copies {
		s := c.Name + " missing"
		if c.OK {
			s = c.Name + " ok"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func readAll(t *testing.T, m *Manager, r Run, file, from string) (string, Source) {
	t.Helper()
	rc, src, err := m.OpenFrom(context.Background(), Apps, r.ID, file, from)
	if err != nil {
		t.Fatalf("open %s from %q: %v", file, from, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b[:min(len(b), 20)]), src
}

// One location down hurts neither the backup nor the other location. The
// copy is made later, from the same file.
func TestOneTargetDown(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	w.nas.down = errDown
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatalf("a backup that reached one location counts: %v", err)
	}
	if run.State != "partial" || !strings.Contains(run.Error, "NAS: can't reach it") {
		t.Fatalf("run %s %q", run.State, run.Error)
	}
	for _, it := range run.Items {
		if copiesOf(it) != "NAS missing, fake ok" || !it.Uploaded || !it.Local {
			t.Fatalf("item %+v", it)
		}
	}
	if len(w.cloud.files) != 2 || len(w.nas.files) != 0 {
		t.Fatalf("cloud %v nas %v", w.cloud.names(), w.nas.names())
	}
	// Still down: tried again on its own, with longer and longer waits.
	st := w.m.TargetStatuses(ctx)[w.nasID]
	if st.FailingSince.IsZero() || st.Error == "" || time.Until(st.NextTry) < 4*time.Minute {
		t.Fatalf("status %+v", st)
	}
	w.m.retryDue(ctx, time.Now())
	time.Sleep(20 * time.Millisecond)
	before := w.nas.puts
	w.m.retryDue(ctx, time.Now().Add(6*time.Minute))
	eventually(t, "a second try", func() bool {
		s := w.m.TargetStatuses(ctx)[w.nasID]
		return s.FailingSince.Equal(st.FailingSince) && time.Until(s.NextTry) > 14*time.Minute
	})
	if w.nas.puts == before {
		t.Fatal("never tried")
	}

	w.nas.set(func() { w.nas.down = nil })
	eventually(t, "the missing copies", func() bool {
		w.m.retryDue(ctx, time.Now().Add(time.Hour)) // again: the last round may still be ending
		return w.last(t).State == "succeeded"
	})
	if len(w.nas.files) != 2 || len(w.cloud.files) != 2 || w.cloud.puts != 2 {
		t.Fatalf("nas %v, cloud %v after %d puts", w.nas.names(), w.cloud.names(), w.cloud.puts)
	}
	rs, _ := w.m.Runs(ctx, Apps)
	if len(rs) != 1 {
		t.Fatal("made the backup again")
	}
	if got := w.eventStates(); got != "fake working, NAS failing, NAS failing, NAS working" && got != "NAS failing, fake working, NAS failing, NAS working" {
		t.Fatalf("events: %s", got)
	}
	// A restore works from either, by choice.
	for from, kind := range map[string]string{w.nasID: TypeFolder, w.cloudID: TypeS3, fromLocal: fromLocal} {
		if b, src := readAll(t, w.m, run, run.Items[0].Name, from); src.Kind != kind || !strings.HasPrefix(b, "PGDMP") {
			t.Errorf("from %s: %q %+v", from, b, src)
		}
	}
}

// With nothing kept on this server, files wait here until every location
// has them, and only that long.
func TestAllTargetsDownKeepsTheFiles(t *testing.T) {
	w := twoTargets(t, false)
	ctx := context.Background()
	w.nas.down, w.cloud.down = errDown, errDown
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err == nil || run.State != "partial" {
		t.Fatalf("%v %s", err, run.State)
	}
	if !run.Local {
		t.Fatal("the only copy was thrown away")
	}
	w.cloud.set(func() { w.cloud.down = nil })
	w.m.RetryCopies(ctx, w.cloudID)
	eventually(t, "the cloud copies", func() bool { return len(w.cloud.names()) == 2 && !w.m.TargetStatuses(ctx)[w.cloudID].LastOK.IsZero() })
	if !w.last(t).Local {
		t.Fatal("the NAS still misses them, but they are gone here")
	}
	w.nas.set(func() { w.nas.down = nil })
	w.m.RetryCopies(ctx, "")
	eventually(t, "the files to leave this server", func() bool { r := w.last(t); return r.State == "succeeded" && !r.Local })
	if b, src := readAll(t, w.m, run, run.Items[1].Name, ""); src.Name != "NAS" || !strings.HasPrefix(b, "PGDMP") {
		t.Fatalf("the first location should serve it: %q %+v", b, src)
	}
}

// A restart in the middle of sending loses nothing.
func TestRestartWhileCopying(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	half, _ := w.m.updateRun(ctx, Apps, run.ID, func(r *Run) {
		r.State = "copying"
		r.Items[0].Copies[0] = Copy{Storage: w.nasID, Name: "NAS"}
	})
	w.nas.set(func() { delete(w.nas.files, "apps/"+run.ID+"/"+half.Items[0].Name) })
	broken := Run{ID: "20260101-000000", Kind: Apps, State: "running", StartedAt: time.Now(), Items: []Item{}}
	w.m.saveRun(ctx, broken)

	w.reopen(t)
	w.hook()
	rs, _ := w.m.Runs(ctx, Apps)
	if rs[0].State != "partial" || rs[1].State != "failed" || !strings.Contains(rs[1].Error, "restarted") {
		t.Fatalf("after the restart: %s %s %q", rs[0].State, rs[1].State, rs[1].Error)
	}
	told := []string{} // for the alerts
	w.m.OnFinish = func(r Run) { told = append(told, r.ID+" "+r.State) }
	done, cancel := context.WithCancel(ctx)
	cancel()
	w.m.Loop(done)
	w.m.Loop(done)
	if !slices.Contains(told, broken.ID+" failed") || len(told) != 2 {
		t.Fatalf("told %v", told)
	}
	eventually(t, "the copy", func() bool {
		w.m.retryDue(ctx, time.Now().Add(time.Second)) // again: the last round may still be ending
		return w.last(t).State == "succeeded"
	})
	if len(w.nas.names()) != 2 {
		t.Fatalf("nas %v", w.nas.names())
	}
}

// A location that doesn't answer at all is asked once per run, not once per
// file, and the next backup starts meanwhile.
func TestStuckTargetBlocksNothing(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	w.m.openTarget = func(l Location) (target, error) {
		if l.ID == w.nasID {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			w.nas.set(func() {
				w.nas.down = &targetError{code: codeUnreachable, msg: "NAS stopped answering", err: errStalled}
			})
			return w.nas, nil
		}
		return w.cloud, nil
	}
	first, err := w.m.Start(Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	eventually(t, "the next backup to start", func() bool { _, err := w.m.Start(Apps, "test", nil); return err == nil })
	eventually(t, "both backups in the other location", func() bool { return len(w.cloud.names()) == 4 })
	if !w.m.Busy() {
		t.Error("copies are on their way, so it is busy")
	}
	close(release)
	eventually(t, "both runs to end", func() bool {
		rs, _ := w.m.Runs(ctx, Apps)
		return len(rs) == 2 && rs[0].State == "partial" && rs[1].State == "partial" && rs[1].ID == first.ID
	})
	if w.nas.puts != 2 {
		t.Errorf("tried %d files of 2 runs on a target that hangs", w.nas.puts)
	}
	eventually(t, "nothing to do", func() bool { return !w.m.Busy() })
}

// A full location gets room by its own retention first; what it has stays.
func TestFullTarget(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	old, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.nas.fail = func(string) error { return &targetError{code: codeFull, msg: "the folder is full"} }
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	if run.State != "partial" || !strings.Contains(run.Error, "NAS: the folder is full") {
		t.Fatalf("%s %q", run.State, run.Error)
	}
	if !strings.Contains(run.Items[1].Copies[0].Error, "waiting") || len(w.nas.names()) != 2 || !strings.Contains(w.nas.names()[0], old.ID) {
		t.Fatalf("items %+v, nas %v", run.Items, w.nas.names())
	}
}

// Damaged and vanished copies are found by the weekly check, sent again,
// and never used for a restore.
func TestDrillChecksCopies(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	samples := map[string]bool{}
	for range 2 {
		d, err := w.m.RunDrill(ctx, "test")
		if err != nil || len(d.Checks) != 2 || len(d.Copies) != 2 {
			t.Fatalf("%v %+v", err, d)
		}
		for _, c := range d.Checks {
			if c.Source != "local" {
				t.Fatalf("read %s from %s although the copy here is good", c.File, c.Source)
			}
		}
		for _, c := range d.Copies {
			if c.State != "passed" || c.Files != 2 {
				t.Fatalf("copies %+v", c)
			}
		}
		samples[d.Copies[0].Sample] = true
	}
	if len(samples) != 2 {
		t.Fatalf("didn't take turns: %v", samples)
	}

	// One flipped bit in the NAS copy that is next in turn.
	key := "apps/" + run.ID + "/" + run.Items[0].Name
	w.nas.set(func() { w.nas.files[key][100] ^= 1 })
	d, _ := w.m.RunDrill(ctx, "test")
	if d.State != "failed" || d.Copies[0].State != "failed" || d.Copies[1].State != "passed" || !strings.Contains(d.Error, "NAS") || !strings.Contains(d.Error, "damaged") {
		t.Fatalf("flipped bit: %+v", d)
	}
	if ok, _ := w.m.DrillGate(ctx); ok {
		t.Fatal("updates go ahead with a damaged copy")
	}
	eventually(t, "a good copy in its place", func() bool {
		w.m.retryDue(ctx, time.Now().Add(time.Second)) // again: the last round may still be ending
		return w.last(t).State == "succeeded"
	})
	if _, src := readAll(t, w.m, run, run.Items[0].Name, w.nasID); src.Name != "NAS" {
		t.Fatal(src)
	}

	// Someone tidied up the NAS.
	w.nas.set(func() { clear(w.nas.files) })
	d, _ = w.m.RunDrill(ctx, "test")
	if d.State != "failed" || len(d.Copies[0].Missing) != 2 || !strings.Contains(d.Error, "no longer there, and 1 more") {
		t.Fatalf("vanished copies: %+v", d)
	}
	if w.last(t).State != "partial" {
		t.Fatalf("run %s", w.last(t).State)
	}
	eventually(t, "them to be sent again", func() bool {
		w.m.retryDue(ctx, time.Now().Add(time.Second)) // again: the last round may still be ending
		return len(w.nas.names()) == 2 && w.last(t).State == "succeeded"
	})

	// Merely unreachable is the backups' own alert, not a failed drill.
	w.nas.set(func() { w.nas.down = errDown })
	d, err = w.m.RunDrill(ctx, "test")
	if err != nil || d.Copies[0].State != "unreachable" {
		t.Fatalf("%v %+v", err, d)
	}
}

// Without a good file here, a drill and a restore use the next good copy.
func TestRestoreFallsBack(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	file := run.Items[0].Name
	local := filepath.Join(w.m.runDir(Apps, run.ID), file)
	b, _ := os.ReadFile(local)
	b[len(b)/2] ^= 1
	os.WriteFile(local, b, 0o600)
	w.nas.files["apps/"+run.ID+"/"+file] = []byte("rubbish")
	w.cloud.cut = 2 // two tries break, the third gets through
	if got, src := readAll(t, w.m, run, file, ""); src.Name != "fake" || !strings.HasPrefix(got, "PGDMP") {
		t.Fatalf("%q from %+v", got, src)
	}
	if ents, _ := os.ReadDir(w.m.fetchDir()); len(ents) != 0 {
		t.Fatalf("download left behind: %v", ents)
	}
	if _, _, err := w.m.OpenFrom(ctx, Apps, run.ID, file, fromLocal); err == nil {
		t.Fatal("read a damaged file")
	}
	w.cloud.set(func() { w.cloud.down = errDown })
	if _, err := w.m.Open(ctx, Apps, run.ID, file); err == nil || !strings.Contains(err.Error(), "damaged") || !strings.Contains(err.Error(), "fake: can't reach it") {
		t.Fatalf("no copy is good: %v", err)
	}
	w.cloud.set(func() { w.cloud.down = nil })
	os.RemoveAll(w.m.runDir(Apps, run.ID))
	w.nas.files["apps/"+run.ID+"/"+file] = w.cloud.files["apps/"+run.ID+"/"+file]
	d, err := w.m.RunDrill(ctx, "test")
	if err != nil || d.Checks[0].Source != TypeFolder || d.Checks[0].From != "NAS" {
		t.Fatalf("%v %+v", err, d.Checks)
	}
}

// A service can have its own locations, or none.
func TestServiceTargets(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{{Storage: w.cloudID}, {Storage: w.cloudID}}}); err == nil {
		t.Fatal("accepted the same location twice")
	}
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{{Storage: w.cloudID, KeepDays: 5}}}); err != nil {
		t.Fatal(err)
	}
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if copiesOf(run.Items[0]) != "NAS ok, fake ok" || copiesOf(run.Items[2]) != "fake ok" {
		t.Fatalf("%+v", run.Items)
	}
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{}}); err != nil {
		t.Fatal(err)
	}
	if run, _ = w.m.RunNow(ctx, Apps, "test", []string{w.app}); len(run.Items) != 1 || len(run.Items[0].Copies) != 0 || run.State != "succeeded" || run.Offsite {
		t.Fatalf("this server only: %+v", run)
	}
	if _, err := w.m.SetAppDestination(ctx, Destination{Local: false, Targets: []Target{{Storage: w.nasID}}}); err == nil {
		t.Fatal("would throw away the only copy of a service kept on this server only")
	}
	// Used by one service is used.
	w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{{Storage: w.cloudID}}})
	w.m.SetAppDestination(ctx, Destination{Local: true, Targets: []Target{{Storage: w.nasID}}})
	if err := w.m.DeleteLocation(ctx, w.cloudID); err == nil {
		t.Fatal("deleted a location a service uses")
	}
}

// Taking a location off the list ends the wait for its copies.
func TestRemovedTargetStopsWaiting(t *testing.T) {
	w := twoTargets(t, false)
	ctx := context.Background()
	w.nas.down = errDown
	if run, _ := w.m.RunNow(ctx, Apps, "test", nil); run.State != "partial" {
		t.Fatal(run.State)
	}
	if _, err := w.m.SetAppDestination(ctx, Destination{Targets: []Target{{Storage: w.cloudID}}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the run to settle", func() bool {
		w.m.retryDue(ctx, time.Now().Add(time.Hour)) // again: the last round may still be ending
		r := w.last(t)
		return r.State == "succeeded" && !r.Local
	})
	eventually(t, "the problem to end", func() bool { return strings.HasSuffix(w.eventStates(), " gone") })
}

func TestTargetRetention(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, err := w.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	name := run.Items[0].Name
	at := func(days int) string { return time.Now().UTC().AddDate(0, 0, -days).Format(runIDFormat) }
	ids := map[int]string{}
	for _, d := range []int{1, 2, 3, 13, 15, 40} {
		ids[d] = at(d)
		w.nas.files["apps/"+ids[d]+"/"+name] = []byte("x")
	}
	w.nas.files["apps/"+at(400)+"/pg-gone.production.db-db.dump.pfyb"] = []byte("x") // a deleted service's last backup
	w.nas.files["apps/"+at(100)+"/notes.txt"] = []byte("not ours")
	w.nas.files["holiday/photo.jpg"] = []byte("not ours")
	old := Run{ID: ids[40], Kind: Apps, State: "succeeded", StartedAt: time.Now().AddDate(0, 0, -40),
		Items: []Item{{Name: name, ServiceID: w.db, Verified: true, Size: 1, Copies: []Copy{{Storage: w.nasID, OK: true}}}}}
	w.m.saveRun(ctx, old)
	if _, err := w.m.RunNow(ctx, Apps, "test", nil); err != nil {
		t.Fatal(err)
	}
	left := strings.Join(w.nas.names(), " ")
	for d, keep := range map[int]bool{1: true, 13: true, 15: false, 40: false} {
		if strings.Contains(left, ids[d]+"/"+name) != keep {
			t.Errorf("%d days old: kept=%v", d, !keep)
		}
	}
	for _, f := range []string{"pg-gone", "notes.txt", "photo.jpg"} {
		if !strings.Contains(left, f) {
			t.Errorf("deleted %s", f)
		}
	}
	if r, _ := w.m.run1(ctx, Apps, ids[40]); len(r.Items[0].Copies) != 0 {
		t.Errorf("the history still lists a removed copy: %+v", r.Items[0])
	}
}

func TestExpired(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	daily := func(n int) (out []time.Time) {
		for i := range n {
			out = append(out, now.AddDate(0, 0, -i).Add(-time.Hour))
		}
		return
	}
	kept := func(tg Target, times []time.Time) string {
		var out []string
		for i, gone := range tg.expired(times, now) {
			if !gone {
				out = append(out, times[i].Format("0102"))
			}
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name  string
		tg    Target
		times []time.Time
		want  string
	}{
		{"days only", Target{KeepDays: 5}, daily(30), "1223 1222 1221 1220 1219"},
		{"weeks end on Sundays", Target{KeepDays: 2, KeepWeeks: 3}, daily(30), "1223 1222 1221 1220 1213"},
		{"months", Target{KeepDays: 1, KeepMonths: 3}, daily(100), "1223 1222 1221 1130 1031"},
		{"all three", Target{KeepDays: 3, KeepWeeks: 2, KeepMonths: 2}, daily(60), "1223 1222 1221 1220 1130"},
		{"an outage empties nothing", Target{KeepDays: 1}, daily(100)[90:], "0924 0923 0922"},
		{"gaps don't use up weeks", Target{KeepDays: 1, KeepWeeks: 4}, []time.Time{now, now.AddDate(0, 0, -50), now.AddDate(0, 0, -100), now.AddDate(0, 0, -150), now.AddDate(0, 0, -200)}, "1223 1103 0914 0726"},
		{"none", Target{KeepDays: 1}, nil, ""},
		{"several a day", Target{KeepDays: 1, KeepWeeks: 1}, []time.Time{now, now.Add(-time.Hour), now.Add(-2 * time.Hour), now.Add(-3 * time.Hour), now.Add(-30 * time.Hour)}, "1223 1223 1223 1223"},
	} {
		if got := kept(c.tg, c.times); got != c.want {
			t.Errorf("%s: kept %s, want %s", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		times     []time.Time
		elsewhere bool
		want      int
	}{{daily(5), false, 2}, {daily(5), true, 2}, {daily(60)[40:], false, 1}, {daily(60)[40:], true, 0}} {
		n := 0
		for _, gone := range localExpired(c.times, 2, c.elsewhere, now) {
			if !gone {
				n++
			}
		}
		if n != c.want {
			t.Errorf("kept %d here, want %d", n, c.want)
		}
	}
}

// What version 1.6.4 saved is read as before, and what is saved now can
// still be read by it.
func TestHistoryAndSettingsFrom164(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	set := func(key, v string) {
		if err := e.st.SetSetting(ctx, key, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	set("storage.locations", `[{"id":"st_b2","name":"B2","endpoint":"https://s3.example.com","region":"eu","bucket":"b","prefix":"passify/","accessKeyId":"k","secretAccessKey":"s"}]`)
	set("backup.config", `{"enabled":true,"hour":4,"local":true,"keepLocal":5,"keepDays":30,"storage":"st_b2"}`)
	set("backup.apps.config", `{"local":false,"keepLocal":2,"keepDays":9,"storage":"st_b2","policies":[{"serviceId":"`+e.db+`","enabled":true,"hour":2,"databases":["db"]}]}`)
	set("backup.runs", `[{"id":"20261221-040000","kind":"system","trigger":"schedule","state":"succeeded","startedAt":"2026-12-21T04:00:00Z","finishedAt":"2026-12-21T04:01:00Z","items":[{"kind":"data","name":"data.tar.gz.pfyb","size":5,"verified":true,"uploaded":true}],"offsite":true,"local":true}]`)
	set("backup.apps.runs", `[
	 {"id":"20261221-020000","kind":"apps","trigger":"schedule","state":"failed","error":"x: upload: no route","startedAt":"2026-12-21T02:00:00Z","items":[{"kind":"postgres","name":"pg-a.dump.pfyb","serviceId":"`+e.db+`","size":7,"verified":true,"uploaded":false,"error":"upload: no route"}],"offsite":true,"local":true},
	 {"id":"20261220-020000","kind":"apps","trigger":"kamil","state":"succeeded","startedAt":"2026-12-20T02:00:00Z","items":[],"offsite":false,"local":false}]`)
	e.reopen(t)
	sys, err := e.m.SystemConfig(ctx)
	if err != nil || !sys.Enabled || sys.Hour != 4 || sys.KeepLocal != 5 || len(sys.Targets) != 1 || sys.Targets[0] != (Target{Storage: "st_b2", KeepDays: 30}) {
		t.Fatalf("system %+v %v", sys, err)
	}
	apps, _ := e.m.AppConfig(ctx)
	if apps.Local || len(apps.Policies) != 1 || apps.Policies[0].Targets != nil || apps.TargetsOf(e.db)[0].KeepDays != 9 {
		t.Fatalf("apps %+v", apps)
	}
	l, _ := e.m.Location(ctx, "st_b2")
	if l.Kind() != TypeS3 || l.SecretAccessKey != "s" {
		t.Fatalf("location %+v", l)
	}
	sr, _ := e.m.Runs(ctx, System)
	if len(sr) != 1 || copiesOf(sr[0].Items[0]) != "B2 ok" || !sr[0].Items[0].Copies[0].Assumed || sr[0].Trigger != "schedule" {
		t.Fatalf("system runs %+v", sr)
	}
	ar, _ := e.m.Runs(ctx, Apps)
	if len(ar) != 2 || ar[1].Trigger != "kamil" || copiesOf(ar[0].Items[0]) != "B2 missing" || !ar[0].Items[0].good() {
		t.Fatalf("app runs %+v", ar)
	}

	// Two locations now, the first of them not a bucket: 1.6.4 must see
	// the bucket, and the history.
	nas, err := e.m.SaveLocation(ctx, Location{Name: "NAS", Type: TypeFolder, Folder: &FolderConfig{Path: "/mnt/nas"}})
	if err != nil {
		t.Fatal(err)
	}
	sys.Targets = []Target{{Storage: nas.ID}, {Storage: "st_b2", KeepDays: 21}}
	if _, err := e.m.SetSystemConfig(ctx, sys); err != nil {
		t.Fatal(err)
	}
	var old struct {
		Storage                   string
		KeepDays, KeepLocal, Hour int
	}
	raw, _ := e.st.Setting(ctx, "backup.config")
	if json.Unmarshal(raw, &old); old.Storage != "st_b2" || old.KeepDays != 21 || old.KeepLocal != 5 || old.Hour != 4 {
		t.Fatalf("1.6.4 would read %+v", old)
	}
	e.m.saveRun(ctx, Run{ID: "20261222-040000", Kind: System, State: "partial", Items: []Item{{Name: "data.tar.gz.pfyb", Uploaded: true}}})
	var runs []struct {
		ID    string
		Items []struct{ Uploaded bool }
	}
	raw, _ = e.st.Setting(ctx, "backup.runs")
	if json.Unmarshal(raw, &runs); len(runs) != 2 || runs[0].ID != "20261222-040000" || !runs[0].Items[0].Uploaded {
		t.Fatalf("1.6.4 would read %+v", runs)
	}
	// Back on 1.6.4 for a day, then forward again: its runs are taken over.
	set("backup.runs", `[{"id":"20261223-040000","state":"succeeded","items":[]},{"id":"20261222-040000","state":"x","items":[]}]`)
	e.reopen(t)
	if sr, _ = e.m.Runs(ctx, System); len(sr) != 3 || sr[0].ID != "20261223-040000" || sr[1].State != "partial" {
		t.Fatalf("after going back and forth: %+v", sr)
	}
}

// Runs stay listed while a copy exists, however many came after.
func TestHistoryLength(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	day := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	for i := range maxRuns + 5 {
		r := Run{ID: day.AddDate(0, 0, i).Format(runIDFormat), Kind: Apps, State: "succeeded"}
		if i == 2 {
			r.Items = []Item{{Name: "a.pfyb", Copies: []Copy{{Storage: "st_x", OK: true}}}}
		}
		b, _ := json.Marshal(r)
		e.st.SaveBackupRun(ctx, string(Apps), r.ID, b)
	}
	e.m.pruneHistory(ctx, Apps)
	all, _ := e.m.RunsBefore(ctx, Apps, "", 0)
	if len(all) != maxRuns+1 || all[maxRuns].ID != "20260103-030000" {
		t.Fatalf("%d runs, oldest %s", len(all), all[len(all)-1].ID)
	}
	if page, _ := e.m.RunsBefore(ctx, Apps, all[maxRuns-1].ID, 10); len(page) != 1 {
		t.Fatalf("older page %+v", page)
	}
}

// Two services due while another backup runs are backed up right after it.
func TestDueWhileBusy(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Hour: 2, Databases: []string{"db"}})
	now := time.Now()
	at := time.Date(now.Year(), now.Month(), now.Day(), 2, 59, 0, 0, time.Local)
	r, err := e.m.begin(Apps, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.m.startDue(ctx, at)
	if rs, _ := e.m.Runs(ctx, Apps); len(rs) != 0 {
		t.Fatal("ran two at once")
	}
	e.m.end(r)
	e.m.startDue(ctx, at.Add(2*time.Minute)) // past its hour
	eventually(t, "the late backup", func() bool {
		rs, _ := e.m.Runs(ctx, Apps)
		return len(rs) == 1 && rs[0].State == "succeeded" && !e.m.Busy()
	})
	e.m.startDue(ctx, at.Add(3*time.Minute))
	time.Sleep(20 * time.Millisecond)
	if rs, _ := e.m.Runs(ctx, Apps); len(rs) != 1 {
		t.Fatal("ran twice")
	}
}

func TestErrorKinds(t *testing.T) {
	wrapped := errors.Join(errors.New("x"), errDown)
	if ErrorCode(wrapped) != codeUnreachable || ErrorCode(errors.New("x")) != "" {
		t.Fatal("codes")
	}
	if giveUp(errDown, 1) || !giveUp(errDown, 2) || !giveUp(&targetError{code: codeFull}, 1) {
		t.Fatal("when to give up")
	}
}
