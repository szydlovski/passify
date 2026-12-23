package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"passify/internal/routetest"
	"passify/internal/store"
)

// The preview password door: the proxy asks /__passify/check on every
// request to a protected preview; only a cookie Passify signed for that
// preview, and not yet expired, lets it through.
func TestPreviewPasswordDoor(t *testing.T) {
	f := fullServer(t)
	f.connectGitHub()
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var p struct {
		Project struct{ ID string } `json:"project"`
	}
	f.want(200, "GET", "/api/v1/projects/acme", nil, &p)
	f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"enabled": true, "protection": "password", "password": "letmein123"}, nil)
	const host, envID = "web-pr-5-acme.apps.test", "env_pr5"
	f.s.setPreviewHosts(map[string]previewHost{
		host:                      {envID: envID, projectID: p.Project.ID, protection: "password"},
		"web-pr-6-acme.apps.test": {envID: "env_pr6", projectID: p.Project.ID, protection: "password"},
	})
	on := func(h, method, path string, form url.Values, cookie string) *http.Response {
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		hdr := map[string]string{"X-Forwarded-Uri": "/dashboard", "X-Forwarded-Method": "GET"}
		if form != nil {
			hdr["Content-Type"] = "application/x-www-form-urlencoded"
		}
		if cookie != "" {
			hdr["Cookie"] = previewCookie + "=" + cookie
		}
		r := newHostRequest(method, "http://"+h+path, body, hdr)
		rec := serve(f.h, r)
		return rec.Result()
	}
	check := func(cookie string) int { return on(host, "GET", previewPath+"/check", nil, cookie).StatusCode }

	// No cookie: off to the password page.
	if res := on(host, "GET", previewPath+"/check", nil, ""); res.StatusCode != 302 || !strings.Contains(res.Header.Get("Location"), previewPath+"/auth") {
		t.Fatalf("no cookie: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	// A wrong password gets no cookie; the right one does.
	if res := on(host, "POST", previewPath+"/auth", url.Values{"password": {"nope"}, "return": {"/"}}, ""); res.StatusCode != 401 || len(res.Cookies()) != 0 {
		t.Fatalf("wrong password: %d %v", res.StatusCode, res.Cookies())
	}
	res := on(host, "POST", previewPath+"/auth", url.Values{"password": {"letmein123"}, "return": {"/dashboard"}}, "")
	if res.StatusCode != 303 || len(res.Cookies()) != 1 {
		t.Fatalf("right password: %d %v", res.StatusCode, res.Cookies())
	}
	good := res.Cookies()[0].Value
	if code := check(good); code != 204 {
		t.Fatalf("the cookie Passify set: %d", code)
	}

	// Cookies Passify didn't sign, or signed for something else, are
	// sent to the password page like no cookie at all.
	future := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	p64, sig, _ := strings.Cut(good, ".")
	forged := map[string]string{
		"garbage signature": base64.RawURLEncoding.EncodeToString([]byte(envID+"|"+future)) + "." + base64.RawURLEncoding.EncodeToString([]byte("not a mac at all, really")),
		"no signature":      base64.RawURLEncoding.EncodeToString([]byte(envID + "|" + future)),
		"empty signature":   p64 + ".",
		"payload swapped":   base64.RawURLEncoding.EncodeToString([]byte(envID+"|"+strconv.FormatInt(time.Now().Add(1000*time.Hour).Unix(), 10))) + "." + sig,
		"expired":           f.s.gateToken(context.Background(), envID, time.Now().Add(-time.Minute)),
		"another preview's": f.s.gateToken(context.Background(), "env_pr6", time.Now().Add(time.Hour)),
		"not base64":        "%%%." + sig,
	}
	for name, c := range forged {
		if code := check(c); code != 302 {
			t.Errorf("%s cookie: %d, want 302 to the password page", name, code)
		}
	}
	// And this preview's good cookie doesn't open the other preview.
	if code := on("web-pr-6-acme.apps.test", "GET", previewPath+"/check", nil, good).StatusCode; code != 302 {
		t.Errorf("a cookie for #5 opened #6: %d", code)
	}
	// Writes without a cookie are refused outright, not redirected.
	r := newHostRequest("POST", "http://"+host+previewPath+"/check", strings.NewReader(""), map[string]string{"X-Forwarded-Method": "POST"})
	if code := serve(f.h, r).Code; code != 401 {
		t.Errorf("a POST without a cookie: %d", code)
	}
}

// newHostRequest is a request to target (whose host it keeps) with
// headers.
func newHostRequest(method, target string, body io.Reader, hdr map[string]string) *http.Request {
	r := httptest.NewRequest(method, target, body)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// GitHub webhooks act only when signed with the GitHub App's webhook
// secret (or PASSIFY_WEBHOOK_SECRET): anything else is refused before it
// opens a preview or deploys a push.
func TestWebhookSignatureRequired(t *testing.T) {
	f := fullServer(t)
	g := f.connectGitHub()
	webID := previewProject(t, f)
	f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"enabled": true, "max": 2}, nil)
	g.pr(5, "feature", "README.md")
	pr, _ := json.Marshal(map[string]any{"action": "opened", "pull_request": g.pulls[5]})
	push, _ := json.Marshal(map[string]any{"ref": "refs/heads/main", "after": "0123456789abcdef0123456789abcdef01234567",
		"repository": map[string]any{"full_name": "acme/web"}, "head_commit": map[string]any{"id": "0123456789abcdef0123456789abcdef01234567",
			"message": "change", "modified": []string{"api/server.go"}}, "commits": []map[string]any{{"modified": []string{"api/server.go"}}}})
	otherKey := func(body string) string {
		m := hmac.New(sha256.New, []byte("not-the-secret"))
		m.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(m.Sum(nil))
	}
	deliver := func(event, body, sig string) int {
		hdr := map[string]string{"X-GitHub-Event": event, "Content-Type": "application/json"}
		if sig != "" {
			hdr["X-Hub-Signature-256"] = sig
		}
		return f.raw("POST", "/api/v1/hooks/github", "", strings.NewReader(body), hdr).Code
	}
	deploys := func() int {
		var ops []store.Operation
		f.want(200, "GET", "/api/v1/operations?service="+webID, nil, &ops)
		return len(ops)
	}
	before := deploys()
	for _, ev := range []struct{ event, body string }{{"pull_request", string(pr)}, {"push", string(push)}} {
		for name, sig := range map[string]string{
			"no signature":             "",
			"another secret":           otherKey(ev.body),
			"signed for another body":  sign(ev.body + " "),
			"the bare hex, no sha256=": strings.TrimPrefix(sign(ev.body), "sha256="),
			"garbage":                  "sha256=00",
		} {
			if code := deliver(ev.event, ev.body, sig); code != 401 {
				t.Errorf("%s with %s: %d, want 401", ev.event, name, code)
			}
		}
	}
	var v previewsView
	f.want(200, "GET", "/api/v1/projects/acme/previews", nil, &v)
	if len(v.Previews) != 0 {
		t.Fatalf("an unsigned webhook opened a preview: %+v", v.Previews)
	}
	if n := deploys(); n != before {
		t.Fatalf("an unsigned push deployed: %d operations, had %d", n, before)
	}

	// The same deliveries, signed, do act: the refusals above were the
	// signature's doing.
	if code := deliver("pull_request", string(pr), sign(string(pr))); code != 202 {
		t.Fatalf("signed pull request: %d", code)
	}
	f.previewState(5, false)
	if code := deliver("push", string(push), sign(string(push))); code >= 300 {
		t.Fatalf("signed push: %d", code)
	}
	waitFor(t, func() bool { return deploys() > before })
}

