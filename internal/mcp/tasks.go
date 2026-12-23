package mcp

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task tools that gather several API answers into one: the overview,
// project variables, and backups.

type overviewIn struct {
	Project     string `json:"project,omitempty" jsonschema:"only this project (name or id)"`
	Environment string `json:"environment,omitempty" jsonschema:"only this environment of the project, e.g. production"`
}

type actionIn struct {
	serviceRef
	Action   string `json:"action" jsonschema:"restart, stop, start or rollback"`
	Revision int    `json:"revision,omitempty" jsonschema:"for rollback: the revision to go back to; default the one before the deployed one"`
	waitOpts
}

type variablesIn struct {
	Project  string                       `json:"project" jsonschema:"project name or id"`
	Set      map[string]map[string]string `json:"set,omitempty" jsonschema:"values to set per environment: {production: {STRIPE_KEY: '…'}}. Never put a value the user would have to paste here: use require"`
	Unset    map[string][]string          `json:"unset,omitempty" jsonschema:"variables to remove per environment: {dev: [OLD_NAME]}"`
	Require  map[string]string            `json:"require,omitempty" jsonschema:"declare required inputs a person fills in on the project's Variables tab: {STRIPE_KEY: 'Secret key from the Stripe dashboard'}"`
	Generate map[string]map[string]string `json:"generate,omitempty" jsonschema:"have Passify generate random secrets per environment, never shown: {production: {CMS_SECRET: '', IMGPROXY_KEY: 'hex:64'}}. Format token (default), hex, base64 or alphanumeric, optional :length (8-512, default 32; bytes for base64). Names that already have a value keep it"`
	// Transfer covers copy, move, promote and link without seeing values.
	Transfer map[string]any `json:"transfer,omitempty" jsonschema:"copy, move, promote or link values without revealing them: {mode: copy|move|promote|link, from: {environment, service?}, to: {environment, service?}, names?: [...], rename?, overwrite?, namesOnly?}"`
}

type backupsIn struct {
	Service string `json:"service,omitempty" jsonschema:"a service id or project.environment.name; omit for every job"`
	Project string `json:"project,omitempty" jsonschema:"only this project's services"`
	// Policy fields; any of them set changes the service's job.
	Enabled   *bool    `json:"enabled,omitempty" jsonschema:"with service: turn its daily backup on or off"`
	Hour      *int     `json:"hour,omitempty" jsonschema:"with service: the local hour (0-23) it runs"`
	Databases []string `json:"databases,omitempty" jsonschema:"with service: which databases to dump; default all"`
	Volumes   []string `json:"volumes,omitempty" jsonschema:"with service: which named volumes to archive; default all"`
	SQLite    []string `json:"sqlite,omitempty" jsonschema:"with service: SQLite files in its volumes to copy on their own, as <volume>/<path> (operation backups.sqlite.list finds them); without volumes, only these are backed up"`
	Bucket    *bool    `json:"bucket,omitempty" jsonschema:"with service, a bucket: whether its files are backed up (on by default)"`
	Storage   []string `json:"storage,omitempty" jsonschema:"with service: the storage locations its copies go to, by name or id, the preferred one first; ['default'] for the server's usual ones, ['local'] for this server only"`
	RunNow    bool     `json:"runNow,omitempty" jsonschema:"start a backup now: of the service, of the project's services, or of every enabled job"`
}

