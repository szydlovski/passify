package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRemoveFolders(t *testing.T) {
	e, _ := testEngine(t, Config{DataDir: t.TempDir()})
	ctx := context.Background()
	put := func(id string, names ...string) string {
		root := filepath.Join(e.cfg.DataDir, "compose", id)
		for _, n := range names {
			p := filepath.Join(root, n)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	has := func(root string, want bool, names ...string) {
		t.Helper()
		for _, n := range names {
			if got := fileExists(filepath.Join(root, n)); got != want {
				t.Errorf("%s/%s: there %v, want %v", filepath.Base(root), n, got, want)
			}
		}
	}
	made := []string{"docker-compose.yml", ".env", "passify.override.json"}

	plain := put("svc_plain", made...)
	e.sweepFolders(ctx)
	has(plain, false, "")

	data := put("svc_data", append(made, "data/db", "data/.env")...)
	e.removeFolders(ctx, "svc_data", false)
	has(data, false, ".env", "passify.override.json")
	has(data, true, "docker-compose.yml", "data/db", "data/.env")
	e.removeFolders(ctx, "svc_data", true)
	has(data, false, "")

	for id, own := range map[string]string{"svc_git": "", "svc_gitdata": "repo/deploy/data/file"} {
		root := put(id, "passify.override.json", "repo/deploy/compose.yml", "repo/.gitignore")
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@b"}, args...)...)
			cmd.Dir = filepath.Join(root, "repo")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		git("init", "-q")
		git("add", ".")
		git("commit", "-qm", "x")
		put(id, "repo/deploy/.env")
		if own != "" {
			put(id, own)
		}
		e.removeFolders(ctx, id, false)
		has(root, false, "repo/deploy/.env")
		has(root, own != "", "repo/deploy/compose.yml")
	}
}
