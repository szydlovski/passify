package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testFile = "apps/20261210-030000/pg-a.b.c-db.dump.pfyb"

func localFile(t *testing.T, size int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.pfyb")
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i * 7 >> 3)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// targetRoundTrip puts, lists, reads and deletes a file.
func targetRoundTrip(t *testing.T, tg target, size int) {
	t.Helper()
	ctx := context.Background()
	src := localFile(t, size)
	if err := tg.Put(ctx, testFile, src); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := tg.Put(ctx, testFile, src); err != nil {
		t.Fatalf("put over it: %v", err)
	}
	objs, err := tg.List(ctx)
	if err != nil || len(objs) != 1 || objs[0].Key != testFile || objs[0].Size != int64(size) || objs[0].LastModified.IsZero() {
		t.Fatalf("list %+v %v", objs, err)
	}
	rc, err := tg.Open(ctx, testFile)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	want, _ := os.ReadFile(src)
	if err != nil || string(got) != string(want) {
		t.Fatalf("read back %d of %d bytes: %v", len(got), len(want), err)
	}
	for range 2 {
		if err := tg.Delete(ctx, testFile); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	if _, err := tg.Open(ctx, testFile); !errors.Is(err, errNotThere) {
		t.Fatalf("open a deleted file: %v", err)
	}
	if err := tg.Check(ctx); err != nil {
		t.Fatalf("check: %v", err)
	}
	if objs, err := tg.List(ctx); err != nil || len(objs) != 0 {
		t.Fatalf("left behind: %v %v", objs, err)
	}
}

func markedFolder(t *testing.T, root string, sameDisk bool) *folderTarget {
	t.Helper()
	tg := newFolder(FolderConfig{Path: root, SameDisk: sameDisk}, "")
	tg.stall = 20 * time.Second
	if err := tg.prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	return tg
}

func TestFolderTarget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	tg := markedFolder(t, root, true)
	targetRoundTrip(t, tg, 40<<20)
	if ents, _ := os.ReadDir(filepath.Join(root, "apps")); len(ents) != 0 {
		t.Errorf("empty run folder left behind")
	}
	if err := tg.Put(context.Background(), "../x", localFile(t, 1)); err == nil {
		t.Error("wrote outside the folder")
	}
}

func TestFolderNotMounted(t *testing.T) {
	ctx := context.Background()
	root, src := t.TempDir(), localFile(t, 10)
	want := func(what string, tg *folderTarget, code string) {
		t.Helper()
		if err := tg.Put(ctx, testFile, src); errCode(err) != code {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := os.Stat(filepath.Join(root, "apps")); err == nil {
			t.Errorf("%s: wrote anyway", what)
		}
	}
	want("no marker", newFolder(FolderConfig{Path: root, SameDisk: true}, ""), codeNotMounted)
	want("no folder", newFolder(FolderConfig{Path: root + "/gone", SameDisk: true}, ""), codeNotMounted)
	markedFolder(t, root, true)
	// The marker alone isn't enough: someone may copy the whole folder.
	want("own disk", newFolder(FolderConfig{Path: root}, filepath.Dir(root)), codeNotMounted)
}

func TestFolderHanging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	tg := markedFolder(t, root, true)
	// Opening a pipe nobody writes to blocks like a dead share.
	dir := filepath.Join(root, filepath.Dir(testFile))
	os.MkdirAll(dir, 0o700)
	if err := syscall.Mkfifo(filepath.Join(root, testFile), 0o600); err != nil {
		t.Fatal(err)
	}
	tg.stall = time.Second
	start := time.Now()
	_, err := tg.Open(ctx, testFile)
	if errCode(err) != codeUnreachable || !errors.Is(err, errStalled) || time.Since(start) > 10*time.Second {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
	// Stopped by hand, it ends at once too.
	tg.stall = time.Minute
	c, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := tg.Open(c, testFile); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	// A folder with a helper that can't be ended is left alone.
	stuck.Lock()
	stuck.since[root] = time.Now()
	stuck.Unlock()
	if _, err := tg.List(ctx); errCode(err) != codeUnreachable || !strings.Contains(err.Error(), "has not answered since") {
		t.Fatal(err)
	}
	stuck.Lock()
	delete(stuck.since, root)
	stuck.Unlock()
}

// Reads that pause (a restore feeding a database) are no hang; a helper
// that dies halfway is an error, not a short file.
func TestFolderReading(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tg := markedFolder(t, t.TempDir(), true)
	if err := tg.Put(ctx, testFile, localFile(t, 8<<20)); err != nil {
		t.Fatal(err)
	}
	// Well above a second: that long a helper built with the race detector
	// takes to exit.
	tg.stall = 3 * time.Second
	rc, err := tg.Open(ctx, testFile)
	if err != nil {
		t.Fatal(err)
	}
	io.CopyN(io.Discard, rc, 1<<20)
	time.Sleep(3500 * time.Millisecond)
	if n, err := io.Copy(io.Discard, rc); err != nil || n != 7<<20 {
		t.Fatalf("%d %v", n, err)
	}
	rc.Close()
	tg.stall = 20 * time.Second
	rc, _ = tg.Open(ctx, testFile)
	io.CopyN(io.Discard, rc, 1<<20)
	rc.(*watchedBody).r.(*helperFile).h.cmd.Process.Kill()
	if _, err := io.Copy(io.Discard, rc); err == nil {
		t.Fatal("a cut file read as whole")
	}
	rc.Close()
}

// tmpfs mounts a small file system; that needs root, which the container
// tests have.
func tmpfs(t *testing.T, opts string) string {
	t.Helper()
	dir := t.TempDir()
	if os.Geteuid() != 0 {
		t.Skip("mounting needs root")
	}
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", opts, "tmpfs", dir).CombinedOutput(); err != nil {
		t.Skipf("can't mount here: %s", out)
	}
	t.Cleanup(func() { exec.Command("umount", "-l", dir).Run() })
	return dir
}

func TestFolderFullAndReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := tmpfs(t, "size=4m")
	tg := markedFolder(t, root, false)
	if err := tg.Put(ctx, testFile, localFile(t, 2<<20)); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(testFile, "1210", "1211", 1)
	if err := tg.Put(ctx, other, localFile(t, 3<<20)); errCode(err) != codeFull || !strings.Contains(err.Error(), "needs 3.0 MB") {
		t.Fatal(err)
	}
	// Full although it looked free: someone else writes too.
	if _, err := putFile(helperRequest{Root: root + "/apps/..", Source: "/dev/zero"}, filepath.Join(root, other), io.Discard); errCode(err) != codeFull {
		t.Fatal(err)
	}
	if objs, err := tg.List(ctx); err != nil || len(objs) != 1 || objs[0].Size != 2<<20 {
		t.Fatalf("%v %v", objs, err)
	}
	if out, err := exec.Command("mount", "-o", "remount,ro", root).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	if err := tg.Put(ctx, other, localFile(t, 10)); errCode(err) != codeDenied || !strings.Contains(err.Error(), "read-only") {
		t.Fatal(err)
	}
	// Unmounted: the empty folder underneath must stay empty.
	exec.Command("umount", root).Run()
	if err := tg.Put(ctx, other, localFile(t, 10)); errCode(err) != codeNotMounted {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("wrote below the mount: %v", ents)
	}
}

// A share whose server died keeps programs inside the kernel, where nothing
// can end them. Everything else must go on, and the share must work again
// once it is back.
func TestFolderOnDeadShare(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sshfs"); err != nil || os.Geteuid() != 0 {
		t.Skip("needs root and sshfs")
	}
	ctx := context.Background()
	s := startSSH(t)
	signer, pemKey := newKey(t)
	s.set(func() { s.userKey = signer.PublicKey() })
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(pemKey), 0o600); err != nil {
		t.Fatal(err)
	}
	remote, root := t.TempDir(), t.TempDir()
	sshfs := exec.Command("sshfs", "-f", "-p", strconv.Itoa(s.addr.Port), "-o", "StrictHostKeyChecking=no,UserKnownHostsFile=/dev/null,IdentityFile="+key,
		"backup@127.0.0.1:"+remote, root)
	if err := sshfs.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sshfs.Process.Signal(syscall.SIGCONT)
		exec.Command("umount", "-l", root).Run()
		sshfs.Process.Kill()
		sshfs.Wait()
	})
	for i := 0; sameDisk(root, filepath.Dir(root)); i++ {
		if i == 50 {
			t.Skip("can't mount here")
		}
		time.Sleep(100 * time.Millisecond)
	}
	tg := markedFolder(t, root, false)
	targetRoundTrip(t, tg, 3<<20)

	sshfs.Process.Signal(syscall.SIGSTOP)
	tg.stall = time.Second
	src := localFile(t, 3<<20)
	start := time.Now()
	if err := tg.Put(ctx, testFile, src); errCode(err) != codeUnreachable {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("held up for %s", time.Since(start))
	}
	time.Sleep(3 * time.Second)
	stuck.Lock()
	_, bad := stuck.since[root]
	stuck.Unlock()
	t.Logf("helper stuck in the kernel: %v", bad)
	start = time.Now()
	if err := tg.Put(ctx, testFile, src); errCode(err) != codeUnreachable || bad && time.Since(start) > 500*time.Millisecond {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}

	sshfs.Process.Signal(syscall.SIGCONT)
	tg.stall = 20 * time.Second
	eventually(t, "the share to work again", func() bool { return tg.Put(ctx, testFile, src) == nil })
}

// A file that isn't as long as the server said is no copy.
func TestFolderCopyWrongSize(t *testing.T) {
	p := filepath.Join(t.TempDir(), "copy")
	_, err := putFile(helperRequest{Root: filepath.Dir(p), Source: "/proc/version"}, p, io.Discard) // says it is empty, and isn't
	if err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("taken: %v", err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Error("the bad copy stays")
	}
}
