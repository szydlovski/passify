package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"passify/internal/engine"
	"passify/internal/store"
)

// gitRepo makes a local repository with files on main and returns its
// path (a local path is a valid git.repo, for tests).
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	commit(t, dir, files, "first")
	return dir
}

func commit(t *testing.T, dir string, files map[string]string, msg string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "commit", "-q", "-m", msg)
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v %s", strings.Join(args, " "), err, out)
	}
}

// TestE2EGitBuilds builds services from Git the way a server does: an app
// from its Dockerfile with build args and a build secret, a pre-deploy
// command and a cron job run by hand, a new commit, an instant rollback
// to the earlier image; and static sites built three ways (a Dockerfile's
// output folder, files as they are, a plain-files folder).
func TestE2EGitBuilds(t *testing.T) {
	d := start(t)
	if code := d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil); code != 201 {
		t.Fatalf("create project: %d", code)
	}

	// ---- an app from a Dockerfile ----
	dockerfile := `# syntax=docker/dockerfile:1
FROM nginx:alpine
ARG GREETING
RUN --mount=type=secret,id=TOKEN wc -c < /run/secrets/TOKEN > /usr/share/nginx/html/secret-length.txt && \
    echo "$GREETING from git" > /usr/share/nginx/html/index.html
COPY VERSION /usr/share/nginx/html/version.txt
`
	repo := gitRepo(t, map[string]string{"Dockerfile": dockerfile, "VERSION": "v1\n"})
	var app created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "built", "deploy": true,
		"spec": map[string]any{"kind": "app",
			"git":       map[string]any{"repo": repo, "branch": "main"},
			"build":     map[string]any{"builder": "dockerfile", "args": map[string]string{"GREETING": "hello"}, "secrets": map[string]string{"TOKEN": "s3cret-value"}},
			"preDeploy": "test -s /usr/share/nginx/html/index.html",
			"cron":      []map[string]any{{"name": "touch", "schedule": "@daily", "command": "cat /usr/share/nginx/html/version.txt"}},
			"domains":   []map[string]any{{"host": "built.e2e.localhost", "port": 80, "https": false}}}}, &app)
	first := d.wait(app.Operation, "succeeded")
	eventually(t, "built.e2e.localhost", 200, "hello from git")
	if first.Image == "" {
		t.Fatal("the deploy names no image")
	}
	// The secret was used in the build and is nowhere in the image.
	waitPath(t, "built.e2e.localhost", "/secret-length.txt", "12\n")
	if hist := docker(t, "history", "--no-trunc", first.Image); strings.Contains(hist, "s3cret-value") {
		t.Error("the build secret is in the image history")
	}
	if insp := docker(t, "image", "inspect", first.Image); strings.Contains(insp, "s3cret-value") {
		t.Error("the build secret is in the image config")
	}

	// A cron job, run by hand, in a one-off container of the image.
	var job store.Operation
	if code := d.call("POST", "/api/v1/services/"+app.Service.ID+"/jobs/touch/run", nil, &job); code != 202 {
		t.Fatalf("run job: %d", code)
	}
	d.wait(job, "succeeded")
	if code := d.call("POST", "/api/v1/services/"+app.Service.ID+"/jobs/nope/run", nil, nil); code != 404 {
		t.Errorf("unknown job: %d", code)
	}

	// A new commit, deployed.
	commit(t, repo, map[string]string{"VERSION": "v2\n"}, "second")
	var op store.Operation
	d.call("POST", "/api/v1/services/"+app.Service.ID+"/deploy", nil, &op)
	second := d.wait(op, "succeeded")
	if second.Image == first.Image {
		t.Fatal("the new commit built the same image")
	}
	eventually(t, "built.e2e.localhost", 200, "hello")
	if code, body := getPath(t, "built.e2e.localhost", "/version.txt"); code != 200 || body != "v2\n" {
		t.Fatalf("after the new commit: %d %q", code, body)
	}

	// Rolling back to the first deployment runs its image again, without
	// a build. (Both builds are revision 1: a redeploy of the same spec.)
	d.call("POST", "/api/v1/services/"+app.Service.ID+"/rollback", map[string]any{"deployment": first.ID}, &op)
	back := d.wait(op, "succeeded")
	if back.Image != first.Image {
		t.Errorf("rollback runs %s, want the first build %s", back.Image, first.Image)
	}
	waitPath(t, "built.e2e.localhost", "/version.txt", "v1\n")

	// A pre-deploy command that fails stops the deploy; the live version
	// stays.
	var svc struct {
		Revision int            `json:"revision"`
		Spec     map[string]any `json:"spec"`
	}
	d.call("GET", "/api/v1/services/"+app.Service.ID, nil, &svc)
	svc.Spec["preDeploy"] = "echo migrating; exit 4"
	var put struct {
		Operation store.Operation `json:"operation"`
	}
	d.call("PUT", "/api/v1/services/"+app.Service.ID+"/spec?deploy=1", map[string]any{"revision": svc.Revision, "spec": svc.Spec}, &put)
	d.wait(put.Operation, "failed")
	waitPath(t, "built.e2e.localhost", "/version.txt", "v1\n")

	// A build that fails fails the deploy.
	commit(t, repo, map[string]string{"Dockerfile": "FROM nginx:alpine\nRUN exit 7\n"}, "broken")
	svc.Spec["preDeploy"] = ""
	d.call("GET", "/api/v1/services/"+app.Service.ID, nil, &struct{ Revision *int }{&svc.Revision})
	d.call("PUT", "/api/v1/services/"+app.Service.ID+"/spec?deploy=1", map[string]any{"revision": svc.Revision, "spec": svc.Spec}, &put)
	d.wait(put.Operation, "failed")
	waitPath(t, "built.e2e.localhost", "/version.txt", "v1\n")

	// ---- static sites ----
	site := func(name string, files map[string]string, build, static map[string]any) created {
		t.Helper()
		var s created
		sp := map[string]any{"kind": "static",
			"git":     map[string]any{"repo": gitRepo(t, files), "branch": "main"},
			"domains": []map[string]any{{"host": name + ".e2e.localhost", "https": false}}}
		if build != nil {
			sp["build"] = build
		}
		if static != nil {
			sp["static"] = static
		}
		d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": name, "deploy": true, "spec": sp}, &s)
		d.wait(s.Operation, "succeeded")
		return s
	}
	// Built in a Dockerfile; the output folder is copied out of the image
	// (relative to its WORKDIR).
	site("docker-site", map[string]string{
		"Dockerfile": "FROM busybox\nWORKDIR /work\nRUN mkdir -p dist/assets && echo '<h1>built in docker</h1>' > dist/index.html && echo a > dist/assets/a.txt\n",
	}, map[string]any{"builder": "dockerfile"}, map[string]any{"output": "dist"})
	eventually(t, "docker-site.e2e.localhost", 200, "built in docker")
	waitPath(t, "docker-site.e2e.localhost", "/assets/a.txt", "a\n")

	// Files as they are, from a subfolder; stack files stay out.
	site("asis", map[string]string{
		"public/index.html": "<p>as is</p>",
		"passify.json":      `{"services":{}}`,
		"README.md":         "not published",
	}, map[string]any{"builder": "none"}, map[string]any{"output": "public"})
	eventually(t, "asis.e2e.localhost", 200, "as is")
	if code, _ := getPath(t, "asis.e2e.localhost", "/README.md"); code != 404 {
		t.Errorf("a file outside the output folder is served: %d", code)
	}

	// A folder of finished files needs no builder at all.
	plain := site("plain", map[string]string{"index.html": "<p>plain</p>", "passify.json": "{}", "css/site.css": "body{}"}, nil, nil)
	eventually(t, "plain.e2e.localhost", 200, "plain")
	if code, _ := getPath(t, "plain.e2e.localhost", "/passify.json"); code == 200 {
		t.Error("the stack file is published")
	}

	// A Dockerfile site without an output folder is refused up front.
	if code := d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "no-output",
		"spec": map[string]any{"kind": "static", "git": map[string]any{"repo": repo, "branch": "main"},
			"build": map[string]any{"builder": "dockerfile"}}}, nil); code != 422 {
		t.Errorf("a Dockerfile site without output: %d, want 422", code)
	}

	// A branch that isn't there fails at the fetch.
	var nobranch created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "nobranch", "deploy": true,
		"spec": map[string]any{"kind": "static", "git": map[string]any{"repo": repo, "branch": "gone"}}}, &nobranch)
	d.wait(nobranch.Operation, "failed")

	for _, id := range []string{app.Service.ID, plain.Service.ID} {
		d.call("DELETE", "/api/v1/services/"+id+"?purge=1", nil, &op)
		d.wait(op, "succeeded")
	}
	eventually(t, "plain.e2e.localhost", 404, "")
}

