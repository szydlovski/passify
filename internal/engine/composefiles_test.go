package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Files that Docker Compose accepts, with a variable where it checks the
// value itself.
func TestComposeCheckVariablesAnywhere(t *testing.T) {
	needComposeCLI(t)
	all := composeListsFiles(t.Context())
	for name, file := range map[string]string{
		"pull_policy": "services: {web: {image: nginx, pull_policy: \"${PULL_POLICY:-always}\"}}\n",
		"include":     "include: [\"${DB:-pg}.yml\"]\nservices: {web: {image: nginx}}\n",
		"extends":     "services: {web: {extends: {file: \"${EV:-pg}.yml\", service: db}}}\n",
		"swappiness":  "services: {web: {image: nginx, mem_swappiness: \"${SW:-10}\"}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := filepath.Join(dir, "docker-compose.yml")
			writeTree(t, dir, map[string]string{"docker-compose.yml": file, "pg.yml": "services: {db: {image: postgres}}\n"})
			_, err := checkComposeFile(t.Context(), dir, f, "x", nil)
			if err != nil && !all && (name == "include" || name == "extends") {
				return // this Docker Compose can't say which files those name
			}
			if err != nil {
				t.Error(err)
			}
			// Such a value doesn't hide a file outside the checkout.
			for _, key := range []string{"env_file", "label_file"} {
				writeTree(t, dir, map[string]string{"o.yml": "services: {web: {image: nginx, pull_policy: \"${P:-always}\", " + key + ": [/etc/hostname]}}\n"})
				if got, err := checkComposeFile(t.Context(), dir, filepath.Join(dir, "o.yml"), "x", nil); err == nil && len(got) == 0 {
					t.Errorf("%s outside the checkout passes", key)
				}
			}
		})
	}
}

