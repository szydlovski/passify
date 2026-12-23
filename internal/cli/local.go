package cli

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"passify/internal/mcp"
)

// The local loop: a folder is linked to a project and environment (and
// optionally a service), passify up deploys the folder as it is, and
// passify run / env pull give local commands the service's variables.

const linkFile = ".passify/link.json"

// Link is what passify link saves in a folder.
type Link struct {
	Server      string `json:"server,omitempty"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service,omitempty"`
}

func findLink(dir string) (*Link, string) {
	for d := dir; ; d = filepath.Dir(d) {
		b, err := os.ReadFile(filepath.Join(d, filepath.FromSlash(linkFile)))
		if err == nil {
			var l Link
			if json.Unmarshal(b, &l) == nil && l.Project != "" {
				return &l, d
			}
		}
		if filepath.Dir(d) == d {
			return nil, ""
		}
	}
}

func saveLink(dir string, l Link) error {
	p := filepath.Join(dir, filepath.FromSlash(linkFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	// The folder holds no secrets, but keep it out of Git anyway.
	_ = os.WriteFile(filepath.Join(filepath.Dir(p), ".gitignore"), []byte("*\n"), 0o644)
	b, _ := json.MarshalIndent(l, "", "  ")
	return os.WriteFile(p, append(b, '\n'), 0o644)
}

var projectName = regexp.MustCompile(`[^a-z0-9-]+`)

// defaultProject is the stack file's name, else the folder's.
func defaultProject(dir string) string {
	if b, err := os.ReadFile(filepath.Join(dir, "passify.json")); err == nil {
		var f struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(b, &f) == nil && f.Name != "" {
			return f.Name
		}
	}
	n := strings.Trim(projectName.ReplaceAllString(strings.ToLower(filepath.Base(dir)), "-"), "-")
	if n == "" {
		n = "app"
	}
	return n
}

func (a *app) cmdLink(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("link", flag.ContinueOnError)
	env := fs.String("env", "production", "")
	svc := fs.String("service", "", "")
	create := fs.Bool("create", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	dir, _ := os.Getwd()
	project := firstOf(first(pos), defaultProject(dir))
	if err := a.ensureProject(ctx, c, project, *create); err != nil {
		return err
	}
	l := Link{Server: c.BaseURL, Project: project, Environment: *env, Service: *svc}
	if err := saveLink(dir, l); err != nil {
		return err
	}
	what := project + "." + *env
	if *svc != "" {
		what += "." + *svc
	}
	fmt.Fprintf(a.out, "Linked this folder to %s on %s.\n", what, c.BaseURL)
	return nil
}

func (a *app) ensureProject(ctx context.Context, c *mcp.Client, name string, create bool) error {
	err := c.JSON(ctx, "GET", "/projects/"+url.PathEscape(name), nil, nil, nil)
	var ae *mcp.APIError
	if errors.As(err, &ae) && ae.Status == 404 {
		if !create {
			return fmt.Errorf("there is no project %s: add --create, or name another", name)
		}
		if err := c.JSON(ctx, "POST", "/projects", nil, map[string]string{"name": name}, nil); err != nil {
			return err
		}
		fmt.Fprintln(a.err, "Created project", name)
		return nil
	}
	return err
}

// target is where a command in this folder points: flags, else the link,
// else the stack file's name.
func (a *app) target(project, env string) (Link, string) {
	dir, _ := os.Getwd()
	l, root := findLink(dir)
	if root == "" {
		root = dir
	}
	out := Link{Environment: "production"}
	if l != nil {
		out = *l
	}
	if out.Project == "" {
		out.Project = defaultProject(root)
	}
	if project != "" {
		out.Project = project
	}
	if env != "" {
		out.Environment = env
	}
	return out, root
}

// ---------- passify up ----------

type applyAnswer struct {
	Plan struct {
		Changes []struct {
			Service string `json:"service"`
			Action  string `json:"action"`
			Error   string `json:"error"`
			Plan    *struct {
				Summary  string   `json:"summary"`
				Warnings []string `json:"warnings"`
			} `json:"plan"`
		} `json:"changes"`
		Problems []string `json:"problems"`
		Inputs   []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Set         bool   `json:"set"`
			Generate    bool   `json:"generate"`
		} `json:"inputs"`
	} `json:"plan"`
	Deploying []string            `json:"deploying"`
	Waiting   map[string][]string `json:"waiting"`
}

// refused is an error when the plan can't be applied, so that a script
// checking a file with it fails.
func (r applyAnswer) refused() error {
	n := len(r.Plan.Problems)
	for _, ch := range r.Plan.Changes {
		if ch.Action == "error" {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return errors.New("this file can't be applied until that is fixed")
}

func (a *app) cmdUp(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	project := fs.String("project", "", "")
	env := fs.String("env", "", "")
	noWait := fs.Bool("no-wait", false, "")
	dry := fs.Bool("plan", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	l, root := a.target(*project, *env)
	if d := first(pos); d != "" {
		if root, err = filepath.Abs(d); err != nil {
			return err
		}
		if *project == "" {
			l.Project = defaultProject(root)
		}
	}
	var file json.RawMessage
	if _, err := os.Stat(filepath.Join(root, "passify.json")); errors.Is(err, os.ErrNotExist) {
		gen := guessStack(root, l.Project)
		file = gen
		fmt.Fprintln(a.err, "No passify.json here; deploying it as one service:")
		fmt.Fprintln(a.err, string(gen))
		fmt.Fprintln(a.err, "(Save that as passify.json to change it.)")
	}
	if err := a.ensureProject(ctx, c, l.Project, true); err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Packing %s…\n", root)
	data, n, err := packFolder(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Uploading %d files (%s)…\n", n, sizeText(len(data)))
	var up struct {
		ID string `json:"id"`
	}
	if err := c.JSON(ctx, "POST", "/uploads", nil, mcp.RawBody{ContentType: "application/gzip", Data: data}, &up); err != nil {
		return err
	}
	at := "/projects/" + url.PathEscape(l.Project) + "/environments/" + url.PathEscape(l.Environment) + "/stack/"
	body := map[string]any{"upload": up.ID}
	if file != nil {
		body["file"] = file
	}
	if *dry {
		var plan json.RawMessage
		if err := c.JSON(ctx, "POST", at+"plan", nil, body, &plan); err != nil {
			return err
		}
		var res applyAnswer
		_ = json.Unmarshal([]byte(`{"plan":`+string(plan)+`}`), &res)
		a.printApply(res, false)
		return res.refused()
	}
	started := time.Now().UTC().Add(-2 * time.Second)
	var res applyAnswer
	if err := c.JSON(ctx, "POST", at+"apply", nil, body, &res); err != nil {
		return err
	}
	a.printApply(res, true)
	if *noWait || len(res.Deploying) == 0 {
		return a.printURLs(ctx, c, l)
	}
	if err := a.followDeploys(ctx, c, l, res.Deploying, started); err != nil {
		return err
	}
	return a.printURLs(ctx, c, l)
}

func (a *app) printApply(res applyAnswer, applied bool) {
	for _, ch := range res.Plan.Changes {
		line := ch.Action
		switch {
		case ch.Error != "":
			line = "error: " + ch.Error
		case ch.Plan != nil && ch.Plan.Summary != "":
			line += ": " + ch.Plan.Summary
		}
		fmt.Fprintf(a.err, "  %-16s %s\n", ch.Service, line)
		if ch.Plan != nil {
			for _, w := range ch.Plan.Warnings {
				fmt.Fprintf(a.err, "! %s: %s\n", ch.Service, w)
			}
		}
	}
	for _, p := range res.Plan.Problems {
		fmt.Fprintln(a.err, "error:", p)
	}
	for _, in := range res.Plan.Inputs {
		if !in.Set && !in.Generate {
			fmt.Fprintf(a.err, "! %s needs a value (%s): passify vars set <project> <env> %s=…\n", in.Name, firstOf(in.Description, "input"), in.Name)
		}
	}
	for svc, names := range res.Waiting {
		fmt.Fprintf(a.err, "! %s waits for %s\n", svc, strings.Join(names, ", "))
	}
	if !applied {
		fmt.Fprintln(a.err, "Nothing changed (--plan).")
	}
}

// quietWait is how long to wait for a deploy while nothing runs at all.
var quietWait = 2 * time.Minute

// followDeploys prints the deploys an apply started, prefixed by service,
// until all have finished.
func (a *app) followDeploys(ctx context.Context, c *mcp.Client, l Link, names []string, since time.Time) error {
	want := map[string]bool{}
	for _, n := range names {
		want[l.Project+"."+l.Environment+"."+n] = true
	}
	seen := map[string]int{} // op id -> log lines printed
	done := map[string]operation{}
	waits := map[string]bool{} // services said to wait for another operation
	deadline := time.Now().Add(time.Hour)
	active := time.Now()
	for len(done) < len(want) && time.Now().Before(deadline) && time.Since(active) < quietWait {
		var ops []operation
		if err := c.JSON(ctx, "GET", "/operations", url.Values{"project": {l.Project}, "limit": {"100"}}, nil, &ops); err != nil {
			return err
		}
		for _, op := range ops {
			if want[op.Target] && (op.State == "running" || op.State == "queued") {
				active = time.Now()
			}
			t, err := time.Parse(time.RFC3339Nano, op.CreatedAt)
			if want[op.Target] && op.State == "running" && err == nil && t.Before(since) && !waits[op.Target] {
				waits[op.Target] = true
				fmt.Fprintf(a.err, "%s deploys when what runs there now (%s) has finished.\n", op.Target, op.Kind)
			}
			if !want[op.Target] || op.Kind != "deploy" || err != nil || t.Before(since) {
				continue
			}
			if _, ok := done[op.Target]; ok {
				continue
			}
			var lines []struct {
				Seq  int    `json:"seq"`
				Line string `json:"line"`
			}
			if err := c.JSON(ctx, "GET", "/operations/"+url.PathEscape(op.ID)+"/logs", url.Values{"after": {strconv.Itoa(seen[op.ID])}}, nil, &lines); err != nil {
				return err
			}
			svc := op.Target[strings.LastIndex(op.Target, ".")+1:]
			for _, ln := range lines {
				fmt.Fprintf(a.out, "%-12s %s\n", svc, ln.Line)
				seen[op.ID] = ln.Seq
			}
			if op.State != "queued" && op.State != "running" && len(lines) == 0 {
				done[op.Target] = op
			}
		}
		if len(done) < len(want) {
			time.Sleep(a.poll)
		}
	}
	var failed []string
	for t, op := range done {
		if op.State != "succeeded" {
			failed = append(failed, t+": "+firstOf(op.Error, op.State))
		}
	}
	for t := range want {
		if _, ok := done[t]; !ok {
			failed = append(failed, t+": no deploy finished; see its Deployments page")
		}
	}
	sort.Strings(failed)
	if len(failed) > 0 {
		return errors.New("deploy failed:\n  " + strings.Join(failed, "\n  "))
	}
	fmt.Fprintln(a.err, "Deployed.")
	return nil
}

func (a *app) printURLs(ctx context.Context, c *mcp.Client, l Link) error {
	var svcs []serviceView
	if err := c.JSON(ctx, "GET", "/services", url.Values{"project": {l.Project}, "environment": {l.Environment}}, nil, &svcs); err != nil {
		return err
	}
	for _, s := range svcs {
		for _, u := range s.URLs {
			fmt.Fprintf(a.out, "%-12s %s\n", s.Name, u)
		}
	}
	return nil
}

// guessStack is the stack used for a folder without passify.json: one
// service, built with its Dockerfile or Railpack, or served as a static
// site when it is only files.
func guessStack(dir, project string) json.RawMessage {
	name := "web"
	svc := map[string]any{"domains": []map[string]any{{"host": "", "port": 8080}}}
	has := func(f string) bool { _, err := os.Stat(filepath.Join(dir, f)); return err == nil }
	switch {
	case has("Dockerfile"):
		if p := exposedPort(filepath.Join(dir, "Dockerfile")); p > 0 {
			svc["domains"] = []map[string]any{{"host": "", "port": p}}
		}
	case has("index.html") && !has("package.json"):
		svc = map[string]any{"kind": "static", "domains": []map[string]any{{"host": "", "port": 80}}}
	default:
		svc["build"] = map[string]any{"builder": "railpack"}
	}
	b, _ := json.MarshalIndent(map[string]any{"name": project, "services": map[string]any{name: svc}}, "", "  ")
	return b
}

var exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d+)`)

func exposedPort(file string) int {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0
	}
	m := exposeRe.FindAllSubmatch(b, -1)
	if len(m) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(string(m[len(m)-1][1]))
	return n
}

// ---------- packing a folder ----------

// alwaysSkip never leaves the machine: VCS data, dependencies Railpack and
// Dockerfiles install again, and local secrets.
var alwaysSkip = []string{".git/", ".passify/", "node_modules/", ".venv/", "__pycache__/", ".env", ".env.*", ".DS_Store"}

type ignore struct {
	pats []string
}

func loadIgnore(root string) *ignore {
	ig := &ignore{pats: append([]string{}, alwaysSkip...)}
	for _, f := range []string{".gitignore", ".dockerignore", ".passifyignore"} {
		fh, err := os.Open(filepath.Join(root, f))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			l := strings.TrimSpace(sc.Text())
			if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "!") {
				continue
			}
			ig.pats = append(ig.pats, l)
		}
		fh.Close()
	}
	return ig
}

// match reports whether rel (slash-separated, relative to the root) is
// ignored. Patterns follow .gitignore loosely: "x" matches a name at any
// depth, "/x" or "a/x" from the root, "x/" only directories.
func (ig *ignore) match(rel string, dir bool) bool {
	base := path.Base(rel)
	for _, p := range ig.pats {
		dirOnly := strings.HasSuffix(p, "/")
		p = strings.TrimSuffix(p, "/")
		if dirOnly && !dir {
			continue
		}
		p = strings.TrimPrefix(p, "**/")
		anchored := strings.Contains(p, "/")
		p = strings.TrimPrefix(p, "/")
		if anchored {
			if ok, _ := path.Match(p, rel); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(p, base); ok {
			return true
		}
	}
	return false
}

const maxPack = 512 << 20

// packFolder makes a .tar.gz of root, leaving ignored files out. Links
// are skipped: the server never follows one.
func packFolder(root string) ([]byte, int, error) {
	ig := loadIgnore(root)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if ig.match(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !(d.IsDir() || d.Type().IsRegular()) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = rel
		h.Uname, h.Gname, h.Uid, h.Gid = "", "", 0, 0
		h.ModTime = time.Unix(0, 0) // same folder, same upload id
		if d.IsDir() {
			h.Name += "/"
			return tw.WriteHeader(h)
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := io.Copy(tw, f); err != nil {
			return err
		}
		n++
		if buf.Len() > maxPack {
			return fmt.Errorf("the folder packs to more than %s: leave build output out with a .passifyignore", sizeText(maxPack))
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if err := tw.Close(); err != nil {
		return nil, 0, err
	}
	if err := gz.Close(); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), n, nil
}

func sizeText(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// ---------- variables for local commands ----------

// serviceRef picks the service a local command means: --service, the
// link's service, or the only app of the environment.
func (a *app) serviceRef(ctx context.Context, c *mcp.Client, flagSvc string) (string, error) {
	if strings.Count(flagSvc, ".") == 2 {
		return flagSvc, nil
	}
	l, _ := a.target("", "")
	name := firstOf(flagSvc, l.Service)
	if name == "" {
		var svcs []serviceView
		if err := c.JSON(ctx, "GET", "/services", url.Values{"project": {l.Project}, "environment": {l.Environment}}, nil, &svcs); err != nil {
			return "", err
		}
		var apps []string
		for _, s := range svcs {
			if s.Kind == "app" || s.Kind == "static" {
				apps = append(apps, s.Name)
			}
		}
		if len(apps) != 1 {
			return "", fmt.Errorf("%s.%s has %d apps (%s): pick one with --service, or passify link --service",
				l.Project, l.Environment, len(apps), strings.Join(apps, ", "))
		}
		name = apps[0]
	}
	return l.Project + "." + l.Environment + "." + name, nil
}

func (a *app) serviceVars(ctx context.Context, c *mcp.Client, ref string) (map[string]string, error) {
	var out struct {
		Env map[string]string `json:"env"`
	}
	if err := c.JSON(ctx, "GET", "/services/"+url.PathEscape(ref)+"/env", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Env, nil
}

// cmdRunCommand runs a local command with a service's variables.
func (a *app) cmdRunCommand(ctx context.Context, c *mcp.Client, svcFlag string, argv []string) error {
	if len(argv) == 0 {
		return errors.New("usage: passify run [--service name] -- <command> [args…]")
	}
	ref, err := a.serviceRef(ctx, c, svcFlag)
	if err != nil {
		return err
	}
	vars, err := a.serviceVars(ctx, c, ref)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Running with %d variables of %s\n", len(vars), ref)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.in, a.out, a.err
	cmd.Env = os.Environ()
	for _, k := range sortedNames(vars) {
		cmd.Env = append(cmd.Env, k+"="+vars[k])
	}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return &exitError{code: ee.ExitCode()}
		}
		return err
	}
	return nil
}

type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("the command exited with %d", e.code) }

func sortedNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (a *app) cmdEnv(ctx context.Context, c *mcp.Client, args []string) error {
	if len(args) == 0 || args[0] != "pull" {
		return errors.New("usage: passify env pull [--service name] [file, default .env]")
	}
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	svc := fs.String("service", "", "")
	pos, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	ref, err := a.serviceRef(ctx, c, *svc)
	if err != nil {
		return err
	}
	vars, err := a.serviceVars(ctx, c, ref)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Variables of %s, pulled %s. Don't commit this file.\n", ref, time.Now().Format("2006-01-02 15:04"))
	for _, k := range sortedNames(vars) {
		fmt.Fprintf(&b, "%s=%s\n", k, dotenvQuote(vars[k]))
	}
	file := firstOf(first(pos), ".env")
	if file == "-" {
		_, err := io.WriteString(a.out, b.String())
		return err
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Wrote %d variables of %s to %s\n", len(vars), ref, file)
	return nil
}

// dotenvQuote quotes a value when it needs it, the way dotenv parsers
// read double-quoted values.
func dotenvQuote(v string) string {
	if v != "" && !strings.ContainsAny(v, " \t\n\r\"'#$\\=`") {
		return v
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "$", `\$`)
	return `"` + r.Replace(v) + `"`
}

// ---------- stack files ----------

func (a *app) cmdStack(ctx context.Context, c *mcp.Client, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: passify stack export|plan|apply|link|status …")
	}
	sub := args[0]
	fs := flag.NewFlagSet("stack", flag.ContinueOnError)
	project := fs.String("project", "", "")
	env := fs.String("env", "", "")
	out := fs.String("o", "", "")
	branch := fs.String("branch", "main", "")
	filePath := fs.String("path", "passify.json", "")
	noDeploy := fs.Bool("no-deploy", false, "")
	local := fs.String("file", "", "")
	pos, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	l, root := a.target(*project, *env)
	at := "/projects/" + url.PathEscape(l.Project) + "/environments/" + url.PathEscape(l.Environment) + "/stack"
	body := map[string]any{}
	if *local != "" {
		b, err := os.ReadFile(*local)
		if err != nil {
			return err
		}
		body["file"] = string(b)
	}
	switch sub {
	case "status":
		return a.raw(ctx, c, "GET", at, nil, nil)
	case "export":
		var res struct {
			Text  string   `json:"text"`
			Notes []string `json:"notes"`
		}
		if err := c.JSON(ctx, "GET", at+"/export", nil, nil, &res); err != nil {
			return err
		}
		for _, n := range res.Notes {
			fmt.Fprintln(a.err, "note:", n)
		}
		if *out == "" {
			_, err := io.WriteString(a.out, res.Text)
			return err
		}
		if err := os.WriteFile(*out, []byte(res.Text), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(a.err, "Wrote %s from %s.%s\n", *out, l.Project, l.Environment)
		return nil
	case "link":
		repo := first(pos)
		if repo == "" {
			return errors.New("usage: passify stack link <owner/repo> [--branch main] [--path passify.json]")
		}
		if err := c.JSON(ctx, "PUT", at, nil, map[string]any{"repo": repo, "branch": *branch, "path": *filePath}, nil); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "%s.%s now follows %s in %s@%s. Apply it with passify stack apply.\n", l.Project, l.Environment, *filePath, repo, *branch)
		return nil
	case "unlink":
		return c.JSON(ctx, "PUT", at, nil, map[string]any{"repo": ""}, nil)
	case "plan", "apply":
		if *local == "" && first(pos) != "" {
			b, err := os.ReadFile(first(pos))
			if err != nil {
				return err
			}
			body["file"] = string(b)
		}
		_ = root
		if sub == "plan" {
			var plan json.RawMessage
			if err := c.JSON(ctx, "POST", at+"/plan", nil, body, &plan); err != nil {
				return err
			}
			var res applyAnswer
			_ = json.Unmarshal([]byte(`{"plan":`+string(plan)+`}`), &res)
			if a.json {
				if _, err := a.out.Write(append(plan, '\n')); err != nil {
					return err
				}
				return res.refused()
			}
			a.printApply(res, false)
			return res.refused()
		}
		if *noDeploy {
			body["deploy"] = false
		}
		started := time.Now().UTC().Add(-2 * time.Second)
		var res applyAnswer
		if err := c.JSON(ctx, "POST", at+"/apply", nil, body, &res); err != nil {
			return err
		}
		a.printApply(res, true)
		if len(res.Deploying) > 0 {
			return a.followDeploys(ctx, c, l, res.Deploying, started)
		}
		return nil
	}
	return fmt.Errorf("unknown stack command %q", sub)
}

// ---------- templates ----------

func (a *app) cmdTemplates(ctx context.Context, c *mcp.Client) error {
	var ts []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		BuiltIn     bool   `json:"builtIn"`
	}
	if err := c.JSON(ctx, "GET", "/templates", nil, nil, &ts); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(ts)
	}
	w := a.table()
	for _, t := range ts {
		mark := ""
		if !t.BuiltIn {
			mark = " (yours)"
		}
		fmt.Fprintf(w, "%s\t%s%s\t%s\n", t.ID, t.Name, mark, trim(t.Description, 70))
	}
	return w.Flush()
}

