package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/api"
	"passify/internal/ops"
	"passify/internal/secret"
	"passify/internal/store"
)

func testAPI(t *testing.T) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := api.New(st, nil, nil, ops.NewHub(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(api.Options{})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	t.Setenv("PASSIFY_CONFIG", filepath.Join(dir, "cli.json"))
	t.Setenv("PASSIFY_TOKEN", "")
	t.Setenv("PASSIFY_SERVER", "")
	return hs
}

// browser plays the person: signs in to the panel and approves the CLI.
func browser(t *testing.T, base string) func(string) {
	return func(link string) {
		go func() {
			jar := &cookieJar{}
			c := &http.Client{Jar: jar}
			resp, err := c.Post(base+"/api/v1/auth/login", "application/json", strings.NewReader(`{"secret":"tok_123"}`))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			u, _ := url.Parse(link)
			q := u.Query()
			body, _ := json.Marshal(map[string]any{"clientId": q.Get("client_id"), "redirectUri": q.Get("redirect_uri"), "state": q.Get("state"),
				"codeChallenge": q.Get("code_challenge"), "codeChallengeMethod": q.Get("code_challenge_method"), "resource": q.Get("resource"), "approve": true})
			resp, err = c.Post(base+"/api/v1/oauth/authorize", "application/json", bytes.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			var ans struct{ Redirect string }
			_ = json.NewDecoder(resp.Body).Decode(&ans)
			resp.Body.Close()
			if r, err := http.Get(ans.Redirect); err == nil {
				r.Body.Close()
			} else {
				t.Error(err)
			}
		}()
	}
}

type cookieJar struct{ cs []*http.Cookie }

func (j *cookieJar) SetCookies(_ *url.URL, cs []*http.Cookie) { j.cs = append(j.cs, cs...) }
func (j *cookieJar) Cookies(*url.URL) []*http.Cookie          { return j.cs }

func run(t *testing.T, a *app, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	a.out = &out
	if err := a.main(context.Background(), args); err != nil {
		t.Fatalf("passify %s: %v", strings.Join(args, " "), err)
	}
	return out.String()
}

func newApp(open func(string)) *app {
	return &app{err: io.Discard, in: strings.NewReader(""), env: os.Getenv, hc: &http.Client{Timeout: 10 * time.Second}, poll: time.Millisecond, open: open}
}

func TestLoginAndCommands(t *testing.T) {
	hs := testAPI(t)
	a := newApp(browser(t, hs.URL))
	if out := run(t, a, "login", hs.URL); !strings.Contains(out, "Signed in to "+hs.URL) {
		t.Fatalf("login: %s", out)
	}
	cfg, _ := loadConfig()
	s := cfg.Servers[hs.URL]
	if s == nil || !strings.HasPrefix(s.Access, "pfa_") || cfg.Current != hs.URL {
		t.Fatalf("config after login: %+v", cfg)
	}
	p, _ := configPath()
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("config is %v, want 0600", st.Mode().Perm())
	}

	// A CLI token opens the whole API, not only /mcp.
	run(t, newApp(nil), "op", "projects.create", "--body", `{"name":"demo"}`)
	if out := run(t, newApp(nil), "--json", "op", "projects.list"); !strings.Contains(out, `"name": "demo"`) {
		t.Errorf("projects.list: %s", out)
	}
	run(t, newApp(nil), "vars", "require", "demo", "STRIPE_KEY", "From the Stripe dashboard")
	run(t, newApp(nil), "vars", "set", "demo", "production", "MODE=live")
	out := run(t, newApp(nil), "vars", "demo")
	for _, want := range []string{"STRIPE_KEY (input)", "missing", "MODE", "set "} {
		if !strings.Contains(out, want) {
			t.Errorf("vars lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "live") {
		t.Error("vars printed a value")
	}
	if out := run(t, newApp(nil), "op", "--list", "rollback"); !strings.Contains(out, "services.rollback id=…") {
		t.Errorf("op --list: %s", out)
	}
	if err := newApp(nil).main(context.Background(), []string{"op", "projects.delete", "ref=demo"}); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("destructive op without --yes: %v", err)
	}
	script := filepath.Join(t.TempDir(), "s.js")
	os.WriteFile(script, []byte(`const ps = api.call("projects.list"); console.log("n", ps.length); return ps.map(p => p.name)`), 0o600)
	if out := run(t, newApp(nil), "run", script); !strings.Contains(out, "n 1") || !strings.Contains(out, `"demo"`) {
		t.Errorf("run: %s", out)
	}
	if out := run(t, newApp(nil), "api", "GET", "/api/v1/projects?x=1"); !strings.Contains(out, `"name": "demo"`) {
		t.Errorf("api: %s", out)
	}

	// Refresh when the access token runs out.
	cfg, _ = loadConfig()
	old := cfg.Servers[hs.URL].Access
	cfg.Servers[hs.URL].Expires = time.Now()
	cfg.save()
	run(t, newApp(nil), "op", "projects.list")
	cfg, _ = loadConfig()
	if cfg.Servers[hs.URL].Access == old {
		t.Error("the token was not refreshed")
	}

	if out := run(t, newApp(nil), "servers"); !strings.Contains(out, "* "+hs.URL) {
		t.Errorf("servers: %s", out)
	}
	run(t, newApp(nil), "logout")
	if err := newApp(nil).main(context.Background(), []string{"op", "projects.list"}); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Errorf("after logout: %v", err)
	}
}

func TestAPITokenFromEnv(t *testing.T) {
	hs := testAPI(t)
	t.Setenv("PASSIFY_SERVER", hs.URL)
	t.Setenv("PASSIFY_TOKEN", "tok_123")
	if out := run(t, newApp(nil), "--json", "op", "projects.list"); !strings.Contains(out, "[]") {
		t.Errorf("projects.list: %s", out)
	}
}
