package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is reported to MCP clients.
const Version = "1.3.0"

const instructions = `Passify deploys and runs services (apps from Git or an image, static sites from Git, databases: Postgres, MySQL, MariaDB, MongoDB or Redis, compose stacks) on Docker.
Git apps build with their Dockerfile, or with Railpack when there is none (build.builder: dockerfile or railpack; build.command and build.start override what Railpack detects; Railpack apps get PORT = the first domain's port). A static site ({kind:static, git:{repo}, static:{output?, spa?}}) is built the same way (or build.builder none: the files published as they are, as the panel's Drop page does) and its files are served by the proxy, no container; rollback to a build still on the server is instant. Automatic addresses: when the instance has a platform domain (overview shows it), every routed domain also answers at <service>-<environment>-<project>.<platform domain>; a domain entry with no host ({port}, compose also {port, target}) gets only that automatic address, and a static site with no domains at all gets it by itself. Apps, workers, databases, buckets and compose stacks with no domains get no address. Without a platform domain there are no automatic addresses. The urls in overview and get_service list what a service answers at.
Workers are apps without domains. Apps can also have preDeploy (a sh -c command run once per deploy in the new image before it gets traffic, e.g. migrations), cron ([{name, schedule:"*/15 * * * *" or @daily, command, timeout?}] run in one-off containers of the deployed image), ports ([{port, public?, public6?}] raw TCP published on the server; public 0 lets Passify pick one) and limits ({cpus:0.5, memory:512} MiB), stopGrace (seconds before a stopping container is killed, default 10) and init:true (a tiny init as PID 1 that passes SIGTERM on, for node/python/shell apps that ignore it and are killed on every deploy). Cron and port changes apply without a restart. server ("name" from servers.list; empty = the main server) runs any service (app, worker, database, bucket, static site, compose stack) on another server joined over the WireGuard mesh; the main server still builds images and serves every domain, and services in one environment reach each other by name across servers. Changing server starts the service fresh there and nothing is copied: volumes, database data and bucket files stay on the old server, and the update_spec plan lists them under warnings; show those to the person before applying (to keep data: back up, move, restore).
A bucket ({kind:bucket, bucket:{name?, quota?, region?}}) is S3-compatible storage (region us-east-1 unless bucket.region says otherwise; use ${{files.region}} rather than assuming it); other services use ${{files.endpoint}}, .bucket, .accessKeyId, .secretAccessKey, .region; a domain on port 3900 exposes the S3 API, on 3902 the files publicly.
A database is dedicated ({kind:database, database:{engine, version}}: its own server and volume, any engine) or shared ({kind:database, database:{engine:"postgres", shared:true, connections?}}: a database and login of its own on the one Postgres server Passify runs for the instance; cheap for small apps, but it shares that server's CPU, memory, version and restarts, has no extra databases, ports, limits or other server, and connections caps its open connections, default 20). Passify names a shared database and its login; ${{db.url}} works the same for both. Shared or dedicated is fixed once created: to change, create the other kind and restore a backup into it.
Start with overview: it says which Passify version runs here; features newer than that version are missing, so don't rely on them.
Address a service by id or as "project.environment.name", e.g. "acme.production.api".
Changes are operations: deploy, restart, stop, start, rollback and delete return an operation id; pass wait=true or use get_operation to follow it.
Updating Passify itself (system.update) restarts it: ask the person in the conversation first, naming the version, and call it only after they say yes.
To deploy files from your own machine or sandbox (a built site, a folder not in Git), use deploy with upload=true and send the folder with the tar|curl command it returns; never base64 files into a tool call. Where the passify CLI is installed and signed in, "passify deploy <service> --dir <folder>" (one existing service) or "passify up <folder>" (a folder with passify.json) uploads, deploys and follows the log in one step.
To change a service: get_service, edit the spec, update_spec without apply to see the plan, then again with apply=true (and deploy=true to roll it out).
Secret values (env vars, build secrets/args, passwords, secret file contents, tokens) are shown as "<hidden>"; leave "<hidden>" in a spec to keep the stored value.
Shared values live in project variables per environment (the variables tool) and are referenced as ${{env.NAME}}; ${{db.url}} (postgres://, mysql://, mongodb:// or redis://), ${{db.<database>.url}} and ${{svc.host}} point at other services of the same environment.
Never ask a person to paste a secret into the chat: declare it as a required input (variables with require: {NAME: "where it comes from"}) and reference it as ${{env.NAME}}; the person fills it in on the project's Variables tab, and services that use it can't deploy until then. For secrets nobody has to know (session keys, signing salts), let Passify make them: variables with generate: {production: {KEY: "hex:64"}}; formats token, hex, base64, alphanumeric. variables also copies, moves, promotes or links values without revealing them.
Several services can share a host on different paths (SPA on "/", API on "/api"); a host+path two services claim is refused.
Everything else (environments, DNS providers, the tunnel, alerts, GitHub, updates, restores…) is reachable with find_operations then call_operation. For work that takes many calls (copy 12 variables and redeploy what changed), write one run_script.`

