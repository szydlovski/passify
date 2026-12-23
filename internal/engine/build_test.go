package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// withRep runs fn as an operation and returns its error and log lines.
func withRep(t *testing.T, st *store.Store, fn func(ctx context.Context, rep *ops.Reporter) error) ([]string, error) {
	t.Helper()
	r := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	var jobErr error
	op, err := r.Start(context.Background(), ops.Request{ServiceID: "svc_build", Kind: "deploy"}, func(ctx context.Context, rep *ops.Reporter) error {
		jobErr = fn(ctx, rep)
		return jobErr
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	lines, _ := st.Logs(context.Background(), op.ID, 0)
	var log []string
	for _, l := range lines {
		log = append(log, l.Line)
	}
	return log, jobErr
}

// fakeDockerCLI puts a "docker" on PATH that records each call (one
// argument per line, calls separated by "--") and its environment, and
// runs script after that.
func fakeDockerCLI(t *testing.T, script string) (calls func() [][]string, envOf func(i int) string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker is a shell script")
	}
	bin := t.TempDir()
	logDir := t.TempDir()
	sh := `#!/bin/sh
n=$(ls "` + logDir + `" | grep -c '^args' )
for a in "$@"; do printf '%s\n' "$a"; done > "` + logDir + `/args$n"
env > "` + logDir + `/env$n"
[ -t 0 ] || cat > "` + logDir + `/stdin$n"
` + script + "\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	calls = func() [][]string {
		var out [][]string
		for i := 0; ; i++ {
			b, err := os.ReadFile(filepath.Join(logDir, "args"+itoa(i)))
			if err != nil {
				return out
			}
			out = append(out, strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"))
		}
	}
	envOf = func(i int) string {
		b, _ := os.ReadFile(filepath.Join(logDir, "env"+itoa(i)))
		return string(b)
	}
	return calls, envOf
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// apiWithImages is a Docker API that has every image.
func apiWithImages(t *testing.T) *client.Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json") {
			_, _ = io.WriteString(w, `{"Id":"sha256:abc","Config":{"WorkingDir":"/srv"}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/info") { // the older image store
			_, _ = io.WriteString(w, `{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","extfs"]]}`)
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	dc, err := client.New(client.WithHost("unix://"+sock), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return dc
}

func TestRepoURL(t *testing.T) {
	if got := repoURL("acme/web"); got != "https://github.com/acme/web.git" {
		t.Errorf("owner/name → %q", got)
	}
	for _, same := range []string{"https://gitlab.com/acme/web.git", "/srv/repos/web", "git@github.com:acme/web.git"} {
		if got := repoURL(same); got != same {
			t.Errorf("%q → %q", same, got)
		}
	}
	// owner/name that is also a folder here is the folder.
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("acme/web", 0o755); err != nil {
		t.Fatal(err)
	}
	if got := repoURL("acme/web"); got != "acme/web" {
		t.Errorf("local folder → %q", got)
	}
}

func TestGitEnvAuthenticatesGitHubOnly(t *testing.T) {
	e, _ := testEngine(t, Config{GitHubToken: "pat",
		GitHubTokens: func(_ context.Context, owner string) string {
			if owner == "acme" {
				return "app-token"
			}
			return ""
		}})
	ctx := context.Background()
	header := func(env []string) string {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "); ok {
				b, _ := base64.StdEncoding.DecodeString(v)
				return string(b)
			}
		}
		return ""
	}
	if got := header(e.gitEnv(ctx, "https://github.com/acme/web.git")); got != "x-access-token:app-token" {
		t.Errorf("installation token: %q", got)
	}
	if got := header(e.gitEnv(ctx, "https://github.com/other/web.git")); got != "x-access-token:pat" {
		t.Errorf("personal token fallback: %q", got)
	}
	env := e.gitEnv(ctx, "https://gitlab.com/acme/web.git")
	if !slices.Equal(env, []string{"GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never"}) {
		t.Errorf("a token went to another host: %v", env)
	}
	e.cfg.GitHubToken = ""
	if got := header(e.gitEnv(ctx, "https://github.com/other/web.git")); got != "" {
		t.Errorf("no token, yet a header: %q", got)
	}
}

func TestFetchSourceClonesTheBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	e, st := testEngine(t, Config{})
	repo := t.TempDir()
	gitIn := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	gitIn("init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("main"), 0o644)
	gitIn("add", "-A")
	gitIn("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "on main")
	gitIn("checkout", "-q", "-b", "next")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("next"), 0o644)
	gitIn("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qam", "on next")

	s := store.Service{ID: "svc_build"}
	var dir, sha string
	log, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) (err error) {
		dir, sha, err = e.fetchSource(ctx, rep, s, &spec.Git{Repo: repo, Branch: "next"})
		return err
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(log, "\n"))
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "next" || len(sha) != 40 {
		t.Fatalf("checkout has %q at %q", b, sha)
	}
	if !slices.ContainsFunc(log, func(l string) bool { return strings.Contains(l, "on next") }) {
		t.Errorf("log doesn't name the commit: %v", log)
	}
	// Older checkouts go; the newest stays.
	old := filepath.Join(e.cfg.DataDir, "src", s.ID, "op_old")
	_ = os.MkdirAll(old, 0o700)
	e.cleanSource(s, filepath.Base(dir))
	if _, err := os.Stat(old); err == nil {
		t.Error("an old checkout stayed")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Error("the current checkout went")
	}

	if _, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		_, _, err := e.fetchSource(ctx, rep, s, &spec.Git{Repo: repo, Branch: "gone"})
		return err
	}); err == nil {
		t.Error("a missing branch cloned")
	}
}