// getPath asks the proxy for path on host.
func getPath(t *testing.T, host, path string) (int, string) {
	t.Helper()
	return proxyGetPath(t, host, path)
}

// waitPath retries until path on host answers 200 with exactly want.
func waitPath(t *testing.T, host, path, want string) {
	t.Helper()
	var code int
	var body string
	for range 40 {
		if code, body = proxyGetPath(t, host, path); code == 200 && body == want {
			return
		}
		sleepQuarter()
	}
	t.Fatalf("%s%s: %d %q, want %q", host, path, code, body, want)
}

// TestE2ERailpack builds an app with no Dockerfile through Railpack (a
// Node server without dependencies) and a static site Railpack plans as
// plain files. It needs the network (Railpack's images, Node).
func TestE2ERailpack(t *testing.T) {
	d := start(t)
	if exec.Command("docker", "image", "inspect", engine.RailpackImage).Run() != nil {
		if out, err := exec.Command("docker", "pull", "-q", engine.RailpackImage).CombinedOutput(); err != nil {
			t.Skipf("can't pull Railpack here: %v %s", err, out)
		}
	}
	if code := d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil); code != 201 {
		t.Fatalf("create project: %d", code)
	}
	repo := gitRepo(t, map[string]string{
		"package.json": `{"name":"rp","version":"1.0.0","scripts":{"start":"node server.js"},"engines":{"node":"22"}}`,
		"server.js": `require("http").createServer((q, s) => s.end("railpack " + process.env.GREETING + " " + process.env.PORT)).listen(process.env.PORT || 3000);
`,
	})
	var app created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "rp", "deploy": true,
		"spec": map[string]any{"kind": "app",
			"git":     map[string]any{"repo": repo, "branch": "main"},
			"env":     map[string]string{"GREETING": "hi"},
			"domains": []map[string]any{{"host": "rp.e2e.localhost", "port": 8080, "https": false}}}}, &app)
	op := d.wait(app.Operation, "succeeded")
	eventually(t, "rp.e2e.localhost", 200, "railpack hi 8080")
	if got := docker(t, "image", "inspect", "-f", `{{index .Config.Labels "dev.passify.builder"}}`, op.Image); got != "railpack" {
		t.Errorf("builder label %q, want railpack", got)
	}

	// A start command Railpack can't run fails the deploy, not the server.
	var bad created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "rp-bad", "deploy": true,
		"spec": map[string]any{"kind": "app", "git": map[string]any{"repo": gitRepo(t, map[string]string{"notes.txt": "nothing to build"}), "branch": "main"},
			"build": map[string]any{"builder": "railpack"}}}, &bad)
	d.wait(bad.Operation, "failed")
}