// NewServer builds the MCP server around an API client.
func NewServer(c *Client) *sdk.Server { return newServer(c, 30*time.Minute) }

// RemoteMaxWait is how long one tool call over HTTP waits for an
// operation: hosted MCP clients give up on a call after about a minute,
// so a wait returns before that with progress and asks to be called again.
const RemoteMaxWait = 45 * time.Second

func newServer(c *Client, maxWait time.Duration) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "passify", Title: "Passify", Version: Version},
		&sdk.ServerOptions{Instructions: instructions})
	t := &tools{c: c, poll: time.Second, maxWait: maxWait}
	t.register(s)
	return s
}

type tools struct {
	c    *Client
	poll time.Duration // how often wait loops poll an operation
	// maxWait caps one call's wait (timeoutSeconds can't go past it).
	maxWait time.Duration
}

func ptr[T any](v T) *T { return &v }

var (
	readOnly    = &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)}
	safeWrite   = &sdk.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(false)}
	disruptive  = &sdk.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(false)}
	destructive = &sdk.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(true)}
)

// ---- inputs ----

type serviceRef struct {
	Service string `json:"service" jsonschema:"service id or project.environment.name, e.g. acme.production.api"`
}

type waitOpts struct {
	Wait           bool `json:"wait,omitempty" jsonschema:"block until the operation finishes and return its final state and log tail"`
	TimeoutSeconds int  `json:"timeoutSeconds,omitempty" jsonschema:"how long this call waits, default 600, max 1800; over the hosted (HTTP) MCP one call waits at most 45 s, then returns progress and you call get_operation with wait=true again"`
}

type getServiceIn struct {
	serviceRef
	Revisions bool `json:"revisions,omitempty" jsonschema:"also list the spec revision history"`
}

type createServiceIn struct {
	Project     string         `json:"project" jsonschema:"project name or id"`
	Environment string         `json:"environment,omitempty" jsonschema:"environment name, default production"`
	Name        string         `json:"name" jsonschema:"service name: lowercase letters, digits and dashes"`
	Spec        map[string]any `json:"spec" jsonschema:"the service spec, e.g. {kind:app, image:nginx:1, domains:[{host,port}]}, {kind:app, git:{repo:owner/name}, domains:[{host,port:8080}]}, {kind:static, git:{repo:owner/site}, domains:[{host}]} or {kind:database, database:{engine:postgres, version:17-alpine}} or {kind:bucket}"`
	Deploy      bool           `json:"deploy,omitempty" jsonschema:"deploy right after creating"`
	Upload      bool           `json:"upload,omitempty" jsonschema:"for an app or static site whose files come from your shell: no git or image needed; the answer has a single-use upload URL and the tar|curl command that deploys it"`
	Context     *string        `json:"context,omitempty" jsonschema:"with upload: the folder inside the archive to build (default: its top)"`
	Output      *string        `json:"output,omitempty" jsonschema:"with upload, static sites: the folder that holds the site; '.' when you upload finished files"`
	waitOpts
}