// Build args and secrets reach docker through its environment: their
// values are never on a command line another user could read.
func TestBuildImageKeepsValuesOffTheCommandLine(t *testing.T) {
	calls, envOf := fakeDockerCLI(t, "exit 0")
	e, st := testEngine(t, Config{})
	dir := t.TempDir()
	b := &spec.Build{Dockerfile: "deploy/Dockerfile", Context: "app", Target: "prod",
		Args:    map[string]string{"B_ARG": "arg-value", "A_ARG": "a"},
		Secrets: map[string]string{"NPM_TOKEN": "npm-secret"}}
	_, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		return e.buildImage(WithNoCache(ctx), rep, dir, "passify/x:1", b, map[string]string{"z": "1", "a": "2"})
	})
	if err != nil {
		t.Fatal(err)
	}
	c := calls()
	if len(c) != 1 {
		t.Fatalf("calls %v", c)
	}
	args := strings.Join(c[0], " ")
	for _, want := range []string{
		"build --progress plain -f " + filepath.Join(dir, "deploy", "Dockerfile") + " -t passify/x:1",
		"--target prod", "--no-cache --pull",
		"--build-arg A_ARG --build-arg B_ARG",
		"--secret id=NPM_TOKEN,env=PASSIFY_BUILD_SECRET_0",
		"--label a=2 --label z=1",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if last := c[0][len(c[0])-1]; last != filepath.Join(dir, "app") {
		t.Errorf("context %q", last)
	}
	if strings.Contains(args, "arg-value") || strings.Contains(args, "npm-secret") {
		t.Errorf("a value on the command line: %s", args)
	}
	env := envOf(0)
	for _, want := range []string{"B_ARG=arg-value", "PASSIFY_BUILD_SECRET_0=npm-secret", "DOCKER_BUILDKIT=1"} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("env lacks %s", want)
		}
	}

	// A failed build is an error.
	fakeDockerCLI(t, "echo 'failed to solve' >&2; exit 1")
	log, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		return e.buildImage(ctx, rep, dir, "passify/x:1", &spec.Build{Dockerfile: "Dockerfile", Context: "."}, nil)
	})
	if err == nil || !slices.Contains(log, "failed to solve") {
		t.Errorf("failed build: %v %v", err, log)
	}
}

