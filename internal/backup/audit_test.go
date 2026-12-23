package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/spec"
	"passify/internal/store"
)

// addApp makes one more app with a volume that is backed up.
func (w *two) addApp(t *testing.T, name, vol string) string {
	t.Helper()
	ctx := context.Background()
	a, err := w.st.Service(ctx, w.app)
	if err != nil {
		t.Fatal(err)
	}
	sp := &spec.Service{Kind: spec.KindApp, Image: "nginx", Volumes: []spec.Volume{{Name: vol, Target: "/srv"}}}
	sp.Normalize(name)
	if err := sp.Validate(); err != nil {
		t.Fatal(err)
	}
	s, err := w.st.CreateService(ctx, a.EnvID, name, "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.st.MarkDeployed(ctx, s.ID, 1, "nginx"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: s.ID, Enabled: true, Volumes: []string{vol}}); err != nil {
		t.Fatal(err)
	}
	return s.ID
}

// Files a place refuses hold up no others.
func TestRefusedFilesBlockNothing(t *testing.T) {
	for name, refusal := range map[string]error{
		"refused":       errors.New("the file is too large (HTTP 400)"),
		"server errors": &targetError{code: codeUnreachable, msg: "the storage has a problem"},
	} {
		w := twoTargets(t, true)
		ctx := context.Background()
		w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}})
		w.cloud.fail = func(n string) error {
			if strings.Contains(n, "/pg-") {
				return refusal
			}
			return nil
		}
		for range 3 {
			w.m.RunNow(ctx, Apps, "test", nil)
			w.m.sendTo(ctx, w.cloudID, nil) // the next try
		}
		n := 0
		for _, f := range w.cloud.names() {
			if strings.Contains(f, "/vol-") {
				n++
			}
		}
		if n != 3 {
			t.Errorf("%s: %d of 3 volumes arrived: %v", name, n, w.cloud.names())
		}
	}
}

// "shop" with "api-data" and "shop-api" with "data" have a file each.
func TestNamesDontCollide(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	one, two := w.addApp(t, "shop", "api-data"), w.addApp(t, "shop-api", "data")
	run, err := w.m.RunNow(ctx, Apps, "test", []string{one, two})
	if err != nil || run.State != "succeeded" || len(run.Items) != 2 {
		t.Fatalf("%v %s %+v", err, run.State, run.Items)
	}
	if run.Items[0].Name == run.Items[1].Name {
		t.Fatal("two services, one file")
	}
	for _, it := range run.Items {
		rc, err := w.m.Open(ctx, Apps, run.ID, it.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Error(err)
		}
		rc.Close()
	}
}

// Older versions named files another way: old and new ones of a volume are
// counted together, and two services that shared a name are not.
func TestRetentionAcrossNames(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	one, two := w.addApp(t, "shop", "api-data"), w.addApp(t, "shop-api", "data")
	const shared = "vol-acme.production.shop-api-data.tar.gz.pfyb"
	for d := 20; d < 26; d++ { // older than the 14 days
		at := time.Now().UTC().AddDate(0, 0, -d)
		id, svc, vol := at.Format(runIDFormat), one, "api-data"
		if d%2 == 0 {
			svc, vol = two, "data"
		}
		w.nas.files["apps/"+id+"/"+shared] = []byte("x")
		w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{{Kind: "volume", Volume: vol, Name: shared, ServiceID: svc, Verified: true, Size: 1, Copies: []Copy{{Storage: w.nasID, OK: true}}}}})
	}
	w.m.RunNow(ctx, Apps, "test", []string{one})
	old := func() (n int) {
		for _, f := range w.nas.names() {
			if strings.HasSuffix(f, "/"+shared) {
				n++
			}
		}
		return n
	}
	// The three newest of each stay: one's new copy and two old ones, and all
	// three of two's.
	if got := old(); got != 5 {
		t.Errorf("%d old copies left: %v", got, w.nas.names())
	}
}