type updateSpecIn struct {
	serviceRef
	Spec     map[string]any `json:"spec" jsonschema:"the complete new spec (not a patch): start from get_service; keep <hidden> values to keep secrets"`
	Apply    bool           `json:"apply,omitempty" jsonschema:"save the new revision; without it only the plan (diff) is returned"`
	Deploy   bool           `json:"deploy,omitempty" jsonschema:"with apply: deploy the new revision right away"`
	Revision int            `json:"revision,omitempty" jsonschema:"the revision you edited, to refuse the save if someone changed it since; default: current"`
	waitOpts
}

type deployIn struct {
	serviceRef
	Rebuild bool    `json:"rebuild,omitempty" jsonschema:"rebuild the image without the Docker build cache"`
	Upload  bool    `json:"upload,omitempty" jsonschema:"deploy a folder from your shell instead: returns a single-use upload URL (15 min) and the tar|curl command to send it; nothing is deployed until the upload arrives"`
	Context *string `json:"context,omitempty" jsonschema:"with upload: the folder inside the archive to build (default: its top)"`
	Output  *string `json:"output,omitempty" jsonschema:"with upload, static sites: the folder inside the build context that holds the site; '.' when you upload finished files (e.g. a built dist/)"`
	waitOpts
}

type operationIn struct {
	Operation string `json:"operation,omitempty" jsonschema:"operation id (op_…); omit to list recent operations"`
	Service   string `json:"service,omitempty" jsonschema:"when listing: only this service's operations"`
	Logs      int    `json:"logs,omitempty" jsonschema:"include the last N log lines of the operation (default 40 when waiting)"`
	waitOpts
}

type logsIn struct {
	serviceRef
	Tail  int  `json:"tail,omitempty" jsonschema:"number of lines, default 200, max 5000"`
	Stats bool `json:"stats,omitempty" jsonschema:"also show current CPU and memory per container"`
}

type domainsIn struct {
	Service string `json:"service,omitempty" jsonschema:"only this service's domains; omit for the whole DNS overview"`
}

type deleteIn struct {
	serviceRef
	Confirm      string `json:"confirm" jsonschema:"repeat the service as project.environment.name to confirm"`
	PurgeVolumes bool   `json:"purgeVolumes,omitempty" jsonschema:"also delete the service's volumes: its data is gone for good"`
	waitOpts
}

// ---- registration ----

