package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"passify/internal/store"
)

type createdSvc struct {
	Service   ServiceView     `json:"service"`
	Operation store.Operation `json:"operation"`
}

// A service through the API, end to end against a Docker that takes
// every call: create and deploy, plan and change, the history views,
// stop, start, restart, rename, rollback, operations, delete.
func TestServiceLifecycle(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	f.want(409, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	if code, _ := f.do("POST", "/api/v1/projects", map[string]any{"name": "Not Valid"}, nil); code < 400 {
		t.Errorf("an invalid project name: %d", code)
	}

	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"MODE": "prod"},
			"domains": []map[string]any{{"host": "web.acme.dev", "port": 80}}}}, &c)
	id := c.Service.ID
	if op := f.waitOp(c.Operation.ID); op.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", op.State, op.Error)
	}
	// What reached Docker: the image, the env and the labels Passify
	// finds its containers by.
	runs := func(want string) {
		t.Helper()
		c, ok := f.docker.lastCreate("acme-production-")
		if !ok || c.Image != "nginx:alpine" || !slices.Contains(c.Env, want) || c.Labels["dev.passify.service"] != id {
			t.Errorf("Docker was asked for %+v (found %v), want %s", c, ok, want)
		}
	}
	runs("MODE=prod")
	// The same name, or a host another service has, is refused.
	f.want(409, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "spec": map[string]any{"kind": "app", "image": "x"}}, nil)
	if code, _ := f.do("POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web2",
		"spec": map[string]any{"kind": "app", "image": "x", "domains": []map[string]any{{"host": "web.acme.dev", "port": 80}}}}, nil); code < 400 {
		t.Errorf("a clashing domain: %d", code)
	}
	if code, _ := f.do("POST", "/api/v1/services", map[string]any{"project": "nope", "name": "x", "spec": map[string]any{"kind": "app", "image": "x"}}, nil); code != 404 {
		t.Errorf("a missing project: %d", code)
	}
	if code, _ := f.do("POST", "/api/v1/services", `{"project":`, nil); code != 400 {
		t.Errorf("broken JSON: %d", code)
	}

	// Look it up by id and by name.
	var v ServiceView
	f.want(200, "GET", "/api/v1/services/acme.production.web", nil, &v)
	if v.ID != id || v.DeployedRevision != 1 {
		t.Fatalf("service %+v", v)
	}
	f.want(404, "GET", "/api/v1/services/acme.production.nope", nil, nil)
	var list []ServiceView
	f.want(200, "GET", "/api/v1/services?project=acme&environment=production", nil, &list)
	if len(list) != 1 {
		t.Errorf("list %d", len(list))
	}

	// Plan: what a change would do, without doing it.
	sp := v.Spec
	sp.Env = map[string]string{"MODE": "staging"}
	var plan struct {
		Effect   string   `json:"effect"`
		Changes  []any    `json:"changes"`
		Warnings []string `json:"warnings"`
	}
	f.want(200, "POST", "/api/v1/services/"+id+"/plan", map[string]any{"spec": sp}, &plan)
	if plan.Effect != "redeploy" {
		t.Errorf("an env change planned %q, want redeploy: %+v", plan.Effect, plan)
	}
	f.want(400, "POST", "/api/v1/services/"+id+"/plan", map[string]any{}, nil)
	sp.Env["DB"] = "${{nothere.url}}"
	f.want(200, "POST", "/api/v1/services/"+id+"/plan", map[string]any{"spec": sp}, &plan)
	if !strings.Contains(strings.Join(plan.Warnings, " "), "broken reference") {
		t.Errorf("no broken-reference warning: %v", plan.Warnings)
	}
	delete(sp.Env, "DB")

	// Change and deploy; a stale revision is refused.
	var put struct {
		Revision  int              `json:"revision"`
		Operation *store.Operation `json:"operation"`
	}
	f.want(200, "PUT", "/api/v1/services/"+id+"/spec?deploy=1", map[string]any{"revision": v.Revision, "spec": sp}, &put)
	if put.Operation == nil || f.waitOp(put.Operation.ID).State != "succeeded" {
		t.Fatalf("second deploy %+v", put)
	}
	runs("MODE=staging")
	stale := sp
	stale.Env = map[string]string{"MODE": "other"}
	f.want(409, "PUT", "/api/v1/services/"+id+"/spec", map[string]any{"revision": v.Revision, "spec": stale}, nil)
	bad := sp
	bad.Kind = "static"
	f.want(422, "PUT", "/api/v1/services/"+id+"/spec", map[string]any{"revision": 2, "spec": bad}, nil)
	f.want(400, "PUT", "/api/v1/services/"+id+"/spec", map[string]any{"revision": 2}, nil)

	var revs struct {
		Revisions []json.RawMessage `json:"revisions"`
	}
	f.want(200, "GET", "/api/v1/services/"+id+"/revisions", nil, &revs)
	if len(revs.Revisions) != 2 {
		t.Errorf("revisions %d", len(revs.Revisions))
	}
	var deps struct {
		Deployments []deploymentView `json:"deployments"`
	}
	f.want(200, "GET", "/api/v1/services/"+id+"/deployments", nil, &deps)
	if len(deps.Deployments) != 2 || !deps.Deployments[0].Live {
		t.Errorf("deployments %+v", deps.Deployments)
	}
	var env struct {
		Env map[string]string `json:"env"`
	}
	f.want(200, "GET", "/api/v1/services/"+id+"/env", nil, &env)
	if env.Env["MODE"] != "staging" {
		t.Errorf("env %v", env.Env)
	}

	// Stop, start, restart, deploy again (and a rebuild).
	for _, verb := range []string{"stop", "start", "restart"} {
		if op := f.start("POST", "/api/v1/services/"+id+"/"+verb, nil); op.State != "succeeded" {
			t.Errorf("%s: %s %s", verb, op.State, op.Error)
		}
	}
	if op := f.start("POST", "/api/v1/services/"+id+"/deploy?rebuild=1", nil); op.Kind != "rebuild" || op.State != "succeeded" {
		t.Errorf("rebuild %+v", op)
	}

	// Roll back to the first revision: a new revision with the old spec.
	if op := f.start("POST", "/api/v1/services/"+id+"/rollback", map[string]any{"revision": 1}); op.State != "succeeded" {
		t.Errorf("rollback %s %s", op.State, op.Error)
	}
	f.want(200, "GET", "/api/v1/services/"+id+"/env", nil, &env)
	if env.Env["MODE"] != "prod" {
		t.Errorf("after rollback env %v", env.Env)
	}
	runs("MODE=prod")
	f.want(404, "POST", "/api/v1/services/"+id+"/rollback", map[string]any{"revision": 99}, nil)
	f.want(404, "POST", "/api/v1/services/"+id+"/rollback", map[string]any{"deployment": "op_none"}, nil)
	f.start("POST", "/api/v1/services/"+id+"/rollback", map[string]any{}) // the previous one
	f.start("POST", "/api/v1/services/"+id+"/rollback", map[string]any{"deployment": deps.Deployments[1].ID})

	// Operations: list, filter, one, its logs; cancelling a finished one.
	var ops []store.Operation
	f.want(200, "GET", "/api/v1/operations?service=acme.production.web&limit=3", nil, &ops)
	if len(ops) != 3 {
		t.Errorf("ops %d", len(ops))
	}
	f.want(200, "GET", "/api/v1/operations?project=acme&state=succeeded&offset=1", nil, &ops)
	f.want(404, "GET", "/api/v1/operations?project=nope", nil, nil)
	f.want(404, "GET", "/api/v1/operations?service=nope.x.y", nil, nil)
	var one store.Operation
	f.want(200, "GET", "/api/v1/operations/"+ops[0].ID, nil, &one)
	var lines []store.LogLine
	f.want(200, "GET", "/api/v1/operations/"+ops[0].ID+"/logs?after=0", nil, &lines)
	if len(lines) == 0 {
		t.Error("no log lines")
	}
	f.want(409, "POST", "/api/v1/operations/"+ops[0].ID+"/cancel", nil, nil)
	f.want(404, "GET", "/api/v1/operations/op_none", nil, nil)

	// Rename.
	f.want(400, "POST", "/api/v1/services/"+id+"/rename", map[string]any{"name": "Bad Name"}, nil)
	var ren struct {
		Operation store.Operation `json:"operation"`
	}
	f.want(200, "POST", "/api/v1/services/"+id+"/rename", map[string]any{"name": "site"}, &ren)
	f.waitOp(ren.Operation.ID)
	f.want(200, "GET", "/api/v1/services/acme.production.site", nil, &v)
	if v.Name != "site" {
		t.Errorf("renamed %q", v.Name)
	}

	// Activity lists what happened in the project.
	var act []map[string]any
	f.want(200, "GET", "/api/v1/projects/acme/activity", nil, &act)
	if len(act) == 0 {
		t.Error("no activity")
	}

	// Delete the service, then the project.
	if op := f.start("DELETE", "/api/v1/services/"+id+"?purge=1", nil); op.State != "succeeded" {
		t.Fatalf("delete %s", op.Error)
	}
	f.want(404, "GET", "/api/v1/services/"+id, nil, nil)
	f.want(204, "DELETE", "/api/v1/projects/acme", nil, nil)
	f.want(404, "GET", "/api/v1/projects/acme", nil, nil)
}