func (a *app) cmdNew(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	env := fs.String("env", "production", "")
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return errors.New("usage: passify new <template> <project> [NAME=value…]  (passify templates lists them)")
	}
	values := map[string]string{}
	for _, kv := range pos[2:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("%q: use NAME=value", kv)
		}
		values[k] = v
	}
	started := time.Now().UTC().Add(-2 * time.Second)
	var res struct {
		Project     string              `json:"project"`
		Environment string              `json:"environment"`
		Services    []string            `json:"services"`
		Deploying   []string            `json:"deploying"`
		Waiting     map[string][]string `json:"waiting"`
	}
	if err := c.JSON(ctx, "POST", "/templates/"+url.PathEscape(pos[0])+"/use", nil,
		map[string]any{"project": pos[1], "environment": *env, "values": values}, &res); err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Created %s in %s.%s\n", strings.Join(res.Services, ", "), res.Project, res.Environment)
	for svc, names := range res.Waiting {
		fmt.Fprintf(a.err, "! %s waits for %s: passify vars set %s %s NAME=…\n", svc, strings.Join(names, ", "), res.Project, res.Environment)
	}
	l := Link{Project: res.Project, Environment: res.Environment}
	if !*noWait && len(res.Deploying) > 0 {
		if err := a.followDeploys(ctx, c, l, res.Deploying, started); err != nil {
			return err
		}
	}
	return a.printURLs(ctx, c, l)
}