func (t *tools) register(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "overview", Title: "Overview",
		Description: "The Passify version this server runs (and the latest release), projects with their environments, services with live state, source and domains, the server's CPU, memory and disks, and what needs attention: services down or unhealthy, undeployed changes, missing inputs, operations that failed in the last day. Filter by project and environment.",
		Annotations: readOnly}, t.overview)
	sdk.AddTool(s, &sdk.Tool{Name: "get_service", Title: "Get service",
		Description: "One service: its full spec (secret values hidden), live status, deployed vs current revision, references and any running operation. revisions=true adds the spec history.",
		Annotations: readOnly}, t.getService)
	sdk.AddTool(s, &sdk.Tool{Name: "create_service", Title: "Create service",
		Description: "Create a service from a spec, creating its project and environment if they don't exist; deploy=true also deploys it (wait=true to follow). Database passwords are generated. " +
			"upload=true creates an app or static site whose files come from your shell (no git or image): the answer's upload has a single-use URL and the tar|curl command that sends the folder and deploys it.",
		Annotations: safeWrite}, t.createService)
	sdk.AddTool(s, &sdk.Tool{Name: "update_spec", Title: "Plan or apply a spec change",
		Description: "Change a service's spec. Always shows the plan (diff and effect: none, routes, restart, rebuild…) first; nothing is saved unless apply=true. With apply=true and deploy=true the new revision is rolled out.",
		Annotations: safeWrite}, t.updateSpec)
	sdk.AddTool(s, &sdk.Tool{Name: "deploy", Title: "Deploy service",
		Description: "Deploy a service's current spec revision (pull or build, then replace containers). rebuild=true builds without cache. Refused while an input it references has no value. Returns the operation; wait=true follows it to the end. " +
			"upload=true deploys a local folder instead, without its bytes passing through this conversation: it returns a single-use URL; from your shell run tar czf - -C <folder> . | curl -fsS -T - '<url>', which answers with the deploy operation to follow with get_operation. The upload becomes the service's source (Git pushes stop redeploying it). For a built static site upload the output folder with output='.'.",
		Annotations: safeWrite}, t.deploy)
	sdk.AddTool(s, &sdk.Tool{Name: "service_action", Title: "Restart, stop, start or roll back",
		Description: "restart, stop or start a deployed service's containers (stop takes it offline until started; no data is lost), or rollback: re-apply an earlier revision as a new one and deploy it.",
		Annotations: disruptive}, t.serviceAction)
	sdk.AddTool(s, &sdk.Tool{Name: "get_operation", Title: "Operation status",
		Description: "State, steps, error and actor of an operation (deploy, restart, …), optionally with its log tail; wait=true blocks until it finishes. Without an operation id, lists recent operations.",
		Annotations: readOnly}, t.getOperation)
	sdk.AddTool(s, &sdk.Tool{Name: "service_logs", Title: "Service logs",
		Description: "The last lines of a service's container logs; stats=true adds current CPU and memory per container.",
		Annotations: readOnly}, t.logs)
	sdk.AddTool(s, &sdk.Tool{Name: "variables", Title: "Project variables",
		Description: "A project's shared variables across environments: set or missing, a fingerprint (equal values match; values are never shown), which services use each, and inputs still needed. Also sets or unsets values, declares required inputs for a person to fill in, generates random secrets (hex, base64, alphanumeric or token, any length), and copies, moves, promotes or links values without revealing them. Returns which services to redeploy.",
		Annotations: safeWrite}, t.variables)
	sdk.AddTool(s, &sdk.Tool{Name: "domains", Title: "Domains and DNS",
		Description: "A service's domains with DNS record state (ok, created, conflict, no_zone, …) and routes; without a service, the whole DNS overview.",
		Annotations: readOnly}, t.domains)
	sdk.AddTool(s, &sdk.Tool{Name: "backups", Title: "Backups",
		Description: "Backup jobs per service (databases dumped, volumes archived, daily hour) with recent runs; for one service or project, or all. With service and enabled/hour/databases/volumes it changes that job; runNow starts a backup.",
		Annotations: safeWrite}, t.backups)
	sdk.AddTool(s, &sdk.Tool{Name: "delete_service", Title: "Delete service",
		Description: "DESTRUCTIVE: removes a service, its containers and routes. purgeVolumes=true also deletes its volumes, which loses its data for good. Requires confirm to repeat project.environment.name. Ask the user first.",
		Annotations: destructive}, t.deleteService)
	sdk.AddTool(s, &sdk.Tool{Name: "find_operations", Title: "Find operations",
		Description: "Search everything Passify can do (every API operation: name, parameters, description) for what the other tools don't cover: environments, DNS providers, the tunnel, alerts, GitHub, updates, volumes, restores… Then call_operation.",
		Annotations: readOnly}, t.findOperations)
	sdk.AddTool(s, &sdk.Tool{Name: "call_operation", Title: "Call an operation",
		Description: "Run one operation by name (find it with find_operations) with args (path and query parameters) and a JSON body. Destructive operations need confirm=true, after asking the user. Secret values in answers are hidden; <hidden> in a spec body keeps the stored value.",
		Annotations: destructive}, t.callOperation)
	sdk.AddTool(s, &sdk.Tool{Name: "run_script", Title: "Run a script",
		Description: "Run a short JavaScript program that calls operations itself, instead of many tool calls: api.call(name, args, body) returns the answer (throws on errors), api.find(query) lists operations, api.wait(operation) follows one to the end, console.log() adds to the log; return a value to get it back. Synchronous, no network or files, 60 s by default. Destructive operations need allowDestructive=true, after asking the user.",
		Annotations: destructive}, t.runScript)
}