// Copies of a service with a long rule of its own keep it when the service
// or its backup job goes.
func TestLongRuleOutlivesPolicy(t *testing.T) {
	for _, how := range []string{"service deleted", "policy removed", "usual places again"} {
		w := twoTargets(t, true)
		ctx := context.Background()
		p := Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}, Targets: []Target{{Storage: w.nasID, KeepDays: 14, KeepMonths: 24}}}
		w.m.SetPolicy(ctx, p)
		run, _ := w.m.RunNow(ctx, Apps, "test", []string{w.app})
		it := run.Items[0]
		for m := 1; m <= 12; m++ {
			at := time.Now().UTC().AddDate(0, 0, -31*m)
			id := at.Format(runIDFormat)
			w.nas.files["apps/"+id+"/"+it.Name] = []byte("x")
			o := it
			o.Size, o.Copies = 1, []Copy{{Storage: w.nasID, OK: true}}
			w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{o}})
		}
		count := func() (n int) {
			for _, k := range w.nas.names() {
				if strings.HasSuffix(k, it.Name) {
					n++
				}
			}
			return
		}
		w.m.RunNow(ctx, Apps, "test", nil)
		before := count()
		if how == "service deleted" {
			if err := w.st.DeleteService(ctx, w.app); err != nil {
				t.Fatal(err)
			}
		} else {
			n := Policy{ServiceID: w.app}
			if how == "usual places again" {
				n = p
				n.Targets = nil
			}
			if _, err := w.m.SetPolicy(ctx, n); err != nil {
				t.Fatal(err)
			}
		}
		w.m.RunNow(ctx, Apps, "test", nil)
		w.reopen(t) // it is saved, too
		w.hook()
		w.m.RunNow(ctx, Apps, "test", nil)
		after := count()
		if how == "usual places again" {
			after -= 2 // it is still backed up
		}
		if after != before || before < 12 {
			t.Errorf("%s: %d copies before, %d after", how, before, after)
		}
		// It holds the location no longer than the others do.
		if slices.Contains(w.m.UsedBy(ctx, w.cloudID), System) {
			t.Error("unexpected use")
		}
		if how == "service deleted" {
			continue
		}
		p.Targets = nil // with the usual rule; the old copies keep theirs
		if _, err := w.m.SetPolicy(ctx, p); err != nil {
			t.Fatal(err)
		}
		had := count()
		w.m.RunNow(ctx, Apps, "test", nil)
		if n := count(); n != had+1 {
			t.Errorf("%s, then the usual rule: %d copies, %d before", how, n, had)
		}
		// Copies made since then go by the usual rule.
		c, _ := w.m.AppConfig(ctx)
		c.RetiredUntil[w.app] = time.Now().UTC().AddDate(0, 0, -31*6-1)
		if err := w.m.saveApps(ctx, c); err != nil {
			t.Fatal(err)
		}
		w.m.RunNow(ctx, Apps, "test", nil)
		if n := count(); n != had+2-6 {
			t.Errorf("%s: %d copies are left, want %d", how, n, had+2-6)
		}
		p.Targets = []Target{{Storage: w.nasID, KeepDays: 14}} // a new rule is for all
		if c, err := w.m.SetPolicy(ctx, p); err != nil || len(c.Retired)+len(c.RetiredUntil) != 0 {
			t.Errorf("%v %+v", err, c)
		}
	}
}

// copyIs waits for what the history says about an item's copy.
func (w *two) copyIs(t *testing.T, what, run string, item int, storage string, ok func(*Copy) bool) {
	t.Helper()
	eventually(t, what, func() bool {
		r, err := w.m.run1(context.Background(), Apps, run)
		return err == nil && ok(r.Items[item].copyIn(storage))
	})
}

