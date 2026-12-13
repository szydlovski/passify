package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"passify/internal/spec"
	"passify/internal/store"
)

// previewProject is acme with production running web (built from
// acme/web, watching api/) and a Redis.
func previewProject(t *testing.T, f *full) (webID string) {
	t.Helper()
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web",
		"spec": map[string]any{"kind": "app", "git": map[string]any{"repo": "acme/web", "branch": "main", "watchPaths": []string{"api/**"}},
			"env":     map[string]string{"STRIPE_SECRET_KEY": "sk_live", "NODE_ENV": "production", "CACHE": "${{cache.url}}"},
			"domains": []map[string]any{{"host": "web.acme.dev", "port": 3000}}}}, &c)
	// As if it had been built and deployed from main.
	if err := f.st.MarkDeployed(context.Background(), c.Service.ID, 1, "passify/acme-production-web:abc123-r1"); err != nil {
		t.Fatal(err)
	}
	var db createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "cache", "deploy": true,
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "redis", "version": "7-alpine"}}}, &db)
	f.waitOp(db.Operation.ID)
	return c.Service.ID
}

func sign(body string) string {
	m := hmac.New(sha256.New, []byte("whsec"))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// hook delivers a signed GitHub webhook.
func (f *full) hook(event, body string) (int, string) {
	rec := f.raw("POST", "/api/v1/hooks/github", "", strings.NewReader(body), map[string]string{
		"X-GitHub-Event": event, "X-Hub-Signature-256": sign(body), "Content-Type": "application/json"})
	return rec.Code, rec.Body.String()
}

// previewState waits until the preview of #n is in a state other than
// deploying (or gone, when gone is set).
func (f *full) previewState(n int, gone bool) *store.Preview {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var v previewsView
		f.want(200, "GET", "/api/v1/projects/acme/previews", nil, &v)
		var found *store.Preview
		for _, p := range v.Previews {
			if p.Environment.Preview != nil && p.Environment.Preview.Number == n {
				found = p.Environment.Preview
			}
		}
		switch {
		case gone && found == nil:
			return nil
		case !gone && found != nil && found.State != "deploying":
			return found
		}
		time.Sleep(30 * time.Millisecond)
	}
	f.t.Fatalf("preview #%d never settled (gone=%v)", n, gone)
	return nil
}

