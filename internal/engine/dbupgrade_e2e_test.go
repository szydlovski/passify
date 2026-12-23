package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// upgradeBench is a Passify with databases to upgrade, on a real Docker.
type upgradeBench struct {
	*testing.T
	e      *Engine
	runner *ops.Runner
	env    store.Environment
	dir    string
}

func openBench(t *testing.T, dir, project string) *upgradeBench {
	t.Helper()
	if os.Getenv("PASSIFY_E2E_DOCKER") == "" {
		t.Skip("set PASSIFY_E2E_DOCKER=1 to run against Docker")
	}
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e, err := New(Config{DataDir: dir}, st, proxy.New(proxy.Config{}), log)
	if err != nil {
		t.Fatal(err)
	}
	b := &upgradeBench{T: t, e: e, runner: ops.NewRunner(st, ops.NewHub(), log), dir: dir}
	ctx := context.Background()
	p, err := st.Project(ctx, project)
	if err != nil {
		if p, err = st.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, filter := range []string{LabelProject + "=" + project, LabelUpgrade} {
				ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+filter, "--filter", "name="+project+"-").Output()
				for _, id := range strings.Fields(string(ids)) {
					_ = exec.Command("docker", "rm", "-fv", id).Run()
				}
			}
			svcs, _ := st.Services(ctx, store.ServiceFilter{ProjectID: p.ID})
			for _, s := range svcs {
				vols, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "name="+volumeName(s.ID, "")).Output()
				for _, v := range strings.Fields(string(vols)) {
					_ = exec.Command("docker", "volume", "rm", "-f", v).Run()
				}
				_ = exec.Command("docker", "network", "rm", envNetwork(s.EnvID)).Run()
			}
		})
	}
	envs, _ := st.Environments(ctx, p.ID)
	b.env = envs[0]
	return b
}

// op runs a job to its end and returns the operation and its log.
func (b *upgradeBench) op(svc string, job ops.Job) (store.Operation, string) {
	b.Helper()
	op, err := b.runner.Start(context.Background(), ops.Request{ServiceID: svc, Kind: "test"}, job)
	if err != nil {
		b.Fatal(err)
	}
	for op.State == "running" {
		time.Sleep(100 * time.Millisecond)
		if op, err = b.e.st.Op(context.Background(), op.ID); err != nil {
			b.Fatal(err)
		}
	}
	lines, _ := b.e.st.Logs(context.Background(), op.ID, 0)
	var log []string
	for _, l := range lines {
		log = append(log, l.Line)
	}
	return op, strings.Join(log, "\n")
}

func (b *upgradeBench) must(svc string, job ops.Job) string {
	b.Helper()
	op, log := b.op(svc, job)
	if op.State != "succeeded" {
		b.Fatalf("%s: %s\n%s", op.State, op.Error, log)
	}
	return log
}

func (b *upgradeBench) deploy(name string, d *spec.DB) store.Service {
	b.Helper()
	ctx := context.Background()
	sp := &spec.Service{Kind: spec.KindDatabase, Database: d}
	sp.Normalize(name)
	if err := sp.Validate(); err != nil {
		b.Fatal(err)
	}
	s, err := b.e.st.CreateService(ctx, b.env.ID, name, "test", sp)
	if err != nil {
		b.Fatal(err)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, sp, 1) })
	return b.service(s.ID)
}

