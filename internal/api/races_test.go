package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/store"
)

// Two people, or a person and a push, change the same thing at once.

func (f *full) apply(want int, services map[string]any) string {
	f.t.Helper()
	return f.want(want, "POST", "/api/v1/projects/acme/environments/production/stack/apply",
		map[string]any{"deploy": false, "file": map[string]any{"services": services}}, nil)
}

func TestApplyKeepsAnEditMadeMeanwhile(t *testing.T) {
	f := fullServer(t)
	id := deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1"})
	for i := range 40 {
		key := fmt.Sprintf("K%d", i)
		var code int
		var wg sync.WaitGroup
		wg.Go(func() { f.apply(200, map[string]any{"web": map[string]any{"image": fmt.Sprintf("nginx:%d", i+2)}}) })
		wg.Go(func() {
			cur, _ := f.st.Service(context.Background(), id)
			if cur.Spec.Env == nil {
				cur.Spec.Env = map[string]string{}
			}
			cur.Spec.Env[key] = "x"
			code, _ = f.do("PUT", "/api/v1/services/"+id+"/spec", map[string]any{"revision": cur.Revision, "spec": cur.Spec}, nil)
		})
		wg.Wait()
		v, _ := f.st.Service(context.Background(), id)
		if code == 200 && v.Spec.Env[key] != "x" {
			t.Fatalf("round %d: an accepted edit is gone", i)
		}
		if v.Spec.Image != fmt.Sprintf("nginx:%d", i+2) {
			t.Fatalf("round %d: the file's image is gone: %s", i, v.Spec.Image)
		}
	}
}

func TestTransferKeepsVariablesSavedMeanwhile(t *testing.T) {
	f := fullServer(t)
	deployedService(t, f, "web", map[string]any{"kind": "app", "image": "nginx:1", "env": map[string]string{"A": "1"}})
	p, _ := f.st.Project(context.Background(), "acme")
	for i := range 60 {
		key := fmt.Sprintf("K%d", i)
		var wg sync.WaitGroup
		wg.Go(func() { // refused when the other one was first
			f.do("POST", "/api/v1/projects/acme/variables/transfer", map[string]any{"mode": "copy", "names": []string{"A"}, "rename": fmt.Sprintf("B%d", i),
				"from": map[string]any{"environment": "production", "service": "web"}, "to": map[string]any{"environment": "production"}}, nil)
		})
		wg.Go(func() {
			f.want(200, "PUT", "/api/v1/projects/acme/variables", map[string]any{"values": map[string]any{"production": map[string]string{key: "x"}}}, nil)
		})
		wg.Wait()
		if ev, _ := f.st.EnvVars(context.Background(), p.Environments[0].ID); ev.Vars[key] != "x" {
			t.Fatalf("round %d: an accepted variable is gone", i)
		}
	}
}

// Shared variables saved one by one at the same time are all kept.
func TestSharedVariablesAtOnce(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Go(func() {
			f.want(200, "PUT", "/api/v1/projects/acme/variables", map[string]any{"values": map[string]any{"production": map[string]string{fmt.Sprintf("K%d", i): "x"}}}, nil)
		})
	}
	wg.Wait()
	p, _ := f.st.Project(context.Background(), "acme")
	if ev, _ := f.st.EnvVars(context.Background(), p.Environments[0].ID); len(ev.Vars) != 30 {
		t.Errorf("%d of 30 variables are there", len(ev.Vars))
	}
}

// The state shown after a change is never the one from before it, even when
// a read was under way.
func TestStateIsNeverFromBeforeAChange(t *testing.T) {
	f := fullServer(t)
	id := f.manyServices(1)
	there, _ := json.Marshal([]map[string]any{{"Id": "c1", "Names": []string{"/c1"}, "State": "running",
		"Labels": map[string]string{engine.LabelManaged: "true", engine.LabelService: id, engine.LabelKind: "compose"}}})
	f.docker.mu.Lock()
	f.docker.answers["GET /containers/json"] = string(there)
	f.docker.slow = func(path string) time.Duration {
		if path == "/containers/json" {
			return 200 * time.Millisecond
		}
		return 0
	}
	from := len(f.docker.calls)
	f.docker.mu.Unlock()
	var wg sync.WaitGroup
	wg.Go(func() {
		if st, _ := f.eng.Statuses(t.Context()); st[id].Running != 1 {
			t.Errorf("the container doesn't show: %+v", st)
		}
	})
	for asked := false; !asked; time.Sleep(time.Millisecond) {
		f.docker.mu.Lock()
		asked = slices.Contains(f.docker.calls[from:], "GET /containers/json")
		f.docker.mu.Unlock()
	}
	f.docker.mu.Lock() // the container goes while that read is under way
	f.docker.answers["GET /containers/json"] = "[]"
	f.docker.mu.Unlock()
	st, err := f.eng.Statuses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st[id]; ok {
		t.Error("a container that is gone still shows")
	}
	wg.Wait()
}