func (t *tools) overview(ctx context.Context, _ *sdk.CallToolRequest, in overviewIn) (*sdk.CallToolResult, any, error) {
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
	var projects []map[string]any
	if err := t.c.JSON(ctx, "GET", "/projects", nil, nil, &projects); err != nil {
		return nil, nil, err
	}
	var svcs []map[string]any
	if err := t.c.JSON(ctx, "GET", "/services", q, nil, &svcs); err != nil {
		return nil, nil, err
	}
	services := make([]map[string]any, 0, len(svcs))
	var problems []string
	for _, v := range svcs {
		s := summary(v)
		services = append(services, s)
		name, state := str(s, "service"), fmt.Sprint(s["state"])
		switch {
		case str(v, "desired") == "running" && state != "running" && state != "<nil>":
			problems = append(problems, fmt.Sprintf("%s is %s", name, state))
		case s["health"] == "unhealthy":
			problems = append(problems, name+" is unhealthy")
		}
		if s["pendingChanges"] == true {
			problems = append(problems, name+" has saved changes that aren't deployed")
		}
	}
	ps := make([]map[string]any, 0, len(projects))
	for _, p := range projects {
		if in.Project != "" && str(p, "name") != in.Project && str(p, "id") != in.Project {
			continue
		}
		var envs []string
		managed := map[string]string{}
		if es, ok := p["environments"].([]any); ok {
			for _, e := range es {
				if em, ok := e.(map[string]any); ok {
					envs = append(envs, str(em, "name"))
					if st, ok := em["stack"].(map[string]any); ok && em["preview"] == nil {
						managed[str(em, "name")] = stackWhere(st)
					}
				}
			}
		}
		pm := map[string]any{"name": p["name"], "environments": envs}
		if len(managed) > 0 {
			// These environments are managed by their passify.json: their
			// services change in the file, not through update_spec.
			pm["managedByFile"] = managed
		}
		ps = append(ps, pm)
		var vars struct {
			Needed []map[string]any `json:"needed"`
		}
		if err := t.c.JSON(ctx, "GET", "/projects/"+esc(str(p, "name"))+"/variables", nil, nil, &vars); err == nil {
			for _, n := range vars.Needed {
				problems = append(problems, fmt.Sprintf("%s needs input %s in %s", p["name"], str(n, "name"), str(n, "environment")))
			}
		}
	}
	problems = append(problems, t.unprotected(ctx, svcs)...)
	oq := url.Values{"limit": {"30"}}
	if in.Project != "" {
		oq.Set("project", in.Project)
	}
	var ops []map[string]any
	_ = t.c.JSON(ctx, "GET", "/operations", oq, nil, &ops)
	var failed []map[string]any
	since := time.Now().Add(-24 * time.Hour)
	for _, o := range ops {
		at, _ := time.Parse(time.RFC3339Nano, str(o, "createdAt"))
		if str(o, "state") == "failed" && str(o, "dismissedAt") == "" && at.After(since) {
			failed = append(failed, map[string]any{"id": o["id"], "target": o["target"], "kind": o["kind"], "error": o["error"], "at": o["createdAt"]})
		}
	}
	out := map[string]any{"projects": ps, "services": services}
	// Which Passify this is, so an agent knows what it can expect: features
	// newer than this version aren't there.
	var rel map[string]any
	if err := t.c.JSON(ctx, "GET", "/system/release", nil, nil, &rel); err == nil {
		pv := map[string]any{"version": rel["current"]}
		if l := str(rel, "latest"); l != "" {
			pv["latest"] = l
		}
		if rel["available"] == true {
			pv["updateAvailable"] = true
			problems = append(problems, fmt.Sprintf("Passify %s is out (this server runs %s)", str(rel, "latest"), str(rel, "current")))
		}
		out["passify"] = pv
	} else {
		var sys map[string]any
		if err := t.c.JSON(ctx, "GET", "/system", nil, nil, &sys); err == nil {
			out["passify"] = map[string]any{"version": sys["version"]}
		}
	}
	var m struct {
		Latest map[string]any `json:"latest"`
	}
	if err := t.c.JSON(ctx, "GET", "/servers/local/metrics", url.Values{"range": {"1h"}}, nil, &m); err == nil && m.Latest != nil {
		srv := map[string]any{"cpuPercent": m.Latest["cpu"], "load": m.Latest["load"], "disks": m.Latest["disks"]}
		if used, ok := m.Latest["memUsed"].(float64); ok {
			if total, ok := m.Latest["memTotal"].(float64); ok && total > 0 {
				srv["memoryPercent"] = int(used * 100 / total)
			}
		}
		out["server"] = srv
	}
	var who struct {
		Role string `json:"role"`
	}
	if err := t.c.JSON(ctx, "GET", "/auth/session", nil, nil, &who); err == nil && who.Role == "viewer" {
		// This connection may look, not change: say so before an agent
		// plans a deploy it can't make.
		out["access"] = "read-only: deploys, edits and other changes are refused (403 read_only); ask the person to make them or to connect with full access"
	}
	if len(problems) > 0 {
		out["problems"] = problems
	}
	if len(failed) > 0 {
		out["failedLastDay"] = failed
	}
	return jsonResult(Redact(out))
}

