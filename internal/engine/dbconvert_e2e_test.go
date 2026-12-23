package engine

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

const shopFile = `services:
  web:
    image: postgres:16-alpine
    # writes a row a second through the database's name
    command: ["sh", "-c", "while true; do psql \"$$DATABASE_URL\" -c 'INSERT INTO visits DEFAULT VALUES'; sleep 0.3; done"]
    environment:
      DATABASE_URL: postgres://shop:sh0p-pw@db:5432/shop
      PLAIN: ${GREETING}
    depends_on:
      db:
        condition: service_healthy
    restart: always
    stop_grace_period: 1s
  # the shop's data
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: shop
      POSTGRES_PASSWORD: sh0p-pw
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U shop"]
      interval: 1s
      retries: 60
    volumes:
      - data:/var/lib/postgresql/data
    restart: always
volumes:
  data:
`

func (b *upgradeBench) stack(name, file string) store.Service {
	b.Helper()
	sp := &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Inline: file}, Env: map[string]string{"GREETING": "hi", "DB_HOST": "db"}}
	sp.Normalize(name)
	if err := sp.Validate(); err != nil {
		b.Fatal(err)
	}
	s, err := b.e.st.CreateService(context.Background(), b.env.ID, name, "test", sp)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		_ = exec.Command("sh", "-c", `docker rm -f $(docker ps -aq --filter label=com.docker.compose.project=`+composeProject(s)+`); docker volume rm $(docker volume ls -q --filter label=com.docker.compose.project=`+composeProject(s)+`); docker network rm `+composeProject(s)+`_default`).Run()
	})
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, sp, 1) })
	return b.service(s.ID)
}

// in runs a statement in a container as the shop's admin.
func (b *upgradeBench) in(ctr, q string) string {
	b.Helper()
	out, err := exec.Command("docker", "exec", ctr, "psql", "-U", "shop", "-At", "-c", q).CombinedOutput()
	if err != nil {
		b.Fatalf("%s: %s", q, out)
	}
	return strings.TrimSpace(string(out))
}

func (b *upgradeBench) convert(s store.Service, name string) (store.Service, *ConvertPlan, ops.Job) {
	b.Helper()
	ctx := context.Background()
	p, err := b.e.PlanConvert(ctx, s, "db", name)
	if err != nil {
		b.Fatal(err)
	}
	db, err := b.e.st.CreateService(ctx, s.EnvID, name, "test", p.Spec)
	if err != nil {
		b.Fatal(err)
	}
	return db, p, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.ConvertDatabase(ctx, rep, s, db, p, "test")
	}
}