// ---- previews ----

func openPreview(t *testing.T, f *full) store.Environment {
	t.Helper()
	g := f.connectGitHub()
	f.want(200, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "*.apps.test"}, nil)
	previewProject(t, f)
	f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"enabled": true}, nil)
	g.pr(5, "docs", "README.md")
	f.want(202, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 5}, nil)
	if pv := f.previewState(5, false); pv.State != "ready" {
		t.Fatalf("%+v", pv)
	}
	f.previewIdle()
	env, _ := f.preview()
	return env
}

func (f *full) preview() (store.Environment, bool) {
	p, err := f.st.Project(context.Background(), "acme")
	if err != nil {
		f.t.Fatal(err)
	}
	return findEnv(p, "pr-5")
}

func (f *full) prHook(action, state string) {
	f.t.Helper()
	pr := map[string]any{"number": 5, "state": state, "head": map[string]any{"ref": "docs", "sha": "beef", "repo": map[string]any{"full_name": "acme/web"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/web"}}}
	b, _ := json.Marshal(map[string]any{"action": action, "pull_request": pr})
	if code, raw := f.hook("pull_request", string(b)); code != 202 || !strings.Contains(raw, "acme") {
		f.t.Fatalf("%s: %d %s", action, code, raw)
	}
}

func (f *full) previewIdle() {
	f.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.s.previews.mu.Lock()
		n := len(f.s.previews.running) + len(f.s.previews.pending)
		f.s.previews.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatal("the preview's work never ends")
		}
	}
}

func (f *full) slowly(d time.Duration, suffix string) {
	f.docker.mu.Lock()
	defer f.docker.mu.Unlock()
	f.docker.slow = func(p string) time.Duration {
		if strings.HasSuffix(p, suffix) {
			return d
		}
		return 0
	}
}

func TestClosedWhilePreviewOpens(t *testing.T) {
	f := fullServer(t)
	f.connectGitHub().pr(5, "docs", "README.md")
	f.want(200, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "*.apps.test"}, nil)
	previewProject(t, f)
	f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"enabled": true}, nil)
	f.prHook("opened", "open")
	f.prHook("closed", "closed")
	f.previewIdle()
	if e, ok := f.preview(); ok {
		t.Errorf("closed, but its preview stays: %s", e.Preview.State)
	}
}

func TestPushWhilePreviewExpires(t *testing.T) {
	f := fullServer(t)
	env := openPreview(t, f)
	f.slowly(100*time.Millisecond, "/containers/json")
	env.Preview.ExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := f.st.SetPreview(t.Context(), env.ID, env.Preview); err != nil {
		t.Fatal(err)
	}
	f.s.tendPreview(t.Context(), env, time.Now().Add(-time.Hour)) // the minute's tick
	f.prHook("synchronize", "open")
	f.previewIdle()
	if e, ok := f.preview(); !ok || e.ID == env.ID {
		t.Error("the push got no preview")
	}
}

// A visitor who comes while a preview is being put to sleep wakes it, and a
// sleep asked for during a wake leaves it asleep, not "ready".
func TestPreviewSleepAndWakeAtOnce(t *testing.T) {
	f := fullServer(t)
	env := openPreview(t, f)
	ctx := t.Context()
	state := func() string { e, _ := f.st.Environment(ctx, env.ID); return e.Preview.State }
	until := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); state() != want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s, want %s", state(), want)
			}
		}
	}
	desired := func(want string) {
		t.Helper()
		svcs, _ := f.st.Services(ctx, store.ServiceFilter{EnvID: env.ID})
		for _, v := range svcs {
			if v.Desired != want {
				t.Errorf("%s: %s is %s, want %s", state(), v.Name, v.Desired, want)
			}
		}
	}
	f.slowly(200*time.Millisecond, "/containers/json")
	asleep := make(chan error, 1)
	go func() { asleep <- f.s.sleepPreview(ctx, env.ID, "idle") }()
	until("sleeping")
	f.s.wakePreview(env.ID, "visitor")
	if err := <-asleep; err != nil {
		t.Fatal(err)
	}
	until("ready")
	desired("running")

	f.slowly(0, "none")
	for range 10 {
		if err := f.s.sleepPreview(ctx, env.ID, "you"); err != nil {
			t.Fatal(err)
		}
		f.s.wakePreview(env.ID, "you")
		time.Sleep(2 * time.Millisecond)
		if err := f.s.sleepPreview(ctx, env.ID, "you"); err != nil {
			t.Fatal(err)
		}
		mu := f.s.powerLock(env.ID)
		mu.Lock() // what still ran has ended
		if st := state(); st == "ready" {
			desired("running")
		} else if st == "sleeping" {
			desired("stopped")
		}
		mu.Unlock()
		if state() == "waking" {
			until("ready")
		}
	}
}
