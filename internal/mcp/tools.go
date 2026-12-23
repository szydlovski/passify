package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"passify/internal/secret"
)

// Version is reported to MCP clients and printed by `passify version`.
// Release builds set it from the tag:
// -ldflags "-X passify/internal/mcp.Version=1.4.2".
var Version = "dev"

const instructions = `Passify deploys and runs apps (Git, image or an uploaded folder), static sites, databases (Postgres, MySQL, MariaDB, MongoDB, Redis; dedicated or shared Postgres), S3 buckets, workers, cron jobs and compose stacks on Docker.
Start with overview: it shows the Passify version (don't rely on features newer than it), every project and service, and what needs attention.
Before the first change of a kind you haven't made yet, read the guide: find_operations with topic (specs, addresses, databases, buckets, variables, uploads, changes, servers, operations); these lines are only the essentials.
Address a service by id or as project.environment.name, e.g. acme.production.api.
Secrets never go through the conversation: create_service and update_spec take generate ({SESSION_SECRET: "base64:32", SIGNING_KEY: "ed25519"}) and Passify makes them on the server; values a person must supply are required inputs (variables require), which they fill in on the project's Variables tab. Never ask anyone to paste a secret into the chat.
Change a service with update_spec patch (only what changes) and look at the plan before apply=true. get_service lists the references a service provides, e.g. ${{db.url}}.
An environment overview lists under managedByFile follows its passify.json: change its services in that file and push (create_service, update_spec, rename and delete are refused there); deploy, restart, rollback, logs, backups and variables work as usual.
Deploy local files with deploy upload=true and the shell command it returns; never put file contents in a tool call.
Updating Passify itself (system.update) restarts it: ask the person first, naming the version. Deleting a service, or purging data, also needs their yes.`

// NewServer builds the MCP server around an API client.
func NewServer(c *Client) *sdk.Server { return newServer(c, 30*time.Minute) }

// RemoteMaxWait is how long one tool call over HTTP waits for an
// operation: hosted MCP clients give up on a call after about a minute,
// so a wait returns before that with progress and asks to be called again.
const RemoteMaxWait = 45 * time.Second

func newServer(c *Client, maxWait time.Duration) *sdk.Server {
	return newServerWith(&tools{c: c, poll: time.Second, maxWait: maxWait})
}

func newServerWith(t *tools) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "passify", Title: "Passify", Version: Version},
		&sdk.ServerOptions{Instructions: instructions})
	t.register(s)
	return s
}

type tools struct {
	c    *Client
	poll time.Duration // how often wait loops poll an operation
	// maxWait caps one call's wait (timeoutSeconds can't go past it).
	maxWait time.Duration
	// isolate runs scripts in a memory-capped child process (inside
	// passifyd, where a runaway script would take the daemon down).
	isolate bool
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
	Project     string            `json:"project" jsonschema:"project name or id"`
	Environment string            `json:"environment,omitempty" jsonschema:"environment name, default production"`
	Name        string            `json:"name" jsonschema:"service name: lowercase letters, digits and dashes"`
	Spec        map[string]any    `json:"spec" jsonschema:"the service spec, e.g. {kind:app, image:nginx:1, domains:[{host,port}]}, {kind:app, git:{repo:owner/name}, domains:[{host,port:8080}]}, {kind:static, git:{repo:owner/site}, domains:[{host}]}, a database (dedicated, its own server, any engine: {kind:database, database:{engine:postgres, version:17-alpine}}; or shared Postgres, a database and login on the instance's one shared Postgres server: {kind:database, database:{engine:postgres, shared:true}}; find_operations topic databases weighs them) or {kind:bucket}"`
	Deploy      bool              `json:"deploy,omitempty" jsonschema:"deploy right after creating"`
	Upload      bool              `json:"upload,omitempty" jsonschema:"for an app or static site whose files come from your shell: no git or image needed; the answer has a single-use upload URL and the tar|curl command that deploys it"`
	Context     *string           `json:"context,omitempty" jsonschema:"with upload: the folder inside the archive to build (default: its top)"`
	Output      *string           `json:"output,omitempty" jsonschema:"with upload, static sites: the folder that holds the site; '.' when you upload finished files"`
	Generate    map[string]string `json:"generate,omitempty" jsonschema:"secrets Passify makes on the server and never shows, so they never pass through this conversation: {SESSION_SECRET: 'base64:32', SIGNING_KEY: 'ed25519'}. Each is stored as a project variable of the environment (an existing value is kept) and the spec's env gets NAME: ${{env.NAME}}. Formats: token (default), hex, base64, alphanumeric with optional :length; key pairs ed25519 (PEM; ed25519:base64 for raw base64), p256, rsa[:3072|4096] also set NAME_PUBLIC to the public key"`
	waitOpts
}

