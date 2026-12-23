package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"passify/internal/proxy"
	"passify/internal/spec"
)

// The restore-drill end-to-end test is the release gate: the release
// workflow runs it (PASSIFY_E2E_DOCKER=1) before anything is published, so
// no version ships whose backups don't come back. It dumps real databases
// with each engine's own tools, then drills the dumps exactly as a server
// does.

func dockerEngine(t *testing.T) *Engine {
	t.Helper()
	if os.Getenv("PASSIFY_E2E_DOCKER") == "" {
		t.Skip("set PASSIFY_E2E_DOCKER=1 to run against Docker")
	}
	e, st := testEngine(t, Config{})
	real, err := New(Config{}, st, proxy.New(proxy.Config{}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	e.docker = real.docker
	return e
}

// image makes sure ref is present, falling back to Google's Docker Hub
// mirror where Docker Hub rate-limits (CI, cloud sandboxes).
func image(t *testing.T, ref string) {
	t.Helper()
	if os.Getenv("PASSIFY_E2E_DOCKER") == "" {
		t.Skip("set PASSIFY_E2E_DOCKER=1 to run against Docker")
	}
	if exec.Command("docker", "image", "inspect", ref).Run() == nil {
		return
	}
	if exec.Command("docker", "pull", "-q", ref).Run() == nil {
		return
	}
	mirror := "mirror.gcr.io/library/" + ref
	if out, err := exec.Command("docker", "pull", "-q", mirror).CombinedOutput(); err != nil {
		t.Fatalf("pull %s: %v %s", ref, err, out)
	}
	if out, err := exec.Command("docker", "tag", mirror, ref).CombinedOutput(); err != nil {
		t.Fatalf("tag %s: %v %s", ref, err, out)
	}
}

// seed runs a database of d, fills it with script (fed to client on
// stdin), and returns a dump made with dump.
func seed(t *testing.T, d *spec.DB, ready, client, script, dump string) []byte {
	t.Helper()
	image(t, d.Image())
	name := "passify-drill-seed-" + suffix()
	args := []string{"run", "-d", "--name", name, "--network", "none"}
	env := map[string]string{}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		env["MYSQL_ROOT_PASSWORD"], env["MYSQL_DATABASE"] = d.Password, d.Database
	case spec.EngineMongo:
		env["MONGO_INITDB_ROOT_USERNAME"], env["MONGO_INITDB_ROOT_PASSWORD"] = d.User, d.Password
	default:
		env["POSTGRES_PASSWORD"], env["POSTGRES_DB"] = d.Password, d.Database
	}
	for k, v := range env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, d.Image())
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("run seed: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	for {
		if exec.CommandContext(ctx, "docker", "exec", name, "sh", "-c", ready).Run() == nil {
			break
		}
		if ctx.Err() != nil {
			out, _ := exec.Command("docker", "logs", "--tail", "30", name).CombinedOutput()
			t.Fatalf("seed database never got ready:\n%s", out)
		}
		time.Sleep(time.Second)
	}
	var out bytes.Buffer
	if err := dockerExec(ctx, name, env, strings.NewReader(script), &out, client); err != nil {
		t.Fatalf("seed: %v", err)
	}
	out.Reset()
	if err := dockerExec(ctx, name, env, nil, &out, dump); err != nil {
		t.Fatalf("dump: %v", err)
	}
	return out.Bytes()
}

func drill(t *testing.T, e *Engine, d *spec.DB, dump []byte) DrillResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	drillCtrs := func() map[string]bool {
		out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+LabelDrill+"=true").Output()
		m := map[string]bool{}
		for _, id := range strings.Fields(string(out)) {
			m[id] = true
		}
		return m
	}
	// A run that was cancelled (CI) can leave one behind: only this
	// drill's count.
	before := drillCtrs()
	var log bytes.Buffer
	res, err := e.DrillDatabase(ctx, d, bytes.NewReader(dump), &log)
	if err != nil {
		t.Fatalf("drill: %v\n%s", err, log.String())
	}
	// Nothing is left behind.
	for id := range drillCtrs() {
		if !before[id] {
			t.Fatalf("drill container left: %s", id)
		}
	}
	return res
}

func TestDrillPostgres(t *testing.T) {
	e := dockerEngine(t)
	d := &spec.DB{Engine: spec.EnginePostgres, Version: "17-alpine", Database: "app", User: "postgres", Password: "pw"}
	// Owned by a role the drill server doesn't have: --no-owner copes.
	dump := seed(t, d, `pg_isready -h 127.0.0.1 -U postgres -d app`, `exec psql -v ON_ERROR_STOP=1 -U postgres -d app`, `
CREATE ROLE appuser;
CREATE TABLE users (id serial PRIMARY KEY, name text);
CREATE TABLE posts (id serial PRIMARY KEY, user_id int REFERENCES users(id), body text);
ALTER TABLE users OWNER TO appuser;
INSERT INTO users(name) SELECT 'u' || g FROM generate_series(1, 250) g;
INSERT INTO posts(user_id, body) SELECT (g % 250) + 1, 'p' FROM generate_series(1, 500) g;
`, `exec pg_dump -U postgres -d app --format=custom`)
	res := drill(t, e, d, dump)
	if res.Tables != 2 || res.Rows != 750 {
		t.Fatalf("restored %+v, want 2 tables and 750 rows", res)
	}
	// A cut-short dump fails.
	if _, err := e.DrillDatabase(context.Background(), d, bytes.NewReader(dump[:len(dump)/2]), io.Discard); err == nil {
		t.Fatal("a truncated dump passed the drill")
	}
}

