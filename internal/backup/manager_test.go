package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"passify/internal/sqlitefile"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/s3"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// fakeEngine stands in for the engine: dumps are fixed bytes per database,
// volumes a small tar.gz.
type fakeEngine struct {
	mu        sync.Mutex
	restored  map[string][]byte
	fail      string // database whose dump fails
	badBucket bool   // dumps of buckets are cut short
}

func (f *fakeEngine) DumpDatabase(_ context.Context, _ string, d *spec.DB, db string, w io.Writer) error {
	admin := d.User
	if db == f.fail {
		return errors.New("pg_dump: connection refused")
	}
	_, err := io.WriteString(w, "PGDMP "+admin+"/"+db+strings.Repeat(".", 3<<20))
	return err
}

func (f *fakeEngine) VerifyDatabaseDump(_ context.Context, _ string, _ *spec.DB, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(b, []byte("PGDMP ")) {
		return errors.New("not a dump")
	}
	return nil
}

func (f *fakeEngine) keep(name string, r io.Reader) error {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restored == nil {
		f.restored = map[string][]byte{}
	}
	f.restored[name] = b
	return err
}

func (f *fakeEngine) RestoreDatabase(_ context.Context, _ string, _ *spec.DB, db string, _ bool, r io.Reader, _ io.Writer) error {
	return f.keep(db, r)
}

func (f *fakeEngine) ServiceVolumes(_ context.Context, s store.Service) (map[string]string, error) {
	out := map[string]string{}
	if s.Spec == nil || s.Spec.Kind == spec.KindDatabase {
		return out, nil
	}
	for _, v := range s.Spec.Volumes {
		if v.Name != "" {
			out[v.Name] = "pfy_" + s.ID + "_" + v.Name
		}
	}
	return out, nil
}

func (f *fakeEngine) ComposeDatabases(context.Context, store.Service) ([]engine.ComposeDB, error) {
	return nil, nil
}

func (f *fakeEngine) ComposeDatabase(context.Context, store.Service, string) (string, *spec.DB, error) {
	return "", nil, errors.New("no compose databases here")
}

func (f *fakeEngine) DumpVolume(_ context.Context, _, name string, w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	body := []byte("file in " + name)
	tw.WriteHeader(&tar.Header{Name: "./hello.txt", Mode: 0o644, Size: int64(len(body))})
	tw.Write(body)
	tw.Close()
	return gz.Close()
}

func (f *fakeEngine) DumpBucket(ctx context.Context, id string, _ *spec.Bucket, w io.Writer) error {
	if f.badBucket {
		_, _ = io.WriteString(w, "half")
		return nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "" {
			_, _ = io.WriteString(w, "hello")
			return
		}
		_, _ = io.WriteString(w, "<R><Contents><Key>a.txt</Key></Contents></R>")
	}))
	defer srv.Close()
	return s3.Dump(ctx, &s3.Client{Endpoint: srv.URL, Bucket: "b", HTTP: srv.Client()}, w)
}