// ---- helpers ----

func text(s string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
}

// jsonResult renders v (already redacted where needed) as indented JSON.
func jsonResult(v any) (*sdk.CallToolResult, any, error) {
	b, err := marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return text(string(b)), nil, nil
}

// get decodes a JSON answer into a generic value.
func (t *tools) get(ctx context.Context, method, path string, q url.Values, body any) (any, error) {
	var v any
	err := t.c.JSON(ctx, method, path, q, body, &v)
	return v, err
}

func need(name, v string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("%s is required", name)
	}
	return nil
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func num(m map[string]any, k string) int {
	f, _ := m[k].(float64)
	return int(f)
}

// summary is the compact list form of a service view.
func summary(v map[string]any) map[string]any {
	out := map[string]any{
		"service":          str(v, "project") + "." + str(v, "environment") + "." + str(v, "name"),
		"id":               v["id"],
		"kind":             v["kind"],
		"revision":         v["revision"],
		"deployedRevision": v["deployedRevision"],
		"pendingChanges":   v["pendingChanges"],
		"desired":          v["desired"],
	}
	if st, ok := v["status"].(map[string]any); ok {
		out["state"] = st["state"]
		if h := str(st, "health"); h != "" {
			out["health"] = h
		}
		out["containers"] = fmt.Sprintf("%d/%d running", num(st, "running"), num(st, "total"))
	}
	if op := str(v, "activeOperationId"); op != "" {
		out["activeOperationId"] = op
	}
	if sp, ok := v["spec"].(map[string]any); ok {
		if img := str(sp, "image"); img != "" {
			out["source"] = img
		} else if g, ok := sp["git"].(map[string]any); ok {
			out["source"] = str(g, "repo") + "@" + str(g, "branch")
		} else if db, ok := sp["database"].(map[string]any); ok {
			out["source"] = str(db, "engine") + " " + str(db, "version")
		}
		var hosts []string
		if ds, ok := sp["domains"].([]any); ok {
			for _, d := range ds {
				if dm, ok := d.(map[string]any); ok {
					h := str(dm, "host")
					if ps, ok := dm["paths"].([]any); ok && len(ps) > 0 {
						var p []string
						for _, x := range ps {
							p = append(p, fmt.Sprint(x))
						}
						h += " " + strings.Join(p, ",")
					}
					hosts = append(hosts, h)
				}
			}
		}
		if len(hosts) > 0 {
			out["domains"] = hosts
		}
	}
	if us, ok := v["urls"].([]any); ok && len(us) > 0 {
		out["urls"] = us // custom and generated addresses it answers on
	}
	return out
}

// progress says which step an operation is on: "step 3 of 6: Build image".
func progress(op map[string]any) string {
	steps, _ := op["steps"].([]any)
	for i, x := range steps {
		st, _ := x.(map[string]any)
		if str(st, "state") == "running" {
			return fmt.Sprintf("step %d of %d: %s", i+1, len(steps), str(st, "name"))
		}
	}
	return ""
}

func terminal(state string) bool { return state != "queued" && state != "running" && state != "" }