// serves waits until the stack writes to a database again.
func (b *upgradeBench) serves(ctr string) {
	b.Helper()
	was := b.in(ctr, "SELECT count(*) FROM visits")
	for range 100 {
		if b.in(ctr, "SELECT count(*) FROM visits") != was {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.Fatal("the stack doesn't write to " + ctr)
}

func (b *upgradeBench) policy(ctr string) string {
	b.Helper()
	out, _ := exec.Command("docker", "inspect", "-f", "{{.HostConfig.RestartPolicy.Name}}", ctr).Output()
	return strings.TrimSpace(string(out))
}

func TestE2EConvertCompose(t *testing.T) {
	image(t, "postgres:16-alpine")
	b := openBench(t, t.TempDir(), "conv")
	ctx := context.Background()
	s := b.stack("shop", shopFile)
	proj := composeProject(s)
	oldDB, web := proj+"-db-1", proj+"-web-1"
	b.in(oldDB, "CREATE TABLE visits (id serial, at timestamptz DEFAULT now())")
	b.serves(oldDB)

	// Cancelled in the middle: the stack runs as before, and the new
	// database is gone.
	db, _, job := b.convert(s, "shop-db")
	op, err := b.runner.Start(ctx, ops.Request{ServiceID: s.ID, Kind: "test"}, job)
	if err != nil {
		t.Fatal(err)
	}
	b.untilMoving(s)
	b.runner.Cancel(op.ID)
	b.runner.Wait()
	b.serves(oldDB)
	if _, err := b.e.st.Service(ctx, db.ID); err == nil {
		t.Error("the unfinished database is still there")
	}
	if b.policy(web) != "always" || b.policy(oldDB) != "always" || b.e.Converting(ctx, s.ID) != nil {
		t.Error("the stack isn't as it was")
	}

	s = b.service(s.ID)
	db, p, job := b.convert(s, "shop-db")
	if !p.Inline || p.EditProblem != "" || len(p.Variables) != 1 {
		t.Fatalf("plan %+v", p)
	}
	log := b.must(s.ID, job)
	newDB := b.e.Live(db.ID)
	b.serves(newDB)
	s = b.service(s.ID)
	if s.Revision != s.DeployedRevision || strings.Contains(s.Spec.Compose.Inline, "sh0p-pw@db:") || s.Spec.Env["DB_HOST"] != "shop-db" {
		t.Errorf("the stack's settings: %+v\n%s", s.Spec.Compose, log)
	}
	// What was written before the move is all there, in the old volume too.
	if exec.Command("docker", "inspect", oldDB).Run() == nil {
		t.Error("the old database's container is still there")
	}
	if exec.Command("docker", "volume", "inspect", proj+"_data").Run() != nil {
		t.Error("the old volume is gone")
	}
	if b.policy(web) != "always" {
		t.Errorf("restart policy %s", b.policy(web))
	}
	// The new database is an ordinary one.
	db = b.service(db.ID)
	b.sql(db, "shop", "sh0p-pw", "shop", "SELECT 1")
	b.must(db.ID, func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Deploy(ctx, rep, db, db.Spec, db.Revision)
	})
	b.serves(b.e.Live(db.ID))
}

// untilMoving waits until the old database runs without its network.
func (b *upgradeBench) untilMoving(s store.Service) {
	b.Helper()
	for range 1200 {
		out, _ := exec.Command("docker", "ps", "-q", "--filter", "label="+LabelUpgrade+"="+s.ID, "--filter", "name=-move-").Output()
		if len(out) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.Fatal("never got to the copy")
}

// A file in Git: the stack waits for a changed one, refuses the old one,
// and can go back.
func TestE2EConvertComposeGit(t *testing.T) {
	image(t, "postgres:16-alpine")
	b := openBench(t, t.TempDir(), "convgit")
	ctx := context.Background()
	repo := t.TempDir()
	push := func(file string) {
		t.Helper()
		if err := os.WriteFile(repo+"/docker-compose.yml", []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("sh", "-c", "cd "+repo+" && (test -d .git || git init -qb main) && git add -A && git -c user.name=t -c user.email=t@example.com commit -qm change").CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	push(shopFile)
	sp := &spec.Service{Kind: spec.KindCompose, Git: &spec.Git{Repo: "file://" + repo, Branch: "main"}, Compose: &spec.Compose{Path: "docker-compose.yml"}, Env: map[string]string{"GREETING": "hi"}}
	s, err := b.e.st.CreateService(ctx, b.env.ID, "shop", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	proj := composeProject(s)
	t.Cleanup(func() {
		_ = exec.Command("sh", "-c", `docker rm -f $(docker ps -aq --filter label=com.docker.compose.project=`+proj+`); docker volume rm `+proj+`_data; docker network rm `+proj+`_default`).Run()
	})
	deploy := func(ctx context.Context, rep *ops.Reporter) error {
		v := b.service(s.ID)
		return b.e.Deploy(ctx, rep, v, v.Spec, v.Revision)
	}
	b.must(s.ID, deploy)
	s = b.service(s.ID)
	oldDB, web := proj+"-db-1", proj+"-web-1"
	b.in(oldDB, "CREATE TABLE visits (id serial, at timestamptz DEFAULT now())")
	b.serves(oldDB)

	_, p, job := b.convert(s, "shop-db")
	if p.Inline || p.EditProblem != "" {
		t.Fatalf("plan %+v", p)
	}
	b.must(s.ID, job)
	if c := b.e.Converting(ctx, s.ID); c == nil || !c.Waiting {
		t.Fatalf("converting %+v", c)
	}
	if b.policy(web) != "no" {
		t.Error("a restart of the server would start the old stack")
	}
	for what, job := range map[string]ops.Job{"deploy": deploy, "start": func(ctx context.Context, rep *ops.Reporter) error { return b.e.Start(ctx, rep, s, s.Spec) }} {
		if op, _ := b.op(s.ID, job); op.State != "failed" || !strings.Contains(op.Error, "cancel the move") {
			t.Errorf("%s of the old file: %s %s", what, op.State, op.Error)
		}
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.CancelConvert(ctx, rep, s.ID) })
	b.serves(oldDB)
	if b.policy(web) != "always" {
		t.Error("the restart policy isn't back")
	}

	// A changed file that starts only in part, and then a cancel: all of
	// the stack is back on the old database, whatever the branch has now.
	s = b.service(s.ID)
	half, p, job := b.convert(s, "shop-half")
	b.must(s.ID, job)
	push(p.Edit.File + "\n") // web, then a service that can't start
	push(strings.Replace(p.Edit.File, "services:\n", "services:\n  broken:\n    image: postgres:16-alpine\n    entrypoint: [/none]\n    depends_on: [web]\n", 1))
	if op, log := b.op(s.ID, deploy); op.State != "failed" || !strings.Contains(log, "broken") {
		t.Fatalf("half a deploy: %s\n%s", op.State, log)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.CancelConvert(ctx, rep, s.ID) })
	b.serves(oldDB)
	if out, _ := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", b.e.Live(half.ID)).Output(); strings.TrimSpace(string(out)) != "false" {
		t.Error("the new database runs next to the old one")
	}
	if out, _ := exec.Command("docker", "inspect", "-f", "{{.Config.Env}}", web).Output(); !strings.Contains(string(out), "@db:5432") {
		t.Errorf("web isn't on the old file: %s", out)
	}
	push(shopFile)

	s = b.service(s.ID)
	db, p, job := b.convert(s, "shop-db2")
	b.must(s.ID, job)
	push(p.Edit.File)
	b.must(s.ID, deploy)
	b.serves(b.e.Live(db.ID))
	if b.e.Converting(ctx, s.ID) != nil || exec.Command("docker", "inspect", oldDB).Run() == nil {
		t.Error("the move isn't over")
	}
	if exec.Command("docker", "volume", "inspect", proj+"_data").Run() != nil {
		t.Error("the old volume is gone")
	}
}

// What a move would lose or lock out is refused before anything stops.
func TestE2EConvertRefused(t *testing.T) {
	image(t, "postgres:16-alpine")
	b := openBench(t, t.TempDir(), "convno")
	for name, c := range map[string]struct{ file, why string }{
		"outside":  {strings.Replace(shopFile, "POSTGRES_USER: shop\n", "POSTGRES_USER: shop\n      PGDATA: /elsewhere\n", 1), "isn't in a volume"},
		"trusting": {strings.Replace(shopFile, "POSTGRES_USER: shop\n", "POSTGRES_USER: shop\n      POSTGRES_HOST_AUTH_METHOD: trust\n", 1), "without a password"},
	} {
		s := b.stack(name, c.file)
		if _, err := b.e.PlanConvert(context.Background(), s, "db", "new-db"); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s := b.stack("changed", strings.Replace(shopFile, "    healthcheck:", "    command: [postgres, -c, max_connections=33]\n    ports: ['127.0.0.1::5432']\n    healthcheck:", 1))
	p, err := b.e.PlanConvert(context.Background(), s, "db", "new-db")
	if err != nil || len(p.Spec.Command) != 3 || len(p.Lost) != 2 || p.EditProblem != "" {
		t.Errorf("plan %+v %v", p, err)
	}
	b.in(composeProject(s)+"-db-1", "ALTER ROLE shop PASSWORD 'new'")
	if _, err := b.e.PlanConvert(context.Background(), s, "db", "new-db"); err == nil || !strings.Contains(err.Error(), "isn't the one") {
		t.Errorf("another password: %v", err)
	}
}

// Passify is killed while it copies: the stack runs as before again.
func TestE2EConvertKilled(t *testing.T) {
	image(t, "postgres:16-alpine")
	if dir := os.Getenv("PASSIFY_CONVERT_CHILD"); dir != "" {
		b := openBench(t, dir, "")
		if err := b.e.discoverLive(context.Background()); err != nil {
			t.Fatal(err)
		}
		svcs, _ := b.e.st.Services(context.Background(), store.ServiceFilter{})
		_, _, job := b.convert(b.service(svcs[0].ID), "shop-db")
		b.must(svcs[0].ID, job)
		return
	}
	dir := t.TempDir()
	b := openBench(t, dir, "convkill")
	ctx := context.Background()
	s := b.stack("shop", shopFile)
	oldDB := composeProject(s) + "-db-1"
	b.in(oldDB, "CREATE TABLE visits (id serial, at timestamptz DEFAULT now())")
	cmd := exec.Command(os.Args[0], "-test.run", "^TestE2EConvertKilled$")
	cmd.Env = append(os.Environ(), "PASSIFY_CONVERT_CHILD="+dir)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b.untilMoving(s)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	time.Sleep(time.Second)
	if err := b.e.discoverLive(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.e.UnfinishedConverts(ctx); len(got) != 1 {
		t.Fatalf("unfinished %v", got)
	}
	if op, _ := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Start(ctx, rep, s, s.Spec) }); op.State != "failed" {
		t.Error("started in the middle of a move")
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.ResumeConvert(ctx, rep, s.ID) })
	b.serves(oldDB)
	if svcs, _ := b.e.st.Services(ctx, store.ServiceFilter{}); len(svcs) != 1 {
		t.Errorf("services %+v", svcs)
	}
}

// A MariaDB with a second account: accounts, rights and rows come along.
func TestE2EConvertMariaDB(t *testing.T) {
	image(t, "mariadb:10.6")
	image(t, "alpine:3")
	b := openBench(t, t.TempDir(), "convmy")
	s := b.stack("shop", `services:
  web:
    image: alpine:3
    command: ["sleep", "infinity"]
    init: true
    environment:
      DB_HOST: db
    depends_on:
      db:
        condition: service_healthy
  db:
    image: mariadb:10.6
    environment:
      MARIADB_ROOT_PASSWORD: r00t-pw
      MARIADB_DATABASE: shop
      MARIADB_USER: shop
      MARIADB_PASSWORD: sh0p-pw
    healthcheck:
      test: ["CMD-SHELL", "mariadb-admin ping -h 127.0.0.1 --silent"]
      interval: 1s
      retries: 90
    volumes: [data:/var/lib/mysql]
volumes:
  data:
`)
	oldDB := composeProject(s) + "-db-1"
	fill := `CREATE TABLE people (id int AUTO_INCREMENT PRIMARY KEY, name varchar(50)) CHARSET utf8mb4;
INSERT INTO people (name) VALUES ('żółw'), ('🐢');
CREATE DATABASE crm; CREATE TABLE crm.deals (v decimal(5,2)); INSERT INTO crm.deals VALUES (12.5);
CREATE USER reporter IDENTIFIED BY 'rep-pw'; GRANT SELECT ON crm.* TO reporter;`
	if out, err := exec.Command("docker", "exec", "-e", "MYSQL_PWD=r00t-pw", oldDB, "mariadb", "-h", "127.0.0.1", "--default-character-set=utf8mb4", "-uroot", "shop", "-e", fill).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	db, p, job := b.convert(s, "shop-db")
	if p.EditProblem != "" || p.Engine != spec.EngineMariaDB {
		t.Fatalf("plan %+v", p)
	}
	b.must(s.ID, job)
	db = b.service(db.ID)
	db.Spec = p.Spec
	if got := b.sql(db, "shop", "sh0p-pw", "shop", "SELECT GROUP_CONCAT(name ORDER BY id) FROM people"); got != "żółw,🐢" {
		t.Errorf("people: %s", got)
	}
	if got := b.sql(db, "reporter", "rep-pw", "crm", "SELECT v FROM deals"); got != "12.50" {
		t.Errorf("deals: %s", got)
	}
	if out, err := exec.Command("docker", "exec", composeProject(s)+"-web-1", "sh", "-c", `nc -z -w 5 "$DB_HOST" 3306 && echo "$DB_HOST"`).CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "shop-db" {
		t.Errorf("the stack doesn't reach it: %v %s", err, out)
	}
}

// A database keeps the variables it ran with, its time zone above all: the
// clock of a MySQL server must not jump. What can't come along is named.
func TestE2EConvertKeepsTheClock(t *testing.T) {
	image(t, "mysql:8.0")
	image(t, "alpine:3")
	dir := t.TempDir()
	t.Cleanup(func() { // MySQL's files are its own user's
		_ = exec.Command("docker", "run", "--rm", "-v", dir+":/d", "alpine:3", "chmod", "-R", "a+rwX", "/d").Run()
	})
	b := openBench(t, dir, "convtz")
	s := b.stack("shop", `services:
  web:
    image: alpine:3
    command: ["sleep", "infinity"]
    init: true
    environment: {DB_HOST: db}
    depends_on:
      db:
        condition: service_healthy
  db:
    image: mysql:8.0
    shm_size: 512m
    environment:
      MYSQL_ROOT_PASSWORD: r00t-pw
      MYSQL_DATABASE: shop
      TZ: Asia/Tokyo
    healthcheck:
      test: ["CMD-SHELL", "mysqladmin ping -h 127.0.0.1 -pr00t-pw --silent"]
      interval: 1s
      retries: 90
    volumes: ["./mysql:/var/lib/mysql"]
`)
	const clock = "SELECT @@system_time_zone, TIMESTAMPDIFF(HOUR, UTC_TIMESTAMP(), NOW())"
	ask := func(ctr string) string {
		return docker(t, "exec", "-e", "MYSQL_PWD=r00t-pw", ctr, "mysql", "-h127.0.0.1", "-uroot", "-NB", "shop", "-e", clock)
	}
	was := ask(composeProject(s) + "-db-1")
	// Another service of the environment that knows it by the stack's name.
	report := &spec.Service{Kind: spec.KindApp, Image: "alpine:3", Env: map[string]string{"DATABASE": "mysql://shop-db:3306/shop"}}
	report.Normalize("report")
	if _, err := b.e.st.CreateService(t.Context(), b.env.ID, "report", "test", report); err != nil {
		t.Fatal(err)
	}
	if p, err := b.e.PlanConvert(t.Context(), s, "db", "shop-db"); err != nil || !slices.Equal(p.Lost, []string{"its shared memory size (shm_size)"}) {
		t.Errorf("under the same name: %v, lost %q", err, p.Lost)
	}
	db, p, job := b.convert(s, "orders-db")
	if len(p.Lost) != 2 || !strings.Contains(p.Lost[1], "shop-db") || !strings.Contains(p.Lost[1], "(report)") {
		t.Errorf("lost %q", p.Lost)
	}
	// The data is in a folder of the server, and still counts.
	if log := b.must(s.ID, job); !strings.Contains(log, "the data takes ") || strings.Contains(log, "the data takes 0") {
		t.Error(log)
	}
	if is := ask(b.e.Live(db.ID)); is != was || !strings.HasSuffix(is, "\t9") {
		t.Errorf("clock %q before, %q after", was, is)
	}
}

// Passify restarts while a service is stopped: it can still be started.
func TestE2EStartAfterRestart(t *testing.T) {
	image(t, "postgres:16-alpine")
	b := openBench(t, t.TempDir(), "restart")
	ctx := context.Background()
	s := b.deploy("db", &spec.DB{Engine: spec.EnginePostgres, Version: "16-alpine", Password: "pw"})
	live := b.e.Live(s.ID)
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Stop(ctx, rep, s, s.Spec) })
	b.e.mu.Lock()
	clear(b.e.live)
	b.e.mu.Unlock()
	if err := b.e.discoverLive(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.e.Live(s.ID); got != live {
		t.Fatalf("knows %q, want %q", got, live)
	}
	// Only the routes can't be restored here: there is no proxy.
	if op, log := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Start(ctx, rep, s, s.Spec) }); op.State != "succeeded" && !strings.Contains(op.Error, "caddy admin") {
		t.Fatalf("%s\n%s", op.Error, log)
	}
	b.sql(s, s.Spec.Database.User, "pw", s.Spec.Database.Database, "SELECT 1")
}
