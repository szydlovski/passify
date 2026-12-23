package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"passify/internal/fleet"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// hold keeps a service busy, as a deploy under way does, until release.
func (f *full) hold(id string) (release func()) {
	f.t.Helper()
	ch := make(chan struct{})
	op, err := f.runner.Start(context.Background(), ops.Request{ServiceID: id, Kind: "restart", Actor: "you"},
		func(context.Context, *ops.Reporter) error { <-ch; return nil })
	if err != nil {
		f.t.Fatal(err)
	}
	return func() { close(ch); f.waitOp(op.ID) }
}

// deploysBy waits for a deploy of a service by who and returns all of them.
func (f *full) deploysBy(id, who string) []store.Operation {
	f.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		list, _ := f.st.Ops(context.Background(), store.OpFilter{ServiceID: id}, 50)
		var out []store.Operation
		for _, o := range list {
			if o.Kind == "deploy" && o.Actor == who {
				out = append(out, f.waitOp(o.ID))
			}
		}
		if len(out) > 0 && f.runner.Busy(id) == "" {
			return out
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("no deploy by %q", who)
		}
	}
}

func deployedService(t *testing.T, f *full, name string, sp map[string]any) string {
	t.Helper()
	f.do("POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": name, "deploy": true, "spec": sp}, &c)
	if op := f.waitOp(c.Operation.ID); op.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", op.State, op.Error)
	}
	return c.Service.ID
}