type updateSpecIn struct {
	serviceRef
	Spec     map[string]any    `json:"spec,omitempty" jsonschema:"the complete new spec: start from get_service; keep <hidden> values to keep secrets. Or send patch instead"`
	Patch    map[string]any    `json:"patch,omitempty" jsonschema:"instead of spec: a JSON merge patch (RFC 7396) applied to the current spec, e.g. {env: {API_URL: 'https://…', OLD: null}}; objects merge, null removes a key, arrays and other values replace"`
	Generate map[string]string `json:"generate,omitempty" jsonschema:"secrets Passify makes on the server and never shows, as in create_service: {CMS_SECRET: 'base64:32', SIGNING_KEY: 'ed25519'}; stored as project variables of the service's environment (existing values kept) and referenced from env"`
	Apply    bool              `json:"apply,omitempty" jsonschema:"save the new revision; without it only the plan (diff) is returned"`
	Deploy   bool              `json:"deploy,omitempty" jsonschema:"with apply: deploy the new revision right away"`
	Revision int               `json:"revision,omitempty" jsonschema:"the revision you edited, to refuse the save if someone changed it since; default: current"`
	waitOpts
}

type deployIn struct {
	serviceRef
	Rebuild bool    `json:"rebuild,omitempty" jsonschema:"rebuild the image without the Docker build cache"`
	Image   string  `json:"image,omitempty" jsonschema:"image services: deploy this tag or digest, saved as a new revision (e.g. ghcr.io/acme/api:sha-1a2b3c4); fails if it can't be pulled"`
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
	Force        bool   `json:"force,omitempty" jsonschema:"when its server can't be reached: delete it now anyway; its containers are removed when the server answers again"`
	waitOpts
}

// ---- registration ----

