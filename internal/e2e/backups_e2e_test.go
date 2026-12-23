package e2e

import (
	"crypto/ed25519"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"passify/internal/backup"
	"passify/internal/engine"
	"passify/internal/mcp"
	"passify/internal/store"
)

// Folder locations run this program again as their helper; in tests that is
// the test binary.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == backup.HelperCommand {
		os.Exit(backup.RunHelper(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == mcp.ScriptChildArg {
		mcp.ServeScriptChild() // run_script starts passifyd, which here is this test
		return
	}
	os.Exit(m.Run())
}

const (
	nasImage    = "linuxserver/openssh-server:latest"
	bucketImage = "dxflrs/garage:v2.6.0"
	nasPassword = "nas-e2e-password"
)

// standIns are a NAS (SFTP with a password or key) and an S3 bucket, both in
// containers.
type standIns struct {
	nas, bucket         string // container names
	nasPort, bucketPort string
	keyFile             string
}

func startStandIns(t *testing.T) standIns {
	t.Helper()
	pull(t, nasImage)
	pull(t, bucketImage)
	s := standIns{nas: "passify-e2e-nas", bucket: "passify-e2e-bucket", keyFile: filepath.Join(t.TempDir(), "key")}
	rm := func() { _ = exec.Command("docker", "rm", "-f", "-v", s.nas, s.bucket).Run() }
	rm()
	t.Cleanup(rm)
	pubKey, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sshKey, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		t.Fatal(err)
	}
	pub := ssh.MarshalAuthorizedKey(sshKey)
	s.nasPort, s.bucketPort = "18522", "18539"
	docker(t, "run", "-d", "--name", s.nas, "-p", "127.0.0.1:"+s.nasPort+":2222", "-e", "PASSWORD_ACCESS=true", "-e", "USER_NAME=backup",
		"-e", "USER_PASSWORD="+nasPassword, "-e", "PUBLIC_KEY="+strings.TrimSpace(string(pub)), nasImage)
	conf := filepath.Join(t.TempDir(), "garage.toml")
	if err := os.WriteFile(conf, []byte(`metadata_dir = "/tmp/meta"
data_dir = "/tmp/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "127.0.0.1:3901"
rpc_secret = "`+strings.Repeat("ab", 32)+`"
[s3_api]
s3_region = "us-east-1"
api_bind_addr = "0.0.0.0:3900"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	docker(t, "create", "--name", s.bucket, "--tmpfs", "/tmp", "-p", "127.0.0.1:"+s.bucketPort+":3900",
		"-e", "GARAGE_DEFAULT_ACCESS_KEY=GK"+strings.Repeat("12", 12), "-e", "GARAGE_DEFAULT_SECRET_KEY="+strings.Repeat("cd", 32), "-e", "GARAGE_DEFAULT_BUCKET=backups",
		bucketImage, "/garage", "server", "--single-node", "--default-bucket")
	docker(t, "cp", conf, s.bucket+":/etc/garage.toml")
	docker(t, "start", s.bucket)
	return s
}

// mount mounts the NAS's folder like an owner would. Without sshfs (or leave
// to mount) another disk stands in for the share.
func (s standIns) mount(t *testing.T) (dir string, remount func()) {
	t.Helper()
	dir = t.TempDir()
	unmount := func() { _ = exec.Command("umount", "-l", dir).Run() }
	t.Cleanup(unmount)
	mount := func() error {
		out, err := exec.Command("sshfs", "-p", s.nasPort, "-o", "StrictHostKeyChecking=no,UserKnownHostsFile=/dev/null,IdentityFile="+s.keyFile,
			"backup@127.0.0.1:/config/share", dir).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w %s", err, out)
		}
		return nil
	}
	err := mount()
	if err == nil {
		return dir, func() {
			unmount()
			if err := mount(); err != nil {
				t.Fatalf("mount again: %v", err)
			}
		}
	}
	if os.Geteuid() != 0 {
		t.Skipf("no sshfs mount here (%v), and only root can mount a memory disk", err)
	}
	t.Logf("no sshfs mount here (%v), using a memory disk", err)
	if out, err := exec.Command("mount", "-t", "tmpfs", "tmpfs", dir).CombinedOutput(); err != nil {
		t.Fatalf("mount: %v %s", err, out)
	}
	return dir, func() {}
}

type backupsState struct {
	Apps struct {
		Running string       `json:"running"`
		Runs    []backup.Run `json:"runs"`
	} `json:"apps"`
}

func (d *daemon) backupRun(t *testing.T, want string) backup.Run {
	t.Helper()
	var last backup.Run
	for range 240 {
		var st backupsState
		d.call("GET", "/api/v1/backups", nil, &st)
		if len(st.Apps.Runs) > 0 {
			last = st.Apps.Runs[0]
			if last.State == want {
				return last
			}
		}
		sleepQuarter()
	}
	t.Fatalf("the backup is %s (%s), want %s", last.State, last.Error, want)
	return last
}

func storedIn(it backup.Item) string {
	var out []string
	for _, c := range it.Copies {
		if c.OK {
			out = append(out, c.Name)
		}
	}
	return strings.Join(out, " ")
}

// TestE2EBackupsToSeveralPlaces backs a real Postgres up to a NAS (SFTP), a
// bucket and a mounted share; turns the NAS off for one backup; loses the
// server's own copies; and restores from each place.
func TestE2EBackupsToSeveralPlaces(t *testing.T) {
	d := start(t)
	s := startStandIns(t)
	pull(t, "postgres:17-alpine")

	var key struct{ HostKey string }
	for i := 0; d.call("POST", "/api/v1/storage/hostkey", map[string]any{"host": "127.0.0.1", "port": 18522}, &key) != 200; i++ {
		if i == 60 {
			t.Fatal("the NAS stand-in never answered")
		}
		time.Sleep(time.Second)
	}
	location := func(body map[string]any) string {
		var out struct{ ID string }
		var code int
		for range 20 { // the stand-ins need a moment to set up users and the bucket
			if code = d.call("POST", "/api/v1/storage", body, &out); code == 200 {
				return out.ID
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("save %v: %d", body["name"], code)
		return ""
	}
	sftp := map[string]any{"host": "127.0.0.1", "port": 18522, "user": "backup", "password": nasPassword, "path": "passify"}
	var refused struct{ Error struct{ Code string } }
	if code := d.call("POST", "/api/v1/storage", map[string]any{"name": "NAS", "type": "sftp", "sftp": sftp}, &refused); code != 409 || refused.Error.Code != "host_key_unconfirmed" {
		t.Fatalf("an unconfirmed host key: %d %+v", code, refused)
	}
	sftp["hostKey"] = key.HostKey
	sftp["password"] = "wrong"
	var denied struct{ Error struct{ Message string } }
	if d.call("POST", "/api/v1/storage/test", map[string]any{"name": "NAS", "type": "sftp", "sftp": sftp}, &denied); !strings.Contains(denied.Error.Message, "refused the user") {
		t.Errorf("a wrong password: %+v", denied)
	}
	sftp["password"] = nasPassword
	nas := location(map[string]any{"name": "NAS", "type": "sftp", "sftp": sftp})
	bucket := location(map[string]any{"name": "Bucket", "endpoint": "http://127.0.0.1:" + s.bucketPort, "region": "us-east-1", "bucket": "backups",
		"prefix": "passify", "accessKeyId": "GK" + strings.Repeat("12", 12), "secretAccessKey": strings.Repeat("cd", 32)})
	docker(t, "exec", "-u", "backup", s.nas, "mkdir", "-p", "/config/share")
	dir, remount := s.mount(t)
	share := location(map[string]any{"name": "Share", "type": "folder", "folder": map[string]any{"path": dir}})

	d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil)
	var db created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "db", "deploy": true,
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine", "database": "app"}}}, &db)
	d.wait(db.Operation, "succeeded")
	sql := func(database, q string) string {
		t.Helper()
		id := docker(t, "ps", "-q", "--filter", "label="+engine.LabelService+"="+db.Service.ID)
		return docker(t, "exec", id, "sh", "-c", `psql -U "$POSTGRES_USER" -d `+database+` -Atc "`+q+`"`)
	}
	sql("app", "create table notes as select n, md5(n::text) as body from generate_series(1, 20000) n")

	targets := []map[string]any{{"storage": nas, "keepDays": 30}, {"storage": bucket, "keepDays": 30}, {"storage": share, "keepDays": 30}}
	if code := d.call("PUT", "/api/v1/backups/apps", map[string]any{"local": true, "keepLocal": 3, "targets": targets}, nil); code != 200 {
		t.Fatalf("targets: %d", code)
	}
	if code := d.call("PUT", "/api/v1/backups/apps/services/"+db.Service.ID, map[string]any{"enabled": true, "hour": 3, "databases": []string{"app"}}, nil); code != 200 {
		t.Fatalf("policy: %d", code)
	}
	run := func() {
		t.Helper()
		if code := d.call("POST", "/api/v1/backups/run", map[string]any{"kind": "apps"}, nil); code >= 300 {
			t.Fatalf("run: %d", code)
		}
	}
	run()
	first := d.backupRun(t, "succeeded")
	if len(first.Items) != 1 || storedIn(first.Items[0]) != "NAS Bucket Share" {
		t.Fatalf("first backup %+v", first.Items)
	}

	// The NAS is off (and with it the mounted share): the bucket still
	// gets its copy.
	docker(t, "stop", "-t", "1", s.nas)
	time.Sleep(time.Second) // runs are named by the second
	run()
	second := d.backupRun(t, "partial")
	if second.ID == first.ID || !strings.Contains(storedIn(second.Items[0]), "Bucket") || strings.Contains(storedIn(second.Items[0]), "NAS") {
		t.Fatalf("with the NAS off %+v", second.Items)
	}
	t.Logf("with the NAS off: %s", second.Error)

	docker(t, "start", s.nas)
	for i := 0; d.call("POST", "/api/v1/storage/hostkey", map[string]any{"host": "127.0.0.1", "port": 18522}, nil) != 200; i++ {
		if i == 60 {
			t.Fatal("the NAS stand-in never came back")
		}
		time.Sleep(time.Second)
	}
	time.Sleep(3 * time.Second)
	remount()
	if code := d.call("POST", "/api/v1/backups/copies/retry", map[string]any{}, nil); code != 202 {
		t.Fatalf("retry: %d", code)
	}
	if r := d.backupRun(t, "succeeded"); r.ID != second.ID || storedIn(r.Items[0]) != "NAS Bucket Share" {
		t.Fatalf("after the NAS came back %+v", r)
	}

	// Lose everything on this server.
	if err := os.RemoveAll(filepath.Join(d.dir, "backups", "apps")); err != nil {
		t.Fatal(err)
	}
	sql("app", "drop table notes")
	restore := func(body map[string]any, from, log string) {
		t.Helper()
		body["run"], body["file"], body["service"], body["from"] = second.ID, second.Items[0].Name, db.Service.ID, from
		var op store.Operation
		if code := d.call("POST", "/api/v1/backups/restore", body, &op); code != 202 {
			t.Fatalf("restore: %d", code)
		}
		d.wait(op, "succeeded")
		var logs any
		d.call("GET", "/api/v1/operations/"+op.ID+"/logs", nil, &logs)
		if !strings.Contains(fmt.Sprint(logs), "reading the copy from "+log) {
			t.Errorf("restored from elsewhere than %s: %v", log, logs)
		}
	}
	const sum = "select count(*), md5(string_agg(body, '' order by n)) from notes"
	restore(map[string]any{"database": "app"}, "", "NAS")
	want := sql("app", sum)
	if !strings.HasPrefix(want, "20000|") {
		t.Fatalf("restored from the NAS: %s", want)
	}
	for name, from := range map[string]string{"Bucket": bucket, "Share": share} {
		db := "from_" + strings.ToLower(name)
		restore(map[string]any{"database": db, "newDatabase": true}, from, name)
		if got := sql(db, sum); got != want {
			t.Errorf("restored from %s: %s, want %s", name, got, want)
		}
	}

	// The restore drill passes, reading and comparing every place.
	if code := d.call("POST", "/api/v1/backups/drills/run", nil, nil); code >= 300 {
		t.Fatalf("drill: %d", code)
	}
	var drills struct{ Drills []backup.Drill }
	for range 240 {
		d.call("GET", "/api/v1/backups/drills", nil, &drills)
		if len(drills.Drills) > 0 && drills.Drills[0].State != "running" {
			break
		}
		sleepQuarter()
	}
	if len(drills.Drills) != 1 || drills.Drills[0].State != "passed" || len(drills.Drills[0].Copies) != 3 {
		t.Fatalf("drill %+v", drills.Drills)
	}
	for _, c := range drills.Drills[0].Copies {
		if c.State != "passed" || c.Files != 2 || c.Sample == "" {
			t.Errorf("copies in %s: %+v", c.Name, c)
		}
	}
}