// railpackScript plays Railpack's prepare: it writes info.json into the
// folder mounted at /out, exiting 75 (a temporary failure) first when
// asked to.
const railpackScript = `
out=""; prev=""
for a in "$@"; do
  case "$a" in *:/out) out="${a%:/out}";; esac
done
if [ -n "$out" ]; then
  if [ -n "$FLAKY" ] && [ ! -e "$out/.tried" ]; then touch "$out/.tried"; exit 75; fi
  printf '%s' "$INFO" > "$out/info.json"
  printf '{}' > "$out/plan.json"
  [ -n "$FAIL" ] && exit 1
fi
exit 0`

func TestRailpackPrepare(t *testing.T) {
	calls, _ := fakeDockerCLI(t, railpackScript)
	e, st := testEngine(t, Config{})
	e.docker = apiWithImages(t)
	app, work := t.TempDir(), filepath.Join(t.TempDir(), "rp")
	sp := &spec.Service{Kind: spec.KindApp, Build: &spec.Build{Command: "make", Start: "./server"}}
	env := map[string]string{"API_KEY": "k-value", "NODE_VERSION": "22"}

	t.Setenv("FLAKY", "1")
	t.Setenv("INFO", `{"success":true,"detectedProviders":["node"],"metadata":{"staticOutputDir":"/app/dist"}}`)
	var info railpackInfo
	log, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) (err error) {
		info, err = e.railpackPrepare(ctx, rep, app, work, sp, env)
		return err
	})
	if err != nil || !info.Success || info.StaticDir() != "/app/dist" {
		t.Fatalf("%+v %v\n%s", info, err, strings.Join(log, "\n"))
	}
	if !slices.Contains(log, "temporary failure, retrying") {
		t.Errorf("no retry after exit 75: %v", log)
	}
	c := calls()
	if len(c) != 2 {
		t.Fatalf("%d calls, want a retry", len(c))
	}
	args := strings.Join(c[1], " ")
	for _, want := range []string{"run --rm --entrypoint /railpack --env-file", app + ":/app:ro", work + ":/out",
		RailpackImage + " prepare /app", "--env API_KEY --env NODE_VERSION", "--build-cmd make", "--start-cmd ./server"} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if strings.Contains(args, "k-value") {
		t.Error("a value on the command line")
	}
	if _, err := os.Stat(filepath.Join(work, "build.env")); err == nil {
		t.Error("the env file stayed after prepare")
	}

	// Railpack can't plan it: the error says what to do.
	t.Setenv("FLAKY", "")
	t.Setenv("INFO", `{"success":false}`)
	_, err = withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		_, err := e.railpackPrepare(ctx, rep, app, work, sp, env)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "add a Dockerfile") {
		t.Errorf("unplannable app: %v", err)
	}
	t.Setenv("INFO", `{"success":true}`)
	t.Setenv("FAIL", "1")
	_, err = withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		_, err := e.railpackPrepare(ctx, rep, app, work, sp, env)
		return err
	})
	if err == nil {
		t.Error("a failing prepare passed")
	}
}