// follow returns the operation as started, or, with wait, polls it until it
// finishes and adds its log tail.
func (t *tools) follow(ctx context.Context, op map[string]any, w waitOpts, logTail int) (map[string]any, error) {
	id := str(op, "id")
	if id == "" || !w.Wait {
		if id != "" {
			op["next"] = "use get_operation with wait=true to follow " + id
		}
		return op, nil
	}
	timeout := time.Duration(w.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	limit := t.maxWait
	if limit <= 0 {
		limit = 30 * time.Minute
	}
	if timeout > limit {
		timeout = limit
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cur := op
	for !terminal(str(cur, "state")) {
		select {
		case <-ctx.Done():
			// Not an error: the operation goes on. Say where it is.
			cur["waitTimedOut"] = true
			if p := progress(cur); p != "" {
				cur["progress"] = p
			}
			cur["next"] = fmt.Sprintf("still %s after waiting %s (the operation goes on); call get_operation with operation=%q and wait=true again to keep following it",
				str(cur, "state"), timeout.Round(time.Second), id)
			if logTail == 0 {
				logTail = 15
			}
			return cur, t.addLogs(context.Background(), cur, logTail)
		case <-time.After(t.poll):
		}
		var next map[string]any
		if err := t.c.JSON(ctx, "GET", "/operations/"+esc(id), nil, nil, &next); err != nil {
			if ctx.Err() != nil {
				continue
			}
			return nil, err
		}
		cur = next
	}
	if logTail == 0 {
		logTail = 40
	}
	return cur, t.addLogs(ctx, cur, logTail)
}

func (t *tools) addLogs(ctx context.Context, op map[string]any, n int) error {
	if n <= 0 {
		return nil
	}
	var lines []map[string]any
	if err := t.c.JSON(ctx, "GET", "/operations/"+esc(str(op, "id"))+"/logs", nil, nil, &lines); err != nil {
		return err
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, str(l, "line"))
	}
	op["logTail"] = out
	return nil
}

// ---- handlers ----

func (t *tools) getService(ctx context.Context, _ *sdk.CallToolRequest, in getServiceIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	v, err := t.get(ctx, "GET", "/services/"+esc(in.Service), nil, nil)
	if err != nil {
		return nil, nil, err
	}
	if refs, err := t.get(ctx, "GET", "/services/"+esc(in.Service)+"/references", nil, nil); err == nil {
		if rs, ok := refs.([]any); ok && len(rs) > 0 {
			if m, ok := v.(map[string]any); ok {
				m["references"] = rs
			}
		}
	}
	if !in.Revisions {
		return jsonResult(Redact(v))
	}
	revs, err := t.get(ctx, "GET", "/services/"+esc(in.Service)+"/revisions", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(map[string]any{"service": v, "revisions": revs}))
}

func (t *tools) createService(ctx context.Context, _ *sdk.CallToolRequest, in createServiceIn) (*sdk.CallToolResult, any, error) {
	if err := need("project", in.Project); err != nil {
		return nil, nil, err
	}
	if err := need("name", in.Name); err != nil {
		return nil, nil, err
	}
	if in.Spec == nil {
		return nil, nil, fmt.Errorf("spec is required")
	}
	if err := RestoreHidden(in.Spec, nil); err != nil {
		return nil, nil, err
	}
	if err := t.ensureProject(ctx, in.Project, in.Environment); err != nil {
		return nil, nil, err
	}
	body := map[string]any{"project": in.Project, "name": in.Name, "spec": in.Spec, "deploy": in.Deploy}
	if in.Upload {
		up := map[string]any{}
		if in.Context != nil {
			up["context"] = *in.Context
		}
		if in.Output != nil {
			up["output"] = *in.Output
		}
		body["upload"] = up
	} else if in.Context != nil || in.Output != nil {
		return nil, nil, fmt.Errorf("context and output go with upload=true")
	}
	if in.Environment != "" {
		body["environment"] = in.Environment
	}
	var resp map[string]any
	if err := t.c.JSON(ctx, "POST", "/services", nil, body, &resp); err != nil {
		return nil, nil, err
	}
	if op, ok := resp["operation"].(map[string]any); ok {
		op, err := t.follow(ctx, op, in.waitOpts, 0)
		if err != nil {
			return nil, nil, err
		}
		resp["operation"] = op
	}
	return jsonResult(Redact(resp))
}

func (t *tools) updateSpec(ctx context.Context, _ *sdk.CallToolRequest, in updateSpecIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	if in.Spec == nil {
		return nil, nil, fmt.Errorf("spec is required: the complete new spec, starting from get_service")
	}
	var cur struct {
		Revision int            `json:"revision"`
		Spec     map[string]any `json:"spec"`
	}
	if err := t.c.JSON(ctx, "GET", "/services/"+esc(in.Service), nil, nil, &cur); err != nil {
		return nil, nil, err
	}
	if err := RestoreHidden(in.Spec, cur.Spec); err != nil {
		return nil, nil, err
	}
	plan, err := t.get(ctx, "POST", "/services/"+esc(in.Service)+"/plan", nil, map[string]any{"spec": in.Spec})
	if err != nil {
		return nil, nil, err
	}
	if !in.Apply {
		return jsonResult(map[string]any{"plan": Redact(plan), "applied": false,
			"next": "call update_spec again with apply=true (and deploy=true) to save this"})
	}
	rev := in.Revision
	if rev == 0 {
		rev = cur.Revision
	}
	q := url.Values{}
	if in.Deploy {
		q.Set("deploy", "1")
	}
	var resp map[string]any
	if err := t.c.JSON(ctx, "PUT", "/services/"+esc(in.Service)+"/spec", q, map[string]any{"revision": rev, "spec": in.Spec}, &resp); err != nil {
		return nil, nil, err
	}
	if op, ok := resp["operation"].(map[string]any); ok {
		op, err := t.follow(ctx, op, in.waitOpts, 0)
		if err != nil {
			return nil, nil, err
		}
		resp["operation"] = op
	}
	resp["applied"] = true
	if sv, ok := resp["service"].(map[string]any); ok {
		resp["service"] = summary(sv)
	}
	return jsonResult(Redact(resp))
}

func (t *tools) startOp(ctx context.Context, path string, q url.Values, body any, w waitOpts) (*sdk.CallToolResult, any, error) {
	var op map[string]any
	if err := t.c.JSON(ctx, "POST", path, q, body, &op); err != nil {
		return nil, nil, err
	}
	op, err := t.follow(ctx, op, w, 0)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(op))
}

