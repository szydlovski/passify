package engine

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/sqlitefile"
)

// linuxBuild builds a package for the Docker server's Linux.
func linuxBuild(t *testing.T, pkg string) string {
	t.Helper()
	arch, err := exec.Command("docker", "version", "--format", "{{.Server.Arch}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "program")
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+strings.TrimSpace(string(arch)))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v %s", pkg, err, b)
	}
	return out
}

// An app keeps writing to its SQLite database while it is backed up: every
// copy is whole, the app never fails, and a restore brings the copy back
// with its owner and without the files next to it changing.
func TestDrillSQLite(t *testing.T) {
	e := dockerEngine(t)
	image(t, volumeHelperImage)
	ctx := context.Background()
	self := linuxBuild(t, "passify/cmd/passifyd")
	old := openSelf
	openSelf = func() (*os.File, error) { return os.Open(self) }
	defer func() { openSelf = old }()
	writer, err := os.Open(linuxBuild(t, "./testdata/sqlitewriter"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	vol, app := "passify-test-"+strings.ToLower(secret.Token(6)), "passify-test-"+strings.ToLower(secret.Token(6))
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sh := func(script string) string {
		t.Helper()
		return docker("run", "--rm", "--network", "none", "-v", vol+":/v", volumeHelperImage, "sh", "-c", script)
	}
	t.Cleanup(func() {
		exec.Command("docker", "rm", "-f", app).Run()
		exec.Command("docker", "volume", "rm", "-f", vol).Run()
	})
	sh(`mkdir "/v/my data" /v/uploads && echo song > /v/uploads/a.mp3 && echo no > /v/not-a.db && chown -R 1000:1000 /v`)
	run := exec.Command("docker", "run", "-i", "--name", app, "--user", "1000:1000", "--network", "none", "-v", vol+":/v", volumeHelperImage,
		"sh", "-c", `cat > /v/w && chmod 755 /v/w && exec /v/w "/v/my data/songs.db"`)
	run.Stdin = writer
	var appOut bytes.Buffer
	run.Stdout, run.Stderr = &appOut, &appOut
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	var files []SQLiteFile
	for i := 0; i < 60 && len(files) == 0; i++ {
		time.Sleep(500 * time.Millisecond)
		if files, err = e.FindSQLite(ctx, "", vol); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) != 1 || files[0].Path != "my data/songs.db" || files[0].Size == 0 {
		t.Fatalf("found %+v; app: %s", files, appOut.String())
	}
	path := files[0].Path
	var last bytes.Buffer
	var rows int64
	for range 5 {
		last.Reset()
		if err := e.DumpSQLite(ctx, "", vol, path, &last); err != nil {
			t.Fatal(err)
		}
		c, err := sqlitefile.Check(ctx, bytes.NewReader(last.Bytes()), t.TempDir())
		if err != nil || c.Tables != 2 || c.Rows%2 != 0 || c.Rows <= rows {
			t.Fatalf("after %d rows: %+v %v", rows, c, err)
		}
		rows = c.Rows
	}
	if err := e.RestoreSQLite(ctx, "", vol, path, bytes.NewReader(last.Bytes())); err == nil || !strings.Contains(err.Error(), "stop the service") {
		t.Fatalf("restored under a running app: %v", err)
	}
	docker("stop", "-t", "10", app)
	if err := run.Wait(); err != nil || !strings.Contains(appOut.String(), "rows ") {
		t.Fatalf("the app failed while it was backed up: %v %s", err, appOut.String())
	}

	// A stopped app's database can be copied too, and leaves nothing there
	// that the app can't write.
	if err := e.DumpSQLite(ctx, "", vol, path, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if bad := sh(`find /v ! -user 1000`); bad != "" {
		t.Fatalf("not the app's anymore: %s", bad)
	}
	if err := e.DumpSQLite(ctx, "", vol, "missing.db", &bytes.Buffer{}); err == nil {
		t.Fatal("copied a missing file")
	}
	if err := e.DumpSQLite(ctx, "", vol, "not-a.db", &bytes.Buffer{}); err == nil {
		t.Fatal("copied something else")
	}

	before := sh(`cat "/v/my data/songs.db" | sha256sum`)
	if err := e.RestoreSQLite(ctx, "", vol, path, bytes.NewReader(last.Bytes()[:last.Len()/2])); err == nil {
		t.Fatal("restored half a backup")
	}
	if now := sh(`cat "/v/my data/songs.db" | sha256sum`); now != before {
		t.Fatal("a failed restore changed the database")
	}
	sh(`echo stale > "/v/my data/songs.db-wal"`)
	if err := e.RestoreSQLite(ctx, "", vol, path, bytes.NewReader(last.Bytes())); err != nil {
		t.Fatal(err)
	}
	if got := sh(`cd "/v/my data" && ls -A && stat -c %u songs.db && cat /v/uploads/a.mp3`); got != "songs.db\n1000\nsong" {
		t.Fatalf("after the restore: %q", got)
	}
	var again bytes.Buffer
	if err := e.DumpSQLite(ctx, "", vol, path, &again); err != nil {
		t.Fatal(err)
	}
	if c, err := sqlitefile.Check(ctx, &again, t.TempDir()); err != nil || c.Rows != rows {
		t.Fatalf("restored %+v, want %d rows: %v", c, rows, err)
	}
}
