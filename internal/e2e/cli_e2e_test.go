package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The passify CLI, as a program, against a real Passify.

type cliRun struct {
	t    *testing.T
	bin  string
	env  []string
	dir  string
	used map[string]bool // commands that ran, to notice one nobody tests
	seen *bytes.Buffer   // everything printed
}

func buildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "passify")
	if out, err := exec.Command("go", "build", "-o", bin, "passify/cmd/passify").CombinedOutput(); err != nil {
		t.Fatalf("build the CLI: %v %s", err, out)
	}
	return bin
}

func newCLI(t *testing.T, bin, url, tok string) *cliRun {
	return &cliRun{t: t, bin: bin, dir: t.TempDir(), used: map[string]bool{}, seen: &bytes.Buffer{},
		env: append(os.Environ(), "PASSIFY_CONFIG="+filepath.Join(t.TempDir(), "cli.json"), "PASSIFY_SERVER="+url, "PASSIFY_TOKEN="+tok)}
}

func (c *cliRun) run(stdin string, args ...string) (string, error) {
	c.t.Helper()
	name := args[0]
	if name == "--json" {
		name = args[1]
	}
	c.used[name] = true
	cmd := exec.Command(c.bin, args...)
	cmd.Env, cmd.Dir, cmd.Stdin = c.env, c.dir, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	c.seen.Write(out)
	return string(out), err
}

// ok runs a command that must succeed and print every one of want.
func (c *cliRun) ok(args []string, want ...string) string {
	c.t.Helper()
	return c.okIn("", args, want...)
}

func (c *cliRun) okIn(stdin string, args []string, want ...string) string {
	c.t.Helper()
	out, err := c.run(stdin, args...)
	if err != nil {
		c.t.Errorf("passify %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			c.t.Errorf("passify %s doesn't say %q:\n%s", strings.Join(args, " "), w, out)
		}
	}
	return out
}

// no runs a command that must fail and say why.
func (c *cliRun) no(args []string, want string) {
	c.t.Helper()
	if out, err := c.run("", args...); err == nil || !strings.Contains(out, want) {
		c.t.Errorf("passify %s should be refused with %q: %v\n%s", strings.Join(args, " "), want, err, out)
	}
}

func words(s string) []string { return strings.Fields(s) }

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Commands this file leaves to other tests.
var cliElsewhere = map[string]string{
	"update":  "scripts/e2e-fleet/update.py: replaces the running binary",
	"move":    "scripts/e2e-fleet/move.sh: needs a second server",
	"traffic": "internal/cli tests: this Passify collects no traffic",
	"db":      "TestClientsCLI only lists; upgrades and moves have their own tests in internal/engine",
}