// Pull request previews end to end: settings, a preview opened by hand and
// by the webhook, its GitHub deployment and comment, an update, sleep and
// wake, closing, and the limits.
func TestPreviewsFlow(t *testing.T) {
	f := fullServer(t)
	g := f.connectGitHub()
	f.want(400, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "not a domain"}, nil)
	f.want(409, "POST", "/api/v1/system/platform-domain/certificate", nil, nil)
	f.want(200, "PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "*.apps.test"}, nil)
	if code, _ := f.do("GET", "/api/v1/system/platform-domain", nil, nil); code != 200 {
		t.Fatalf("platform domain: %d", code)
	}
	previewProject(t, f)

	var v previewsView
	f.want(200, "GET", "/api/v1/projects/acme/previews", nil, &v)
	if v.Settings.Enabled || len(v.Repos) != 1 || v.Repos[0] != "acme/web" || v.Access == nil || !v.Access.Ready {
		t.Fatalf("previews before %+v access %+v", v, v.Access)
	}

	// Settings are checked.
	for _, bad := range []map[string]any{
		{"secrets": "leak"}, {"base": "nope"}, {"database": "clone"}, {"protection": "magic"},
		{"protection": "password", "password": "short"}, {"seedService": "web"}, {"overrides": map[string]string{"1BAD": "x"}},
	} {
		if code, _ := f.do("PUT", "/api/v1/projects/acme/previews", bad, nil); code != 422 {
			t.Errorf("settings %v: %d", bad, code)
		}
	}
	f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"enabled": true, "protection": "password", "password": "letmein123",
		"max": 2, "overrides": map[string]string{"PUBLIC_URL": "${{preview.url}}"}}, &v)
	if !v.Settings.Enabled || !v.PasswordSet || v.Settings.PasswordHash != "" || v.Settings.Password != "" {
		t.Fatalf("saved settings leak or lost the password: %+v", v.Settings)
	}
	// Saving again without the password keeps it.
	f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"enabled": true, "protection": "password", "max": 2,
		"overrides": map[string]string{"PUBLIC_URL": "${{preview.url}}"}}, &v)
	if !v.PasswordSet {
		t.Fatal("the password was dropped")
	}

	// Opened by hand: the pull request touches only docs, so web runs
	// production's image instead of building.
	g.pr(5, "docs", "README.md")
	g.mu.Lock()
	g.pulls[6] = map[string]any{"number": 6, "state": "closed", "head": map[string]any{"ref": "x", "repo": map[string]any{"full_name": "acme/web"}}, "base": map[string]any{"repo": map[string]any{"full_name": "acme/web"}}}
	g.pulls[7] = map[string]any{"number": 7, "state": "open", "head": map[string]any{"ref": "x", "repo": map[string]any{"full_name": "evil/web"}}, "base": map[string]any{"repo": map[string]any{"full_name": "acme/web"}}}
	g.mu.Unlock()
	f.want(409, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 6}, nil)
	f.want(409, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 7}, nil)
	f.want(422, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 5, "repo": "other/repo"}, nil)
	if code, _ := f.do("POST", "/api/v1/projects/acme/previews", map[string]any{"number": 404}, nil); code < 400 {
		t.Errorf("a missing pull request: %d", code)
	}
	f.want(202, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 5}, nil)
	pv := f.previewState(5, false)
	if pv.State != "ready" || pv.Branch != "docs" || len(pv.Built) != 0 {
		t.Fatalf("preview #5 %+v", pv)
	}
	var web ServiceView
	f.want(200, "GET", "/api/v1/services/acme.pr-5.web", nil, &web)
	if web.Spec.Image != "passify/acme-production-web:abc123-r1" || web.Spec.Git != nil {
		t.Errorf("web in the preview should run production's image: %+v", web.Spec)
	}
	if _, leaked := web.Spec.Env["STRIPE_SECRET_KEY"]; leaked {
		t.Error("a production secret reached the preview")
	}
	if ev, err := f.st.EnvVars(context.Background(), f.env("acme", "pr-5").ID); err != nil || !strings.HasPrefix(ev.Vars["PUBLIC_URL"], "http") {
		t.Errorf("override not applied: %v %v", ev.Vars, err)
	}
	g.mu.Lock()
	statuses := strings.Join(g.statuses, ",")
	comment := ""
	for _, c := range g.comments {
		comment = c
	}
	g.mu.Unlock()
	if !strings.Contains(statuses, "in_progress") || !strings.Contains(statuses, "success") || !strings.Contains(comment, "pr-5") {
		t.Errorf("GitHub saw statuses %q and comment %q", statuses, comment)
	}

	// Sleep and wake.
	f.want(202, "POST", "/api/v1/projects/acme/previews/5/sleep", nil, nil)
	waitFor(t, func() bool {
		env := f.env("acme", "pr-5")
		if env.Preview == nil || env.Preview.State != "sleeping" {
			return false
		}
		// The stops are done too, so waking doesn't race them.
		var ops []store.Operation
		f.want(200, "GET", "/api/v1/operations", nil, &ops)
		for _, op := range ops {
			if op.State == "running" || op.State == "queued" {
				return false
			}
		}
		return true
	})
	f.want(202, "POST", "/api/v1/projects/acme/previews/5/wake", nil, nil)
	waitFor(t, func() bool { env := f.env("acme", "pr-5"); return env.Preview != nil && env.Preview.State == "ready" })
	f.want(404, "POST", "/api/v1/projects/acme/previews/9/wake", nil, nil)

	// The webhook: a push to the pull request that touches api/ builds web
	// from the branch (the clone fails here: no network for git).
	g.pr(5, "docs", "README.md", "api/server.go")
	body, _ := json.Marshal(map[string]any{"action": "synchronize", "pull_request": g.pulls[5]})
	if code, raw := f.hook("pull_request", string(body)); code != 202 || !strings.Contains(raw, "acme") {
		t.Fatalf("webhook: %d %s", code, raw)
	}
	waitFor(t, func() bool {
		pv := f.previewState(5, false)
		return len(pv.Built) > 0
	})
	pv = f.previewState(5, false)
	if len(pv.Built) != 1 || pv.Built[0] != "web" {
		t.Errorf("after touching api/: %+v", pv)
	}
	f.want(200, "GET", "/api/v1/services/acme.pr-5.web", nil, &web)
	if web.Spec.Git == nil || web.Spec.Git.Branch != "docs" {
		t.Errorf("web should build the branch now: %+v", web.Spec)
	}

	// Ignored events.
	body, _ = json.Marshal(map[string]any{"action": "labeled", "pull_request": g.pulls[5]})
	if code, raw := f.hook("pull_request", string(body)); code != 202 || !strings.Contains(raw, "labeled") {
		t.Errorf("labeled: %d %s", code, raw)
	}
	body, _ = json.Marshal(map[string]any{"action": "opened", "pull_request": g.pulls[7]})
	if code, raw := f.hook("pull_request", string(body)); code != 202 || !strings.Contains(raw, "fork") {
		t.Errorf("fork: %d %s", code, raw)
	}
	if code, _ := f.hook("pull_request", `{"action":"opened"}`); code != 400 {
		t.Errorf("no pull request: %d", code)
	}

	// The limit: a third preview gets a comment instead (max 2).
	g.pr(8, "b8", "README.md")
	g.pr(9, "b9", "README.md")
	f.want(202, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 8}, nil)
	f.previewState(8, false)
	f.want(202, "POST", "/api/v1/projects/acme/previews", map[string]any{"number": 9}, nil)
	waitFor(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, c := range g.comments {
			if strings.Contains(c, "the most it keeps") {
				return true
			}
		}
		return false
	})

	// Previews based on production keep it.
	f.want(409, "DELETE", "/api/v1/projects/acme/environments/production", nil, nil)

	// Closing removes the preview; removing by hand too.
	g.mu.Lock()
	g.pulls[5]["state"] = "closed"
	g.mu.Unlock()
	body, _ = json.Marshal(map[string]any{"action": "closed", "pull_request": g.pulls[5]})
	f.hook("pull_request", string(body))
	f.previewState(5, true)
	f.want(202, "DELETE", "/api/v1/projects/acme/previews/8", nil, nil)
	f.previewState(8, true)
	f.want(404, "DELETE", "/api/v1/projects/acme/previews/8", nil, nil)
}

func (f *full) env(project, name string) store.Environment {
	p, err := f.st.Project(context.Background(), project)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range p.Environments {
		if e.Name == name {
			return e
		}
	}
	return store.Environment{}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

var _ = spec.KindApp