// A database on a drop-in image restores on that image: a TimescaleDB dump
// needs the extension, which postgres:<version> doesn't have.
func TestDrillTimescale(t *testing.T) {
	e := dockerEngine(t)
	d := &spec.DB{Engine: spec.EnginePostgres, Version: "latest-pg17", CustomImage: "timescale/timescaledb:latest-pg17",
		Database: "app", User: "postgres", Password: "pw"}
	// A job (a continuous aggregate's refresh) keeps its owner as data:
	// the drill server needs that role, though it never logs in.
	dump := seed(t, d, `pg_isready -h 127.0.0.1 -U postgres -d app`, `exec psql -v ON_ERROR_STOP=1 -U postgres -d app`, `
CREATE EXTENSION IF NOT EXISTS timescaledb;
CREATE TABLE metrics (at timestamptz NOT NULL, value double precision);
SELECT create_hypertable('metrics', 'at');
INSERT INTO metrics SELECT now() - g * interval '1 hour', g FROM generate_series(1, 300) g;
CREATE ROLE owner LOGIN;
ALTER TABLE metrics OWNER TO owner;
SET ROLE owner;
SELECT add_retention_policy('metrics', interval '90 days');
RESET ROLE;
`, `exec pg_dump -U postgres -d app --format=custom`)
	d.Databases = []spec.Database{{Name: "app", User: "owner"}}
	res := drill(t, e, d, dump)
	if res.Tables < 1 || res.Rows < 300 {
		t.Fatalf("restored %+v, want the metrics table and its 300 rows", res)
	}
}

func TestDrillMariaDB(t *testing.T) {
	e := dockerEngine(t)
	d := &spec.DB{Engine: spec.EngineMariaDB, Version: "11", Database: "app", User: "root", Password: "pw"}
	dump := seed(t, d, `MYSQL_PWD=pw mariadb-admin ping -h 127.0.0.1 -uroot --silent`, `MYSQL_PWD=pw exec mariadb -uroot -h 127.0.0.1 app`, `
CREATE TABLE users (id INT AUTO_INCREMENT PRIMARY KEY, name TEXT) ENGINE=InnoDB;
INSERT INTO users(name) VALUES ('a'),('b'),('c');
CREATE TABLE tags (id INT PRIMARY KEY) ENGINE=InnoDB;
`, `MYSQL_PWD=pw exec mariadb-dump -uroot -h 127.0.0.1 --single-transaction app`)
	res := drill(t, e, d, dump)
	if res.Tables != 2 {
		t.Fatalf("restored %+v, want 2 tables", res)
	}
}

func TestDrillMongo(t *testing.T) {
	e := dockerEngine(t)
	d := &spec.DB{Engine: spec.EngineMongo, Version: "7", Database: "app", User: "admin", Password: "-pw"}
	// The options Passify uses itself, with a password that looks like one.
	auth := strings.NewReplacer(`"$PFY_U"`, "admin", `"$PFY_P"`, "-pw").Replace(mongoAuth)
	// The image's entrypoint first runs a temporary mongod to create the
	// root user, then stops it and starts the real one: a ping that
	// lands on the temporary server (it already knows the user) let the
	// seed run into that restart now and then. Wait for the real one,
	// as the server's own health check does.
	dump := seed(t, d, `[ ! -e /tmp/docker-entrypoint-temp-mongod.pid ] && mongosh --quiet `+auth+` --eval 'db.runCommand({ping:1}).ok' | grep -q 1`, `exec mongosh --quiet `+auth+` app`, `
db.users.insertMany([{n:1},{n:2},{n:3},{n:4}]);
db.posts.insertOne({t:"x"});
`, `exec mongodump --quiet `+auth+` --db app --archive --gzip`)
	res := drill(t, e, d, dump)
	if res.Tables != 2 || res.Rows != 5 {
		t.Fatalf("restored %+v, want 2 collections and 5 documents", res)
	}
}

func TestDrillVolume(t *testing.T) {
	e := dockerEngine(t)
	image(t, volumeHelperImage)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, n := range []string{"./a.txt", "./dir/b.txt", "./dir/c.bin"} {
		body := bytes.Repeat([]byte("x"), 5000)
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(body))})
		tw.Write(body)
	}
	tw.Close()
	gz.Close()
	res, err := e.DrillVolume(context.Background(), bytes.NewReader(buf.Bytes()))
	if err != nil || res.Files != 3 || res.Bytes < 15000 {
		t.Fatalf("volume drill %+v %v", res, err)
	}
	if _, err := e.DrillVolume(context.Background(), bytes.NewReader(buf.Bytes()[:buf.Len()/2])); err == nil {
		t.Fatal("a truncated archive passed")
	}
}
