package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type entry struct {
	name, body, link string
	typ              byte
	mode             int64
}

func tarGz(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body)), Linkname: e.link}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// An upload is unpacked inside its folder only: names that climb out,
// absolute names and links don't reach anything outside, .git is left
// out, and only the executable bit of a mode survives.
func TestUploadStaysInItsFolder(t *testing.T) {
	e, _ := testEngine(t, Config{})
	id, size, err := e.SaveUpload(bytes.NewReader(tarGz(t,
		entry{name: "./index.html", body: "hi"},
		entry{name: "../../escape.txt", body: "out"},
		entry{name: "/etc/abs.txt", body: "abs"},
		entry{name: "a/../../../b.txt", body: "b"},
		entry{name: "run.sh", body: "#!/bin/sh", mode: 0o4755},
		entry{name: "link", typ: tar.TypeSymlink, link: "/etc/passwd"},
		entry{name: "hard", typ: tar.TypeLink, link: "/etc/passwd"},
		entry{name: ".git/config", body: "[core]"},
		entry{name: "sub", typ: tar.TypeDir, mode: 0o755},
	)))
	if err != nil || size == 0 {
		t.Fatal(id, size, err)
	}
	if _, ok := UploadID(UploadPrefix + id); !ok {
		t.Fatalf("id %q is not an upload id", id)
	}
	if fi, _ := os.Stat(e.uploadPath(id)); fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("upload readable by others: %v", fi.Mode())
	}

	root := t.TempDir()
	dst := filepath.Join(root, "site")
	if err := e.extractUpload(id, dst); err != nil {
		t.Fatal(err)
	}
	var got []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		rel, _ := filepath.Rel(root, p)
		if !fi.IsDir() {
			got = append(got, rel)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			t.Errorf("link written: %s", rel)
		}
		return nil
	})
	want := "site/b.txt site/escape.txt site/etc/abs.txt site/index.html site/run.sh"
	if strings.Join(got, " ") != want {
		t.Fatalf("files = %v\nwant    %s", got, want)
	}
	if fi, _ := os.Stat(filepath.Join(dst, "run.sh")); fi.Mode().Perm() != 0o755 {
		t.Fatalf("run.sh mode = %v (setuid must not survive)", fi.Mode())
	}

	if b, err := e.UploadFile(id, "index.html"); err != nil || string(b) != "hi" {
		t.Fatalf("UploadFile = %q, %v", b, err)
	}
	if _, err := e.UploadFile(id, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := e.UploadFile("../../passify", "x"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("id outside uploads: %v", err)
	}
}

func TestUploadIsChecked(t *testing.T) {
	e, _ := testEngine(t, Config{})
	if _, _, err := e.SaveUpload(strings.NewReader("not gzip")); err == nil || !strings.Contains(err.Error(), "not a .tar.gz") {
		t.Fatalf("garbage accepted: %v", err)
	}
	// A header that claims more than an upload may unpack to is refused
	// before anything is read.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644, Size: maxUploadBytes + 1})
	_ = tw.Flush()
	_ = gz.Close()
	if _, _, err := e.SaveUpload(&buf); err == nil || !strings.Contains(err.Error(), "unpacks to more than") {
		t.Fatalf("bomb accepted: %v", err)
	}
	if err := e.extractUpload("0123456789abcdef01234567", t.TempDir()); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("missing upload: %v", err)
	}
	// Nothing half-written stays behind.
	entries, _ := os.ReadDir(e.uploadsDir())
	if len(entries) != 0 {
		t.Fatalf("left in uploads: %v", entries)
	}
}

func TestPruneUploads(t *testing.T) {
	e, _ := testEngine(t, Config{})
	a, _, _ := e.SaveUpload(bytes.NewReader(tarGz(t, entry{name: "a", body: "a"})))
	b, _, _ := e.SaveUpload(bytes.NewReader(tarGz(t, entry{name: "b", body: "b"})))
	c, _, _ := e.SaveUpload(bytes.NewReader(tarGz(t, entry{name: "c", body: "c"})))
	old := time.Now().Add(-48 * time.Hour)
	for _, id := range []string{a, b} {
		_ = os.Chtimes(e.uploadPath(id), old, old)
	}
	if n := e.PruneUploads(map[string]bool{a: true}, 24*time.Hour); n != 1 {
		t.Fatalf("pruned %d, want 1", n)
	}
	for id, want := range map[string]bool{a: true, b: false, c: true} {
		if _, err := os.Stat(e.uploadPath(id)); (err == nil) != want {
			t.Errorf("%s kept = %v, want %v", id, err == nil, want)
		}
	}
}

func TestSQLString(t *testing.T) {
	for in, want := range map[string]string{
		"plain":          `'plain'`,
		`it's`:           `'it\'s'`,
		`back\slash`:     `'back\\slash'`,
		`\'; DROP x; --`: `'\\\'; DROP x; --'`,
	} {
		if got := sqlString(in); got != want {
			t.Errorf("sqlString(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestPlainFilesAndStackFiles(t *testing.T) {
	dir := t.TempDir()
	if plainFiles(dir) {
		t.Fatal("empty folder is a finished site")
	}
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "passify.json"), []byte("{}"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".passifyignore"), []byte("x"), 0o644)
	if !plainFiles(dir) {
		t.Fatal("index.html alone needs no build")
	}
	dropStackFiles(dir)
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("stack files published with the site: %v", entries)
	}
	_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0o644)
	if plainFiles(dir) {
		t.Fatal("package.json next to index.html: needs a build")
	}
}

func TestSizesAndPaths(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KB", 5 << 20: "5.0 MB", 3 << 30: "3.0 GB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %s, want %s", n, got, want)
		}
	}
	for p, want := range map[string][2]string{"/a/b/c.txt": {"/a/b", "c.txt"}, "/c.txt": {"/", "c.txt"}, "c.txt": {"/", "c.txt"}} {
		if d, f := splitPath(p); d != want[0] || f != want[1] {
			t.Errorf("splitPath(%s) = %s %s", p, d, f)
		}
	}
}

func TestUploadWarnsAboutEnvAndDeps(t *testing.T) {
	e, _ := testEngine(t, Config{})
	_, _, warns, err := e.SaveUploadChecked(bytes.NewReader(tarGz(t,
		entry{name: "index.js", body: "x"}, entry{name: ".env.local", body: "SECRET=1"},
		entry{name: ".env.example", body: "SECRET="}, entry{name: "node_modules/a/b.js", body: "x"})))
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 2 || !strings.Contains(warns[0], ".env.local") || strings.Contains(warns[0], ".env.example") || !strings.Contains(warns[1], "node_modules") {
		t.Fatalf("warnings %q", warns)
	}
	if _, _, warns, _ := e.SaveUploadChecked(bytes.NewReader(tarGz(t, entry{name: "a", body: "a"}))); len(warns) != 0 {
		t.Fatalf("clean upload warned: %q", warns)
	}
}