// A changed variable rebuilds no more than it has to: a new value of a plain
// one nothing, a new variable the app but not its packages, and one the
// package manager reads the packages too.
func TestE2ERailpackRebuilds(t *testing.T) {
	d := start(t)
	if exec.Command("docker", "image", "inspect", engine.RailpackImage).Run() != nil {
		if out, err := exec.Command("docker", "pull", "-q", engine.RailpackImage).CombinedOutput(); err != nil {
			t.Skipf("can't pull Railpack here: %v %s", err, out)
		}
	}
	if code := d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil); code != 201 {
		t.Fatalf("create project: %d", code)
	}
	repo := gitRepo(t, map[string]string{
		"package.json": `{"name":"rb","version":"1.0.0","engines":{"node":"22"},"scripts":{
			"postinstall":"mkdir -p node_modules && node -p 'Math.random()' > node_modules/installed",
			"build":"node build.js","start":"node server.js"}}`,
		"build.js": `require("fs").writeFileSync("built", Math.random() + " " + [process.env.QUOTED, process.env.LATE].join("|"));`,
		"server.js": `const f = (p) => require("fs").readFileSync(p, "utf8").trim();
require("http").createServer((q, s) => s.end([f("node_modules/installed"), f("built"), process.env.PLAIN, process.env.PASSIFY_BUILD_ENV ?? "clean"].join("\n"))).listen(process.env.PORT || 3000);
`,
	})
	quoted := "it's $HOME `id`\n\"two\" lines"
	env := map[string]string{"PLAIN": "one", "QUOTED": quoted, "NODE_ENV": "production"}
	spec := func() map[string]any {
		return map[string]any{"kind": "app", "git": map[string]any{"repo": repo, "branch": "main"}, "env": env,
			"domains": []map[string]any{{"host": "rb.e2e.localhost", "port": 8080, "https": false}}}
	}
	// state is what the running app was installed and built as.
	type state struct{ installed, built, plain string }
	read := func(plain string) state {
		t.Helper()
		eventually(t, "rb.e2e.localhost", 200, "\n"+plain+"\nclean")
		_, body := proxyGet(t, "rb.e2e.localhost")
		installed, rest, _ := strings.Cut(body, "\n")
		return state{installed, strings.TrimSuffix(rest, "\n"+plain+"\nclean"), plain}
	}
	var app created
	d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "rb", "deploy": true, "spec": spec()}, &app)
	d.wait(app.Operation, "succeeded")
	first := read("one")
	if !strings.HasSuffix(first.built, " "+quoted+"|") {
		t.Errorf("the build saw %q, want %q", first.built, quoted)
	}
	change := func(k, v, plain string) state {
		t.Helper()
		env[k] = v
		var put created
		if code := d.call("PUT", "/api/v1/services/"+app.Service.ID+"/spec?deploy=1", map[string]any{"spec": spec()}, &put); code >= 300 {
			t.Fatalf("change %s: %d", k, code)
		}
		d.wait(put.Operation, "succeeded")
		return read(plain)
	}
	second := change("PLAIN", "two", "two")
	if second.installed != first.installed || second.built != first.built {
		t.Errorf("a new value of a plain variable rebuilt: %+v then %+v", first, second)
	}
	third := change("LATE", "here", "two")
	if third.installed != first.installed {
		t.Error("a new variable installed the packages again")
	}
	if third.built == first.built || !strings.HasSuffix(third.built, "|here") {
		t.Errorf("a new variable didn't reach the build: %q", third.built)
	}
	fourth := change("NPM_CONFIG_LOGLEVEL", "error", "two")
	if fourth.installed == first.installed {
		t.Error("a variable the package manager reads must install again")
	}
	fifth := change("NPM_CONFIG_LOGLEVEL", "warn", "two")
	if fifth.installed == fourth.installed {
		t.Error("a new value of one the package manager reads must install again")
	}
	var again store.Operation
	d.call("POST", "/api/v1/services/"+app.Service.ID+"/deploy", nil, &again)
	d.wait(again, "succeeded")
	sixth := read("two")
	if sixth.installed != fifth.installed || sixth.built == fifth.built {
		t.Errorf("deploying again with nothing changed must build but not install: %+v then %+v", fifth, sixth)
	}
}