// A read-only sign-in reads every GET route of the API (as the
// source registers them, so new routes are covered by themselves) and never sees a
// secret value: env, build args and secrets, project variables, the
// database password, storage keys, the backup key, the API token, the
// GitHub App's key and webhook secret. The reads that would hand one out
// whole are refused.
func TestReadOnlySeesNoSecrets(t *testing.T) {
	f := fullServer(t)
	f.connectGitHub()
	_, endpoint := newMemS3(t)
	const c = "CANARY7f3a"
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var web, built, db, stack createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web",
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"API_KEY": c + "-env", "PLAIN": c + "-plain"},
			"domains": []map[string]any{{"host": "web.acme.dev", "port": 80}}}}, &web)
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "built",
		"spec": map[string]any{"kind": "app", "git": map[string]any{"repo": "acme/web", "branch": "main"},
			"build": map[string]any{"args": map[string]string{"NPM_TOKEN": c + "-arg"}, "secrets": map[string]string{"SENTRY": c + "-buildsecret"}}}}, &built)
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "db", "deploy": true,
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17"}}}, &db)
	f.waitOp(db.Operation.ID)
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "stack",
		"spec": map[string]any{"kind": "compose", "compose": map[string]any{"inline": "services:\n  a:\n    image: nginx\n    environment:\n      DB_PASSWORD: " + c + "-compose\n"}}}, &stack)
	f.want(200, "PUT", "/api/v1/projects/acme/variables", map[string]any{"values": map[string]any{"production": map[string]string{"STRIPE_KEY": c + "-var"}}}, nil)
	// A second revision, so plans, history and activity hold a diff of
	// the file's lines.
	f.want(200, "PUT", "/api/v1/services/"+stack.Service.ID+"/spec", map[string]any{"revision": 1,
		"spec": map[string]any{"kind": "compose", "compose": map[string]any{"inline": "services:\n  a:\n    image: nginx\n    environment:\n      DB_PASSWORD: " + c + "-compose\n      API_KEY: " + c + "-compose2\n"}}}, nil)
	f.want(200, "PUT", "/api/v1/system/alerts", map[string]any{"webhookUrl": "https://hooks.example.com/services/" + c + "-hook",
		"discordUrl": "https://discord.com/api/webhooks/1/" + c + "-discord", "telegram": map[string]any{"botToken": "123456789:" + c + "-telegram-bot-token", "chat": "42"}}, nil)
	f.want(200, "PUT", "/api/v1/services/"+web.Service.ID+"/access", map[string]any{"password": c + "-access"}, nil)
	access, err := f.s.accessSecret(context.Background(), web.Service.ID)
	if err != nil || access.Hash == "" {
		t.Fatalf("access password: %v", err)
	}
	var loc storageView
	f.want(200, "POST", "/api/v1/storage", map[string]any{"name": "Main", "endpoint": endpoint, "region": "us-east-1", "bucket": "b",
		"accessKeyId": "key", "secretAccessKey": c + "-s3"}, &loc)

	// Secrets Passify made up: the database password and the backup key.
	var dbv ServiceView
	f.want(200, "GET", "/api/v1/services/"+db.Service.ID, nil, &dbv)
	u, err := url.Parse(dbv.Connection)
	pw, _ := u.User.Password()
	if err != nil || len(pw) < 12 {
		t.Fatalf("database connection %q", dbv.Connection)
	}
	var key map[string]string
	f.want(200, "GET", "/api/v1/backups/key", nil, &key)
	secrets := map[string]string{"env": c + "-env", "plain env": c + "-plain", "build arg": c + "-arg", "build secret": c + "-buildsecret",
		"project variable": c + "-var", "storage key": c + "-s3", "database password": pw, "backup key": key["backupKey"],
		"API token": "tok_full", "webhook secret": `"whsec"`, "GitHub App key": "PRIVATE KEY",
		"inline compose file": c + "-compose", "alert webhook URL": c + "-hook",
		"Discord webhook URL": c + "-discord", "Telegram bot token": c + "-telegram", "access password": c + "-access", "access password hash": access.Hash}
	knownGaps := map[string]string{}

	var vt struct{ Token string }
	f.want(200, "POST", "/api/v1/auth/viewer-token", nil, &vt)
	if !strings.HasPrefix(vt.Token, "pfv_") {
		t.Fatalf("viewer token %q", vt.Token)
	}
	var ops []store.Operation
	f.want(200, "GET", "/api/v1/operations?limit=1", nil, &ops)
	if len(ops) == 0 {
		t.Fatal("no operation to read")
	}

	routes := routetest.SignedIn(t, ".", 159)
	svcIDs := []string{web.Service.ID, built.Service.ID, db.Service.ID, stack.Service.ID}
	adminSaw := map[string]bool{}
	read := func(path, tok string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		r := httptest.NewRequest("GET", path, nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+tok)
		return serve(f.h, r)
	}
	for _, m := range routes {
		if m.Method != "GET" {
			continue
		}
		pattern := m.Path
		var paths []string
		fill := strings.NewReplacer("{ref}", "acme", "{env}", "production", "{kind}", "system", "{run}", "latest", "{file}", "data.pfyb", "{zone}", "acme.dev")
		switch {
		case strings.HasPrefix(pattern, "/api/v1/services/{id}"):
			for _, id := range svcIDs {
				paths = append(paths, fill.Replace(strings.Replace(pattern, "{id}", id, 1)))
			}
		case strings.HasPrefix(pattern, "/api/v1/operations/{id}"):
			paths = []string{strings.Replace(pattern, "{id}", ops[0].ID, 1)}
		case strings.HasPrefix(pattern, "/api/v1/servers/{id}"):
			paths = []string{strings.Replace(pattern, "{id}", "local", 1)}
		default:
			paths = []string{fill.Replace(pattern)}
		}
		// Written out here, not read from viewerReadDenied, so a route
		// dropped from that list fails this test.
		denied := map[string]bool{
			"/api/v1/services/{id}/terminal":                 true,
			"/api/v1/backups/key":                            true,
			"/api/v1/backups/{kind}/runs/{run}/files/{file}": true,
			"/api/v1/services/{id}/env":                      true,
		}[pattern]
		for _, p := range paths {
			if p == "/api/v1/events" || strings.HasSuffix(p, "/terminal") && !denied {
				continue // streams; the terminal is checked below as denied
			}
			admin := read(p, "tok_full").Body.String()
			for name, s := range secrets {
				if strings.Contains(admin, s) {
					adminSaw[name] = true
				}
			}
			rec := read(p, vt.Token)
			if denied {
				if rec.Code != 403 {
					t.Errorf("viewer GET %s: %d, want 403", p, rec.Code)
				}
				continue
			}
			body := rec.Body.String()
			for name, s := range secrets {
				if strings.Contains(body, s) {
					t.Errorf("viewer GET %s shows the %s", p, name)
				}
			}
			for name, s := range knownGaps {
				if strings.Contains(body, s) {
					t.Logf("known gap: viewer GET %s shows the %s", p, name)
				}
			}
		}
	}
	// The admin saw what was seeded, so its absence above means something.
	for _, name := range []string{"env", "plain env", "build arg", "build secret", "project variable", "database password", "backup key", "inline compose file", "alert webhook URL"} {
		if !adminSaw[name] {
			t.Errorf("no route showed the admin the %s: the check above proves nothing for it", name)
		}
	}
}