func (t *tools) deploy(ctx context.Context, _ *sdk.CallToolRequest, in deployIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	if in.Upload {
		body := map[string]any{}
		if in.Context != nil {
			body["context"] = *in.Context
		}
		if in.Output != nil {
			body["output"] = *in.Output
		}
		v, err := t.get(ctx, "POST", "/services/"+esc(in.Service)+"/upload-url", nil, body)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(v)
	}
	if in.Context != nil || in.Output != nil {
		return nil, nil, fmt.Errorf("context and output go with upload=true")
	}
	q := url.Values{}
	if in.Rebuild {
		q.Set("rebuild", "1")
	}
	return t.startOp(ctx, "/services/"+esc(in.Service)+"/deploy", q, nil, in.waitOpts)
}

func (t *tools) getOperation(ctx context.Context, _ *sdk.CallToolRequest, in operationIn) (*sdk.CallToolResult, any, error) {
	if in.Operation == "" {
		q := url.Values{"limit": {"20"}}
		if in.Service != "" {
			q.Set("service", in.Service)
		}
		var ops []map[string]any
		if err := t.c.JSON(ctx, "GET", "/operations", q, nil, &ops); err != nil {
			return nil, nil, err
		}
		out := make([]map[string]any, 0, len(ops))
		for _, o := range ops {
			out = append(out, map[string]any{"id": o["id"], "target": o["target"], "kind": o["kind"], "state": o["state"],
				"actor": o["actor"], "createdAt": o["createdAt"], "error": o["error"]})
		}
		return jsonResult(out)
	}
	var op map[string]any
	if err := t.c.JSON(ctx, "GET", "/operations/"+esc(in.Operation), nil, nil, &op); err != nil {
		return nil, nil, err
	}
	op, err := t.follow(ctx, op, in.waitOpts, in.Logs)
	if err != nil {
		return nil, nil, err
	}
	if !in.Wait {
		delete(op, "next")
		if err := t.addLogs(ctx, op, in.Logs); err != nil {
			return nil, nil, err
		}
	}
	return jsonResult(Redact(op))
}