func TestClientsCLI(t *testing.T) {
	d := start(t)
	bin := buildCLI(t)
	c := newCLI(t, bin, d.url, token)
	write(t, c.dir, map[string]string{
		"app/Dockerfile":     "FROM nginx:alpine\nCOPY index.html /usr/share/nginx/html/index.html\n",
		"app/index.html":     "cli-one",
		"stack/passify.json": `{"name":"e2e","services":{"page":{"kind":"static","build":{"builder":"none","context":"page"},"domains":[{"host":"page.e2e.localhost","https":false}]}}}`,
		"stack/page/a.html":  "x", "stack/page/index.html": "cli-page",
	})

	// Sign in with a token on stdin, without the environment's.
	in := newCLI(t, bin, "", "")
	in.okIn(token+"\n", []string{"login", d.url, "--token"})
	in.ok(words("servers"), d.url)
	in.ok([]string{"use", d.url})
	in.ok(words("status"))
	in.ok([]string{"logout", d.url})
	in.no(words("status"), "passify login")
	for k := range in.used {
		c.used[k] = true
	}
	bad := newCLI(t, bin, d.url, "tok_wrong")
	bad.no(words("status"), "401")

	c.ok(words("help"), "Everyday:")
	c.ok(words("version"), "e2e")
	c.no(words("nonsense"), "unknown command")
	c.ok(words("status"), "No services")
	c.no(words("deploy e2e.production.web"), "not found")

	// A project and a service, made with the raw commands.
	c.ok([]string{"api", "POST", "/projects", "--body", `{"name":"e2e"}`}, `"e2e"`)
	c.ok(words("vars set e2e production PLAIN=cli-plain-value"))
	c.ok(words("vars generate e2e production MADE=hex:32"))
	c.ok([]string{"vars", "require", "e2e", "NEEDED", "from the mail"})
	if out := c.ok(words("vars e2e"), "PLAIN", "MADE", "NEEDED"); strings.Contains(out, "cli-plain-value") {
		t.Error("passify vars shows a value")
	}
	c.ok([]string{"api", "POST", "/services", "--body", `{"project":"e2e","name":"web","upload":true,"spec":{"kind":"app","build":{"builder":"dockerfile"},` +
		`"env":{"PLAIN":"${{env.PLAIN}}","WAITS":"${{env.NEEDED}}"},"cron":[{"name":"tick","schedule":"0 3 * * *","command":"echo cron-ran"}]}}`})
	c.no(words("deploy e2e.production.web --dir app"), "NEEDED")
	c.ok(words("vars set e2e production NEEDED=now"))
	c.ok(words("deploy e2e.production.web --dir app"), "succeeded")
	c.ok(words("domains add e2e.production.web web.e2e.localhost --port 80 --no-https"))
	eventually(t, "web.e2e.localhost", 200, "cli-one")
	c.ok(words("domains e2e.production.web"), "web.e2e.localhost")

	write(t, c.dir, map[string]string{"app/index.html": "cli-two"})
	c.ok(words("deploy e2e.production.web --dir app"), "succeeded")
	eventually(t, "web.e2e.localhost", 200, "cli-two")
	c.ok(words("rollback e2e.production.web"), "succeeded")
	c.ok(words("stop e2e.production.web"))
	eventually(t, "web.e2e.localhost", 503, "")
	c.ok(words("start e2e.production.web"))
	c.ok(words("restart e2e.production.web"))
	eventually(t, "web.e2e.localhost", 200, "cli-")
	c.ok(words("status e2e"), "e2e.production.web", "running")
	c.ok(words("--json status e2e"), `"web"`)
	c.ok(words("logs e2e.production.web -n 50"), "nginx")
	c.ok(words("ops e2e.production.web"), "deploy", "restart")
	c.ok(words("jobs e2e.production.web"), "tick")
	c.ok(words("jobs run e2e.production.web tick"), "cron-ran")
	c.ok(words("machines"), "main")
	c.ok(words("uptime e2e.production.web"))
	c.no(words("db old e2e.production.nothing"), "not found")
	c.no(words("move e2e.production.web nowhere"), "nowhere")

	// Domain options, then away with it.
	c.okIn("open-sesame\n", words("domains password e2e.production.web"))
	c.ok(words("domains set e2e.production.web web.e2e.localhost --access password"))
	// Nobody answers for Passify behind this proxy, so it lets nobody in
	// (TestE2EProtectedDomain signs in).
	eventually(t, "web.e2e.localhost", 503, "protected")
	c.ok(words("domains remove e2e.production.web web.e2e.localhost"))
	eventually(t, "web.e2e.localhost", 404, "")

	// Logins and tokens.
	registry := loginOnly(t, "ci", "registry-secret")
	if out, err := c.run("wrong\n", "registries", "add", registry, "--username", "ci"); err == nil {
		t.Errorf("registries add took a wrong password: %s", out)
	}
	c.okIn("registry-secret\n", words("registries add "+registry+" --username ci"))
	c.ok(words("registries"), registry, "ci")
	c.ok(words("registries remove " + registry))
	made := regexp.MustCompile(`pf[a-z]*_[A-Za-z0-9_-]{16,}`).FindString(c.ok(words("tokens create ci e2e.production.web")))
	if made == "" {
		t.Fatal("tokens create shows no token")
	}
	ci := newCLI(t, bin, d.url, made)
	ci.ok(words("deploy e2e.production.web"), "succeeded")
	ci.no(words("stop e2e.production.web"), "")
	c.ok(words("tokens"), "ci")
	c.ok(words("tokens remove ci"))
	ci.no(words("deploy e2e.production.web"), "401")

	// Folders: link, run with the service's variables, pull them.
	c.ok(words("link e2e --service web"))
	c.ok([]string{"run", "--", "sh", "-c", "echo got-$PLAIN"}, "got-cli-plain-value")
	c.ok(words("env pull pulled.env"))
	if b, _ := os.ReadFile(filepath.Join(c.dir, "pulled.env")); !strings.Contains(string(b), "cli-plain-value") {
		t.Errorf("env pull wrote %q", b)
	}

	// A stack file takes over its environment, and says so when bypassed.
	c.ok(words("stack export -o exported.json"))
	if b, _ := os.ReadFile(filepath.Join(c.dir, "exported.json")); !strings.Contains(string(b), `"web"`) {
		t.Errorf("stack export wrote %q", b)
	}
	c.ok(words("up stack --project e2e-stack --env production --plan"), "page")
	c.ok(words("up stack --project e2e-stack --env production"), "Deployed")
	eventually(t, "page.e2e.localhost", 200, "cli-page")
	c.no(words("domains add e2e-stack.production.page other.e2e.localhost"), "passify.json")
	c.ok([]string{"api", "POST", "/templates", "--body", `{"id":"tiny","file":{"name":"Tiny","services":{"tiny":{"image":"nginx:alpine"}}}}`})
	c.ok(words("templates"), "tiny", "umami")
	c.ok(words("new tiny e2e-tiny"), "tiny")

	// The catalog, scripts and restore drills.
	c.ok(words("op --list restart"), "services.restart")
	c.ok(words("op services.get id=e2e.production.web"), "web")
	c.no(words("op services.delete id=e2e.production.web"), "--yes")
	c.okIn(`console.log("services: " + api.call("services.list").length)`, words("run -"), "services: 3")
	c.ok([]string{"api", "POST", "/backups/run", "--body", `{"kind":"system"}`})
	for range 60 {
		if out, _ := c.run("", "api", "GET", "/backups"); strings.Contains(out, `"succeeded"`) {
			break
		}
		sleepQuarter()
	}
	c.ok(words("drill"))
	c.ok(words("drill run"), "passed")

	if purge := c.ok(words("op services.delete id=e2e.production.web purge=1 --yes")); purge == "" {
		t.Error("delete says nothing")
	}

	// Every command is tried here or named above with where it is.
	src, err := os.ReadFile("../cli/cli.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(src), "switch cmd {")
	body, _, _ = strings.Cut(body, `return fmt.Errorf("unknown command`)
	for _, line := range regexp.MustCompile(`case (.+):`).FindAllStringSubmatch(body, -1) {
		for _, m := range regexp.MustCompile(`"([a-z]+)"`).FindAllStringSubmatch(line[1], -1) {
			if !c.used[m[1]] && cliElsewhere[m[1]] == "" {
				t.Errorf("no test runs passify %s against a real Passify", m[1])
			}
		}
	}
}
