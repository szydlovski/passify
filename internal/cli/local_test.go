package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"passify/internal/api"
	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/secret"
	"passify/internal/store"
)

// stackAPI is a Passify API with an engine (no Docker calls are made),
// signed in with the API token through the environment.
func stackAPI(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "master.key"))
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: dir}, st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(st, eng, nil, ops.NewHub(), nil, log, "tok_123", "").With(api.Options{})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	t.Setenv("PASSIFY_CONFIG", filepath.Join(dir, "cli.json"))
	t.Setenv("PASSIFY_SERVER", hs.URL)
	t.Setenv("PASSIFY_TOKEN", "tok_123")
}

func TestUpPlanApplyEnvRun(t *testing.T) {
	stackAPI(t)
	folder := filepath.Join(t.TempDir(), "My Shop")
	os.MkdirAll(filepath.Join(folder, "node_modules", "x"), 0o755)
	os.WriteFile(filepath.Join(folder, "node_modules", "x", "big.js"), []byte("nope"), 0o644)
	os.WriteFile(filepath.Join(folder, ".env"), []byte("SECRET=local"), 0o644)
	os.WriteFile(filepath.Join(folder, "passify.json"), []byte(`{
	  "services": {
	    "db": {"database": {"engine": "postgres", "version": "17"}},
	    "web": {"image": "nginx:1", "env": {"DATABASE_URL": "${{db.url}}", "GREETING": "hello world"},
	            "domains": [{"host": "", "port": 80}]}
	  }}`), 0o644)
	cwd, _ := os.Getwd()
	t.Cleanup(func() { os.Chdir(cwd) })
	os.Chdir(folder)

	out := run(t, newApp(nil), "link", "--create")
	if !strings.Contains(out, "Linked this folder to my-shop.production") {
		t.Fatalf("link: %s", out)
	}
	var errOut bytes.Buffer
	a := newApp(nil)
	a.err = &errOut
	run(t, a, "up", "--plan")
	if !strings.Contains(errOut.String(), "web") || !strings.Contains(errOut.String(), "create") {
		t.Fatalf("up --plan: %s", errOut.String())
	}

	run(t, newApp(nil), "stack", "apply", "--no-deploy", "--file", "passify.json")
	out = run(t, newApp(nil), "env", "pull", "--service", "web", "-")
	if !strings.Contains(out, `GREETING="hello world"`) || !strings.Contains(out, "DATABASE_URL=postgres://postgres:") {
		t.Fatalf("env pull: %s", out)
	}
	out = run(t, newApp(nil), "run", "--service", "web", "--", "sh", "-c", `printf '%s' "$GREETING"`)
	if out != "hello world" {
		t.Fatalf("run: %q", out)
	}
	if err := newApp(nil).main(context.Background(), []string{"run", "--service", "web", "--", "sh", "-c", "exit 3"}); err == nil {
		t.Fatal("exit code lost")
	}
	out = run(t, newApp(nil), "stack", "export")
	if !strings.Contains(out, "${{db.url}}") || strings.Contains(out, "hello world") {
		t.Fatalf("export: %s", out)
	}
	if out := run(t, newApp(nil), "templates"); !strings.Contains(out, "umami") {
		t.Fatalf("templates: %s", out)
	}
}

func TestPackFolder(t *testing.T) {
	root := t.TempDir()
	for f, c := range map[string]string{
		"src/app.js":          "x",
		"dist/out.js":         "built",
		"node_modules/a/b.js": "dep",
		".env":                "SECRET=1",
		".env.example":        "SECRET=",
		"logs/a.log":          "log",
		"docs/keep.log":       "keep",
		".passifyignore":      "dist/\n/logs\n",
		".git/config":         "x",
	} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(root, f), []byte(c), 0o644)
	}
	data, _, err := packFolder(root)
	if err != nil {
		t.Fatal(err)
	}
	gz, _ := gzip.NewReader(bytes.NewReader(data))
	tr := tar.NewReader(gz)
	var files []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			files = append(files, h.Name)
		}
	}
	sort.Strings(files)
	want := []string{".passifyignore", "docs/keep.log", "src/app.js"}
	if strings.Join(files, ",") != strings.Join(want, ",") {
		t.Fatalf("packed %v, want %v", files, want)
	}
	again, _, _ := packFolder(root)
	if !bytes.Equal(data, again) {
		t.Fatal("packing the same folder twice differs")
	}
}

func TestGuessStack(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "Dockerfile"), []byte("FROM x\nEXPOSE 3000\n"), 0o644)
	if s := string(guessStack(d, "p")); !strings.Contains(s, `"port": 3000`) {
		t.Fatal(s)
	}
	d = t.TempDir()
	os.WriteFile(filepath.Join(d, "index.html"), []byte("<h1>hi"), 0o644)
	if s := string(guessStack(d, "p")); !strings.Contains(s, `"static"`) {
		t.Fatal(s)
	}
	if q := dotenvQuote(`a "b" $c`); q != `"a \"b\" \$c"` {
		t.Fatal(q)
	}
}

// What a changed server leaves behind is said by every command that plans or
// applies a stack file.
func TestStackWarnings(t *testing.T) {
	f := newFakeAPI(t)
	const warning = "db is a database: it starts empty on node2."
	plan := `{"source":{},"inputs":[],"unmanaged":[],"changes":[{"service":"db","action":"update","fields":["server"],
		"plan":{"summary":"1 change(s). The service will be redeployed.","warnings":["` + warning + `"]}}]}`
	f.on("POST /projects/acme/environments/production/stack/plan", plan)
	f.on("POST /projects/acme/environments/production/stack/apply", `{"plan":`+plan+`,"deploying":[]}`)
	for _, sub := range []string{"plan", "apply"} {
		_, errOut, err := cli("stack", sub, "--project", "acme", "--env", "production")
		if err != nil {
			t.Fatal(err, errOut)
		}
		if !strings.Contains(errOut, warning) {
			t.Errorf("stack %s hides the warning:\n%s", sub, errOut)
		}
	}
}
