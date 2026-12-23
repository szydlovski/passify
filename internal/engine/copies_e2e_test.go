package engine

import (
	"context"
	"database/sql"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/s3"
	"passify/internal/spec"
	"passify/internal/store"
)

// A copy that isn't the same as the original is noticed, and the old version
// serves again.
func TestE2EUpgradeNoticesABadCopy(t *testing.T) {
	t.Cleanup(func() { afterCopy = nil })
	for _, c := range []struct {
		name string
		d    *spec.DB
		to   string
		harm func(context.Context, dbEnd) error
	}{
		{"pg", pgService("app", "16-alpine", ""), "17-alpine", func(ctx context.Context, to dbEnd) error {
			_, err := to.lines(ctx, pgEnv(to.d, "app"), "DELETE FROM t WHERE a = 1;", pgQuery)
			return err
		}},
		{"mysql", &spec.DB{Engine: spec.EngineMySQL, Version: "8.0", Password: "root-pw", Database: "app", User: "app"}, "8.4", func(ctx context.Context, to dbEnd) error {
			_, err := to.lines(ctx, mysqlEnv(to.d), "DELETE FROM app.t WHERE a = 1;", mysqlQuery)
			return err
		}},
	} {
		image(t, c.d.Image())
		b := openBench(t, t.TempDir(), "badcopy"+c.name)
		s := b.deploy("db", c.d)
		d := s.Spec.Database
		user := d.User
		b.sql(s, user, d.Password, d.Database, "CREATE TABLE t (a int); INSERT INTO t VALUES (1), (2)")
		afterCopy = func(ctx context.Context, to dbEnd) {
			if err := c.harm(ctx, to); err != nil {
				t.Error(err)
			}
		}
		op, log := b.op(s.ID, b.upgrade(s, c.to, ""))
		if op.State != "failed" || !strings.Contains(op.Error, "differs from the original") {
			t.Errorf("%s: %s %s\n%s", c.name, op.State, op.Error, log)
		}
		s = b.service(s.ID)
		if got := b.sql(s, user, d.Password, d.Database, "SELECT count(*) FROM t"); got != "2" || s.Spec.Database.Version != d.Version {
			t.Errorf("%s: %s rows on version %s", c.name, got, s.Spec.Database.Version)
		}
	}
}

// What an upgrade leaves out is in its log.
func TestE2EUpgradeNamesWhatItLeaves(t *testing.T) {
	image(t, "postgres:16-alpine")
	b := openBench(t, t.TempDir(), "leaves")
	s := b.deploy("db", pgService("app", "16-alpine", ""))
	d := s.Spec.Database
	b.sql(s, d.User, d.Password, d.Database, `CREATE SUBSCRIPTION feed CONNECTION 'host=192.0.2.1 dbname=x' PUBLICATION p WITH (connect=false, slot_name='feed')`)
	b.sql(s, d.User, d.Password, d.Database, `ALTER SUBSCRIPTION feed ENABLE`)
	b.sql(s, d.User, d.Password, "template1", `CREATE EXTENSION hstore; CREATE TABLE every (a int)`)
	log := b.must(s.ID, b.upgrade(s, "17-alpine", ""))
	for _, want := range []string{"subscription (it is copied switched off) feed of app", "template1: extension hstore, every"} {
		if strings.Count(log, want) != 2 {
			t.Errorf("%q isn't there twice:\n%s", want, log)
		}
	}
}

// A MySQL root that only some machines may use stays that way.
func TestE2EUpgradeKeepsRootHosts(t *testing.T) {
	image(t, "mysql:8.0")
	b := openBench(t, t.TempDir(), "roothosts")
	s := b.deploy("db", &spec.DB{Engine: spec.EngineMySQL, Version: "8.0", Password: "root-pw", Database: "app", User: "app"})
	b.sql(s, "root", "root-pw", "app", `CREATE SERVER far FOREIGN DATA WRAPPER mysql OPTIONS (HOST '192.0.2.1', DATABASE 'x', USER 'u');
CREATE USER root@'127.0.0.1' IDENTIFIED BY 'root-pw'; GRANT ALL ON *.* TO root@'127.0.0.1' WITH GRANT OPTION; DROP USER root@'%';
INSTALL COMPONENT 'file://component_validate_password'`)
	log := b.must(s.ID, b.upgrade(s, "8.4", ""))
	s = b.service(s.ID)
	if got := b.sql(s, "root", "root-pw", "app", "SELECT GROUP_CONCAT(Host ORDER BY Host) FROM mysql.user WHERE User = 'root'"); got != "127.0.0.1,localhost" {
		t.Errorf("root may log in from %s", got)
	}
	b.sql(s, "root", "root-pw", "app", "CREATE USER later@'%' IDENTIFIED BY 'x'; GRANT SELECT ON app.* TO later@'%'") // it still may
	for _, want := range []string{"(CREATE SERVER) far", "component file://component_validate_password"} {
		if !strings.Contains(log, want) {
			t.Errorf("%q isn't in the log:\n%s", want, log)
		}
	}
}

// The new version's end can't be recorded: the old one serves again, and
// the settings say so.
func TestE2EUpgradeNotRecorded(t *testing.T) {
	image(t, "postgres:16-alpine")
	dir := t.TempDir()
	b := openBench(t, dir, "notrecorded")
	s := b.deploy("db", pgService("app", "16-alpine", ""))
	d := s.Spec.Database
	raw, err := sql.Open("sqlite", filepath.Join(dir, "passify.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER full BEFORE UPDATE OF image ON service_specs WHEN NEW.revision > 1 BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if op, log := b.op(s.ID, b.upgrade(s, "17-alpine", "")); op.State != "failed" {
		t.Fatalf("%s\n%s", op.State, log)
	}
	if _, err := raw.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	if left := b.e.UnfinishedUpgrades(t.Context()); len(left) > 0 {
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.ResumeUpgrade(ctx, rep, s.ID) })
	}
	s = b.service(s.ID)
	if got := b.sql(s, d.User, d.Password, d.Database, "SHOW server_version"); !strings.HasPrefix(got, "16") || s.Spec.Database.Version != "16-alpine" || s.Revision != s.DeployedRevision {
		t.Errorf("runs %s; settings %s r%d, deployed r%d", got, s.Spec.Database.Version, s.Revision, s.DeployedRevision)
	}
}