func (t *tools) serviceAction(ctx context.Context, _ *sdk.CallToolRequest, in actionIn) (*sdk.CallToolResult, any, error) {
	if err := need("service", in.Service); err != nil {
		return nil, nil, err
	}
	switch in.Action {
	case "restart", "stop", "start":
		return t.startOp(ctx, "/services/"+esc(in.Service)+"/"+in.Action, nil, nil, in.waitOpts)
	case "rollback":
		return t.startOp(ctx, "/services/"+esc(in.Service)+"/rollback", nil, map[string]any{"revision": in.Revision}, in.waitOpts)
	}
	return nil, nil, fmt.Errorf("action must be restart, stop, start or rollback, not %q", in.Action)
}

func (t *tools) variables(ctx context.Context, _ *sdk.CallToolRequest, in variablesIn) (*sdk.CallToolResult, any, error) {
	if err := need("project", in.Project); err != nil {
		return nil, nil, err
	}
	base := "/projects/" + esc(in.Project)
	out := map[string]any{}
	for name, desc := range in.Require {
		if err := t.c.JSON(ctx, "PUT", base+"/inputs/"+esc(name), nil, map[string]string{"description": desc}, nil); err != nil {
			return nil, nil, fmt.Errorf("require %s: %w", name, err)
		}
	}
	if len(in.Set) > 0 || len(in.Unset) > 0 || len(in.Generate) > 0 {
		set := map[string]map[string]string{}
		for env, vs := range in.Set {
			for k, v := range vs {
				if v == Hidden {
					continue // keep the stored value
				}
				if set[env] == nil {
					set[env] = map[string]string{}
				}
				set[env][k] = v
			}
		}
		var resp map[string]any
		if err := t.c.JSON(ctx, "PUT", base+"/variables", nil, map[string]any{"values": set, "unset": in.Unset, "generate": in.Generate}, &resp); err != nil {
			return nil, nil, err
		}
		if r, ok := resp["redeploy"]; ok {
			out["redeploy"] = r
		}
	}
	if in.Transfer != nil {
		var resp map[string]any
		if err := t.c.JSON(ctx, "POST", base+"/variables/transfer", nil, in.Transfer, &resp); err != nil {
			return nil, nil, err
		}
		out["transfer"] = resp["result"]
	}
	grid, err := t.get(ctx, "GET", base+"/variables", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	out["variables"] = grid
	return jsonResult(Redact(out))
}

func (t *tools) backups(ctx context.Context, _ *sdk.CallToolRequest, in backupsIn) (*sdk.CallToolResult, any, error) {
	type job struct {
		ServiceID string         `json:"serviceId"`
		Service   string         `json:"service"`
		Kind      string         `json:"kind"`
		Databases []string       `json:"databases"`
		Volumes   []string       `json:"volumes"`
		Bucket    bool           `json:"bucket,omitempty"`
		Policy    map[string]any `json:"policy"`
		Targets   any            `json:"targets"`
	}
	var state struct {
		System map[string]any `json:"system"`
		Apps   struct {
			Services []job            `json:"services"`
			Runs     []map[string]any `json:"runs"`
			Warning  string           `json:"warning"`
		} `json:"apps"`
	}
	if err := t.c.JSON(ctx, "GET", "/backups", nil, nil, &state); err != nil {
		return nil, nil, err
	}
	var svcID string
	if in.Service != "" {
		var sv struct {
			ID string `json:"id"`
		}
		if err := t.c.JSON(ctx, "GET", "/services/"+esc(in.Service), nil, nil, &sv); err != nil {
			return nil, nil, err
		}
		svcID = sv.ID
	}
	changes := in.Enabled != nil || in.Hour != nil || in.Databases != nil || in.Volumes != nil || in.SQLite != nil || in.Bucket != nil || in.Storage != nil
	if changes {
		if svcID == "" {
			return nil, nil, fmt.Errorf("changing a backup job needs service")
		}
		var j *job
		for i := range state.Apps.Services {
			if state.Apps.Services[i].ServiceID == svcID {
				j = &state.Apps.Services[i]
			}
		}
		if j == nil {
			return nil, nil, fmt.Errorf("%s has no databases or volumes to back up", in.Service)
		}
		p := map[string]any{"enabled": true, "hour": 3, "databases": j.Databases, "volumes": j.Volumes, "bucket": j.Bucket && j.Policy == nil}
		for k, v := range j.Policy {
			if k != "serviceId" {
				p[k] = v
			}
		}
		if in.Enabled != nil {
			p["enabled"] = *in.Enabled
		}
		if in.Hour != nil {
			p["hour"] = *in.Hour
		}
		if in.Databases != nil {
			p["databases"] = in.Databases
		}
		if in.SQLite != nil {
			p["sqlite"] = in.SQLite
			if j.Policy == nil {
				p["volumes"] = []string{}
			}
		}
		if in.Bucket != nil {
			p["bucket"] = *in.Bucket
		}
		if in.Volumes != nil {
			p["volumes"] = in.Volumes
		}
		if in.Storage != nil {
			targets, err := t.backupTargets(ctx, in.Storage, j.Policy)
			if err != nil {
				return nil, nil, err
			}
			p["targets"] = targets
		}
		if err := t.c.JSON(ctx, "PUT", "/backups/apps/services/"+esc(svcID), nil, p, &state); err != nil {
			return nil, nil, err
		}
	}
	jobs := []job{}
	ids := []string{}
	for _, j := range state.Apps.Services {
		if (svcID != "" && j.ServiceID != svcID) || (in.Project != "" && !strings.HasPrefix(j.Service, in.Project+".")) {
			continue
		}
		jobs = append(jobs, j)
		if j.Policy != nil && j.Policy["enabled"] == true {
			ids = append(ids, j.ServiceID)
		}
	}
	out := map[string]any{"jobs": jobs}
	if in.RunNow {
		body := map[string]any{"kind": "apps"}
		if svcID != "" || in.Project != "" {
			if len(ids) == 0 {
				return nil, nil, fmt.Errorf("no enabled backup job to run here; enable one first")
			}
			body["services"] = ids
		}
		if err := t.c.JSON(ctx, "POST", "/backups/run", nil, body, nil); err != nil {
			return nil, nil, err
		}
		out["started"] = "backup started; call backups again to see the new run"
	}
	var runs []map[string]any
	for _, r := range state.Apps.Runs {
		items, _ := r["items"].([]any)
		var mine []any
		for _, it := range items {
			im, _ := it.(map[string]any)
			if (svcID == "" || str(im, "serviceId") == svcID) && (in.Project == "" || strings.HasPrefix(str(im, "service"), in.Project+".")) {
				mine = append(mine, it)
			}
		}
		if len(mine) == 0 && (svcID != "" || in.Project != "") {
			continue
		}
		r["items"] = mine
		runs = append(runs, r)
		if len(runs) == 5 {
			break
		}
	}
	out["recentRuns"] = runs
	if state.Apps.Warning != "" {
		out["warning"] = state.Apps.Warning
	}
	if svcID == "" && in.Project == "" {
		out["passify"] = map[string]any{"enabled": state.System["enabled"], "hour": state.System["hour"], "warning": state.System["warning"]}
	}
	return jsonResult(Redact(out))
}

// backupTargets turns names of storage locations into a policy's targets.
// Locations the policy already names keep how long copies stay there.
func (t *tools) backupTargets(ctx context.Context, names []string, policy map[string]any) (any, error) {
	if len(names) == 1 && names[0] == "default" {
		return nil, nil
	}
	targets := []any{}
	if len(names) == 0 || len(names) == 1 && names[0] == "local" {
		return targets, nil
	}
	var have struct {
		Locations []struct{ ID, Name string } `json:"locations"`
	}
	if err := t.c.JSON(ctx, "GET", "/storage", nil, nil, &have); err != nil {
		return nil, err
	}
	old, _ := policy["targets"].([]any)
	for _, n := range names {
		id, known := "", []string{}
		for _, l := range have.Locations {
			known = append(known, l.Name)
			if l.ID == n || strings.EqualFold(l.Name, n) {
				id = l.ID
			}
		}
		if id == "" {
			return nil, fmt.Errorf("no storage location %q; there are: %s", n, strings.Join(known, ", "))
		}
		var target any = map[string]any{"storage": id}
		for _, o := range old {
			if m, ok := o.(map[string]any); ok && str(m, "storage") == id {
				target = o
			}
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// ensureProject creates a project and environment when they don't exist yet.
func (t *tools) ensureProject(ctx context.Context, project, env string) error {
	// GET /projects/{ref} answers {"project": {…, "environments": […]}, …}.
	var got struct {
		Project struct {
			Environments []struct{ Name string } `json:"environments"`
		} `json:"project"`
	}
	p := &got.Project
	if err := t.c.JSON(ctx, "GET", "/projects/"+esc(project), nil, nil, &got); err != nil {
		if ae, ok := err.(*APIError); !ok || ae.Status != 404 {
			return err
		}
		if err := t.c.JSON(ctx, "POST", "/projects", nil, map[string]string{"name": project}, nil); err != nil {
			return err
		}
		p.Environments = append(p.Environments, struct{ Name string }{"production"})
	}
	if env == "" {
		return nil
	}
	for _, e := range p.Environments {
		if e.Name == env {
			return nil
		}
	}
	return t.c.JSON(ctx, "POST", "/projects/"+esc(project)+"/environments", nil, map[string]string{"name": env}, nil)
}

// unprotected lists databases and buckets among svcs that have no daily
// backup, so an agent that just created one is nudged to turn it on.
func (t *tools) unprotected(ctx context.Context, svcs []map[string]any) []string {
	var state struct {
		Apps struct {
			Services []struct {
				ServiceID string         `json:"serviceId"`
				Service   string         `json:"service"`
				Kind      string         `json:"kind"`
				Policy    map[string]any `json:"policy"`
			} `json:"services"`
		} `json:"apps"`
	}
	if err := t.c.JSON(ctx, "GET", "/backups", nil, nil, &state); err != nil {
		return nil // backups turned off or not reachable: say nothing
	}
	shown := map[string]bool{}
	for _, v := range svcs {
		shown[str(v, "id")] = true
	}
	var out []string
	for _, j := range state.Apps.Services {
		if !shown[j.ServiceID] || (j.Kind != "database" && j.Kind != "bucket") {
			continue
		}
		if j.Policy == nil || j.Policy["enabled"] != true {
			out = append(out, fmt.Sprintf("%s (%s) has no backups: backups service=%s enabled=true turns on a daily one", j.Service, j.Kind, j.Service))
		}
	}
	return out
}

// stackWhere names the stack file an environment follows.
func stackWhere(st map[string]any) string {
	path := str(st, "path")
	if path == "" {
		path = "passify.json"
	}
	repo := str(st, "repo")
	if strings.HasPrefix(repo, "upload:") {
		return path + " (uploaded with passify up)"
	}
	if b := str(st, "branch"); b != "" {
		repo += "@" + b
	}
	return path + " in " + repo
}
