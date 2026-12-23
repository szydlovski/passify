// Package cli is the passify command. Its commands come in three layers,
// like the MCP server's tools: task commands for everyday work, "op" for
// any operation in the API catalog, and "run" for a script. "api" is the
// escape hatch for a raw request.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"passify/internal/catalog"
	"passify/internal/mcp"
)

type app struct {
	out, err io.Writer
	in       io.Reader
	env      func(string) string
	hc       *http.Client
	cfg      *Config
	open     func(string) // opens the browser
	server   string       // --server
	json     bool         // --json
	poll     time.Duration
}

const usage = `passify: deploy and run services on a Passify server.

Sign in:
  login <server>             sign in through the browser (OAuth); saves a token
  login <server> --token     use the server's API token instead (read from stdin;
                             a read-only token from Settings → Access works too)
  login <server> --read-only ask the browser approval for read-only access
  logout [server]            forget a server's token
  servers                    servers you signed in to; * is the default
  use <server>               make a server the default

Everyday:
  status [project]           services, their state, and what needs attention
  deploy <service>           deploy and follow it (--rebuild, --no-wait)
  deploy <service> --dir <folder>
                             upload a folder as its source and deploy it
                             (--context sub/folder; static sites: --output)
  deploy <service> --image <ref>
                             deploy another tag or digest of its image
  restart|stop|start <service>
  rollback <service>         redeploy the revision before (--to N); no rebuild
                             while its build is still on the server
  machines                   the Passify's servers and their WireGuard mesh
  machines rename <old> <new>
                             rename a server; services that run there follow
  move <service> <server>    run a service on another server ("main": the main
                             one). --with-data takes its volumes, database or
                             files along: shows the size first, --yes runs it,
                             --replace deletes its data there. Without it the
                             data stays behind (--yes agrees)
  db upgrade <database> <version>
                             move a Postgres, MySQL or MariaDB to a new major
                             version with its data (--image when it runs one of
                             its own); it is unavailable during the copy,
                             so it needs --yes
  db old <service>           old copies of its data, left by an upgrade or a
                             move, and until when they stay
  db back <database>         run on the newest old copy again (--copy <id>)
  db forget <service> <id>   delete an old copy now (needs --yes)
  db move <stack> <service> [name]
                             move a compose stack's database, with its data,
                             into a database service of its own; shows what
                             changes first (--yes runs it, --file <path> writes
                             the changed compose file)
  db move <stack> <service> --cancel
                             start a stack that waits for its file as before
  jobs <service>             cron jobs: schedule, next and last run
  jobs run <service> <job>   run a cron job now and follow it
  logs <service>             recent logs (-n 200, -f to follow)
  traffic <service>          requests, errors, latency, visitors, top paths
                             (--range 1h|24h|7d|30d)
  uptime <service>           its checked domains: up or down, uptime, incidents
                             (--range 24h|7d|30d)
  drill [run]                the last restore drill, or run one and follow it
                             (exits 1 when it failed)
  ops [service]              recent operations
  domains <service>          its domains and addresses
  domains add <service> <host>
                             route a host to it and deploy (--port, --path,
                             --target for compose, --no-https; "platform" for
                             its platform address)
  domains set <service> <host>
                             change a domain. Options for add and set:
                             --redirect <host> [--permanent]  send visitors on
                             --access password|signin|public  who gets in
                             --allow 203.0.113.0/24,…         only from these
                             --open /api/webhooks,…           open to everyone
                             --header "Name: value"           on every response
                             --strict-https                   HTTPS only (HSTS)
                             --check /health [--check-status 200] | --no-check
                                                              uptime, every minute
                             an empty value takes an option off (--allow "")
  domains password <service> the password for --access password (on stdin;
                             --remove takes it away)
  domains remove <service> <host> [--path /api]
  domains cert <host>        get its certificate through the connected DNS zone
                             now, before the domain points at the server
  registries                 logins for private image registries
  registries add <host> --username <name>
                             save one (password or token on stdin)
  registries remove <host>
  tokens                     deploy tokens for CI
  tokens create <name> <service>…
                             a token that can only deploy these services
  tokens remove <name or id>
  vars <project>             variables per environment (values never shown)
  vars set <project> <env> NAME=value…
  vars unset <project> <env> NAME…
  vars generate <project> <env> NAME[=format[:length]]…
                             random values Passify makes and never shows
                             (format token, hex, base64, alphanumeric; e.g.
                             IMGPROXY_KEY=hex:64; or a key pair: ed25519, p256,
                             rsa → NAME and NAME_PUBLIC); names with a value
                             keep it
  vars require <project> NAME "where the value comes from"

Folders and stack files:
  link [project]             link this folder to a project (--env, --service, --create)
  up [folder]                deploy this folder: upload it, apply its passify.json
                             (or one service guessed from it), follow the deploys
                             (--project, --env, --plan, --no-wait). --plan
                             uploads the folder too, then only shows the plan
  run -- <command>           run a local command with a service's variables
                             (--service name; the linked or only app by default)
  env pull [file]            write a service's variables to .env (or -)
  stack export [-o file]     write passify.json from what an environment runs
  stack link <owner/repo>    make the environment follow the repo's passify.json
  stack plan|apply [file]    show or apply the linked (or a local) stack file;
                             plan fails when the file can't be applied
  templates                  templates to start from
  new <template> <project> [NAME=value…]
                             start a project from a template

Everything else:
  update [version]           update Passify on the server (the latest release by
                             default; --file <passifyd> uploads a build) and wait
                             until it runs again. Prints what changes first;
                             --check only prints that and installs nothing
  op --list [words]          find an operation in the API catalog
  op <name> [key=value…]     run one (--body JSON or @file, --yes if destructive)
  run <script.js|->          run a script: api.call(name, args, body), api.wait(op), console.log
  api <METHOD> <path>        raw request (--body JSON or @file)

A service is project.environment.name, e.g. acme.production.api.
Flags before the command: --server <url>, --json. PASSIFY_SERVER and
PASSIFY_TOKEN (an API or deploy token) work without login, e.g. in CI.
`