func (b *upgradeBench) service(id string) store.Service {
	b.Helper()
	s, err := b.e.st.Service(context.Background(), id)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func (b *upgradeBench) upgrade(s store.Service, version, image string) ops.Job {
	return func(ctx context.Context, rep *ops.Reporter) error {
		next, err := b.e.CheckUpgrade(ctx, s, version, image)
		if err != nil {
			return err
		}
		return b.e.UpgradeDatabase(ctx, rep, s, next, "test")
	}
}

// sql runs a statement in the service's live container.
func (b *upgradeBench) sql(s store.Service, user, password, db, q string) string {
	b.Helper()
	ctr := b.e.Live(s.ID)
	args := []string{"exec", "-e", "PGPASSWORD=" + password, "-e", "MYSQL_PWD=" + password, ctr}
	if s.Spec.Database.Engine == spec.EnginePostgres {
		args = append(args, "psql", "-h", "127.0.0.1", "-X", "-At", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", db, "-c", q)
	} else {
		args = append(args, "sh", "-c", `exec "$(command -v mariadb || command -v mysql)" -h 127.0.0.1 --default-character-set=utf8mb4 -N -B -u "$0" "$1" -e "$2"`, user, db, q)
	}
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		b.Fatalf("%s: %s", q, out)
	}
	return strings.TrimSpace(string(out))
}

func (b *upgradeBench) started(s store.Service) string {
	b.Helper()
	out, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}} {{.State.StartedAt}}", b.e.Live(s.ID)).CombinedOutput()
	if err != nil {
		b.Fatalf("%s", out)
	}
	return strings.TrimSpace(string(out))
}

// clean fails when an upgrade left something of its own behind.
func (b *upgradeBench) clean(s store.Service, volumes int) {
	b.Helper()
	out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+LabelUpgrade+"="+s.ID).Output()
	if len(strings.Fields(string(out))) != 0 {
		b.Errorf("the upgrade left containers: %s", out)
	}
	out, _ = exec.Command("docker", "volume", "ls", "-q", "--filter", "name="+volumeName(s.ID, "")).Output()
	if n := len(strings.Fields(string(out))); n != volumes {
		b.Errorf("%d volumes, want %d: %s", n, volumes, out)
	}
	if u := b.e.upgrades(context.Background()); len(u) != 0 {
		b.Errorf("unfinished upgrades: %+v", u)
	}
}

func pgService(name, version, image string) *spec.DB {
	return &spec.DB{Engine: spec.EnginePostgres, Version: version, CustomImage: image, Password: "adm!n 'pw", Database: name,
		Databases: []spec.Database{{Name: "crm", User: "crm", Password: "crm-pw"}}}
}

func (b *upgradeBench) fillPG(s store.Service, extension string) {
	b.Helper()
	d := s.Spec.Database
	b.sql(s, d.User, d.Password, d.Database, `CREATE EXTENSION `+extension)
	b.sql(s, d.User, d.Password, d.Database, `CREATE ROLE reporter LOGIN PASSWORD 'rep-pw'`)
	b.sql(s, d.User, d.Password, d.Database, `CREATE DATABASE "Old Data" OWNER reporter`)
	b.sql(s, d.User, d.Password, d.Database, `ALTER SYSTEM SET max_connections = 137`)
	b.sql(s, d.User, d.Password, d.Database, `ALTER SYSTEM SET search_path = "$user", public, crm`)
	b.sql(s, d.User, d.Password, d.Database, `
CREATE TABLE people (id serial PRIMARY KEY, name text NOT NULL);
INSERT INTO people (name) SELECT 'person ' || n || ' żółw' FROM generate_series(1, 200000) n;
CREATE TABLE "Odd ""name" (a int);
CREATE VIEW first_people AS SELECT * FROM people WHERE id < 10;
CREATE FUNCTION shout(t text) RETURNS text LANGUAGE sql AS 'SELECT upper(t)';
CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
CREATE TRIGGER touched BEFORE UPDATE ON people FOR EACH ROW EXECUTE FUNCTION touch();
ALTER TABLE people OWNER TO reporter; GRANT SELECT ON people TO crm;
CREATE MATERIALIZED VIEW stale AS SELECT id FROM people WHERE id < 100;
INSERT INTO people (id, name) VALUES (0, 'zero'); DELETE FROM people WHERE id = 1;
CREATE MATERIALIZED VIEW empty AS SELECT id FROM people WITH NO DATA;
SELECT lo_from_bytea(0, 'a large object');`)
	// An index that failed halfway: a dump leaves it out.
	_ = exec.Command("docker", "exec", b.e.Live(s.ID), "psql", "-U", d.User, "-d", d.Database, "-c",
		"CREATE UNIQUE INDEX CONCURRENTLY broken ON people ((id / 2))").Run()
	b.sql(s, "crm", "crm-pw", "crm", `CREATE TABLE deals (v numeric); INSERT INTO deals VALUES (12.5), (7)`)
}