// Cut off between taking the new database off the network and putting it
// back under its name.
func TestE2EConvertNamesTwice(t *testing.T) {
	image(t, "postgres:16-alpine")
	b := openBench(t, t.TempDir(), "nametwice")
	s := b.deploy("db", pgService("app", "16-alpine", ""))
	net := envNetwork(s.EnvID)
	docker(t, "network", "disconnect", "-f", net, b.e.Live(s.ID))
	for range 2 {
		if err := b.e.nameDatabase(t.Context(), &dbConvert{StackID: "x", DB: s.ID, Name: "db"}); err != nil {
			t.Fatal(err)
		}
		if got := docker(t, "inspect", "-f", `{{(index .NetworkSettings.Networks "`+net+`").Aliases}}`, b.e.Live(s.ID)); !strings.Contains(got, "db") {
			t.Errorf("it answers to %s", got)
		}
	}
}

// The shared servers are down when a bucket or database on them is stopped
// or deleted: its key and login are closed all the same.
func TestE2ECloseWhileSharedServerIsDown(t *testing.T) {
	b := openBench(t, t.TempDir(), "closedown")
	for _, name := range []string{SharedStorageName, SharedPGName} {
		if exec.Command("docker", "container", "inspect", name).Run() == nil {
			t.Skipf("%s already runs on this Docker; not touching it", name)
		}
	}
	image(t, (&spec.Bucket{Version: spec.GarageVersion}).Image())
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", SharedStorageName, SharedPGName).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", sharedStorageVolume, sharedPGVolume).Run()
		_ = exec.Command("docker", "network", "rm", envNetwork(b.env.ID), sharedStorageNetwork).Run()
	})
	ctx := t.Context()
	down := func(how, name string, sp *spec.Service, server string) store.Service {
		t.Helper()
		sp.Normalize(name)
		s, err := b.e.st.CreateService(ctx, b.env.ID, name, "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, 1) })
		if s = b.service(s.ID); s.DeployedRevision != 1 {
			t.Fatalf("%s wasn't deployed", name)
		}
		docker(t, "stop", server)
		b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			if how == "stop" {
				return b.e.Stop(ctx, rep, s, s.Spec)
			}
			return b.e.Remove(ctx, rep, s, s.Spec, false, false)
		})
		docker(t, "start", server)
		return s
	}
	for _, how := range []string{"stop", "delete"} {
		s := down(how, "files-"+how, &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{Shared: true}}, SharedStorageName)
		bk := s.Spec.Bucket
		err := error(nil)
		for range 40 { // until the server answers
			c := &s3.Client{Endpoint: "http://" + storageIP(t, SharedStorageName) + ":3900", Region: bk.RegionName(), Bucket: bk.Name, Key: bk.AccessKey, Secret: bk.SecretKey, HTTP: http.DefaultClient}
			if err = c.Put(ctx, "after", http.Header{"Content-Type": {"text/plain"}}, strings.NewReader("x"), 1); err == nil || strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "Forbidden") || strings.Contains(err.Error(), "AccessDenied") {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if err == nil {
			t.Errorf("%s: the bucket's key still writes", how)
		}
		t.Logf("%s: %v", how, err)

		s = down(how, "db-"+how, &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Engine: spec.EnginePostgres, Shared: true}}, SharedPGName)
		can := ""
		for range 40 {
			if out, err := b.e.sharedSQL(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = :'u';`, map[string]string{"u": s.Spec.Database.User}); err == nil {
				can = strings.TrimSpace(out)
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if can != "f" {
			t.Errorf("%s: the database's login is open (%q)", how, can)
		}
	}
}

// Anything that is different in a copied volume is noticed, and a sparse
// file counts with the space it takes there.
func TestE2EVolumeCopyIsCompared(t *testing.T) {
	image(t, volumeHelperImage)
	b := openBench(t, t.TempDir(), "volcmp")
	ctx, err := b.e.withCLI(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const vol = "passify-volcmp-test"
	docker(t, "volume", "create", vol)
	t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", vol).Run() })
	in := func(script string) {
		docker(t, "run", "--rm", "-v", vol+":/v", volumeHelperImage, "sh", "-ec", "cd /v; "+script)
	}
	in("echo hello > a; mkdir d; echo x > d/b; ln -s a l; ln a hard")
	for _, harm := range []string{"echo hellO > a", "chmod 600 d/b", "chown 33 a", "chown 33 d", "rm d/b", "echo > new", "ln -sf d l", "touch -d 2001-01-01 a"} {
		was, _, err := fingerprint(ctx, "x", vol)
		if err != nil {
			t.Fatal(err)
		}
		if err := sameAs(ctx, "x", vol, was); err != nil {
			t.Errorf("before %q: %v", harm, err)
		}
		in(harm)
		if err := sameAs(ctx, "x", vol, was); err == nil {
			t.Errorf("%q isn't noticed", harm)
		}
	}
	in("truncate -s 3G sparse; ln sparse again")
	if n, err := volumeSize(ctx, vol); err != nil || n < 3<<30 || n > 4<<30 {
		t.Errorf("size %d, %v", n, err)
	}
}
