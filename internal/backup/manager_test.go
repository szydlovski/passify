package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// fakePG stands in for the engine: dumps are fixed bytes per database.
type fakePG struct {
	mu       sync.Mutex
	restored map[string][]byte
	fail     string // database whose dump fails
}

func (f *fakePG) DumpPostgres(_ context.Context, _, admin, db string, w io.Writer) error {
	if db == f.fail {
		return errors.New("pg_dump: connection refused")
	}
	_, err := io.WriteString(w, "PGDMP "+admin+"/"+db+strings.Repeat(".", 3<<20))
	return err
}

func (f *fakePG) VerifyDump(_ context.Context, _ string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(b, []byte("PGDMP ")) {
		return errors.New("not a dump")
	}
	return nil
}

func (f *fakePG) RestorePostgres(_ context.Context, _, _, db string, _ bool, r io.Reader, _ io.Writer) error {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restored == nil {
		f.restored = map[string][]byte{}
	}
	f.restored[db] = b
	return err
}

type env struct {
	dir string
	st  *store.Store
	box *secret.Box
	m   *Manager
	pg  *fakePG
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
	sp := &spec.Service{Kind: spec.KindPostgres, Postgres: &spec.Postgres{Version: "17", Password: "pw",
		Databases: []spec.Database{{Name: "extra", Password: "x"}}}}
	sp.Normalize("db")
	svc, err := st.CreateService(ctx, envs[0].ID, "db", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDeployed(ctx, svc.ID, 1, "postgres:17"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "secret-thing", []byte("sealed value")); err != nil {
		t.Fatal(err)
	}
	pg := &fakePG{}
	m, err := New(st, pg, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return env{dir: dir, st: st, box: box, m: m, pg: pg}
}

// The whole path: back up, lose the server, restore the data directory
// from the off-server copy with nothing but the backup key, and read the
// sealed secrets again; restore a database dump.
func TestBackupAndRestore(t *testing.T) {
	e := setup(t)
	f, srv := newFakeS3(t)
	ctx := context.Background()
	if _, err := e.m.SetConfig(ctx, Config{Enabled: true, Hour: 3, KeepLocal: 2, KeepDays: 14,
		S3: &S3Config{Endpoint: srv.URL, Bucket: "b", Prefix: "passify", AccessKeyID: "key", SecretAccessKey: "s"}}); err != nil {
		t.Fatal(err)
	}
	run, err := e.m.RunNow(ctx, "test")
	if err != nil {
		t.Fatalf("run: %v %+v", err, run)
	}
	if len(run.Items) != 3 {
		t.Fatalf("items %+v", run.Items)
	}
	for _, it := range run.Items {
		if !it.Verified || !it.Uploaded || it.Error != "" {
			t.Fatalf("item %+v", it)
		}
	}
	keys := f.keys()
	want := []string{
		"passify/" + run.ID + "/data.tar.gz.pfyb",
		"passify/" + run.ID + "/pg-acme.production.db-db.dump.pfyb",
		"passify/" + run.ID + "/pg-acme.production.db-extra.dump.pfyb",
	}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("uploaded %v", keys)
	}
	// Nothing readable leaks into the bucket.
	for _, k := range keys {
		if bytes.Contains(f.objects[k], []byte("PGDMP")) || bytes.Contains(f.objects[k], []byte("pfy_tok")) {
			t.Fatalf("%s is not encrypted", k)
		}
	}

	// The server is gone: only the bucket and the backup key are left.
	os.RemoveAll(e.m.runDir(run.ID))
	key, err := LoadKey(filepath.Join(e.dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := newS3(S3Config{Endpoint: srv.URL, Bucket: "b", Prefix: "passify/", AccessKeyID: "key", SecretAccessKey: "s"}).
		Get(ctx, run.ID+"/data.tar.gz.pfyb")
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

	// A database dump comes back from S3 through Open.
	rc2, err := e.m.Open(ctx, run.ID, "pg-acme.production.db-extra.dump.pfyb")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.pg.RestorePostgres(ctx, "", "postgres", "extra", false, rc2, io.Discard); err != nil {
		t.Fatal(err)
	}
	rc2.Close()
	if !bytes.HasPrefix(e.pg.restored["extra"], []byte("PGDMP postgres/extra")) {
		t.Fatal("dump did not round-trip")
	}

	// Restoring over a live data directory needs -force.
	if err := RestoreDataArchive(strings.NewReader(""), e.dir, false, nil); err == nil {
		t.Fatal("restored over a non-empty data dir")
	}
}

func TestFailedDumpFailsRunButKeepsTheRest(t *testing.T) {
	e := setup(t)
	e.pg.fail = "extra"
	run, err := e.m.RunNow(context.Background(), "test")
	if err == nil || run.State != "failed" || !strings.Contains(run.Error, "connection refused") {
		t.Fatalf("run %+v err %v", run, err)
	}
	ok := 0
	for _, it := range run.Items {
		if it.Verified {
			ok++
		}
	}
	if ok != 2 {
		t.Fatalf("want data + one dump kept, got %+v", run.Items)
	}
	if _, err := os.Stat(filepath.Join(e.m.runDir(run.ID), "pg-acme.production.db-extra.dump.pfyb")); err == nil {
		t.Fatal("half-written dump left behind")
	}
	runs, _ := e.m.Runs(context.Background())
	if len(runs) != 1 || runs[0].State != "failed" || !runs[0].Local {
		t.Fatalf("history %+v", runs)
	}
}

func TestLocalRetentionAndOpenGuards(t *testing.T) {
	e := setup(t)
	for _, id := range []string{"20261201-030000", "20261202-030000", "20261203-030000", "20261204-030000"} {
		os.MkdirAll(e.m.runDir(id), 0o700)
	}
	e.m.pruneLocal(2, "20261201-030000")
	for id, keep := range map[string]bool{"20261201-030000": true, "20261202-030000": false, "20261203-030000": true, "20261204-030000": true} {
		_, err := os.Stat(e.m.runDir(id))
		if (err == nil) != keep {
			t.Errorf("%s kept=%v", id, err == nil)
		}
	}
	for _, bad := range [][2]string{{"../x", "data.tar.gz.pfyb"}, {"20261203-030000", "../../master.key"}, {"20261203-030000", "master.key"}} {
		if _, err := e.m.Open(context.Background(), bad[0], bad[1]); err == nil {
			t.Errorf("opened %v", bad)
		}
	}
}

func TestDue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	at := func(h int) (tm timeT) { return day(h) }
	if !e.m.due(ctx, at(3)) || e.m.due(ctx, at(4)) {
		t.Fatal("default hour 3")
	}
	e.m.saveRun(ctx, Run{ID: "20261210-030000", Trigger: "schedule", StartedAt: at(3)})
	if e.m.due(ctx, at(3)) {
		t.Fatal("ran twice in one night")
	}
	e.m.SetConfig(ctx, Config{Enabled: false, Hour: 3})
	if e.m.due(ctx, day(3).AddDate(0, 0, 1)) {
		t.Fatal("disabled backups ran")
	}
}

type timeT = time.Time

func day(h int) time.Time { return time.Date(2026, 12, 10, h, 30, 0, 0, time.Local) }