func (t *tools) logs(ctx context.Context, _ *sdk.CallToolRequest, in logsIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	tail := in.Tail
	if tail <= 0 {
		tail = 200
	}
	r, err := t.c.Do(ctx, "GET", "/services/"+esc(in.Service)+"/logs", url.Values{"tail": {strconv.Itoa(tail)}}, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := r.Err(); err != nil {
		return nil, nil, err
	}
	out := string(r.Body)
	if out == "" {
		out = "(no log lines)"
	}
	if in.Stats {
		st, err := t.get(ctx, "GET", "/services/"+esc(in.Service)+"/stats", nil, nil)
		if err != nil {
			return nil, nil, err
		}
		b, _ := marshal(st)
		out = "Stats:\n" + string(b) + "\n\nLogs:\n" + out
	}
	return text(out), nil, nil
}

func (t *tools) domains(ctx context.Context, _ *sdk.CallToolRequest, in domainsIn) (*sdk.CallToolResult, any, error) {
	var dns map[string]any
	if err := t.c.JSON(ctx, "GET", "/dns", nil, nil, &dns); err != nil {
		return nil, nil, err
	}
	if in.Service == "" {
		return jsonResult(Redact(dns))
	}
	var svc struct {
		ID   string   `json:"id"`
		Kind string   `json:"kind"`
		URLs []string `json:"urls"`
		Spec struct {
			Domains []any `json:"domains"`
		} `json:"spec"`
	}
	if err := t.c.JSON(ctx, "GET", "/services/"+esc(in.Service), nil, nil, &svc); err != nil {
		return nil, nil, err
	}
	var hosts []any
	if hs, ok := dns["hosts"].([]any); ok {
		for _, h := range hs {
			if hm, ok := h.(map[string]any); ok && str(hm, "serviceId") == svc.ID {
				hosts = append(hosts, hm)
			}
		}
	}
	out := map[string]any{"domains": svc.Spec.Domains, "dns": hosts, "address": dns["address"]}
	if len(svc.URLs) > 0 {
		out["urls"] = svc.URLs
	}
	if len(svc.Spec.Domains) == 0 && svc.Kind != "static" {
		out["note"] = "this service has no domains; add some to spec.domains with update_spec"
	}
	return jsonResult(Redact(out))
}

var confirmRe = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+\.[a-z0-9-]+$`)

func (t *tools) deleteService(ctx context.Context, _ *sdk.CallToolRequest, in deleteIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	var svc map[string]any
	if err := t.c.JSON(ctx, "GET", "/services/"+esc(in.Service), nil, nil, &svc); err != nil {
		return nil, nil, err
	}
	path := str(svc, "project") + "." + str(svc, "environment") + "." + str(svc, "name")
	if !confirmRe.MatchString(in.Confirm) || in.Confirm != path {
		return nil, nil, fmt.Errorf("not deleted: confirm must be %q", path)
	}
	var q url.Values
	if in.PurgeVolumes {
		q = url.Values{"purge": {"1"}}
	}
	r, err := t.c.Do(ctx, http.MethodDelete, "/services/"+esc(str(svc, "id")), q, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := r.Err(); err != nil {
		return nil, nil, err
	}
	var op map[string]any
	if err := json.Unmarshal(r.Body, &op); err != nil {
		return nil, nil, err
	}
	op, err = t.follow(ctx, op, in.waitOpts, 0)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(op))
}
