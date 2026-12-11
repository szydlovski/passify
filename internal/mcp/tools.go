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
const Version = "0.1.0"

const instructions = `Passify deploys and runs services (apps from Git or an image, databases: Postgres, MySQL, MariaDB or Redis, compose stacks) on Docker.
Address a service by id or as "project.environment.name", e.g. "acme.production.api".
Changes are operations: deploy, restart, stop, start, rollback and delete return an operation id; pass wait=true or use get_operation to follow it.
To change a service: get_service, edit the spec, update_spec without apply to see the plan, then again with apply=true (and deploy=true to roll it out).
Secret values (env vars, build secrets/args, passwords, secret file contents, tokens) are shown as "<hidden>"; leave "<hidden>" in a spec to keep the stored value.
Shared values live in environment variables (env_variables) and are referenced as ${{env.NAME}}; ${{db.url}} (postgres://, mysql:// or redis://), ${{db.<database>.url}} and ${{svc.host}} point at other services of the same environment.
Never ask a person to paste a secret into the chat: declare it as a required input (PUT /projects/{ref}/inputs/{name} with a description of where it comes from) and reference it as ${{env.NAME}}; the person fills it in on the project's Variables tab, and services that use it can't deploy until then. GET /projects/{ref}/variables shows what is set and what is needed; POST /projects/{ref}/variables/transfer copies, moves, promotes or links values without revealing them.
Several services can share a host on different paths (SPA on "/", API on "/api"); a host+path two services claim is refused.
Everything else in the API is reachable with search_api then call_api.`

// NewServer builds the MCP server around an API client.
func NewServer(c *Client) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "passify", Title: "Passify", Version: Version},
		&sdk.ServerOptions{Instructions: instructions})
	t := &tools{c: c, poll: time.Second}
	t.register(s)
	return s
}

type tools struct {
	c    *Client
	poll time.Duration // how often wait loops poll an operation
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
	TimeoutSeconds int  `json:"timeoutSeconds,omitempty" jsonschema:"how long to wait, default 600, max 1800"`
}

type listServicesIn struct {
	Project     string `json:"project,omitempty" jsonschema:"only services in this project (name or id)"`
	Environment string `json:"environment,omitempty" jsonschema:"only this environment of the project, e.g. production"`
}

type getServiceIn struct {
	serviceRef
	Revisions bool `json:"revisions,omitempty" jsonschema:"also list the spec revision history"`
}

type createServiceIn struct {
	Project     string         `json:"project" jsonschema:"project name or id"`
	Environment string         `json:"environment,omitempty" jsonschema:"environment name, default production"`
	Name        string         `json:"name" jsonschema:"service name: lowercase letters, digits and dashes"`
	Spec        map[string]any `json:"spec" jsonschema:"the service spec, e.g. {kind:app, image:nginx:1, domains:[{host,port}]} or {kind:postgres, postgres:{version:17-alpine}}"`
	Deploy      bool           `json:"deploy,omitempty" jsonschema:"deploy right after creating"`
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
	Rebuild bool `json:"rebuild,omitempty" jsonschema:"rebuild the image without the Docker build cache"`
	waitOpts
}

type lifecycleIn struct {
	serviceRef
	Action string `json:"action" jsonschema:"restart, stop or start"`
	waitOpts
}

