package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rendered(r Route) string {
	b, _ := json.Marshal(New(Config{HTTPPort: 80, HTTPSPort: 443}).Render([]Route{r}))
	return string(b)
}

func TestRenderRedirect(t *testing.T) {
	r := Route{Host: "www.a.dev", TLS: true, Redirect: &Redirect{URL: "https://a.dev"}}
	if s := rendered(r); !strings.Contains(s, `{"handler":"static_response","headers":{"Location":["https://a.dev{http.request.uri}"]},"status_code":307}`) || strings.Contains(s, "reverse_proxy") {
		t.Errorf("temporary: %s", s)
	}
	r.Redirect.Permanent = true
	if s := rendered(r); !strings.Contains(s, `"status_code":308`) {
		t.Errorf("permanent: %s", s)
	}
}

func TestRenderHeaders(t *testing.T) {
	s := rendered(Route{Host: "a.dev", Upstream: "web:80", TLS: true, Headers: map[string]string{"X-Robots-Tag": "noindex", "X-Env": "{env.HOME}"}})
	if !strings.Contains(s, `{"handler":"headers","response":{"deferred":true,"set":{"X-Env":["\\{env.HOME}"],"X-Robots-Tag":["noindex"]}}},{"handler":"reverse_proxy"`) {
		t.Errorf("%s", s)
	}
}

// A guarded route whose check is missing (Passify can't be reached by the
// proxy, or the hook didn't run) is shut, whatever it would serve.
func TestGuardWithoutACheckRefuses(t *testing.T) {
	for name, r := range map[string]Route{
		"app":     {Upstream: "secret-app:80"},
		"site":    {Upstream: "static:80", Static: &StaticSite{Root: "/srv/secret-app"}},
		"waking":  {Handle: map[string]any{"handler": "reverse_proxy", "x": "secret-app"}},
		"stopped": {Stopped: true},
	} {
		r.Host, r.Guard = "a.dev", &Guard{Mode: "password"}
		s := rendered(r)
		if strings.Contains(s, "secret-app") || !strings.Contains(s, "This address is protected") || !strings.Contains(s, `"status_code":503`) {
			t.Errorf("%s: %s", name, s)
		}
	}
	r := Route{Host: "a.dev", Upstream: "app:80", Guard: &Guard{Mode: "password"}, Before: []map[string]any{{"handler": "check"}}}
	if s := rendered(r); !strings.Contains(s, `"handle":[{"handler":"check"},{"handler":"reverse_proxy"`) {
		t.Errorf("the check runs before the app: %s", s)
	}
}

// With CADDY_BIN set, a real Caddy serves the options over plain HTTP.
func TestCaddyDomainOptionsLive(t *testing.T) {
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("set CADDY_BIN to a caddy binary")
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "all")
		fmt.Fprint(w, "app")
	}))
	defer app.Close()
	port := 19000 + int(time.Now().UnixNano()%1000)
	c := New(Config{HTTPPort: port, HTTPSPort: port + 1000, AdminURL: "http://127.0.0.1:1"})
	up := strings.TrimPrefix(app.URL, "http://")
	doc := c.Render([]Route{
		{Host: "www.a.test", Redirect: &Redirect{URL: "https://a.test", Permanent: true}},
		{Host: "a.test", Upstream: up, Headers: map[string]string{"X-Robots-Tag": "noindex", "X-Env": "{env.PATH} {file./etc/hostname}"}},
		{Host: "shut.test", Upstream: up, Guard: &Guard{Mode: "password"}},
	})
	doc["admin"] = map[string]any{"disabled": true}
	b, _ := json.Marshal(doc)
	f := filepath.Join(t.TempDir(), "caddy.json")
	_ = os.WriteFile(f, b, 0o600)
	cmd := exec.Command(bin, "run", "--config", f)
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+t.TempDir(), "XDG_CONFIG_HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(host, uri string) (*http.Response, string) {
		var last error
		for range 50 {
			req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, uri), nil)
			req.Host = host
			res, err := cl.Do(req)
			if err == nil {
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				return res, string(body)
			}
			last = err
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal(last)
		return nil, ""
	}
	res, _ := get("www.a.test", "/shop/a%20b?q=1&x=%2F")
	if res.StatusCode != 308 || res.Header.Get("Location") != "https://a.test/shop/a%20b?q=1&x=%2F" {
		t.Errorf("redirect: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ = get("www.a.test", "//evil.test/x"); !strings.HasPrefix(res.Header.Get("Location"), "https://a.test/") {
		t.Errorf("redirect leaves the target host: %s", res.Header.Get("Location"))
	}
	res, body := get("a.test", "/")
	if body != "app" || len(res.Header.Values("X-Robots-Tag")) != 1 || res.Header.Get("X-Robots-Tag") != "noindex" || res.Header.Get("X-Env") != "{env.PATH} {file./etc/hostname}" {
		t.Errorf("headers: %q %v", body, res.Header)
	}
	if res, body = get("shut.test", "/"); res.StatusCode != 503 || strings.Contains(body, "app") {
		t.Errorf("guarded without a check: %d %s", res.StatusCode, body)
	}
}

// A host by name comes before a wildcard that covers it: Caddy takes the
// first match, and the name may be protected.
func TestNameBeforeWildcard(t *testing.T) {
	s := New(Config{HTTPPort: 80}).Render([]Route{{Host: "*.acme.dev", Upstream: "wild:80"}, {Host: "web.acme.dev", Upstream: "web:80", Guard: &Guard{Mode: "password"}}})
	b, _ := json.Marshal(s)
	if i, j := strings.Index(string(b), `"web.acme.dev"`), strings.Index(string(b), `"*.acme.dev"`); i < 0 || j < i {
		t.Errorf("order: name at %d, wildcard at %d", i, j)
	}
}

// Headers for the app stay off Passify's own answers: a cached redirect to
// the sign-in page would lock people out.
func TestHeadersComeAfterTheCheck(t *testing.T) {
	r := Route{Host: "a.dev", Upstream: "web:80", Guard: &Guard{Mode: "password"}, Headers: map[string]string{"Cache-Control": "max-age=60"}}
	if s := rendered(r); strings.Contains(s, "max-age=60") {
		t.Errorf("on the refusal: %s", s)
	}
	r.Before = []map[string]any{{"handler": "the_check"}}
	if s := rendered(r); strings.Index(s, "max-age=60") < strings.Index(s, "the_check") {
		t.Errorf("before the check: %s", s)
	}
}