// A service that uses a required input with no value is never deployed:
// not when created with deploy, not by a deploy request, not by a stack
// apply, not when its environment is copied with deploy. Once the input
// has a value, it deploys.
func TestRequiredInputsBlockDeploys(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	opsOf := func(svc string) []store.Operation {
		var ops []store.Operation
		f.want(200, "GET", "/api/v1/operations?service="+svc, nil, &ops)
		return ops
	}

	// Created with deploy: saved, not deployed, and says why.
	var created struct {
		Service       ServiceView      `json:"service"`
		Operation     *store.Operation `json:"operation"`
		MissingInputs []string         `json:"missingInputs"`
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "pay", "deploy": true,
		"inputs": map[string]string{"STRIPE_KEY": "Stripe → API keys"},
		"spec":   map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"STRIPE": "${{env.STRIPE_KEY}}"}}}, &created)
	if created.Operation != nil && created.Operation.ID != "" || len(created.MissingInputs) != 1 || created.MissingInputs[0] != "STRIPE_KEY" {
		t.Fatalf("created %+v", created)
	}
	if ops := opsOf("acme.production.pay"); len(ops) != 0 {
		t.Fatalf("deployed without its input: %+v", ops)
	}
	// Asked to deploy: refused, naming the input.
	if code, raw := f.do("POST", "/api/v1/services/acme.production.pay/deploy", nil, nil); code != 422 || !strings.Contains(raw, "STRIPE_KEY") {
		t.Fatalf("deploy without the input: %d %s", code, raw)
	}

	// A stack apply that adds another user of it: applied, left waiting.
	file := `{"services": {"worker": {"image": "busybox", "command": ["sleep", "1d"], "env": {"KEY": "${{env.STRIPE_KEY}}"}},
	  "plain": {"image": "busybox", "command": ["sleep", "1d"]}}}`
	var applied struct {
		Waiting map[string][]string `json:"waiting"`
	}
	f.want(200, "POST", "/api/v1/projects/acme/environments/production/stack/apply", map[string]any{"file": json.RawMessage(file)}, &applied)
	if w := applied.Waiting["worker"]; len(w) != 1 || w[0] != "STRIPE_KEY" {
		t.Fatalf("apply waiting %+v", applied.Waiting)
	}
	waitFor(t, func() bool { ops := opsOf("acme.production.plain"); return len(ops) > 0 && ops[0].State == "succeeded" })
	if ops := opsOf("acme.production.worker"); len(ops) != 0 {
		t.Fatalf("the stack apply deployed worker without its input: %+v", ops)
	}

	// A copy of production, deployed (a copy takes production's values,
	// and there are none yet): pay and worker wait, plain deploys.
	f.want(201, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "staging", "from": "production", "deploy": true}, nil)
	waitFor(t, func() bool {
		ops := opsOf("acme.staging.plain")
		return len(ops) > 0 && ops[0].State != "queued" && ops[0].State != "running"
	})
	for _, name := range []string{"pay", "worker"} {
		if ops := opsOf("acme.staging." + name); len(ops) != 0 {
			t.Errorf("staging %s deployed without its input: %+v", name, ops)
		}
	}

	// The value, in production only.
	f.want(200, "PUT", "/api/v1/projects/acme/variables", map[string]any{"values": map[string]any{"production": map[string]string{"STRIPE_KEY": "sk_test_1"}}}, nil)
	if op := f.start("POST", "/api/v1/services/acme.production.pay/deploy", nil); op.State != "succeeded" {
		t.Fatalf("deploy with the input: %s %s", op.State, op.Error)
	}
}