func (t *tools) register(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "overview", Title: "Overview",
		Description: "The Passify version this server runs (and the latest release), projects with their environments, services with live state, source and domains, the server's CPU, memory and disks, and what needs attention: services down or unhealthy, undeployed changes, missing inputs, databases and buckets without backups, operations that failed in the last day. Filter by project and environment.",
		Annotations: readOnly}, t.overview)
	sdk.AddTool(s, &sdk.Tool{Name: "get_service", Title: "Get service",
		Description: "One service: its full spec (secret values hidden), live status, deployed vs current revision, the references it uses (and whether each resolves), the references it provides to other services (provides, e.g. ${{files.accessKeyId}}) and any running operation. revisions=true adds the spec history.",
		Annotations: readOnly}, t.getService)
	sdk.AddTool(s, &sdk.Tool{Name: "create_service", Title: "Create service",
		Description: "Create a service from a spec, creating its project and environment if they don't exist; deploy=true also deploys it (wait=true to follow). Database passwords are generated; generate makes other secrets and key pairs on the server. References are checked: brokenReferences lists any that don't resolve (and then deploy waits). Git services deploy on every push to their branch (autoDeploy) unless the spec sets autoDeploy:false. " +
			"upload=true creates an app or static site whose files come from your shell (no git or image): the answer's upload has a single-use URL and the tar|curl command that sends the folder and deploys it.",
		Annotations: safeWrite}, t.createService)
	sdk.AddTool(s, &sdk.Tool{Name: "update_spec", Title: "Plan or apply a spec change",
		Description: "Change a service's spec: send patch (a JSON merge patch with only what changes) or spec (the whole spec). Always shows the plan (diff, effect: none, routes, restart, rebuild…, and warnings such as broken references) first; nothing is saved unless apply=true. With apply=true and deploy=true the new revision is rolled out. generate adds server-made secrets.",
		Annotations: safeWrite}, t.updateSpec)
	sdk.AddTool(s, &sdk.Tool{Name: "deploy", Title: "Deploy service",
		Description: "Deploy a service's current spec revision (pull or build, then replace containers). rebuild=true builds without cache. Refused while an input it references has no value. Returns the operation; wait=true follows it to the end. " +
			"upload=true deploys a local folder instead, without its bytes passing through this conversation: it returns a single-use URL and the command to run from your shell (it leaves out .env files, node_modules and whatever .gitignore excludes), which answers with the deploy operation to follow with get_operation. The upload becomes the service's source (Git pushes stop redeploying it). For a built static site upload the output folder with output='.'.",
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
		Description: "A service's domains with DNS record state (ok, created, conflict, no_zone, …) redirects, protection and uptime; without a service, the whole DNS overview.",
		Annotations: readOnly}, t.domains)
	sdk.AddTool(s, &sdk.Tool{Name: "backups", Title: "Backups",
		Description: "Backup jobs per service (databases dumped, volumes archived, daily hour, storage locations) with recent runs and whether each location has its copy; for one service or project, or all. With service and enabled/hour/databases/volumes/sqlite/storage it changes that job; runNow starts a backup.",
		Annotations: safeWrite}, t.backups)
	sdk.AddTool(s, &sdk.Tool{Name: "delete_service", Title: "Delete service",
		Description: "DESTRUCTIVE: removes a service, its containers and routes. purgeVolumes=true also deletes its volumes, which loses its data for good. Requires confirm to repeat project.environment.name. Ask the user first.",
		Annotations: destructive}, t.deleteService)
	sdk.AddTool(s, &sdk.Tool{Name: "find_operations", Title: "Find operations",
		Description: "Search everything Passify can do (every API operation: name, parameters, description) for what the other tools don't cover: environments, DNS providers, the tunnel, alerts, GitHub, updates, volumes, restores… Then call_operation. With topic instead of query it returns the guide on that topic (specs, addresses, databases, buckets, variables, uploads, changes, servers, operations); topic \"?\" lists them.",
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
	env := in.Environment
	if env == "" {
		env = "production"
	}
	generated, err := t.generate(ctx, in.Project, env, in.Generate, in.Spec)
	if err != nil {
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
	if len(generated) > 0 {
		resp["generated"] = generated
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
	if in.Spec == nil && in.Patch == nil && len(in.Generate) == 0 {
		return nil, nil, fmt.Errorf("send spec (the complete new spec, starting from get_service) or patch (only what changes)")
	}
	if in.Spec != nil && in.Patch != nil {
		return nil, nil, fmt.Errorf("send spec or patch, not both")
	}
	var cur struct {
		Revision    int            `json:"revision"`
		Project     string         `json:"project"`
		Environment string         `json:"environment"`
		Spec        map[string]any `json:"spec"`
	}
	if err := t.c.JSON(ctx, "GET", "/services/"+esc(in.Service), nil, nil, &cur); err != nil {
		return nil, nil, err
	}
	if in.Spec == nil {
		// A patch (or only generate) starts from the stored spec, real
		// values and all, so nothing has to be resent.
		base, err := clone(cur.Spec)
		if err != nil {
			return nil, nil, err
		}
		in.Spec = MergePatch(base, in.Patch)
	}
	if err := RestoreHidden(in.Spec, cur.Spec); err != nil { // <hidden> (also inside a patch) keeps the stored value
		return nil, nil, err
	}
	var generated []string
	if len(in.Generate) > 0 {
		if !in.Apply {
			// Only say what would happen: the values are made on apply.
			addEnvRefs(in.Spec, in.Generate)
		} else {
			var err error
			if generated, err = t.generate(ctx, cur.Project, cur.Environment, in.Generate, in.Spec); err != nil {
				return nil, nil, err
			}
		}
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
	if len(generated) > 0 {
		resp["generated"] = generated
	}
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
		if in.Image != "" {
			return nil, nil, fmt.Errorf("use either upload or image")
		}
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
	var body any
	if in.Image != "" {
		body = map[string]any{"image": in.Image}
	}
	return t.startOp(ctx, "/services/"+esc(in.Service)+"/deploy", q, body, in.waitOpts)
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
	if slices.ContainsFunc(svc.Spec.Domains, func(d any) bool { m, _ := d.(map[string]any); return m["uptime"] != nil }) {
		var up struct {
			Targets []struct {
				Target    string   `json:"target"`
				State     string   `json:"state"`
				Percent   *float64 `json:"percent"`
				LastError string   `json:"lastError,omitempty"`
			} `json:"targets"`
		}
		if err := t.c.JSON(ctx, "GET", "/services/"+esc(svc.ID)+"/uptime", url.Values{"range": {"24h"}}, nil, &up); err == nil {
			out["uptime24h"] = up.Targets
		}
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
	q := url.Values{}
	if in.PurgeVolumes {
		q.Set("purge", "1")
	}
	if in.Force {
		q.Set("force", "1")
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

// generate has Passify make secrets for env of project (kept when they
// already exist) and points spec's env at them. It returns the variable
// names set up, never values.
func (t *tools) generate(ctx context.Context, project, env string, gen map[string]string, sp map[string]any) ([]string, error) {
	if len(gen) == 0 {
		return nil, nil
	}
	for name, recipe := range gen {
		if _, err := secret.GenerateNamed(name, recipe); err != nil {
			return nil, fmt.Errorf("generate %s: %w (%s)", name, err, secret.RecipeHelp)
		}
	}
	body := map[string]any{"generate": map[string]map[string]string{env: gen}}
	if err := t.c.JSON(ctx, "PUT", "/projects/"+esc(project)+"/variables", nil, body, nil); err != nil {
		return nil, fmt.Errorf("generate: %w", err)
	}
	return addEnvRefs(sp, gen), nil
}

// addEnvRefs sets env NAME: ${{env.NAME}} in spec for each generated
// name (and NAME_PUBLIC for key pairs) unless env already sets it.
func addEnvRefs(sp map[string]any, gen map[string]string) []string {
	envm, _ := sp["env"].(map[string]any)
	if envm == nil {
		envm = map[string]any{}
		sp["env"] = envm
	}
	var names []string
	for name, recipe := range gen {
		ns := []string{name}
		if secret.IsKeyPair(recipe) {
			ns = append(ns, name+secret.PublicSuffix)
		}
		for _, n := range ns {
			if _, ok := envm[n]; !ok {
				envm[n] = "${{env." + n + "}}"
			}
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// MergePatch applies a JSON merge patch (RFC 7396) to target.
func MergePatch(target, patch map[string]any) map[string]any {
	if target == nil {
		target = map[string]any{}
	}
	for k, v := range patch {
		if v == nil {
			delete(target, k)
			continue
		}
		if pm, ok := v.(map[string]any); ok {
			tm, _ := target[k].(map[string]any)
			target[k] = MergePatch(tm, pm)
			continue
		}
		target[k] = v
	}
	return target
}

func clone(m map[string]any) (map[string]any, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(b, &out)
}
