package engine

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// TestE2ESharedPostgres: two shared databases in two environments get
// their own database and login on one server, reach it by the shared host
// name with ${{db.url}}, can't reach each other's data, and come back from
// a dump; stop, start and delete act on the login only.
func TestE2ESharedPostgres(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if exec.Command("docker", "container", "inspect", SharedPGName).Run() == nil {
		t.Skip("a passify-postgres already runs on this Docker; not touching it")
	}
	image(t, sharedPGImage())
	st := e.st
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", SharedPGName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", sharedPGVolume).Run()
		nets, _ := exec.Command("docker", "network", "ls", "-q", "--filter", "name=pfy-").Output()
		for _, n := range strings.Fields(string(nets)) {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
		_ = exec.Command("docker", "network", "rm", SharedPGNetwork).Run()
	})
	p, err := st.CreateProject(ctx, "shared")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	prod := envs[0]
	staging, err := st.CreateEnvironment(ctx, p.ID, "staging")
	if err != nil {
		t.Fatal(err)
	}
	newDB := func(envID string) (store.Service, *spec.Service) {
		sp := &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true, Password: "pw-" + envID[len(envID)-4:]}}
		sp.Normalize("db")
		if err := sp.Validate(); err != nil {
			t.Fatal(err)
		}
		s, err := st.CreateService(ctx, envID, "db", "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		return s, s.Spec
	}
	a, aSpec := newDB(prod.ID)
	b, bSpec := newDB(staging.ID)
	if aSpec.Database.Database == bSpec.Database.Database || !strings.HasPrefix(aSpec.Database.Database, "db_") {
		t.Fatalf("names: %q and %q", aSpec.Database.Database, bSpec.Database.Database)
	}
	op := func(s store.Service, job ops.Job) { t.Helper(); runOp(t, runner, st, s.ID, job) }
	for _, x := range []struct {
		s  store.Service
		sp *spec.Service
	}{{a, aSpec}, {b, bSpec}} {
		op(x.s, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, x.s, x.sp, 1) })
	}

	// An app in production connects with the URL the reference gives.
	r, err := e.newResolver(ctx, prod.ID)
	if err != nil {
		t.Fatal(err)
	}
	url, err := r.lookup(ctx, e, "db.url", 0)
	if err != nil || !strings.Contains(url, "@"+spec.SharedPostgresHost+":5432/"+aSpec.Database.Database) {
		t.Fatalf("db.url = %q, %v", url, err)
	}
	psql := func(env, url, sql string) (string, error) {
		out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", envNetwork(env), sharedPGImage(),
			"psql", url, "-qAt", "-v", "ON_ERROR_STOP=1", "-c", sql).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := psql(prod.ID, url, "CREATE TABLE notes(t text); INSERT INTO notes VALUES ('hello'); SELECT t FROM notes"); err != nil || out != "hello" {
		t.Fatalf("app in production: %s %v", out, err)
	}
	// Its login reaches nothing else: not staging's database, not postgres.
	for _, other := range []string{bSpec.Database.Database, "postgres"} {
		u := strings.Replace(url, "/"+aSpec.Database.Database, "/"+other, 1)
		if out, err := psql(prod.ID, u, "SELECT 1"); err == nil {
			t.Fatalf("production's login connected to %s: %s", other, out)
		}
	}
	if out, err := psql(prod.ID, url, "CREATE DATABASE sneaky"); err == nil {
		t.Fatalf("a shared login created a database: %s", out)
	}

	// Dump, then restore over a changed table.
	var dump bytes.Buffer
	if err := e.DumpDatabase(ctx, a.ID, aSpec.Database, aSpec.Database.Database, &dump); err != nil {
		t.Fatal(err)
	}
	if err := e.VerifyDatabaseDump(ctx, a.ID, aSpec.Database, bytes.NewReader(dump.Bytes())); err != nil {
		t.Fatal(err)
	}
	if _, err := psql(prod.ID, url, "DELETE FROM notes"); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if err := e.RestoreDatabase(ctx, a.ID, aSpec.Database, aSpec.Database.Database, false, bytes.NewReader(dump.Bytes()), &log); err != nil {
		t.Fatalf("restore: %v\n%s", err, log.String())
	}
	if out, err := psql(prod.ID, url, "SELECT t FROM notes"); err != nil || out != "hello" {
		t.Fatalf("after restore: %s %v", out, err)
	}
	// Next to it, the name has to stay in its namespace.
	if err := e.RestoreDatabase(ctx, a.ID, aSpec.Database, "elsewhere", true, bytes.NewReader(dump.Bytes()), &log); err == nil {
		t.Fatal("restored into a database outside the service's names")
	}
	if err := e.RestoreDatabase(ctx, a.ID, aSpec.Database, aSpec.Database.Database+"_restored", true, bytes.NewReader(dump.Bytes()), &log); err != nil {
		t.Fatalf("restore next to it: %v\n%s", err, log.String())
	}
	// The same dump loads into staging's database too (no owners in it).
	if err := e.RestoreDatabase(ctx, b.ID, bSpec.Database, bSpec.Database.Database, false, bytes.NewReader(dump.Bytes()), &log); err != nil {
		t.Fatalf("restore into staging: %v\n%s", err, log.String())
	}

	// Stop closes the login, start opens it again; status follows.
	a, _ = st.Service(ctx, a.ID)
	op(a, func(ctx context.Context, rep *ops.Reporter) error { return e.Stop(ctx, rep, a, aSpec) })
	if _, err := psql(prod.ID, url, "SELECT 1"); err == nil {
		t.Fatal("a stopped shared database still lets its login in")
	}
	sts, _ := e.Statuses(ctx)
	if sts[a.ID].State != "stopped" || sts[b.ID].State != "running" {
		t.Fatalf("statuses: %+v %+v", sts[a.ID], sts[b.ID])
	}
	op(a, func(ctx context.Context, rep *ops.Reporter) error { return e.Start(ctx, rep, a, aSpec) })
	if out, err := psql(prod.ID, url, "SELECT count(*) FROM notes"); err != nil || out != "1" {
		t.Fatalf("after start: %s %v", out, err)
	}

	// Delete with purge drops the database and the login.
	op(b, func(ctx context.Context, rep *ops.Reporter) error { return e.Remove(ctx, rep, b, bSpec, true, false) })
	out, err := e.sharedSQL(ctx, `SELECT count(*) FROM pg_database WHERE datname = :'d';`, map[string]string{"d": bSpec.Database.Database})
	if err != nil || strings.TrimSpace(lastLine(out)) != "0" {
		t.Fatalf("staging's database after delete: %q %v", out, err)
	}
	e.RemoveEnvNetwork(ctx, staging.ID)
	if exec.Command("docker", "network", "inspect", envNetwork(staging.ID)).Run() == nil {
		t.Fatal("the shared server kept staging's network alive")
	}
	if got := e.SharedPostgres(ctx); !got.Running || got.Databases != 2 {
		t.Fatalf("shared status %+v", got)
	}
}