// A file that could name an env file in a way that isn't seen doesn't count
// as one that names none.
func TestNoFileLists(t *testing.T) {
	f := filepath.Join(t.TempDir(), "c.yml")
	for text, want := range map[string]bool{
		"services: {a: {image: x, pull_policy: \"${P:-always}\"}}": true,
		"services: {a: {image: x, env_file: a}}":                   false,
		"services: {a: {image: x, \"env\\x5ffile\": a}}":           false,
		"services: {a: {image: x, ? !!binary ZW52X2ZpbGU= : a}}":   false,
		"include: [b.yml]": false,
		"s\x00e\x00r\x00v\x00i\x00c\x00e\x00s\x00:\x00": false,
	} {
		if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := noFileLists(f); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

// A copy of the checked file runs as the file itself does.
func TestCheckedCopyWithoutAProfile(t *testing.T) {
	needComposeCLI(t)
	dir := t.TempDir()
	f, c := filepath.Join(dir, "docker-compose.yml"), filepath.Join(dir, "copy.json")
	writeTree(t, dir, map[string]string{"docker-compose.yml": `services:
  web:
    image: nginx
    depends_on: {db: {condition: service_started, required: false}, cache: {condition: service_started}}
  cache: {image: redis}
  db: {image: postgres, profiles: [own]}
`})
	raw, err := composeConfig(t.Context(), dir, f, "p", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := checkedCopy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeNew(c, b); err != nil {
		t.Fatal(err)
	}
	out, err := composeRead(t.Context(), dir, nil, "-p", "p", "-f", c, "--project-directory", dir, "config")
	if err != nil || !strings.Contains(string(out), "cache:\n        condition") {
		t.Errorf("%v\n%s", err, out)
	}
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// What a deploy reads can't be where the stack writes.
func TestComposeWritableMounts(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "deploy")
	writeTree(t, repo, map[string]string{"deploy/data/x/y": "", "deploy/conf/a": "", "deploy/passify.override.json": "", ".git/HEAD": "", "deploy/.git/HEAD": ""})
	for link, to := range map[string]string{"self": ".", "viadata": "data/x", "git": "../.git"} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	bind := func(src string, ro bool) string {
		s := `{"type":"bind","source":"` + filepath.Join(dir, src) + `","target":"/x"`
		if ro {
			s += `,"read_only":true`
		}
		return s + "}"
	}
	const rw, ro = false, true
	for _, c := range []struct {
		name, volumes, more, want string
		running                   []string
	}{
		{name: "a folder", volumes: bind("data", rw) + "," + bind("conf", ro)},
		{name: "a folder twice", volumes: bind("data", rw) + "," + bind("data", ro)},
		{name: "everything, read-only", volumes: bind("", ro)},
		{name: ".env", volumes: bind(".env", rw)},
		{name: "built from the folder it writes to", volumes: bind("data", rw), more: `,"build":{"context":"` + dir + `/data","dockerfile":"Dockerfile"}`},
		{name: "everything", volumes: bind("", rw), want: "the folder of the compose file"},
		{name: "everything through a link", volumes: bind("self", rw), want: "the folder of the compose file"},
		{name: "history", volumes: bind(".git/hooks", rw), want: ".git"},
		{name: "Passify's file", volumes: bind("passify.override.json", rw), want: "a file Passify wrote"},
		{name: "a folder in a writable one", volumes: bind("data", rw) + "," + bind("data/x", ro), want: "data/x is inside"},
		{name: "one that isn't there yet", volumes: bind("data", rw) + "," + bind("data/new/a", rw), want: "data/new/a is inside"},
		{name: "a link through a writable one", volumes: bind("data", rw) + "," + bind("viadata", ro), want: "viadata is inside"},
		{name: "in what runs now", volumes: bind("data/x", ro), running: []string{filepath.Join(dir, "data")}, want: "data/x is inside"},
		{name: "variables", volumes: bind("data", rw), more: `,"env_file":[{"path":"` + dir + `/data/a.env"}]`, want: "env_file"},
		{name: "labels", volumes: bind("data", rw), more: `,"label_file":["` + dir + `/data/a"]`, want: "label_file"},
		{name: "a build", volumes: bind("data", rw), more: `,"build":{"context":"` + dir + `/data/x"}`, want: "build context"},
		{name: "a job's", volumes: bind("conf", ro), more: `}},"jobs":{"j":{"volumes":[` + bind("", rw) + `]`, want: "job j: writable bind mount"},
		{name: "a secret", volumes: bind("data", rw), more: `}},"secrets":{"s":{"file":"` + dir + `/data/s"`, want: "secret s"},
	} {
		got, err := composeHostAccess([]byte(`{"services":{"a":{"volumes":[`+c.volumes+`]`+c.more+`}}}`), "p", stackPlace{dir: dir, repo: repo, writes: c.running})
		if s := strings.Join(got, "; "); err != nil || (c.want == "") != (s == "") || !strings.Contains(s, c.want) {
			t.Errorf("%s: got %q %v, want %q", c.name, s, err, c.want)
		}
	}
}

// An upload goes over what the stack left in its folder, links included.
func TestUploadDoesNotFollowLinks(t *testing.T) {
	e, _ := testEngine(t, Config{})
	outside, dst := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dst, "data")); err != nil {
		t.Fatal(err)
	}
	id, _, err := e.SaveUpload(strings.NewReader(string(tarGz(t, entry{name: "data/sub/a", body: "x"}))))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.extractUpload(id, dst); err == nil {
		t.Error("unpacked through a link")
	}
	if got, _ := os.ReadDir(outside); len(got) != 0 {
		t.Errorf("written outside: %v", got)
	}
}

// The files Passify writes replace a link instead of following it.
func TestWriteNewReplacesLinks(t *testing.T) {
	dir := t.TempDir()
	other, p := filepath.Join(dir, "other"), filepath.Join(dir, ".env")
	writeTree(t, dir, map[string]string{"other": "theirs"})
	if err := os.Symlink(other, p); err != nil {
		t.Fatal(err)
	}
	if err := writeEnvFile(p, map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); string(b) != "theirs" {
		t.Errorf("wrote through the link: %q", b)
	}
	if b, _ := os.ReadFile(p); string(b) != "A=1\n" {
		t.Errorf(".env is %q", b)
	}
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A checkout keeps its history, but nothing in .git that git would run.
// Files dropped from the repository go, and the stack's own stay.
func TestOwnGit(t *testing.T) {
	for name, c := range map[string]struct{ cut, packed, sha256, beside bool }{
		"plain": {}, "cut off": {cut: true}, "packed refs": {packed: true}, "sha256": {sha256: true}, "beside": {beside: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			src := t.TempDir()
			format := "sha1"
			if c.sha256 {
				format = "sha256"
			}
			testGit(t, src, "init", "-q", "-b", "main", "--object-format="+format)
			writeTree(t, src, map[string]string{"docker-compose.yml": "services: {}\n", "gone": "x", "old/gone": "x", "data/tracked": "1", "same": "s"})
			testGit(t, src, "add", "-A")
			testGit(t, src, "commit", "-q", "-m", "one")
			first := testGit(t, src, "rev-parse", "HEAD")

			root := t.TempDir()
			repo := filepath.Join(root, "repo")
			testGit(t, root, "clone", "-q", "--depth", "1", "file://"+src, repo)
			if c.packed {
				testGit(t, repo, "pack-refs", "--all")
			}
			ran := filepath.Join(root, "ran")
			writeTree(t, repo, map[string]string{".git/hooks/reference-transaction": "#!/bin/sh\ntouch " + ran + "\n", "data/own": "kept"})
			_ = os.Chmod(filepath.Join(repo, ".git/hooks/reference-transaction"), 0o755)
			testGit(t, repo, "config", "core.fsmonitor", "touch "+ran)
			_ = os.Remove(ran)
			if c.cut { // after it was moved aside
				if err := os.Rename(filepath.Join(repo, ".git"), filepath.Join(root, "passify.old-git")); err != nil {
					t.Fatal(err)
				}
			}
			if err := ownGit(ctx, root); err != nil {
				t.Fatal(err)
			}
			if got := testGit(t, repo, "rev-parse", "HEAD"); got != first {
				t.Errorf("HEAD is %s, want %s", got, first)
			}
			if got := testGit(t, repo, "status", "--porcelain"); got != "?? data/own" {
				t.Errorf("status %q", got)
			}

			writeTree(t, src, map[string]string{"new/run.sh": "#!/bin/sh\n", "data/tracked": "2"})
			_ = os.Chmod(filepath.Join(src, "new/run.sh"), 0o755)
			_ = os.Symlink("same", filepath.Join(src, "link"))
			testGit(t, src, "rm", "-q", "gone", "old/gone")
			testGit(t, src, "add", "-A")
			testGit(t, src, "commit", "-q", "-m", "two")
			testGit(t, repo, "remote", "set-url", "origin", "file://"+src)
			testGit(t, repo, "fetch", "-q", "--depth", "1", "origin", "main")
			outside := t.TempDir()
			if c.beside {
				// The stack put links where the commit has folders.
				if err := os.Symlink(outside, filepath.Join(repo, "new")); err != nil {
					t.Fatal(err)
				}
				if err := checkoutBeside(ctx, nil, nil, root, "FETCH_HEAD"); err != nil {
					t.Fatal(err)
				}
			} else {
				testGit(t, repo, "reset", "-q", "--hard", "FETCH_HEAD")
			}
			if got := testGit(t, repo, "status", "--porcelain"); got != "?? data/own" {
				t.Errorf("status after the update %q", got)
			}
			if fileExists(filepath.Join(repo, "old")) {
				t.Error("an empty folder stays")
			}
			if in, _ := os.ReadDir(outside); len(in) > 0 {
				t.Errorf("written through a link: %v", in)
			}
			if in, _ := filepath.Glob(filepath.Join(root, "passify.*")); len(in) > 0 {
				t.Errorf("left behind: %v", in)
			}
			if fileExists(ran) {
				t.Error("something from the old .git ran")
			}
		})
	}
}

// Deleting a stack keeps what it put in a submodule's place, and runs
// nothing from there.
func TestClearStackFolderSubmodule(t *testing.T) {
	root := t.TempDir()
	repo, sub := filepath.Join(root, "repo"), filepath.Join(root, "repo", "data", "x")
	writeTree(t, repo, map[string]string{"docker-compose.yml": "services: {}\n"})
	testGit(t, repo, "init", "-q")
	testGit(t, repo, "add", "-A")
	testGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,data/x")
	testGit(t, repo, "commit", "-q", "-m", "one")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	testGit(t, sub, "init", "-q")
	writeTree(t, sub, map[string]string{"own": "kept"})
	testGit(t, sub, "add", "-A")
	testGit(t, sub, "commit", "-q", "-m", "x")
	testGit(t, sub, "config", "core.fsmonitor", "touch "+ran+"; false")
	if err := clearStackFolder(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if fileExists(ran) {
		t.Error("ran what the stack's repository names")
	}
	if !fileExists(filepath.Join(sub, "own")) {
		t.Error("the stack's own file is gone")
	}
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := clearStackFolder(t.Context(), root); err != nil || fileExists(root) {
		t.Errorf("an unchanged checkout stays: %v", err)
	}
}

// The script finds a link anywhere on the way to a mounted path.
func TestLinkScript(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"repo/data/a b/c": "", "-n/f": ""})
	for link, to := range map[string]string{"repo/data/x": "/etc", "repo/data/gone": "/nowhere", "repo/self": "."} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.Replace(linkScript, "cd /stack", "cd '"+root+"'", 1)
	for path, linked := range map[string]bool{
		"repo/data/x": true, "repo/data/x/ssh": true, "repo/data/gone": true, "repo/self/data": true,
		"repo/data": false, "repo/data/a b/c": false, "repo/data/new/one": false, "-n/f": false, ".": false,
	} {
		out, err := exec.Command("sh", "-c", script, "sh", "repo", path).CombinedOutput()
		if err != nil || (string(out) == path) != linked || !linked && len(out) > 0 {
			t.Errorf("%s: %q %v", path, out, err)
		}
	}
}

// Docker Compose prints a $ in a path twice.
func TestComposeCheckDollarPaths(t *testing.T) {
	needComposeCLI(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "docker-compose.yml")
	writeTree(t, dir, map[string]string{"docker-compose.yml": "services: {a: {image: x, volumes: [\"./a$$b:/x\"]}}\n"})
	if err := os.Symlink("/etc", filepath.Join(dir, "a$b")); err != nil {
		t.Fatal(err)
	}
	if got, err := checkComposeFile(t.Context(), dir, f, "p", nil); err != nil || !strings.Contains(strings.Join(got, ""), "bind mount "+dir+"/a$b") {
		t.Errorf("%v %v", got, err)
	}
}