func (b *upgradeBench) checkPG(s store.Service, series string) {
	b.Helper()
	d := s.Spec.Database
	if got := b.sql(s, d.User, d.Password, d.Database, "SHOW server_version_num"); !strings.HasPrefix(got, series) {
		b.Errorf("runs %s, want %s", got, series)
	}
	if got := b.sql(s, d.User, d.Password, d.Database, "SELECT string_agg(setting, '|' ORDER BY name) FROM pg_settings WHERE name IN ('max_connections', 'search_path')"); got != `137|"$user", public, crm` {
		b.Errorf("server settings: %s", got)
	}
	if got := b.sql(s, "reporter", "rep-pw", d.Database, "SELECT count(*), max(name) FILTER (WHERE id = 7) FROM people"); got != "200000|person 7 żółw" {
		b.Errorf("people: %s", got)
	}
	if got := b.sql(s, "crm", "crm-pw", "crm", "SELECT sum(v) FROM deals"); got != "19.5" {
		b.Errorf("deals: %s", got)
	}
	// The sequence goes on where it was.
	if got := b.sql(s, "reporter", "rep-pw", d.Database, "SELECT nextval('people_id_seq')"); got < "200001" {
		b.Errorf("next id %s", got)
	}
	if got := b.sql(s, "reporter", "rep-pw", "Old Data", "SELECT current_user = 'reporter'"); got != "t" {
		b.Errorf("the third database: %s", got)
	}
}

func TestE2EUpgradePostgres(t *testing.T) {
	image(t, "postgres:16-alpine")
	image(t, "postgres:17-alpine")
	b := openBench(t, t.TempDir(), "upg16")
	ctx := context.Background()
	s := b.deploy("db", pgService("app", "16-alpine", ""))
	b.fillPG(s, "pg_trgm")

	// A plain change of the version is refused, on every way in.
	moved := cloneSpec(s.Spec)
	moved.Database.Version = "17-alpine"
	v2, err := b.e.st.UpdateSpec(ctx, s.ID, s.Revision, "test", moved)
	if err != nil {
		t.Fatal(err)
	}
	before := b.started(s)
	if op, _ := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Deploy(ctx, rep, v2, moved, v2.Revision)
	}); op.State != "failed" || !strings.Contains(op.Error, "upgrade") {
		t.Fatalf("a plain deploy of another version: %s %s", op.State, op.Error)
	}
	if b.started(s) != before {
		t.Fatal("the refused deploy touched the database")
	}
	if _, err := b.e.st.UpdateSpec(ctx, s.ID, 0, "test", s.Spec); err != nil {
		t.Fatal(err)
	}
	if err := b.e.st.MarkDeployed(ctx, s.ID, 3, s.LiveImage); err != nil {
		t.Fatal(err)
	}
	s = b.service(s.ID)

	// Cancelled in the middle of the copy: the old version is back.
	op, err := b.runner.Start(ctx, ops.Request{ServiceID: s.ID, Kind: "test"}, b.upgrade(s, "17-alpine", ""))
	if err != nil {
		t.Fatal(err)
	}
	b.untilCopying(s)
	b.runner.Cancel(op.ID)
	b.runner.Wait()
	if op, _ = b.e.st.Op(ctx, op.ID); op.State != "failed" {
		t.Errorf("cancelled upgrade %s", op.State)
	}
	s = b.service(s.ID)
	b.checkPG(s, "16")
	b.clean(s, 1)

	// Cancelled when the new version is just starting: it may have taken
	// something in, so its data is kept and the old version is back.
	if op, err = b.runner.Start(ctx, ops.Request{ServiceID: s.ID, Kind: "test"}, b.upgrade(s, "17-alpine", "")); err != nil {
		t.Fatal(err)
	}
	b.untilSwitching(s)
	b.runner.Cancel(op.ID)
	b.runner.Wait()
	s = b.service(s.ID)
	b.checkPG(s, "16")
	b.clean(s, 2)
	if kept := b.e.KeptCopies(ctx, s.ID); len(kept) != 1 || kept[0].Label != "Postgres 17-alpine (unfinished upgrade)" {
		t.Fatalf("kept %+v", kept)
	} else if err := b.e.DropKept(ctx, s.ID, kept[0].ID); err != nil {
		t.Fatal(err)
	}

	b.must(s.ID, b.upgrade(s, "17-alpine", ""))
	s = b.service(s.ID)
	b.checkPG(s, "17")
	b.clean(s, 2)
	if s.Revision != s.DeployedRevision {
		t.Errorf("revision %d, deployed %d", s.Revision, s.DeployedRevision)
	}
	// A later deploy stays on the new data.
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
	b.checkPG(s, "17")

	// Back to the old data and forth again; then delete the copy.
	d := s.Spec.Database
	b.sql(s, d.User, d.Password, d.Database, "CREATE TABLE since (a int)")
	kept := b.e.KeptCopies(ctx, s.ID)
	if len(kept) != 1 || kept[0].Label != "Postgres 16-alpine" {
		t.Fatalf("kept %+v", kept)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.SwitchBack(ctx, rep, s, kept[0], "test")
	})
	s = b.service(s.ID)
	b.checkPG(s, "16")
	if kept = b.e.KeptCopies(ctx, s.ID); len(kept) != 1 {
		t.Fatalf("kept %+v", kept)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.SwitchBack(ctx, rep, s, kept[0], "test")
	})
	s = b.service(s.ID)
	b.sql(s, d.User, d.Password, d.Database, "SELECT * FROM since")
	b.e.ExpireKept(ctx, time.Now().Add(KeepFor-time.Hour))
	b.clean(s, 2)
	b.e.ExpireKept(ctx, time.Now().Add(KeepFor+time.Hour))
	b.clean(s, 1)
	b.checkPG(s, "17")
}