type rollbackIn struct {
	serviceRef
	Revision int `json:"revision,omitempty" jsonschema:"revision to go back to; default the one before the deployed one (see get_service revisions=true)"`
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
	Tail int `json:"tail,omitempty" jsonschema:"number of lines, default 200, max 5000"`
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

type takeoverIn struct {
	Host string `json:"host" jsonschema:"the hostname whose existing DNS record Passify should overwrite"`
}

type searchIn struct {
	Query string `json:"query,omitempty" jsonschema:"words to look for in method, path and description, e.g. 'volumes' or 'dns address'; empty lists every route"`
}

type callIn struct {
	Method string            `json:"method" jsonschema:"GET, POST, PUT or DELETE"`
	Path   string            `json:"path" jsonschema:"API path such as /api/v1/services/acme.production.api/volumes (the /api/v1 prefix is optional)"`
	Query  map[string]string `json:"query,omitempty" jsonschema:"query parameters, e.g. {tail: '50'}"`
	Body   any               `json:"body,omitempty" jsonschema:"JSON request body"`
}

// ---- registration ----

func (t *tools) register(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "list_projects", Title: "List projects",
		Description: "List Passify projects and their environments.", Annotations: readOnly}, t.listProjects)
	sdk.AddTool(s, &sdk.Tool{Name: "list_services", Title: "List services",
		Description: "List services with live state, revision, pending changes, source and domains. Filter by project and environment.",
		Annotations: readOnly}, t.listServices)
	sdk.AddTool(s, &sdk.Tool{Name: "get_service", Title: "Get service",
		Description: "One service: its full spec (secret values hidden), live status, deployed vs current revision, and any running operation. revisions=true adds the spec history.",
		Annotations: readOnly}, t.getService)
	sdk.AddTool(s, &sdk.Tool{Name: "create_service", Title: "Create service",
		Description: "Create a service in a project from a spec; deploy=true also deploys it (wait=true to follow). Database passwords are generated.",
		Annotations: safeWrite}, t.createService)
	sdk.AddTool(s, &sdk.Tool{Name: "update_spec", Title: "Plan or apply a spec change",
		Description: "Change a service's spec. Always shows the plan (diff and effect: none, routes, restart, rebuild…) first; nothing is saved unless apply=true. With apply=true and deploy=true the new revision is rolled out.",
		Annotations: safeWrite}, t.updateSpec)
	sdk.AddTool(s, &sdk.Tool{Name: "deploy", Title: "Deploy service",
		Description: "Deploy a service's current spec revision (pull or build, then replace containers). rebuild=true builds without cache. Returns the operation; wait=true follows it to the end.",
		Annotations: safeWrite}, t.deploy)
	sdk.AddTool(s, &sdk.Tool{Name: "service_lifecycle", Title: "Restart, stop or start",
		Description: "Restart, stop or start a deployed service's containers. stop takes the service offline until started again (no data is lost).",
		Annotations: disruptive}, t.lifecycle)
	sdk.AddTool(s, &sdk.Tool{Name: "rollback", Title: "Roll back",
		Description: "Re-apply an earlier spec revision as a new revision and deploy it. History only moves forward, so a rollback can itself be rolled back.",
		Annotations: disruptive}, t.rollback)
	sdk.AddTool(s, &sdk.Tool{Name: "get_operation", Title: "Operation status",
		Description: "State, steps, error and actor of an operation (deploy, restart, …), optionally with its log tail; wait=true blocks until it finishes. Without an operation id, lists recent operations.",
		Annotations: readOnly}, t.getOperation)
	sdk.AddTool(s, &sdk.Tool{Name: "service_logs", Title: "Service logs",
		Description: "The last lines of a service's container logs.", Annotations: readOnly}, t.logs)
	sdk.AddTool(s, &sdk.Tool{Name: "service_stats", Title: "Service stats",
		Description: "Current resource usage (CPU, memory, network, …) of a service's containers.", Annotations: readOnly}, t.stats)
	sdk.AddTool(s, &sdk.Tool{Name: "domains", Title: "Domains and DNS",
		Description: "A service's domains with DNS record state (ok, created, conflict, no_zone, …) and routes; without a service, the whole DNS overview.",
		Annotations: readOnly}, t.domains)
	sdk.AddTool(s, &sdk.Tool{Name: "delete_service", Title: "Delete service",
		Description: "DESTRUCTIVE: removes a service, its containers and routes. purgeVolumes=true also deletes its volumes, which loses its data for good. Requires confirm to repeat project.environment.name. Ask the user first.",
		Annotations: destructive}, t.deleteService)
	sdk.AddTool(s, &sdk.Tool{Name: "dns_takeover", Title: "Take over DNS record",
		Description: "DESTRUCTIVE: overwrites an existing DNS record that Passify did not create (state conflict) so the host points at this server. Whatever it pointed at before stops receiving traffic. Ask the user first.",
		Annotations: destructive}, t.takeover)
	t.registerInfra(s)
	sdk.AddTool(s, &sdk.Tool{Name: "search_api", Title: "Search the API",
		Description: "Search every Passify API route (method, path, description) for things the other tools don't cover. Then use call_api.",
		Annotations: readOnly}, t.search)
	sdk.AddTool(s, &sdk.Tool{Name: "call_api", Title: "Call the API",
		Description: "Make any authenticated Passify API request (find routes with search_api). Can do anything the panel can, including DESTRUCTIVE requests (DELETE, ?purge=1, dns takeover): ask the user before those. Secret values in answers are hidden; <hidden> in a spec body keeps the stored value.",
		Annotations: destructive}, t.call)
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
	return out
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
	if timeout > 30*time.Minute {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cur := op
	for !terminal(str(cur, "state")) {
		select {
		case <-ctx.Done():
			cur["waitTimedOut"] = true
			cur["next"] = "still " + str(cur, "state") + "; call get_operation with wait=true again"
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

func (t *tools) listProjects(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
	v, err := t.get(ctx, "GET", "/projects", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(v))
}

func (t *tools) listServices(ctx context.Context, _ *sdk.CallToolRequest, in listServicesIn) (*sdk.CallToolResult, any, error) {
	q := url.Values{}
	if in.Project != "" {
		q.Set("project", in.Project)
	}
	if in.Environment != "" {
		if in.Project == "" {
			return nil, nil, fmt.Errorf("environment needs project")
		}
		q.Set("environment", in.Environment)
	}
	var svcs []map[string]any
	if err := t.c.JSON(ctx, "GET", "/services", q, nil, &svcs); err != nil {
		return nil, nil, err
	}
	out := make([]map[string]any, 0, len(svcs))
	for _, v := range svcs {
		out = append(out, summary(v))
	}
	return jsonResult(out)
}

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
	body := map[string]any{"project": in.Project, "name": in.Name, "spec": in.Spec, "deploy": in.Deploy}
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
	q := url.Values{}
	if in.Rebuild {
		q.Set("rebuild", "1")
	}
	return t.startOp(ctx, "/services/"+esc(in.Service)+"/deploy", q, nil, in.waitOpts)
}

func (t *tools) lifecycle(ctx context.Context, _ *sdk.CallToolRequest, in lifecycleIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	switch in.Action {
	case "restart", "stop", "start":
	default:
		return nil, nil, fmt.Errorf("action must be restart, stop or start, not %q", in.Action)
	}
	return t.startOp(ctx, "/services/"+esc(in.Service)+"/"+in.Action, nil, nil, in.waitOpts)
}

func (t *tools) rollback(ctx context.Context, _ *sdk.CallToolRequest, in rollbackIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	return t.startOp(ctx, "/services/"+esc(in.Service)+"/rollback", nil, map[string]any{"revision": in.Revision}, in.waitOpts)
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
	if len(r.Body) == 0 {
		return text("(no log lines)"), nil, nil
	}
	return text(string(r.Body)), nil, nil
}

func (t *tools) stats(ctx context.Context, _ *sdk.CallToolRequest, in serviceRef) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	v, err := t.get(ctx, "GET", "/services/"+esc(in.Service)+"/stats", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(v)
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
		ID   string `json:"id"`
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
	if len(svc.Spec.Domains) == 0 {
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

func (t *tools) takeover(ctx context.Context, _ *sdk.CallToolRequest, in takeoverIn) (*sdk.CallToolResult, any, error) {
	if err := need("host", in.Host); err != nil {
		return nil, nil, err
	}
	v, err := t.get(ctx, "POST", "/dns/takeover", nil, map[string]any{"host": in.Host})
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(Redact(v))
}

func (t *tools) search(_ context.Context, _ *sdk.CallToolRequest, in searchIn) (*sdk.CallToolResult, any, error) {
	rs := SearchRoutes(in.Query)
	if len(rs) == 0 {
		return text("no route matches; search with fewer words, or an empty query to list all"), nil, nil
	}
	return jsonResult(map[string]any{
		"routes": rs,
		"notes": "{id} is a service id or project.environment.name; {ref} a project name or id. " +
			"Errors look like {error:{code,message,hint,operationId}}. Mutations return an operation; follow it with get_operation.",
	})
}

var specPath = regexp.MustCompile(`^(?:/api/v1)?/services/([^/]+)/(spec|plan)$`)

func (t *tools) call(ctx context.Context, _ *sdk.CallToolRequest, in callIn) (*sdk.CallToolResult, any, error) {
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return nil, nil, fmt.Errorf("method must be GET, POST, PUT, PATCH or DELETE")
	}
	if err := need("path", in.Path); err != nil {
		return nil, nil, err
	}
	path := "/" + strings.TrimLeft(strings.TrimSpace(in.Path), "/")
	if strings.HasSuffix(path, "/terminal") || strings.HasSuffix(path, "/events") {
		return nil, nil, fmt.Errorf("%s is a stream; use service_logs or get_operation instead", path)
	}
	q := url.Values{}
	for k, v := range in.Query {
		q.Set(k, v)
	}
	if q.Get("follow") == "1" {
		q.Del("follow") // a followed log never ends
	}
	// Keep <hidden> secrets when a spec read through this server is sent back.
	if m := specPath.FindStringSubmatch(path); m != nil {
		if body, ok := in.Body.(map[string]any); ok {
			if sp, ok := body["spec"].(map[string]any); ok {
				var cur struct {
					Spec map[string]any `json:"spec"`
				}
				if err := t.c.JSON(ctx, "GET", "/services/"+m[1], nil, nil, &cur); err != nil {
					return nil, nil, err
				}
				if err := RestoreHidden(sp, cur.Spec); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	r, err := t.c.Do(ctx, method, path, q, in.Body)
	if err != nil {
		return nil, nil, err
	}
	if err := r.Err(); err != nil {
		return nil, nil, err
	}
	body := r.Body
	if strings.Contains(r.ContentType, "json") {
		body = RedactJSON(body)
	}
	if len(body) == 0 {
		return text(fmt.Sprintf("%d %s", r.Status, http.StatusText(r.Status))), nil, nil
	}
	return text(string(body)), nil, nil
}
