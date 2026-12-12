package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func selfSigned(t *testing.T, name string) PEMCert {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(k)
	return PEMCert{Cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Key: string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})), Names: []string{name}}
}

func previewRoutes() []Route {
	auth := map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": "host.docker.internal:7171"}},
		"rewrite": map[string]any{"method": "GET", "uri": "/__passify/check"},
		"handle_response": []any{map[string]any{"match": map[string]any{"status_code": []int{2}},
			"routes": []any{map[string]any{"handle": []any{map[string]any{"handler": "vars"}}}}}}}
	wake := map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": "host.docker.internal:7171"}}}
	return []Route{
		{Host: "shop.example.com", Upstream: "web:80", TLS: true},
		{Host: "web-pr-1-shop.apps.example.com", Upstream: "web2:80", TLS: true, Generated: true, AccessLog: true, Before: []map[string]any{auth}},
		{Host: "api-pr-1-shop.apps.example.com", Upstream: "stopped:80", Stopped: true, TLS: true, Generated: true, AccessLog: true, Handle: wake},
		{Host: "web-pr-1-shop.apps.example.com", Paths: []string{"/__passify"}, Upstream: "host.docker.internal:7171", TLS: true, Generated: true, Handle: wake},
	}
}

func TestRenderPreviewFeatures(t *testing.T) {
	c := New(Config{HTTPPort: 80, HTTPSPort: 443})
	c.SetCertificates([]PEMCert{selfSigned(t, "*.apps.example.com")})
	doc := c.Render(previewRoutes())
	b, _ := json.Marshal(doc)
	s := string(b)
	for _, want := range []string{`"skip_certificates":["api-pr-1-shop.apps.example.com","web-pr-1-shop.apps.example.com"]`,
		`"load_pem"`, `"logger_names"`, `"/__passify/check"`, `"/__passify/*"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, `"skip_certificates":["shop.example.com"`) {
		t.Error("a custom host must keep its own certificate")
	}
	if !(PEMCert{Names: []string{"*.a.dev"}}).Covers("x.a.dev") || (PEMCert{Names: []string{"*.a.dev"}}).Covers("x.y.a.dev") {
		t.Error("Covers")
	}
}

// With CADDY_BIN set, the real Caddy checks the rendered config.
func TestRenderValidatesWithCaddy(t *testing.T) {
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("set CADDY_BIN to a caddy binary")
	}
	c := New(Config{HTTPPort: 18080, HTTPSPort: 18443, ACMEEmail: "ops@example.com"})
	c.SetCertificates([]PEMCert{selfSigned(t, "*.apps.example.com")})
	c.SetTrustedProxies([]string{"172.18.0.5/32"})
	b, _ := json.Marshal(c.Render(previewRoutes()))
	f := filepath.Join(t.TempDir(), "caddy.json")
	_ = os.WriteFile(f, b, 0o600)
	out, err := exec.Command(bin, "validate", "--config", f).CombinedOutput()
	if err != nil {
		t.Fatalf("caddy validate: %v\n%s", err, out)
	}
}

// With CADDY_BIN set, run Caddy and check forward auth, waking and access
// logs end to end over plain HTTP.
func TestCaddyForwardAuthLive(t *testing.T) {
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("set CADDY_BIN to a caddy binary")
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "app") }))
	defer app.Close()
	pfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/__passify/check":
			if c, _ := r.Cookie("ok"); c != nil {
				w.WriteHeader(204)
				return
			}
			http.Redirect(w, r, "/__passify/auth?return="+r.Header.Get("X-Forwarded-Uri"), http.StatusFound)
		default:
			w.WriteHeader(503)
			fmt.Fprint(w, "waking "+r.Host)
		}
	}))
	defer pfy.Close()
	up := strings.TrimPrefix(app.URL, "http://")
	pu := strings.TrimPrefix(pfy.URL, "http://")
	auth := map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": pu}},
		"rewrite": map[string]any{"method": "GET", "uri": "/__passify/check"},
		"headers": map[string]any{"request": map[string]any{"set": map[string]any{"X-Forwarded-Uri": []string{"{http.request.uri}"}}}},
		"handle_response": []any{map[string]any{"match": map[string]any{"status_code": []int{2}},
			"routes": []any{map[string]any{"handle": []any{map[string]any{"handler": "vars"}}}}}}}
	wake := map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": pu}}}
	port := 18000 + int(time.Now().UnixNano()%1000)
	c := New(Config{HTTPPort: port, HTTPSPort: port + 1})
	doc := c.Render([]Route{
		{Host: "web.test", Upstream: up, AccessLog: true, Before: []map[string]any{auth}},
		{Host: "web.test", Paths: []string{"/__passify"}, Upstream: pu, Handle: wake},
		{Host: "asleep.test", Upstream: "stopped:1", Stopped: true, AccessLog: true, Handle: wake},
	})
	doc["admin"] = map[string]any{"disabled": true}
	b, _ := json.Marshal(doc)
	f := filepath.Join(t.TempDir(), "caddy.json")
	_ = os.WriteFile(f, b, 0o600)
	var logs strings.Builder
	cmd := exec.Command(bin, "run", "--config", f)
	cmd.Stdout = &logs
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(host, path string, cookie bool) (int, string, string) {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		req.Host = host
		if cookie {
			req.AddCookie(&http.Cookie{Name: "ok", Value: "1"})
		}
		for i := 0; i < 50; i++ {
			res, err := cl.Do(req)
			if err == nil {
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				return res.StatusCode, string(body), res.Header.Get("Location")
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("caddy not answering")
		return 0, "", ""
	}
	if code, _, loc := get("web.test", "/page?x=1", false); code != 302 || loc != "/__passify/auth?return=/page?x=1" {
		t.Errorf("without cookie: %d %q", code, loc)
	}
	if code, body, _ := get("web.test", "/page", true); code != 200 || body != "app" {
		t.Errorf("with cookie: %d %q", code, body)
	}
	if code, body, _ := get("web.test", "/__passify/auth", false); code != 503 || body != "waking web.test" {
		t.Errorf("passify path: %d %q", code, body)
	}
	if code, body, _ := get("asleep.test", "/", false); code != 503 || body != "waking asleep.test" {
		t.Errorf("asleep: %d %q", code, body)
	}
	time.Sleep(300 * time.Millisecond)
	if !strings.Contains(logs.String(), `"host":"asleep.test"`) || !strings.Contains(logs.String(), "http.log.access.passify_access") {
		t.Errorf("access log: %s", logs.String())
	}
}

// With CADDY_BIN set: behind the tunnel, a visitor who came over http is
// sent to https, and one who came over https reaches the upstream.
func TestCaddyEdgeRedirectLive(t *testing.T) {
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("set CADDY_BIN to a caddy binary")
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Header.Get("X-Forwarded-Proto")) }))
	defer app.Close()
	port := 19000 + int(time.Now().UnixNano()%1000)
	c := New(Config{HTTPPort: port, HTTPSPort: port + 1})
	doc := c.Render([]Route{
		{Host: "site.test", Upstream: strings.TrimPrefix(app.URL, "http://"), Edge: true},
		{Host: "site.test", Paths: []string{"/api"}, Upstream: strings.TrimPrefix(app.URL, "http://"), Edge: true},
	})
	doc["admin"] = map[string]any{"disabled": true}
	b, _ := json.Marshal(doc)
	f := filepath.Join(t.TempDir(), "caddy.json")
	_ = os.WriteFile(f, b, 0o600)
	cmd := exec.Command(bin, "run", "--config", f)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(visitor, path string) (int, string, string) {
		for i := 0; i < 50; i++ {
			req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
			req.Host = "site.test"
			if visitor != "" {
				req.Header.Set("Cf-Visitor", `{"scheme":"`+visitor+`"}`)
			}
			res, err := cl.Do(req)
			if err != nil {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			return res.StatusCode, res.Header.Get("Location"), string(body)
		}
		t.Fatal("caddy did not answer")
		return 0, "", ""
	}
	if code, loc, _ := get("http", "/docs/?q=1"); code != 308 || loc != "https://site.test/docs/?q=1" {
		t.Errorf("http visitor: %d %q", code, loc)
	}
	if code, _, body := get("https", "/api/x"); code != 200 || body != "https" {
		t.Errorf("https visitor: %d %q", code, body)
	}
	if code, _, _ := get("", "/"); code != 200 {
		t.Errorf("no Cf-Visitor (direct to the origin): %d", code)
	}
}