// untilSwitching waits until the new version is about to be deployed.
func (b *upgradeBench) untilSwitching(s store.Service) {
	b.Helper()
	for range 3000 {
		if b.e.upgrades(context.Background())[s.ID].NewRevision > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.Fatal("never got to the new version")
}

// untilCopying waits until the old version runs again without its network.
func (b *upgradeBench) untilCopying(s store.Service) {
	b.Helper()
	for range 600 {
		out, _ := exec.Command("docker", "ps", "-q", "--filter", "label="+LabelUpgrade+"="+s.ID, "--filter", "name=-upgrade-old-", "--filter", "health=healthy").Output()
		if len(out) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.Fatal("the upgrade never got to copying")
}

// 18 keeps its files elsewhere, and the extension comes with the image.
func TestE2EUpgradePostgresExtension(t *testing.T) {
	image(t, "postgres:18-alpine")
	for _, img := range []string{"pgvector/pgvector:pg17", "pgvector/pgvector:pg18"} {
		if exec.Command("docker", "image", "inspect", img).Run() != nil && exec.Command("docker", "pull", "-q", img).Run() != nil {
			if out, err := exec.Command("sh", "-c", "docker pull -q mirror.gcr.io/"+img+" && docker tag mirror.gcr.io/"+img+" "+img).CombinedOutput(); err != nil {
				t.Fatalf("pull %s: %s", img, out)
			}
		}
	}
	b := openBench(t, t.TempDir(), "upgvec")
	s := b.deploy("db", pgService("app", "17", "pgvector/pgvector:pg17"))
	b.fillPG(s, "vector")
	d := s.Spec.Database
	b.sql(s, d.User, d.Password, d.Database, `CREATE TABLE points (v vector(3)); INSERT INTO points VALUES ('[1,2,3]')`)

	before := b.started(s)
	op, log := b.op(s.ID, b.upgrade(s, "18-alpine", "postgres:18-alpine"))
	if op.State != "failed" || !strings.Contains(op.Error, "vector") {
		t.Fatalf("an image without the extension: %s %s\n%s", op.State, op.Error, log)
	}
	if b.started(s) != before {
		t.Error("the database stopped for an upgrade that couldn't work")
	}
	b.clean(s, 1)

	b.must(s.ID, b.upgrade(s, "18", "pgvector/pgvector:pg18"))
	s = b.service(s.ID)
	b.checkPG(s, "18")
	if got := b.sql(s, d.User, d.Password, d.Database, "SELECT v <-> '[1,2,4]' FROM points"); got != "1" {
		t.Errorf("distance %s", got)
	}
	if got := s.Spec.Volumes[0].Target; got != "/var/lib/postgresql/18/docker" {
		t.Errorf("data folder %s", got)
	}
	b.clean(s, 2)
	// Deleting everything takes the old copy along.
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Remove(ctx, rep, s, s.Spec, true, false)
	})
	b.clean(s, 0)
}