func (f *fakeEngine) DumpSQLite(_ context.Context, _, vol, file string, w io.Writer) error {
	if file == "missing.db" {
		return errors.New("no such file")
	}
	dir, err := os.MkdirTemp("", "sqlite-test-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	db, err := sql.Open("sqlite", filepath.Join(dir, "a.db"))
	if err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE t (x); INSERT INTO t VALUES (1), (2)`); err != nil {
		return err
	}
	db.Close()
	return sqlitefile.Dump(context.Background(), filepath.Join(dir, "a.db"), w)
}

func (f *fakeEngine) RestoreVolume(_ context.Context, _, name string, r io.Reader) error {
	return f.keep("vol:"+name, r)
}

type env struct {
	dir string
	st  *store.Store
	box *secret.Box
	m   *Manager
	eng *fakeEngine
	db  string // the Postgres service
	app string // an app with a named volume
}

func setup(t *testing.T) env {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	os.WriteFile(filepath.Join(dir, "api-token"), []byte("pfy_tok\n"), 0o600)
	os.MkdirAll(filepath.Join(dir, "files", "svc_1", "r1"), 0o755)
	os.WriteFile(filepath.Join(dir, "files", "svc_1", "r1", "00-app.conf"), []byte("conf"), 0o444)
	os.MkdirAll(filepath.Join(dir, "src", "svc_1", "op_1"), 0o755)
	os.WriteFile(filepath.Join(dir, "src", "svc_1", "op_1", "big"), []byte("checkout"), 0o644)

	ctx := context.Background()
	p, err := st.CreateProject(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	sp := &spec.Service{Kind: spec.KindPostgres, Postgres: &spec.DB{Version: "17", Password: "pw",
		Databases: []spec.Database{{Name: "extra", Password: "x"}}}}
	sp.Normalize("db")
	svc, err := st.CreateService(ctx, envs[0].ID, "db", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDeployed(ctx, svc.ID, 1, "postgres:17"); err != nil {
		t.Fatal(err)
	}
	asp := &spec.Service{Kind: spec.KindApp, Image: "nginx", Volumes: []spec.Volume{{Name: "uploads", Target: "/srv"}, {Source: "/etc/x", Target: "/x"}}}
	asp.Normalize("web")
	app, err := st.CreateService(ctx, envs[0].ID, "web", "test", asp)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDeployed(ctx, app.ID, 1, "nginx"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "secret-thing", []byte("sealed value")); err != nil {
		t.Fatal(err)
	}
	eng := &fakeEngine{}
	m, err := New(st, eng, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return env{dir: dir, st: st, box: box, m: m, eng: eng, db: svc.ID, app: app.ID}
}

// reopen is what a restart of Passify does.
func (e *env) reopen(t *testing.T) {
	t.Helper()
	m, err := New(e.st, e.eng, e.dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	m.OnTarget, m.pause = e.m.OnTarget, time.Millisecond
	e.m = m
}

var testS3 = func(url string) *S3Config {
	return &S3Config{Endpoint: url, Bucket: "b", Prefix: "passify", AccessKeyID: "key", SecretAccessKey: "s"}
}

// testStorage saves a storage location for the fake S3 and returns its id.
func testStorage(t *testing.T, m *Manager, url string) string {
	t.Helper()
	l, err := m.SaveLocation(context.Background(), Location{Name: "fake", S3Config: *testS3(url)})
	if err != nil {
		t.Fatal(err)
	}
	return l.ID
}

// The whole path for Passify itself: back up, lose the server, restore the
// data directory from the off-server copy with nothing but the backup key,
// and read the sealed secrets again. No app data is in it.
func TestSystemBackupAndRestore(t *testing.T) {
	e := setup(t)
	f, srv := newFakeS3(t)
	ctx := context.Background()
	cfg := DefaultSystemConfig()
	cfg.Storage = testStorage(t, e.m, srv.URL)
	if _, err := e.m.SetSystemConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, System, "test", nil)
	if err != nil {
		t.Fatalf("run: %v %+v", err, run)
	}
	if len(run.Items) != 1 || !run.Items[0].Verified || !run.Items[0].Uploaded || run.Items[0].Error != "" {
		t.Fatalf("items %+v", run.Items)
	}
	if keys := f.keys(); strings.Join(keys, ",") != "passify/system/"+run.ID+"/data.tar.gz.pfyb" {
		t.Fatalf("uploaded %v", keys)
	}
	if bytes.Contains(f.objects[f.keys()[0]], []byte("pfy_tok")) {
		t.Fatal("not encrypted")
	}
	if len(e.eng.restored) != 0 {
		t.Fatal("touched app data")
	}

	// The server is gone: only the bucket and the backup key are left.
	os.RemoveAll(e.m.runDir(System, run.ID))
	key, err := LoadKey(filepath.Join(e.dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	c := *testS3(srv.URL)
	c.Prefix = "passify/"
	rc, err := newS3(c).Open(ctx, "system/"+run.ID+"/data.tar.gz.pfyb")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Decrypt(rc, key)
	if err != nil {
		t.Fatal(err)
	}
	newDir := filepath.Join(t.TempDir(), "data")
	if err := RestoreDataArchive(plain, newDir, false, func(p string) error { return store.CheckFile(ctx, p) }); err != nil {
		t.Fatal(err)
	}
	rc.Close()
	for _, p := range []string{"api-token", "master.key", "files/svc_1/r1/00-app.conf"} {
		if _, err := os.Stat(filepath.Join(newDir, p)); err != nil {
			t.Errorf("%s not restored", p)
		}
	}
	for _, p := range []string{"src", KeyFile, "backups"} {
		if _, err := os.Stat(filepath.Join(newDir, p)); err == nil {
			t.Errorf("%s should not be in the backup", p)
		}
	}
	box, err := secret.Open(filepath.Join(newDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(filepath.Join(newDir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if v, err := st2.Setting(ctx, "secret-thing"); err != nil || string(v) != "sealed value" {
		t.Fatalf("sealed setting after restore: %q %v", v, err)
	}
	if ps, _ := st2.Projects(ctx); len(ps) != 1 || ps[0].Name != "acme" {
		t.Fatalf("projects after restore: %+v", ps)
	}
	// The run is still readable through Open, from S3.
	rc2, err := e.m.Open(ctx, System, run.ID, "data.tar.gz.pfyb")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, rc2)
	rc2.Close()

	// Restoring over a live data directory needs -force.
	if err := RestoreDataArchive(strings.NewReader(""), e.dir, false, nil); err == nil {
		t.Fatal("restored over a non-empty data dir")
	}
}

// App backups do nothing until a policy names what to keep, then save
// exactly that, in their own namespace.
func TestAppBackupsAreOptIn(t *testing.T) {
	e := setup(t)
	f, srv := newFakeS3(t)
	ctx := context.Background()
	if _, err := e.m.RunNow(ctx, Apps, "test", nil); err == nil || !strings.Contains(err.Error(), "nothing to back up") {
		t.Fatalf("ran with no policies: %v", err)
	}
	if _, err := e.m.SetAppDestination(ctx, Destination{Local: false}); err == nil {
		t.Fatal("accepted a destination that keeps nothing")
	}
	if _, err := e.m.SetAppDestination(ctx, Destination{Local: false, Storage: testStorage(t, e.m, srv.URL)}); err != nil {
		t.Fatal(err)
	}
	// Only what the service has can be chosen; Postgres' raw volume can't.
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"nope"}}); err == nil {
		t.Fatal("accepted an unknown database")
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Volumes: []string{"data"}}); err == nil {
		t.Fatal("accepted Postgres' data volume")
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Hour: 2, Databases: []string{"extra"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, Hour: 4, Volumes: []string{"uploads"}}); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil {
		t.Fatalf("run: %v %+v", err, run)
	}
	var names []string
	for _, it := range run.Items {
		if !it.Verified || !it.Uploaded {
			t.Fatalf("item %+v", it)
		}
		names = append(names, it.Name)
	}
	want := "pg-acme.production.db-extra.dump.pfyb,vol-acme.production.web-uploads.tar.gz.pfyb"
	if strings.Join(names, ",") != want {
		t.Fatalf("items %v", names)
	}
	if keys := f.keys(); len(keys) != 2 || !strings.HasPrefix(keys[0], "passify/apps/"+run.ID+"/") {
		t.Fatalf("uploaded %v", keys)
	}
	if run.Local {
		t.Fatal("kept a local copy with local off")
	}
	if _, err := os.Stat(e.m.runDir(Apps, run.ID)); err == nil {
		t.Fatal("staging left on the server")
	}
	// Both come back through Open (from S3).
	for _, n := range names {
		rc, err := e.m.Open(ctx, Apps, run.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(n, "pg-") {
			err = e.eng.RestoreDatabase(ctx, "", &spec.DB{User: "postgres"}, "extra", false, rc, io.Discard)
		} else {
			err = e.eng.RestoreVolume(ctx, "", "uploads", rc)
		}
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.HasPrefix(e.eng.restored["extra"], []byte("PGDMP postgres/extra")) {
		t.Fatal("dump did not round-trip")
	}
	if verifyTarGz(bytes.NewReader(e.eng.restored["vol:uploads"])) != nil {
		t.Fatal("volume did not round-trip")
	}
	// Passify's own system never saw them.
	if runs, _ := e.m.Runs(ctx, System); len(runs) != 0 {
		t.Fatalf("system history %+v", runs)
	}
	// Only one service, by request.
	run, err = e.m.RunNow(ctx, Apps, "test", []string{e.app})
	if err != nil || len(run.Items) != 1 || run.Items[0].Volume != "uploads" {
		t.Fatalf("only: %v %+v", err, run.Items)
	}
	// Naming nothing removes the policy.
	cfg, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app})
	if err != nil || len(cfg.Policies) != 1 {
		t.Fatalf("remove policy: %v %+v", err, cfg.Policies)
	}
}

func TestFailedDumpFailsRunButKeepsTheRest(t *testing.T) {
	e := setup(t)
	e.eng.fail = "extra"
	ctx := context.Background()
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Databases: []string{"db", "extra"}}); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err == nil || run.State != "failed" || !strings.Contains(run.Error, "connection refused") {
		t.Fatalf("run %+v err %v", run, err)
	}
	ok := 0
	for _, it := range run.Items {
		if it.Verified {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("want one dump kept, got %+v", run.Items)
	}
	if _, err := os.Stat(filepath.Join(e.m.runDir(Apps, run.ID), "pg-acme.production.db-extra.dump.pfyb")); err == nil {
		t.Fatal("half-written dump left behind")
	}
	runs, _ := e.m.Runs(ctx, Apps)
	if len(runs) != 1 || runs[0].State != "failed" || !runs[0].Local {
		t.Fatalf("history %+v", runs)
	}
}

func TestLocalRetentionAndOpenGuards(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	put := func(k Kind, id, name string) {
		t.Helper()
		os.MkdirAll(e.m.runDir(k, id), 0o700)
		if err := os.WriteFile(filepath.Join(e.m.runDir(k, id), name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"20261201-030000", "20261202-030000", "20261203-030000", "20261204-030000"} {
		put(System, id, "a.pfyb")
	}
	put(System, "20261201-030000", "rare.pfyb") // another item, backed up once
	put(System, "20261204-030000", "b.pfyb.partial")
	put(Apps, "20261130-030000", "a.pfyb")
	e.m.pruneLocal(ctx, System, "99999999-999999", 2, now)
	for f, keep := range map[string]bool{
		"20261201-030000/a.pfyb": false, "20261202-030000": false, "20261203-030000/a.pfyb": true, "20261204-030000/a.pfyb": true,
		"20261201-030000/rare.pfyb": true, "20261204-030000/b.pfyb.partial": false,
	} {
		_, err := os.Stat(filepath.Join(e.m.Dir(System), f))
		if (err == nil) != keep {
			t.Errorf("%s kept=%v", f, err == nil)
		}
	}
	if _, err := os.Stat(e.m.runDir(Apps, "20261130-030000")); err != nil {
		t.Error("pruning Passify's backups removed an app backup")
	}
	for _, bad := range [][2]string{{"../x", "data.tar.gz.pfyb"}, {"20261203-030000", "../../master.key"}, {"20261203-030000", "master.key"}} {
		if _, err := e.m.Open(context.Background(), System, bad[0], bad[1]); err == nil {
			t.Errorf("opened %v", bad)
		}
	}
	if _, err := e.m.Open(context.Background(), Kind("../"), "20261203-030000", "x.pfyb"); err == nil {
		t.Error("opened an unknown kind")
	}
}

func TestDue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if !e.m.systemDue(ctx, day(3)) || e.m.systemDue(ctx, day(4)) {
		t.Fatal("default hour 3")
	}
	e.m.saveRun(ctx, Run{ID: "20261210-030000", Kind: System, Trigger: "schedule", StartedAt: day(3)})
	if e.m.systemDue(ctx, day(3)) {
		t.Fatal("ran twice in one night")
	}
	e.m.SetSystemConfig(ctx, SystemConfig{Enabled: false, Hour: 3})
	if e.m.systemDue(ctx, day(3).AddDate(0, 0, 1)) {
		t.Fatal("disabled backups ran")
	}

	if due := e.m.appsDue(ctx, day(2)); len(due) != 0 {
		t.Fatalf("apps due with no policies: %v", due)
	}
	e.m.SetPolicy(ctx, Policy{ServiceID: e.db, Enabled: true, Hour: 2, Databases: []string{"db"}})
	e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: false, Hour: 2, Volumes: []string{"uploads"}})
	if due := e.m.appsDue(ctx, day(2)); len(due) != 1 || due[0] != e.db {
		t.Fatalf("due %v", due)
	}
	e.m.saveRun(ctx, Run{ID: "20261210-020000", Kind: Apps, Trigger: "schedule", StartedAt: day(2),
		Items: []Item{{ServiceID: e.db}}})
	if due := e.m.appsDue(ctx, day(2)); len(due) != 0 {
		t.Fatalf("ran twice: %v", due)
	}
}

func day(h int) time.Time { return time.Date(2026, 12, 10, h, 30, 0, 0, time.Local) }

// A policy can name one SQLite file of a volume: only that is backed up,
// checked, and drilled.
func TestSQLiteFile(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for _, bad := range []string{"uploads", "uploads/", "uploads/../x.db", "uploads//x.db", "nope/x.db", "uploads/a\nb.db"} {
		if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, SQLite: []string{bad}}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, SQLite: []string{"uploads/app.db", "uploads/sub/app.db", "uploads/sub.app.db"}}); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil || len(run.Items) != 3 {
		t.Fatalf("%v %+v", err, run)
	}
	if it := run.Items[0]; it.Kind != "sqlite" || !it.Verified || it.Name != "sq-acme.production.web~uploads-app.db.gz.pfyb" || it.Database != "uploads/app.db" {
		t.Fatalf("%+v", it)
	}
	d, err := e.m.RunDrill(ctx, "test")
	if err != nil || len(d.Checks) != 3 || d.Checks[0].Result != "1 tables, 2 rows" {
		t.Fatalf("%v %+v", err, d)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, SQLite: []string{"uploads/missing.db"}}); err != nil {
		t.Fatal(err)
	}
	if run, _ := e.m.RunNow(ctx, Apps, "test", nil); run.State != "failed" {
		t.Fatalf("a missing file should fail the run: %+v", run)
	}
}

func TestBucketBackup(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	app, err := e.st.Service(ctx, e.app)
	if err != nil {
		t.Fatal(err)
	}
	sp := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{Shared: true}}
	sp.Normalize("files")
	b, err := e.st.CreateService(ctx, app.EnvID, "files", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: e.app, Enabled: true, Bucket: true}); err == nil {
		t.Error("accepted an app as a bucket")
	}
	if _, err := e.m.SetPolicy(ctx, Policy{ServiceID: b.ID, Enabled: true, Bucket: true}); err != nil {
		t.Fatal(err)
	}
	run, _ := e.m.RunNow(ctx, Apps, "test", nil)
	if len(run.Items) != 1 || !strings.HasSuffix(run.Items[0].Error, "not backed up") {
		t.Fatalf("not deployed: %+v", run.Items)
	}
	if err := e.st.MarkDeployed(ctx, b.ID, 1, "shared:storage"); err != nil {
		t.Fatal(err)
	}
	run, err = e.m.RunNow(ctx, Apps, "test", nil)
	if err != nil || len(run.Items) != 1 || !run.Items[0].Verified || run.Items[0].Name != "bk-acme.production.files.tar.gz.pfyb" {
		t.Fatalf("%v %+v", err, run.Items)
	}
	rc, err := e.m.Open(ctx, Apps, run.ID, run.Items[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if n, err := s3.Check(rc); err != nil || n.Files != 1 || n.Bytes != 5 {
		t.Errorf("%+v %v", n, err)
	}
	e.eng.badBucket = true
	if run, err = e.m.RunNow(ctx, Apps, "test", nil); err == nil || run.Items[0].Verified {
		t.Errorf("a broken archive passed: %+v", run.Items)
	}
}