// serverVersion says which Passify the server runs, and whether a newer
// release is out: "Passify 0.8.0 at https://… (1.0.0 is out)".
func (a *app) serverVersion(ctx context.Context, c *mcp.Client) string {
	var rel struct {
		Current   string `json:"current"`
		Latest    string `json:"latest"`
		Available bool   `json:"available"`
	}
	if err := c.JSON(ctx, "GET", "/system/release", nil, nil, &rel); err != nil || rel.Current == "" {
		return ""
	}
	out := "Passify " + rel.Current + " at " + c.BaseURL
	if rel.Available && rel.Latest != "" {
		out += " (" + rel.Latest + " is out)"
	}
	return out
}

// Main runs the passify command and returns its exit code.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &app{out: stdout, err: stderr, in: stdin, env: os.Getenv, hc: &http.Client{Timeout: 2 * time.Minute}, poll: time.Second, open: openBrowser}
	if err := a.main(context.Background(), args); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		fmt.Fprintln(stderr, "passify:", err)
		var ae *mcp.APIError
		if errors.As(err, &ae) && ae.Status == 401 && a.cfg != nil {
			fmt.Fprintln(stderr, "Sign in again: passify login", a.cfg.Current)
		}
		return 1
	}
	return 0
}

func (a *app) main(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("passify", flag.ContinueOnError)
	fs.SetOutput(a.err)
	fs.StringVar(&a.server, "server", "", "server URL")
	fs.BoolVar(&a.json, "json", false, "print JSON")
	fs.Usage = func() { fmt.Fprint(a.err, usage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	var err error
	if a.cfg, err = loadConfig(); err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	args = fs.Args()
	if len(args) == 0 {
		fmt.Fprint(a.out, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(a.out, usage)
		return nil
	case "version":
		fmt.Fprintln(a.out, "passify", mcp.Version)
		if c, err := a.client(ctx); err == nil {
			if v := a.serverVersion(ctx, c); v != "" {
				fmt.Fprintln(a.out, v)
			}
		}
		return nil
	case "login":
		return a.cmdLogin(ctx, rest)
	case "logout":
		return a.cmdLogout(rest)
	case "servers":
		return a.cmdServers()
	case "use":
		return a.cmdUse(rest)
	}
	c, err := a.client(ctx)
	if err != nil {
		return err
	}
	switch cmd {
	case "status":
		return a.cmdStatus(ctx, c, rest)
	case "deploy":
		return a.cmdDeploy(ctx, c, rest)
	case "restart", "stop", "start":
		return a.cmdLifecycle(ctx, c, cmd, rest)
	case "rollback":
		return a.cmdRollback(ctx, c, rest)
	case "logs":
		return a.cmdLogs(ctx, c, rest)
	case "ops":
		return a.cmdOps(ctx, c, rest)
	case "machines":
		return a.cmdMachines(ctx, c, rest)
	case "move":
		return a.cmdMove(ctx, c, rest)
	case "db":
		return a.cmdDB(ctx, c, rest)
	case "jobs":
		return a.cmdJobs(ctx, c, rest)
	case "traffic":
		return a.cmdTraffic(ctx, c, rest)
	case "drill":
		return a.cmdDrill(ctx, c, rest)
	case "uptime":
		return a.cmdUptime(ctx, c, rest)
	case "domains":
		return a.cmdDomains(ctx, c, rest)
	case "registries":
		return a.cmdRegistries(ctx, c, rest)
	case "tokens":
		return a.cmdTokens(ctx, c, rest)
	case "vars":
		return a.cmdVars(ctx, c, rest)
	case "link":
		return a.cmdLink(ctx, c, rest)
	case "up":
		return a.cmdUp(ctx, c, rest)
	case "env":
		return a.cmdEnv(ctx, c, rest)
	case "stack":
		return a.cmdStack(ctx, c, rest)
	case "templates":
		return a.cmdTemplates(ctx, c)
	case "new":
		return a.cmdNew(ctx, c, rest)
	case "op":
		return a.cmdOp(ctx, c, rest)
	case "run":
		return a.cmdRun(ctx, c, rest)
	case "api":
		return a.cmdAPI(ctx, c, rest)
	case "update":
		return a.cmdUpdate(ctx, c, rest)
	}
	return fmt.Errorf("unknown command %q; see passify help", cmd)
}

// parse parses a command's flags wherever they appear among its arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func (a *app) printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(a.out, string(b))
	return err
}

func (a *app) table() *tabwriter.Writer { return tabwriter.NewWriter(a.out, 0, 4, 2, ' ', 0) }

// ---------- sign-in ----------

func (a *app) cmdLogin(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	useToken := fs.Bool("token", false, "")
	readOnly := fs.Bool("read-only", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	base := normalizeURL(firstOf(first(pos), a.server))
	if base == "" {
		return errors.New("usage: passify login <server>")
	}
	if !*useToken {
		if err := a.login(ctx, base, *readOnly); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Signed in to", base+a.roleNote(ctx, base))
		return nil
	}
	fmt.Fprint(a.err, "API token (data/api-token on the server, or a read-only token): ")
	b, err := io.ReadAll(io.LimitReader(a.in, 4096))
	if err != nil {
		return err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return errors.New("no token given")
	}
	c := &mcp.Client{BaseURL: base, Token: tok, Actor: actor, HTTP: a.hc}
	if err := c.JSON(ctx, "GET", "/system", nil, nil, nil); err != nil {
		return err
	}
	a.cfg.Servers[base] = &Server{URL: base, Token: tok}
	a.cfg.Current = base
	if err := a.cfg.save(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "\nSigned in to", base+a.roleNote(ctx, base), "with the token")
	return nil
}

// roleNote says " (read-only)" when the saved sign-in for base can only look.
func (a *app) roleNote(ctx context.Context, base string) string {
	srv := a.cfg.Servers[base]
	if srv == nil {
		return ""
	}
	c := &mcp.Client{BaseURL: base, Token: firstOf(srv.Access, srv.Token), Actor: actor, HTTP: a.hc}
	var who struct {
		Role string `json:"role"`
	}
	if err := c.JSON(ctx, "GET", "/auth/session", nil, nil, &who); err == nil && who.Role == "viewer" {
		return " (read-only)"
	}
	return ""
}

func (a *app) cmdLogout(args []string) error {
	base := normalizeURL(firstOf(first(args), a.server, a.cfg.Current))
	s := a.cfg.Servers[base]
	if s == nil {
		return fmt.Errorf("not signed in to %s", base)
	}
	if s.Refresh != "" && s.TokenURL != "" {
		_, _ = a.hc.PostForm(strings.TrimSuffix(s.TokenURL, "/token")+"/revoke", url.Values{"token": {s.Refresh}})
	}
	delete(a.cfg.Servers, base)
	if a.cfg.Current == base {
		a.cfg.Current = ""
		for k := range a.cfg.Servers {
			a.cfg.Current = k
			break
		}
	}
	if err := a.cfg.save(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Signed out of", base)
	return nil
}

func (a *app) cmdServers() error {
	keys := make([]string, 0, len(a.cfg.Servers))
	for k := range a.cfg.Servers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		fmt.Fprintln(a.out, "No servers. Sign in with passify login <server>.")
		return nil
	}
	w := a.table()
	for _, k := range keys {
		mark, how := " ", "login"
		if k == a.cfg.Current {
			mark = "*"
		}
		if a.cfg.Servers[k].Token != "" {
			how = "API token"
		}
		fmt.Fprintf(w, "%s %s\t%s\n", mark, k, how)
	}
	return w.Flush()
}

func (a *app) cmdUse(args []string) error {
	base := normalizeURL(first(args))
	if a.cfg.Servers[base] == nil {
		return fmt.Errorf("not signed in to %s: run passify login %s", base, base)
	}
	a.cfg.Current = base
	return a.cfg.save()
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// ---------- everyday ----------

type serviceView struct {
	ID               string `json:"id"`
	Project          string `json:"project"`
	Environment      string `json:"environment"`
	Name             string `json:"name"`
	Kind             string `json:"kind"`
	Revision         int    `json:"revision"`
	DeployedRevision int    `json:"deployedRevision"`
	Desired          string `json:"desired"`
	PendingChanges   bool   `json:"pendingChanges"`
	Status           struct {
		State   string `json:"state"`
		Health  string `json:"health"`
		Running int    `json:"running"`
		Total   int    `json:"total"`
	} `json:"status"`
	Spec struct {
		Image string `json:"image"`
		Git   *struct {
			Repo, Branch string
		} `json:"git"`
		Bucket *struct {
			Shared bool `json:"shared"`
		} `json:"bucket"`
		Database *struct {
			Engine, Version string
			Shared          bool
		} `json:"database"`
		Domains []struct {
			Host string `json:"host"`
		} `json:"domains"`
		Server string `json:"server"`
	} `json:"spec"`
	URLs []string `json:"urls"`
}

func (s serviceView) ref() string { return s.Project + "." + s.Environment + "." + s.Name }

func (s serviceView) source() string {
	switch {
	case s.Spec.Image != "":
		return s.Spec.Image
	case s.Spec.Git != nil && strings.HasPrefix(s.Spec.Git.Repo, "upload:"):
		return "folder " + strings.TrimPrefix(s.Spec.Git.Repo, "upload:")[:min(7, len(s.Spec.Git.Repo)-7)]
	case s.Spec.Git != nil:
		return s.Spec.Git.Repo + "@" + s.Spec.Git.Branch
	case s.Spec.Bucket != nil && s.Spec.Bucket.Shared:
		return "bucket (shared)"
	case s.Spec.Database != nil && s.Spec.Database.Shared:
		return s.Spec.Database.Engine + " " + s.Spec.Database.Version + " (shared)"
	case s.Spec.Database != nil:
		return s.Spec.Database.Engine + " " + s.Spec.Database.Version
	}
	return s.Kind
}

func (a *app) cmdStatus(ctx context.Context, c *mcp.Client, args []string) error {
	q := url.Values{}
	if p := first(args); p != "" {
		q.Set("project", p)
	}
	var svcs []serviceView
	if err := c.JSON(ctx, "GET", "/services", q, nil, &svcs); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(svcs)
	}
	if len(svcs) == 0 {
		fmt.Fprintln(a.out, "No services.")
		return nil
	}
	sort.Slice(svcs, func(i, j int) bool { return svcs[i].ref() < svcs[j].ref() })
	if v := a.serverVersion(ctx, c); v != "" {
		fmt.Fprintln(a.err, v)
	}
	w := a.table()
	fmt.Fprintln(w, "SERVICE\tSTATE\tREV\tSOURCE\tDOMAINS")
	var notes []string
	for _, s := range svcs {
		state := firstOf(s.Status.State, "new")
		if s.Status.Health != "" && s.Status.Health != "healthy" {
			state += " (" + s.Status.Health + ")"
		}
		rev := strconv.Itoa(s.DeployedRevision)
		if s.PendingChanges {
			rev += "→" + strconv.Itoa(s.Revision)
			notes = append(notes, s.ref()+" has changes that aren't deployed")
		}
		if s.Desired == "running" && s.Status.State != "" && s.Status.State != "running" {
			notes = append(notes, s.ref()+" is "+s.Status.State)
		}
		var hosts []string
		for _, u := range s.URLs {
			hosts = append(hosts, strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"))
		}
		if len(s.URLs) == 0 {
			for _, d := range s.Spec.Domains {
				if d.Host != "" {
					hosts = append(hosts, d.Host)
				}
			}
		}
		src := s.source()
		if s.Spec.Server != "" {
			src += " @ " + s.Spec.Server
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.ref(), state, rev, src, strings.Join(hosts, " "))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintln(a.out, "!", n)
	}
	return nil
}

type operation struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	State     string `json:"state"`
	Target    string `json:"target"`
	Actor     string `json:"actor"`
	Error     string `json:"error"`
	CreatedAt string `json:"createdAt"`
}

// follow prints an operation's log as it runs and fails when it fails.
func (a *app) follow(ctx context.Context, c *mcp.Client, op operation) error {
	if a.json {
		defer func() { _ = a.printJSON(op) }()
	} else {
		fmt.Fprintf(a.err, "%s %s (%s)\n", op.Kind, op.Target, op.ID)
	}
	after := 0
	for {
		var lines []struct {
			Seq  int    `json:"seq"`
			Line string `json:"line"`
		}
		if err := c.JSON(ctx, "GET", "/operations/"+url.PathEscape(op.ID)+"/logs", url.Values{"after": {strconv.Itoa(after)}}, nil, &lines); err != nil {
			return err
		}
		for _, l := range lines {
			if !a.json {
				fmt.Fprintln(a.out, l.Line)
			}
			after = l.Seq
		}
		if op.State != "queued" && op.State != "running" && len(lines) == 0 {
			break
		}
		if op.State == "queued" || op.State == "running" {
			time.Sleep(a.poll)
			if err := c.JSON(ctx, "GET", "/operations/"+url.PathEscape(op.ID), nil, nil, &op); err != nil {
				return err
			}
		}
	}
	if op.State != "succeeded" {
		return fmt.Errorf("%s %s: %s", op.Kind, op.State, op.Error)
	}
	if !a.json {
		fmt.Fprintln(a.err, "Done:", op.Kind, op.State)
	}
	return nil
}

func (a *app) startOp(ctx context.Context, c *mcp.Client, path string, q url.Values, body any, wait bool) error {
	var op operation
	if err := c.JSON(ctx, "POST", path, q, body, &op); err != nil {
		return err
	}
	if !wait {
		if a.json {
			return a.printJSON(op)
		}
		fmt.Fprintf(a.out, "%s %s started: %s\n", op.Kind, op.Target, op.ID)
		return nil
	}
	return a.follow(ctx, c, op)
}

func needService(pos []string, cmd string) (string, error) {
	if len(pos) != 1 {
		return "", fmt.Errorf("usage: passify %s <project.environment.name>", cmd)
	}
	return url.PathEscape(pos[0]), nil
}

func (a *app) cmdDeploy(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	rebuild := fs.Bool("rebuild", false, "")
	noWait := fs.Bool("no-wait", false, "")
	dir := fs.String("dir", "", "")
	image := fs.String("image", "", "")
	ctxDir := fs.String("context", "", "")
	output := fs.String("output", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	svc, err := needService(pos, "deploy")
	if err != nil {
		return err
	}
	if *dir != "" {
		if *image != "" {
			return errors.New("use either --dir or --image")
		}
		return a.deployFolder(ctx, c, svc, *dir, *ctxDir, *output, !*noWait)
	}
	q := url.Values{}
	if *rebuild {
		q.Set("rebuild", "1")
	}
	var body any
	if *image != "" {
		body = map[string]any{"image": *image}
	}
	return a.startOp(ctx, c, "/services/"+svc+"/deploy", q, body, !*noWait)
}

func (a *app) cmdLifecycle(ctx context.Context, c *mcp.Client, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	svc, err := needService(pos, cmd)
	if err != nil {
		return err
	}
	return a.startOp(ctx, c, "/services/"+svc+"/"+cmd, nil, nil, !*noWait)
}

func (a *app) cmdRollback(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	to := fs.Int("to", 0, "")
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	svc, err := needService(pos, "rollback")
	if err != nil {
		return err
	}
	return a.startOp(ctx, c, "/services/"+svc+"/rollback", nil, map[string]any{"revision": *to}, !*noWait)
}

func (a *app) cmdLogs(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	n := fs.Int("n", 200, "")
	follow := fs.Bool("f", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	svc, err := needService(pos, "logs")
	if err != nil {
		return err
	}
	q := url.Values{"tail": {strconv.Itoa(*n)}}
	if *follow {
		q.Set("follow", "1")
	}
	return a.stream(ctx, c, "/services/"+svc+"/logs", q, a.out)
}

func (a *app) cmdOps(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("ops", flag.ContinueOnError)
	n := fs.Int("n", 20, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*n)}}
	if s := first(pos); s != "" {
		q.Set("service", s)
	}
	var ops []operation
	if err := c.JSON(ctx, "GET", "/operations", q, nil, &ops); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(ops)
	}
	w := a.table()
	fmt.Fprintln(w, "ID\tKIND\tTARGET\tSTATE\tBY\tWHEN")
	for _, o := range ops {
		state := o.State
		if o.Error != "" {
			state += ": " + trim(o.Error, 60)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", o.ID, o.Kind, o.Target, state, o.Actor, ago(o.CreatedAt))
	}
	return w.Flush()
}

// cmdJobs lists a service's cron jobs, or runs one now.
func (a *app) cmdJobs(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("jobs", flag.ContinueOnError)
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 && pos[0] == "run" {
		if len(pos) != 3 {
			return errors.New("usage: passify jobs run <service> <job>")
		}
		return a.startOp(ctx, c, "/services/"+pos[1]+"/jobs/"+url.PathEscape(pos[2])+"/run", nil, nil, !*noWait)
	}
	svc, err := needService(pos, "jobs")
	if err != nil {
		return err
	}
	var out struct {
		Jobs []struct {
			Name     string      `json:"name"`
			Schedule string      `json:"schedule"`
			Command  string      `json:"command"`
			Paused   bool        `json:"paused"`
			Next     string      `json:"next"`
			Running  string      `json:"running"`
			Deployed bool        `json:"deployed"`
			Last     []operation `json:"last"`
		} `json:"jobs"`
		Timezone string `json:"timezone"`
	}
	if err := c.JSON(ctx, "GET", "/services/"+svc+"/jobs", nil, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if len(out.Jobs) == 0 {
		fmt.Fprintln(a.out, "No cron jobs. Add them to the spec's cron list.")
		return nil
	}
	w := a.table()
	fmt.Fprintf(w, "JOB\tSCHEDULE (%s)\tNEXT\tLAST RUN\tCOMMAND\n", out.Timezone)
	for _, j := range out.Jobs {
		next := j.Next
		if t, err := time.Parse(time.RFC3339, j.Next); err == nil {
			next = t.Local().Format("Jan 2 15:04")
		}
		switch {
		case j.Paused:
			next = "paused"
		case !j.Deployed:
			next = "not deployed"
		}
		last := "never"
		if j.Running != "" {
			last = "running " + j.Running
		} else if len(j.Last) > 0 {
			last = j.Last[0].State + " " + ago(j.Last[0].CreatedAt)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", j.Name, j.Schedule, next, last, trim(j.Command, 50))
	}
	return w.Flush()
}

func trim(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n-1] + "…"
	}
	return s
}

func ago(iso string) string {
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return iso
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d d ago", int(d.Hours()/24))
}

func (a *app) cmdVars(ctx context.Context, c *mcp.Client, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: passify vars <project> | vars set|unset|generate|require …")
	}
	switch args[0] {
	case "set", "unset", "generate":
		if len(args) < 4 {
			return fmt.Errorf("usage: passify vars %s <project> <env> NAME…", args[0])
		}
		project, env := args[1], args[2]
		body := map[string]any{}
		if args[0] == "set" {
			vals := map[string]string{}
			for _, kv := range args[3:] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("%q: use NAME=value", kv)
				}
				vals[k] = v
			}
			body["values"] = map[string]any{env: vals}
		} else if args[0] == "generate" {
			gen := map[string]string{}
			for _, kv := range args[3:] {
				k, recipe, _ := strings.Cut(kv, "=")
				gen[k] = recipe
			}
			body["generate"] = map[string]any{env: gen}
		} else {
			body["unset"] = map[string]any{env: args[3:]}
		}
		var resp struct {
			Redeploy []string `json:"redeploy"`
		}
		if err := c.JSON(ctx, "PUT", "/projects/"+url.PathEscape(project)+"/variables", nil, body, &resp); err != nil {
			return err
		}
		if len(resp.Redeploy) > 0 {
			fmt.Fprintln(a.out, "Saved. Redeploy to apply:", strings.Join(resp.Redeploy, ", "))
		} else {
			fmt.Fprintln(a.out, "Saved.")
		}
		return nil
	case "require":
		if len(args) != 4 {
			return errors.New(`usage: passify vars require <project> NAME "where the value comes from"`)
		}
		if err := c.JSON(ctx, "PUT", "/projects/"+url.PathEscape(args[1])+"/inputs/"+url.PathEscape(args[2]), nil,
			map[string]string{"description": args[3]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "%s is now a required input of %s.\n", args[2], args[1])
		return nil
	}
	var grid struct {
		Environments []string `json:"environments"`
		Variables    []struct {
			Name  string `json:"name"`
			Input bool   `json:"input"`
			Cells map[string]struct {
				Set         bool   `json:"set"`
				Fingerprint string `json:"fingerprint"`
			} `json:"cells"`
		} `json:"variables"`
		Needed []struct {
			Environment, Name string
		} `json:"needed"`
	}
	if err := c.JSON(ctx, "GET", "/projects/"+url.PathEscape(args[0])+"/variables", nil, nil, &grid); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(grid)
	}
	w := a.table()
	fmt.Fprintln(w, "NAME\t"+strings.ToUpper(strings.Join(grid.Environments, "\t")))
	for _, v := range grid.Variables {
		row := v.Name
		if v.Input {
			row += " (input)"
		}
		for _, e := range grid.Environments {
			cell := v.Cells[e]
			switch {
			case cell.Set:
				row += "\tset " + cell.Fingerprint
			case v.Input:
				row += "\tmissing"
			default:
				row += "\t-"
			}
		}
		fmt.Fprintln(w, row)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, n := range grid.Needed {
		fmt.Fprintf(a.out, "! %s needs %s\n", n.Environment, n.Name)
	}
	return nil
}

// ---------- everything else ----------

func readBody(spec string, in io.Reader) (any, error) {
	if spec == "" {
		return nil, nil
	}
	var b []byte
	switch {
	case spec == "-":
		var err error
		if b, err = io.ReadAll(in); err != nil {
			return nil, err
		}
	case strings.HasPrefix(spec, "@"):
		var err error
		if b, err = os.ReadFile(spec[1:]); err != nil {
			return nil, err
		}
	default:
		b = []byte(spec)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("the body is not JSON: %w", err)
	}
	return v, nil
}

func (a *app) cmdOp(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("op", flag.ContinueOnError)
	list := fs.Bool("list", false, "")
	bodySpec := fs.String("body", "", "")
	yes := fs.Bool("yes", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *list || len(pos) == 0 {
		rs := catalog.Search(strings.Join(pos, " "))
		if a.json {
			return a.printJSON(rs)
		}
		w := a.table()
		for _, r := range rs {
			d := r.Description
			if r.Destructive {
				d = "[destructive] " + d
			}
			params := ""
			for _, p := range r.Params() {
				params += " " + p + "=…"
			}
			fmt.Fprintf(w, "%s%s\t%s\n", r.Name, params, trim(d, 100))
		}
		return w.Flush()
	}
	r, ok := catalog.ByName(pos[0])
	if !ok {
		return fmt.Errorf("no operation %q; try passify op --list %s", pos[0], pos[0])
	}
	if r.Stream() {
		return fmt.Errorf("%s is a stream; use passify logs or the panel", r.Name)
	}
	if r.Destructive && !*yes {
		return fmt.Errorf("%s is destructive: add --yes to run it", r.Name)
	}
	kv := map[string]string{}
	for _, p := range pos[1:] {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			return fmt.Errorf("%q: use key=value", p)
		}
		kv[k] = v
	}
	path, rest, missing := r.Fill(kv)
	if len(missing) > 0 {
		return fmt.Errorf("%s needs %s", r.Name, strings.Join(missing, "=…, ")+"=…")
	}
	q := url.Values{}
	for k, v := range rest {
		q.Set(k, v)
	}
	body, err := readBody(*bodySpec, a.in)
	if err != nil {
		return err
	}
	return a.raw(ctx, c, r.Method, path, q, body)
}

// raw sends a request and prints the answer as it came.
func (a *app) raw(ctx context.Context, c *mcp.Client, method, path string, q url.Values, body any) error {
	resp, err := c.Do(ctx, method, path, q, body)
	if err != nil {
		return err
	}
	if err := resp.Err(); err != nil {
		return err
	}
	out := resp.Body
	if strings.Contains(resp.ContentType, "json") {
		var v any
		if json.Unmarshal(out, &v) == nil {
			return a.printJSON(v)
		}
	}
	if len(out) == 0 {
		fmt.Fprintln(a.out, resp.Status, http.StatusText(resp.Status))
		return nil
	}
	_, err = a.out.Write(out)
	return err
}

func (a *app) cmdAPI(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("api", flag.ContinueOnError)
	bodySpec := fs.String("body", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: passify api <METHOD> <path> [--body JSON|@file|-]")
	}
	u, err := url.Parse(pos[1])
	if err != nil {
		return err
	}
	body, err := readBody(*bodySpec, a.in)
	if err != nil {
		return err
	}
	return a.raw(ctx, c, strings.ToUpper(pos[0]), u.Path, u.Query(), body)
}

func (a *app) cmdRun(ctx context.Context, c *mcp.Client, args []string) error {
	// passify run [--service x] -- cmd … runs a local command with a
	// service's variables; passify run script.js runs a script.
	script := false
	for i, arg := range args {
		if arg == "--" {
			fs := flag.NewFlagSet("run", flag.ContinueOnError)
			svc := fs.String("service", "", "")
			if _, err := parse(fs, args[:i]); err != nil {
				return err
			}
			return a.cmdRunCommand(ctx, c, *svc, args[i+1:])
		}
		if arg == "-" || strings.HasSuffix(arg, ".js") {
			script = true
		}
	}
	if !script && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return a.cmdRunCommand(ctx, c, "", args)
	}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	timeout := fs.Int("timeout", 60, "")
	destructive := fs.Bool("allow-destructive", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: passify run <script.js|-> [--timeout 60] [--allow-destructive]")
	}
	var src []byte
	if pos[0] == "-" {
		src, err = io.ReadAll(a.in)
	} else {
		src, err = os.ReadFile(pos[0])
	}
	if err != nil {
		return err
	}
	res, err := mcp.RunScript(ctx, c, string(src), *timeout, *destructive)
	if err != nil {
		return err
	}
	if a.json {
		if err := a.printJSON(res); err != nil {
			return err
		}
	} else {
		for _, l := range res.Log {
			fmt.Fprintln(a.out, l)
		}
		if res.Result != nil {
			if err := a.printJSON(res.Result); err != nil {
				return err
			}
		}
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	return nil
}

// deployFolder uploads a folder as an app's or static site's source
// through a single-use upload URL and follows the deploy it starts.
func (a *app) deployFolder(ctx context.Context, c *mcp.Client, svc, dir, ctxDir, output string, wait bool) error {
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	body := map[string]any{}
	if ctxDir != "" {
		body["context"] = ctxDir
	}
	if output != "" {
		body["output"] = output
	}
	var slot struct {
		URL string `json:"url"`
	}
	if err := c.JSON(ctx, "POST", "/services/"+svc+"/upload-url", nil, body, &slot); err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Packing %s…\n", root)
	data, n, err := packFolder(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Uploading %d files (%s)…\n", n, sizeText(len(data)))
	req, err := http.NewRequestWithContext(ctx, "PUT", slot.URL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := a.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var res struct {
		Operation string `json:"operation"`
		Error     struct {
			Message string `json:"message"`
			Hint    string `json:"hint"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &res)
	if resp.StatusCode >= 300 || res.Operation == "" {
		msg := res.Error.Message
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		if res.Error.Hint != "" {
			msg += " (" + res.Error.Hint + ")"
		}
		return fmt.Errorf("upload failed: %s %s", resp.Status, msg)
	}
	var op operation
	if err := c.JSON(ctx, "GET", "/operations/"+res.Operation, nil, nil, &op); err != nil {
		return err
	}
	if !wait {
		fmt.Fprintf(a.out, "%s %s started: %s\n", op.Kind, op.Target, op.ID)
		return nil
	}
	return a.follow(ctx, c, op)
}