func TestE2EUpgradeMySQL(t *testing.T) {
	for _, c := range []struct{ engine, from, to, series string }{
		{spec.EngineMySQL, "8.0", "8.4", "8.4"},
		{spec.EngineMariaDB, "10.6", "11", "11."},
	} {
		t.Run(c.engine, func(t *testing.T) {
			t.Parallel()
			image(t, c.engine+":"+c.from)
			image(t, c.engine+":"+c.to)
			b := openBench(t, t.TempDir(), "upg"+c.engine)
			s := b.deploy("db", &spec.DB{Engine: c.engine, Version: c.from, Password: "root-pw", Database: "app", User: "app",
				Databases: []spec.Database{{Name: "crm", User: "crm", Password: "crm-pw"}}})
			b.sql(s, "root", "root-pw", "app", "CREATE TABLE people (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(80), raw BLOB) DEFAULT CHARSET=utf8mb4;"+
				" INSERT INTO people (name, raw) VALUES ('żółw 🐢', x'00ff27'), ('two', NULL);"+
				" INSERT INTO people (name) SELECT a.name FROM people a, people b, people c, people d, people e;"+
				" CREATE VIEW names AS SELECT name FROM people;"+
				" CREATE TRIGGER trg BEFORE INSERT ON people FOR EACH ROW SET NEW.name = CONCAT(NEW.name, '!');"+
				" CREATE PROCEDURE hello() SELECT 'hello';"+
				" CREATE USER reporter@'%' IDENTIFIED BY 'rep-pw'; GRANT SELECT ON app.* TO reporter@'%';")
			b.sql(s, "crm", "crm-pw", "crm", "CREATE TABLE deals (v INT); INSERT INTO deals VALUES (4)")
			// A view over another database, roles, a job, and what only one
			// of the two engines has.
			b.sql(s, "root", "root-pw", "app", "CREATE VIEW deals AS SELECT v FROM crm.deals;"+
				" SET GLOBAL event_scheduler = ON; CREATE EVENT job ON SCHEDULE EVERY 1 SECOND DO INSERT INTO crm.deals VALUES (0);")
			if c.engine == spec.EngineMySQL {
				b.sql(s, "root", "root-pw", "app", "CREATE ROLE readers; GRANT SELECT ON crm.* TO readers; CREATE USER lee@'%' IDENTIFIED BY 'lee-pw';"+
					" GRANT readers TO lee@'%'; SET DEFAULT ROLE readers TO lee@'%'; CREATE USER boss@'%' IDENTIFIED BY 'x'; GRANT ALL ON *.* TO boss@'%' WITH GRANT OPTION")
			} else {
				b.sql(s, "root", "root-pw", "app", "CREATE ROLE readers; GRANT SELECT ON crm.* TO readers; CREATE USER lee@'%' IDENTIFIED BY 'lee-pw';"+
					" GRANT readers TO lee@'%'; SET DEFAULT ROLE readers FOR lee@'%'; CREATE SEQUENCE numbers")
			}
			before := b.started(s)
			if c.engine == spec.EngineMySQL {
				// 8.4 no longer takes this way to log in: said before anything stops.
				b.sql(s, "root", "root-pw", "app", "CREATE USER ancient@'%' IDENTIFIED WITH mysql_native_password BY 'x'")
				if op, _ := b.op(s.ID, b.upgrade(s, c.to, "")); op.State != "failed" || !strings.Contains(op.Error, "ancient") {
					t.Fatalf("%s %s", op.State, op.Error)
				}
				if b.started(s) != before {
					t.Error("the database stopped for an upgrade that couldn't work")
				}
				b.sql(s, "root", "root-pw", "app", "DROP USER ancient@'%'; SET PERSIST max_connections = 137; SET PERSIST sql_mode = 'ANSI_QUOTES,NO_ZERO_DATE'")
			}
			b.must(s.ID, b.upgrade(s, c.to, ""))
			s = b.service(s.ID)
			if got := b.sql(s, "app", "root-pw", "app", "SELECT VERSION()"); !strings.HasPrefix(got, c.series) {
				t.Errorf("runs %s", got)
			}
			if got := b.sql(s, "reporter", "rep-pw", "app", "SELECT COUNT(*), HEX(MAX(raw)), HEX(MIN(CASE WHEN id = 1 THEN name END)) FROM people"); got != "34\t00FF27\tC5BCC3B3C5827720F09F90A2" {
				t.Errorf("people: %s", got)
			}
			if c.engine == spec.EngineMySQL {
				if got := b.sql(s, "root", "root-pw", "app", "SELECT @@global.max_connections, @@global.sql_mode"); got != "137\tANSI_QUOTES,NO_ZERO_DATE" {
					t.Errorf("server settings: %s", got)
				}
			}
			if got := b.sql(s, "crm", "crm-pw", "crm", "SELECT MAX(v) FROM deals"); got != "4" {
				t.Errorf("deals: %s", got)
			}
			if got := b.sql(s, "lee", "lee-pw", "crm", "SELECT MAX(v) FROM deals"); got != "4" {
				t.Errorf("through a role: %s", got)
			}
			if got := b.sql(s, "root", "root-pw", "app", "SELECT MAX(v) FROM deals"); got != "4" {
				t.Errorf("a view over another database: %s", got)
			}
			b.clean(s, 2)
		})
	}
}