func TestRailpackBuildStampsLabels(t *testing.T) {
	calls, envOf := fakeDockerCLI(t, "exit 0")
	e, st := testEngine(t, Config{})
	e.docker = apiWithImages(t)
	app, work := t.TempDir(), t.TempDir()
	env := map[string]string{"SECRET": "s-value", "VITE_X": "v"}
	// No steps: not a plan steadyPlan knows, so every variable is a secret.
	if err := os.WriteFile(filepath.Join(work, "plan.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		return e.railpackBuild(WithNoCache(ctx), rep, app, work, "passify/x:2", "svc_1", env, map[string]string{"VITE_X": "v"},
			map[string]string{LabelBuilder: spec.BuilderRailpack, "dev.passify.service": "svc_1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	c := calls()
	if len(c) != 2 {
		t.Fatalf("calls %v, want the build and the label stamp", c)
	}
	build := strings.Join(c[0], " ")
	for _, want := range []string{"BUILDKIT_SYNTAX=" + RailpackImage, "cache-key=svc_1", "secrets-hash=" + secretsHash(map[string]string{"VITE_X": "v"}),
		"-f " + filepath.Join(work, "plan.json"), "--no-cache", "--secret id=SECRET,env=PASSIFY_BUILD_SECRET_0", "--secret id=VITE_X,env=PASSIFY_BUILD_SECRET_1"} {
		if !strings.Contains(build, want) {
			t.Errorf("build %q lacks %q", build, want)
		}
	}
	if strings.Contains(build, "s-value") || !strings.Contains(envOf(0), "PASSIFY_BUILD_SECRET_0=s-value\n") {
		t.Error("the secret's value went the wrong way")
	}
	stamp := strings.Join(c[1], " ")
	if !strings.Contains(stamp, "--label "+LabelBuilder+"=railpack") || !strings.HasSuffix(stamp, " -") {
		t.Errorf("stamp %q", stamp)
	}

	// The stamp isn't tried when the build fails.
	calls, _ = fakeDockerCLI(t, "exit 1")
	_, err = withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		return e.railpackBuild(ctx, rep, app, work, "passify/x:2", "svc_1", nil, nil, nil)
	})
	if err == nil || len(calls()) != 1 {
		t.Errorf("failed build: %v, %d calls", err, len(calls()))
	}
}

// buildApp picks the builder: the Dockerfile when there is one (or when
// asked), Railpack otherwise.
func TestBuildAppPicksTheBuilder(t *testing.T) {
	calls, _ := fakeDockerCLI(t, railpackScript)
	t.Setenv("INFO", `{"success":true}`)
	e, st := testEngine(t, Config{})
	e.docker = apiWithImages(t)

	withDockerfile := t.TempDir()
	_ = os.WriteFile(filepath.Join(withDockerfile, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	sp := &spec.Service{Kind: spec.KindApp, Build: &spec.Build{Builder: spec.BuilderAuto, Dockerfile: "Dockerfile", Context: "."}}
	log, err := withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		return e.buildApp(ctx, rep, withDockerfile, "passify/a:1", sp, nil, "svc_a")
	})
	if err != nil || len(calls()) != 1 || calls()[0][0] != "build" || !slices.Contains(log, "building with Dockerfile") {
		t.Fatalf("Dockerfile build: %v %v %v", err, calls(), log)
	}

	src := filepath.Join(t.TempDir(), "src")
	_ = os.MkdirAll(src, 0o755)
	_ = os.WriteFile(filepath.Join(src, "package.json"), []byte("{}"), 0o644)
	sp.Env = map[string]string{"VITE_API": "https://api"}
	log, err = withRep(t, st, func(ctx context.Context, rep *ops.Reporter) error {
		return e.buildApp(ctx, rep, src, "passify/a:2", sp, map[string]string{"dev.passify.service": "svc_a"}, "svc_a")
	})
	if err != nil {
		t.Fatalf("Railpack build: %v %v", err, log)
	}
	c := calls()
	if len(c) != 4 || c[1][0] != "run" || c[2][0] != "build" || c[3][0] != "build" {
		t.Fatalf("calls %v, want prepare, build and stamp after the first build", c)
	}
	if !slices.Contains(c[3], LabelBuilder+"=railpack") {
		t.Errorf("the image isn't labelled as a Railpack build: %v", c[3])
	}
	if !slices.Contains(log, "no Dockerfile: building with Railpack") {
		t.Errorf("log %v", log)
	}
	if _, err := os.Stat(src + ".railpack"); err == nil {
		t.Error("Railpack's work folder stayed")
	}
}

// A plan's cache must not depend on which variables an app has.
func TestSteadyPlan(t *testing.T) {
	plan := func(names ...string) []byte {
		b, _ := json.Marshal(map[string]any{"secrets": names, "future": 1.5, "steps": []any{
			map[string]any{"name": "packages", "commands": []any{map[string]any{"path": "/bin"}, map[string]any{"cmd": "mise install", "customName": "tools"}}},
			map[string]any{"name": "install", "secrets": []string{"NPM_TOKEN"}, "commands": []any{map[string]any{"cmd": "npm ci"}}},
			map[string]any{"name": "build", "secrets": []string{"*"}, "commands": []any{map[string]any{"cmd": "sh -c 'a && b'"}}},
		}})
		return b
	}
	env := map[string]string{"NPM_TOKEN": "t", "A": "it's $HOME\nnext"}
	one, secrets, ok := steadyPlan(plan("A", "NPM_TOKEN", "UNSET"), env)
	if !ok {
		t.Fatal("not rewritten")
	}
	if len(secrets) != 2 || secrets["NPM_TOKEN"] != "t" ||
		secrets[buildEnvSecret] != "export A='it'\\''s $HOME\nnext'\nexport NPM_TOKEN='t'\n" {
		t.Errorf("secrets %q", secrets)
	}
	for _, want := range []string{`"future":1.5`, `"path":"/bin"`, `"customName":"tools"`, `"customName":"npm ci"`, `exec \"$@\"' sh npm ci"`, `' sh sh -c 'a `, `"secrets":["NPM_TOKEN","PASSIFY_BUILD_ENV"]`} {
		if !strings.Contains(string(one), want) {
			t.Errorf("plan lacks %s:\n%s", want, one)
		}
	}
	if strings.Contains(string(one), "next") {
		t.Error("a value is in the plan")
	}
	env["B"] = "new"
	two, _, _ := steadyPlan(plan("A", "B", "NPM_TOKEN", "UNSET"), env)
	if string(one) != string(two) {
		t.Errorf("one more variable changes the plan:\n%s\n%s", one, two)
	}

	// A build that lists variables by prefix (Ruby) counts them all.
	ruby := []byte(`{"secrets":["A"],"steps":[{"name":"build","secrets":["RAILS_ENV"],"commands":[{"cmd":"rake"}]}]}`)
	if p, _, ok := steadyPlan(ruby, env); !ok || !strings.Contains(string(p), `"secrets":["*"]`) {
		t.Errorf("ruby: %v %s", ok, p)
	}

	// What it doesn't know it leaves alone.
	env["ODD.NAME"], env["UID"] = "o", "1"
	env["A"] = strings.Repeat("x", 200<<10)
	for name, raw := range map[string][]byte{"too big": plan("A"), "no variables": plan(), "not for a shell": plan("ODD.NAME"), "the shell's own": plan("UID"), "not a plan": []byte("nope"), "no steps": []byte(`{"secrets":["A"]}`)} {
		if _, _, ok := steadyPlan(raw, env); ok {
			t.Errorf("%s: rewritten", name)
		}
	}
}

// Two clones of one commit are the same folder, .git included, and git still
// works in them.
func TestSettledCheckoutsAreEqual(t *testing.T) {
	ctx := context.Background()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	repo := t.TempDir()
	git(repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(repo, "add", ".")
	git(repo, "commit", "-qm", "one")
	clone := func(when time.Time) map[string]string {
		dir := filepath.Join(t.TempDir(), "c")
		git(repo, "clone", "-q", "--depth", "1", "file://"+repo, dir)
		// As if cloned at another time.
		if err := os.Chtimes(filepath.Join(dir, "a.txt"), when, when); err != nil {
			t.Fatal(err)
		}
		git(dir, "status")
		settleCheckout(ctx, dir)
		files := map[string]string{}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, rerr := os.ReadFile(p)
				rel, _ := filepath.Rel(dir, p)
				files[rel], err = string(b), rerr
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if out := git(dir, "status", "--porcelain"); out != "" {
			t.Errorf("git status: %q", out)
		}
		if out := git(dir, "describe", "--always", "--dirty"); strings.Contains(out, "dirty") {
			t.Errorf("git describe: %q", out)
		}
		return files
	}
	one, two := clone(time.Unix(1_700_000_000, 0)), clone(time.Unix(1_800_000_000, 0))
	if !maps.Equal(one, two) {
		for k := range one {
			if one[k] != two[k] {
				t.Errorf("%s differs", k)
			}
		}
	}
}