// asOf164 turns a run into one that version 1.6.4 made.
func (w *two) asOf164(t *testing.T, id string) {
	t.Helper()
	if _, err := w.m.updateRun(context.Background(), Apps, id, func(r *Run) {
		for i := range r.Items {
			r.Items[i].SHA256 = ""
			for j := range r.Items[i].Copies {
				r.Items[i].Copies[j].Assumed = true
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// A damaged file never reaches a restore, wherever it is and whoever made
// it: the next good copy does.
func TestRestoreChecksFirst(t *testing.T) {
	for name, c := range map[string]struct{ old, here, tight bool }{
		"file here from 1.6.4":        {old: true, here: true},
		"copy from 1.6.4":             {old: true},
		"copy":                        {},
		"copy, little room":           {tight: true},
		"copy from 1.6.4, tight room": {old: true, tight: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := twoTargets(t, true)
			ctx := context.Background()
			run, err := w.m.RunNow(ctx, Apps, "test", nil)
			if err != nil {
				t.Fatal(err)
			}
			if c.old {
				w.asOf164(t, run.ID)
			}
			if c.tight {
				w.m.fetchRoom = 1 << 60
			}
			file := run.Items[0].Name
			local := filepath.Join(w.m.runDir(Apps, run.ID), file)
			damage := func(b []byte) { b[len(b)-100] ^= 1 }
			from := "NAS"
			if c.here {
				b, _ := os.ReadFile(local)
				damage(b)
				if err := os.WriteFile(local, b, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				os.Remove(local)
				damage(w.nas.files["apps/"+run.ID+"/"+file])
				from = "fake"
				if _, _, err := w.m.OpenFrom(ctx, Apps, run.ID, file, w.nasID); !errors.Is(err, errDamaged) && (err == nil || !strings.Contains(err.Error(), "damaged")) {
					t.Errorf("the damaged copy alone: %v", err)
				}
			}
			rc, src, err := w.m.OpenFrom(ctx, Apps, run.ID, file, "")
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			if _, err := io.Copy(io.Discard, rc); err != nil || src.Name != from {
				t.Errorf("read from %s: %v", src, err)
			}
		})
	}
}

// A damaged copy fails the drill, also one that an older version made.
func TestDrillDamagedOldCopy(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	w.asOf164(t, run.ID)
	b := w.cloud.files["apps/"+run.ID+"/"+run.Items[0].Name]
	b[len(b)-100] ^= 1
	for range 2 { // samples take turns
		if d, _ := w.m.RunDrill(ctx, "test"); d.State == "failed" {
			if ok, _ := w.m.DrillGate(ctx); ok {
				t.Error("automatic updates are still allowed")
			}
			return
		}
	}
	t.Fatal("the drill passed")
}

// A database that was chosen and can't be found fails the run; one of a
// stopped stack doesn't.
func TestComposeDatabaseGone(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	a, _ := w.st.Service(ctx, w.app)
	sp := &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: "services: {db: {image: postgres}}"}}
	sp.Normalize("stack")
	s, err := w.st.CreateService(ctx, a.EnvID, "stack", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	w.st.MarkDeployed(ctx, s.ID, 1, "")
	c, _ := w.m.AppConfig(ctx) // chosen while it still ran
	c.Policies = []Policy{{ServiceID: s.ID, Enabled: true, Databases: []string{"db/app"}}}
	if err := w.m.saveApps(ctx, c); err != nil {
		t.Fatal(err)
	}
	if run, err := w.m.RunNow(ctx, Apps, "test", nil); err == nil || run.State != "failed" {
		t.Errorf("gone: %s %v", run.State, err)
	}
	if err := w.st.SetDesired(ctx, s.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	if run, err := w.m.RunNow(ctx, Apps, "test", nil); err != nil || run.State != "succeeded" {
		t.Errorf("stopped: %s %v", run.State, err)
	}
}

// All copies of a disk that was away count again once it is back.
func TestDiskBackAfterDrill(t *testing.T) {
	w := twoTargets(t, false)
	ctx := context.Background()
	w.m.SetAppDestination(ctx, Destination{Local: true, KeepLocal: 1, Targets: []Target{{Storage: w.nasID}}})
	var runs []Run
	for range 5 {
		r, _ := w.m.RunNow(ctx, Apps, "test", nil)
		runs = append(runs, r)
	}
	away := w.nas.files
	w.nas.set(func() { w.nas.files = map[string][]byte{} })
	if d, _ := w.m.RunDrill(ctx, "test"); d.State != "failed" {
		t.Fatalf("with the disk away: %s", d.State)
	}
	newest := away["apps/"+runs[4].ID+"/"+runs[4].Items[0].Name]
	newest[len(newest)-100] ^= 1 // the first one looked at is damaged
	w.nas.set(func() { w.nas.files = away })
	w.m.RunDrill(ctx, "test")
	for _, r := range runs[:4] {
		for _, it := range r.Items {
			rc, err := w.m.Open(ctx, Apps, r.ID, it.Name)
			if err != nil {
				t.Errorf("%s/%s: %v", r.ID, it.Name, err)
				continue
			}
			rc.Close()
		}
	}
}

// Policies saved at the same time are all kept.
func TestPoliciesSavedTogether(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	for range 20 {
		w.m.SetPolicy(ctx, Policy{ServiceID: w.app})
		w.m.SetPolicy(ctx, Policy{ServiceID: w.db})
		var wg sync.WaitGroup
		for _, p := range []Policy{{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}}, {ServiceID: w.db, Enabled: true, Databases: []string{"db"}}} {
			wg.Go(func() {
				if _, err := w.m.SetPolicy(ctx, p); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Go(func() { w.m.DropGone(ctx) })
		wg.Go(func() { w.m.SetAppDestination(ctx, Destination{Local: true, Targets: []Target{{Storage: w.nasID}}}) })
		wg.Wait()
		if c, _ := w.m.AppConfig(ctx); len(c.Policies) != 2 || len(c.Targets) != 1 {
			t.Fatalf("left: %+v", c)
		}
	}
}

// A location that points somewhere else has only the copies that are there.
func TestLocationMoved(t *testing.T) {
	w := twoTargets(t, false)
	ctx := context.Background()
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	gone, kept := "apps/"+run.ID+"/"+run.Items[0].Name, 1
	w.cloud.set(func() { delete(w.cloud.files, gone) }) // the new bucket got only the other one
	l, _ := w.m.Location(ctx, w.cloudID)
	l.SecretAccessKey = "another" // only how to get in
	if _, err := w.m.SaveLocation(ctx, l); err != nil {
		t.Fatal(err)
	}
	if c := w.last(t).Items[0].copyIn(w.cloudID); !c.OK {
		t.Fatalf("a new key moved the copies: %+v", c)
	}
	l.Bucket = "another"
	if _, err := w.m.SaveLocation(ctx, l); err != nil {
		t.Fatal(err)
	}
	if c := w.last(t).Items[0].copyIn(w.cloudID); c.OK {
		t.Error("the copy still counts")
	}
	w.copyIs(t, "the other copy to be found", run.ID, kept, w.cloudID, func(c *Copy) bool { return c.OK })
	if r := w.last(t); r.State != "partial" || r.Items[0].copyIn(w.cloudID).OK {
		t.Errorf("%s %+v", r.State, r.Items[0].Copies)
	}
}

// deleting removes a file once a megabyte was written: by then the folder
// it is in was listed.
type deleting struct {
	path string
	n    int
}

func (d *deleting) Write(b []byte) (int, error) {
	if d.n += len(b); d.n > 1<<20 {
		os.Remove(d.path)
	}
	return len(b), nil
}

// A file that is removed while Passify's data is backed up is left out.
func TestFileVanishesDuringBackup(t *testing.T) {
	dir, tmp := t.TempDir(), t.TempDir()
	big := make([]byte, 4<<20)
	rand.Read(big)
	os.MkdirAll(filepath.Join(dir, "uploads", "b"), 0o700)
	os.WriteFile(filepath.Join(dir, "uploads", "a"), big, 0o600)
	for _, gone := range []string{"b", "c"} { // a folder, a file
		os.MkdirAll(filepath.Join(dir, "uploads", "b"), 0o700)
		os.WriteFile(filepath.Join(dir, "uploads", "c"), big, 0o600)
		err := WriteDataArchive(context.Background(), &deleting{path: filepath.Join(dir, "uploads", gone)}, dir, tmp, func(_ context.Context, p string) error {
			return os.WriteFile(p, []byte("db"), 0o600)
		})
		if err != nil {
			t.Errorf("%s: %v", gone, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "uploads", gone)); err == nil {
			t.Errorf("%s was not removed in time to prove anything", gone)
		}
	}
	if err := WriteDataArchive(context.Background(), io.Discard, filepath.Join(dir, "missing"), tmp, func(_ context.Context, p string) error { return os.WriteFile(p, nil, 0o600) }); err == nil {
		t.Error("no data folder, no error")
	}
}

// A damaged archive changes nothing in a data folder that is in use, and a
// good one replaces what it holds.
func TestForcedRestore(t *testing.T) {
	e := setup(t)
	big := make([]byte, 4<<20)
	rand.Read(big)
	os.WriteFile(filepath.Join(e.dir, "zz-site"), big, 0o600)
	run, err := e.m.RunNow(context.Background(), System, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(e.m.runDir(System, run.ID), "data.tar.gz.pfyb"))
	dest := t.TempDir()
	for name, text := range map[string]string{"passify.db": "working", "passify.db-wal": "log", "zz-site": "old", "mine": "mine"} {
		os.WriteFile(filepath.Join(dest, name), []byte(text), 0o600)
	}
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(dest, name)); return string(b) }
	restore := func(b []byte) error {
		rd, err := Decrypt(bytes.NewReader(b), e.m.key)
		if err != nil {
			t.Fatal(err)
		}
		return RestoreDataArchive(rd, dest, true, func(p string) error { return store.CheckFile(context.Background(), p) })
	}
	bad := bytes.Clone(b)
	bad[len(bad)-40] ^= 1
	if err := restore(bad); err == nil || read("passify.db") != "working" || read("passify.db-wal") != "log" || read("zz-site") != "old" {
		t.Errorf("a damaged archive: %v, db is now %d bytes", err, len(read("passify.db")))
	}
	if err := restore(b); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckFile(context.Background(), filepath.Join(dest, "passify.db")); err != nil || read("passify.db-wal") == "log" || read("zz-site") != string(big) || read("mine") != "mine" {
		t.Errorf("a good archive: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dest, "backups", ".snap-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Copies of the wrong size don't count towards the ones that are kept.
func TestRetentionIgnoresCutCopies(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	run, _ := w.m.RunNow(ctx, Apps, "test", nil)
	good := map[string]bool{}
	for i := range 8 {
		at := time.Now().UTC().AddDate(0, 0, -20-i)
		id := at.Format(runIDFormat)
		it := run.Items[0]
		it.Size, it.Copies = 5, []Copy{{Storage: w.nasID, OK: true}}
		w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{it}})
		key := "apps/" + id + "/" + it.Name
		w.nas.files[key] = []byte("whole")
		if i < 4 {
			w.nas.files[key] = []byte("cu")
		} else if i < 6 {
			good[key] = true
		}
	}
	w.nas.set(func() { delete(w.nas.files, "apps/"+run.ID+"/"+run.Items[0].Name) })
	w.m.RunNow(ctx, Apps, "test", nil) // the newest good one; two more stay
	for k := range good {
		if !slices.Contains(w.nas.names(), k) {
			t.Errorf("%s was removed, though newer ones are cut short", k)
		}
	}
}

// The only storage location was away during a drill: its copies are gone, and
// drills say so, until it is back. Then the next drill counts them again.
func TestOnlyLocationBack(t *testing.T) {
	w := twoTargets(t, false)
	ctx := context.Background()
	if _, err := w.m.SetAppDestination(ctx, Destination{Local: false, Targets: []Target{{Storage: w.nasID, KeepDays: 30}}}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if _, err := w.m.RunNow(ctx, Apps, "test", nil); err != nil {
			t.Fatal(err)
		}
	}
	files := w.nas.files
	w.nas.set(func() { w.nas.files = map[string][]byte{} })
	for range 2 {
		if d, _ := w.m.RunDrill(ctx, "test"); d.State != "failed" {
			t.Errorf("with the disk away: %s %s", d.State, d.Error)
		}
		if ok, _ := w.m.DrillGate(ctx); ok {
			t.Error("Passify may update itself without a backup")
		}
	}
	w.nas.set(func() { w.nas.files = files })
	d, err := w.m.RunDrill(ctx, "test")
	if d.State != "passed" || len(d.Checks) == 0 {
		t.Errorf("with the disk back: %s %v, %d restored", d.State, err, len(d.Checks))
	}
	runs, _ := w.m.Runs(ctx, Apps)
	for _, r := range runs {
		for _, it := range r.Items {
			rc, _, err := w.m.OpenFrom(ctx, Apps, r.ID, it.Name, "")
			if err != nil {
				t.Errorf("%s/%s: %v", r.ID, it.Name, err)
				continue
			}
			rc.Close()
		}
	}
}

// Where no backup goes any more, copies still leave when they are due, and
// the newest stay. A paused backup's location is left alone.
func TestUnusedLocationIsPruned(t *testing.T) {
	for how, want := range map[string]int{"paused": 6, "own places, policy removed": 3, "own places, service deleted": 3, "usual places, policy removed": 3} {
		t.Run(how, func(t *testing.T) {
			w := twoTargets(t, true)
			ctx := context.Background()
			p := Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}}
			cloud := []Target{{Storage: w.cloudID, KeepDays: 7}}
			usual := []Target{{Storage: w.nasID, KeepDays: 7}}
			if strings.HasPrefix(how, "usual") {
				usual = cloud
				if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.db}); err != nil {
					t.Fatal(err)
				}
			} else {
				p.Targets = cloud
			}
			if _, err := w.m.SetAppDestination(ctx, Destination{Local: true, KeepLocal: 2, Targets: usual}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.m.SetPolicy(ctx, p); err != nil {
				t.Fatal(err)
			}
			r, _ := w.m.RunNow(ctx, Apps, "test", []string{w.app})
			it := r.Items[0]
			for d := 60; d < 65; d++ {
				at := time.Now().UTC().AddDate(0, 0, -d)
				id := at.Format(runIDFormat)
				w.cloud.files["apps/"+id+"/"+it.Name] = w.cloud.files["apps/"+r.ID+"/"+it.Name]
				w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{it}})
			}
			nas := len(w.nas.names())
			var err error
			switch {
			case how == "paused":
				p.Enabled = false
				_, err = w.m.SetPolicy(ctx, p)
			case strings.HasSuffix(how, "deleted"):
				err = w.st.DeleteService(ctx, w.app)
			default:
				_, err = w.m.SetPolicy(ctx, Policy{ServiceID: w.app})
			}
			if err != nil {
				t.Fatal(err)
			}
			w.m.pruneUnused(ctx)
			if n := w.cloud.names(); len(n) != want || !slices.Contains(n, "apps/"+r.ID+"/"+it.Name) {
				t.Errorf("%d copies are left, want %d: %v", len(n), want, n)
			}
			if n := len(w.nas.names()); n != nas {
				t.Errorf("another location: %d copies, %d before", n, nas)
			}
		})
	}
}