// Pushes that arrive while a service is busy deploy once, when it is free.
func TestPushWhileBusyDeploysLater(t *testing.T) {
	f := fullServer(t)
	f.connectGitHub()
	id := previewProject(t, f)
	ctx := context.Background()
	v, _ := f.st.Service(ctx, id)
	sp := *v.Spec
	sp.AutoDeploy = true
	g := *sp.Git
	g.WatchPaths = nil
	sp.Git = &g
	if _, err := f.st.UpdateSpec(ctx, id, 0, "you", &sp); err != nil {
		t.Fatal(err)
	}
	body := `{"ref":"refs/heads/main","repository":{"full_name":"acme/web"},"commits":[{"modified":["api/x.go"]}]}`
	release := f.hold(id)
	for _, delivery := range []string{"d-1", "d-2"} {
		rec := f.raw("POST", "/api/v1/hooks/github", "", strings.NewReader(body), map[string]string{
			"X-GitHub-Event": "push", "X-GitHub-Delivery": delivery, "X-Hub-Signature-256": sign(body), "Content-Type": "application/json"})
		if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"waiting"`) {
			t.Fatalf("push while busy: %d %s", rec.Code, rec.Body)
		}
	}
	release()
	if n := len(f.deploysBy(id, "GitHub push")); n != 1 {
		t.Errorf("%d deploys for two pushes, want 1", n)
	}
	if all, _ := f.s.waitingDeploys(ctx); len(all) != 0 {
		t.Errorf("still waiting: %v", all)
	}
}

func TestApplyWhileBusyDeploysLater(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1"})
	release := f.hold(id)
	for _, image := range []string{"nginx:2", "nginx:3"} {
		f.want(200, "POST", "/api/v1/projects/acme/environments/production/stack/apply",
			map[string]any{"file": map[string]any{"services": map[string]any{"web": map[string]any{"image": image}}}}, nil)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if all, _ := f.s.waitingDeploys(context.Background()); all[id] != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the deploy doesn't wait")
		}
	}
	release()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		v, _ := f.st.Service(context.Background(), id)
		if v.DeployedRevision == 3 && v.LiveImage == "nginx:3" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deployed r%d (%s), want r3", v.DeployedRevision, v.LiveImage)
		}
	}
}

// Passify ending loses no waiting deploy, and starts none any more.
func TestWaitingDeploySurvivesRestart(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1"})
	ctx := context.Background()
	v, _ := f.st.Service(ctx, id)
	release := f.hold(id)
	ch, err := f.s.deployLater(ctx, v, "GitHub push")
	if err != nil {
		t.Fatal(err)
	}
	f.runner.Stop()
	release()
	f.runner.Wait()
	if all, _ := f.s.waitingDeploys(ctx); all[id] != "GitHub push" {
		t.Fatalf("lost: %v", all)
	}
	select {
	case <-ch:
		t.Fatal("started while Passify ends")
	default:
	}
	f.runner.Reopen() // the next start
	f.s.runLater(ctx)
	f.deploysBy(id, "GitHub push")
}

func TestWaitingDeployOfDeletedService(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1"})
	ctx := context.Background()
	v, _ := f.st.Service(ctx, id)
	release := f.hold(id)
	ch, err := f.s.deployLater(ctx, v, "you")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.DeleteService(ctx, id); err != nil {
		t.Fatal(err)
	}
	release()
	select {
	case _, ok := <-ch:
		if ok {
			t.Error("a deleted service was deployed")
		}
	case <-time.After(5 * time.Second):
		t.Error("still waits for a deleted service")
	}
}

// Saving a domain and deploying also deploys what was saved before it.
func TestDomainSaveDeploysEarlierChanges(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1"})
	path := "/api/v1/services/" + id
	withDomain := func(image, host string) map[string]any {
		return map[string]any{"spec": map[string]any{"kind": "app", "image": image, "domains": []map[string]any{{"host": host, "port": 80}}}}
	}
	f.want(200, "PUT", path+"/spec", map[string]any{"spec": map[string]any{"kind": "app", "image": "nginx:2"}}, nil)

	var plan struct{ Effect, Summary string }
	raw := f.want(200, "POST", path+"/plan", withDomain("nginx:2", "web.acme.dev"), &plan)
	if plan.Effect != "redeploy" || !strings.Contains(plan.Summary, "saved after r1") {
		t.Errorf("the plan doesn't say so: %s", raw)
	}
	var r struct{ Operation store.Operation }
	f.want(200, "PUT", path+"/spec?deploy=1", withDomain("nginx:2", "web.acme.dev"), &r)
	op := f.waitOp(r.Operation.ID)
	v, _ := f.st.Service(context.Background(), id)
	if c, _ := f.docker.lastCreate("acme-production-"); op.Kind != "deploy" || c.Image != "nginx:2" || v.DeployedRevision != 3 {
		t.Errorf("%s: r%d deployed, the container runs %s", op.Kind, v.DeployedRevision, c.Image)
	}
	// With nothing else waiting, a domain still only moves routes.
	f.want(200, "PUT", path+"/spec?deploy=1", withDomain("nginx:2", "www.acme.dev"), &r)
	if op := f.waitOp(r.Operation.ID); op.Kind != "update routes" {
		b, _ := json.Marshal(op)
		t.Errorf("a domain alone: %s", b)
	}
}

// A waiting deploy isn't used up while the server it is for is away.
func TestWaitingDeployWaitsForItsServer(t *testing.T) {
	f := fullServer(t)
	_, far := deadServer(t, f)
	ctx := context.Background()
	release := f.hold(far.ID)
	if _, err := f.s.deployLater(ctx, far, "GitHub push"); err != nil {
		t.Fatal(err)
	}
	release()
	f.s.runLater(ctx)
	if all, _ := f.s.waitingDeploys(ctx); all[far.ID] != "GitHub push" {
		t.Fatalf("lost: %v", all)
	}
	// Meant for a server that answers, it runs.
	v, _ := f.st.Service(ctx, far.ID)
	v.Spec.Server = ""
	if _, err := f.st.UpdateSpec(ctx, far.ID, 0, "you", v.Spec); err != nil {
		t.Fatal(err)
	}
	f.s.runLater(ctx)
	if all, _ := f.s.waitingDeploys(ctx); len(all) != 0 || f.runner.Busy(far.ID) == "" {
		t.Errorf("not started: %v", all)
	}
}

// A database of a stack file whose server went away while it was busy holds
// back none of the file's other services, and is deployed later.
func TestWaitingDeployHoldsBackNoOthers(t *testing.T) {
	f := fullServer(t)
	_, far := deadServer(t, f)
	defer fleet.SetDial(func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route to host") })()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	web, _ := f.st.Service(ctx, deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1"}))
	far.Kind = spec.KindDatabase // it goes first
	release := f.hold(far.ID)
	time.AfterFunc(200*time.Millisecond, release)
	failed := f.s.deployAll(ctx, []store.Service{far, web}, "GitHub push", nil)
	if ctx.Err() != nil {
		t.Error("it waited for the server")
	}
	if len(failed) != 1 || !strings.Contains(failed[far.Name], "once it does") {
		t.Errorf("failed: %v", failed)
	}
	f.deploysBy(web.ID, "GitHub push")
	if all, _ := f.s.waitingDeploys(ctx); all[far.ID] != "GitHub push" {
		t.Errorf("lost: %v", all)
	}
}