// Passify is killed on the way: in the middle of the copy the old version
// comes back, once everything was copied the new one starts.
func TestE2EUpgradeKilled(t *testing.T) {
	image(t, "postgres:16-alpine")
	image(t, "postgres:17-alpine")
	if dir := os.Getenv("PASSIFY_UPGRADE_CHILD"); dir != "" {
		b := openBench(t, dir, "upgkill")
		if err := b.e.discoverLive(context.Background()); err != nil {
			t.Fatal(err)
		}
		svcs, _ := b.e.st.Services(context.Background(), store.ServiceFilter{})
		s := b.service(svcs[0].ID)
		if kept := b.e.KeptCopies(context.Background(), s.ID); len(kept) > 0 {
			b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
				return b.e.SwitchBack(ctx, rep, s, kept[0], "test")
			})
			return
		}
		b.must(s.ID, b.upgrade(s, "17-alpine", ""))
		return
	}
	dir := t.TempDir()
	b := openBench(t, dir, "upgkill")
	ctx := context.Background()
	s := b.deploy("db", pgService("app", "16-alpine", ""))
	b.fillPG(s, "pg_trgm")
	kill := func(when func()) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run", "^TestE2EUpgradeKilled$")
		cmd.Env = append(os.Environ(), "PASSIFY_UPGRADE_CHILD="+dir)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		when()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		time.Sleep(time.Second) // commands it had sent end
		if err := b.e.discoverLive(ctx); err != nil {
			t.Fatal(err)
		}
	}
	resume := func() string {
		t.Helper()
		if got := b.e.UnfinishedUpgrades(ctx); len(got) != 1 {
			t.Fatalf("unfinished %v", got)
		}
		// Nothing else may touch the volume meanwhile.
		s = b.service(s.ID)
		if op, _ := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Start(ctx, rep, s, s.Spec) }); op.State != "failed" {
			t.Error("started in the middle of an upgrade")
		}
		return b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.ResumeUpgrade(ctx, rep, s.ID) })
	}

	kill(func() { b.untilCopying(s) })
	resume()
	s = b.service(s.ID)
	b.checkPG(s, "16")
	b.clean(s, 1)

	kill(func() { b.untilSwitching(s) })
	log := resume()
	s = b.service(s.ID)
	if !strings.Contains(log, "everything was copied") && !strings.Contains(log, "had started already") {
		t.Errorf("log:\n%s", log)
	}
	b.checkPG(s, "17")
	b.clean(s, 2)

	// Killed on the way back to the old copy: Passify gets there.
	kill(func() { b.untilSwitching(s) })
	resume()
	s = b.service(s.ID)
	b.checkPG(s, "16")
	b.clean(s, 2)
	if kept := b.e.KeptCopies(ctx, s.ID); len(kept) != 1 || kept[0].Label != "Postgres 17-alpine" {
		t.Errorf("kept %+v", kept)
	}
}

func TestCheckUpgrade(t *testing.T) {
	e, _ := testEngine(t, Config{})
	svc := func(d *spec.DB, change func(*spec.Service)) store.Service {
		sp := &spec.Service{Kind: spec.KindDatabase, Database: d}
		sp.Normalize("db")
		if change != nil {
			change(sp)
		}
		return store.Service{ID: "svc_1", Spec: sp, Revision: 2, DeployedRevision: 2}
	}
	pg := func(v, img string) *spec.DB {
		return &spec.DB{Engine: "postgres", Version: v, CustomImage: img, Password: "x"}
	}
	for i, c := range []struct {
		s              store.Service
		version, image string
		want           string // part of the error, "" for none
	}{
		{svc(pg("16", ""), nil), "17", "", ""},
		{svc(pg("16", ""), nil), "16.4", "", "share their data format"},
		{svc(pg("17", ""), nil), "16", "", "only go up"},
		{svc(pg("17", ""), nil), "latest", "", "can't tell"},
		{svc(pg("2.17", "timescale/timescaledb:2.17.2-pg16"), nil), "17", "", "name the image"},
		{svc(pg("16", "timescale/timescaledb:2.17.2-pg16"), nil), "17", "timescale/timescaledb:2.17.2-pg17", ""},
		{svc(pg("16", "pgvector/pgvector:pg16"), nil), "18", "pgvector/pgvector:pg17", "give both the same"},
		{svc(&spec.DB{Engine: "redis", Version: "7", Password: "x"}, nil), "8", "", "itself"},
		{svc(&spec.DB{Engine: "mysql", Version: "8.0", Password: "x"}, nil), "8.4", "", ""},
		{svc(&spec.DB{Engine: "mariadb", Version: "11.4", Password: "x"}, nil), "11", "", "share"},
		{svc(pg("16", ""), func(sp *spec.Service) { sp.Volumes[0] = spec.Volume{Source: "/srv/pg", Target: sp.Volumes[0].Target} }), "17", "", "folder of the server"},
	} {
		_, err := e.CheckUpgrade(context.Background(), c.s, c.version, c.image)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("case %d: %v, want %q", i, err, c.want)
		}
	}
	var other *ErrOtherVersion
	if err := OtherVersion(svc(pg("16", ""), nil).Spec, svc(pg("17", ""), nil).Spec); !errors.As(err, &other) {
		t.Errorf("16 to 17: %v", err)
	}
	if err := OtherVersion(svc(pg("16.1", ""), nil).Spec, svc(pg("16-alpine", ""), nil).Spec); err != nil {
		t.Errorf("a minor change: %v", err)
	}
}
