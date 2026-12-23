package e2e

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"passify/internal/uptime"
)

// visit asks the proxy for a URL as a browser with a cookie jar would,
// without following redirects.
func visit(t *testing.T, jar http.CookieJar, method, raw string, form url.Values) (int, string, string) {
	t.Helper()
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", httpPort))
		}}}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, raw, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.Do(req)
	if err != nil {
		return 0, err.Error(), ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header.Get("Location")
}

// TestE2EProtectedDomain: a protected app answers a stranger with a
// sign-in page at every address it has, its generated one included; the
// password opens it; an open path needs none; a redirect keeps path and
// query; and when Passify is gone nobody gets in. Its uptime check gets
// through, and sees a stopped container.
func TestE2EProtectedDomain(t *testing.T) {
	d := start(t)
	ctx := context.Background()
	gw, err := d.eng.HostGatewayIP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", netip.AddrPortFrom(gw, 0).String())
	if err != nil {
		t.Skipf("can't listen on Docker's bridge: %v", err)
	}
	hook := &http.Server{Handler: d.srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hook.Serve(ln) }()
	t.Cleanup(func() { hook.Close() })
	d.eng.SetProxyListen(ln.Addr().String())

	d.call("PUT", "/api/v1/system/platform-domain", map[string]any{"domain": "apps.localhost"}, nil)
	d.call("POST", "/api/v1/projects", map[string]any{"name": "e2e"}, nil)
	var c created
	if code := d.call("POST", "/api/v1/services", map[string]any{"project": "e2e", "name": "web", "deploy": true, "spec": map[string]any{
		"kind": "app", "image": "nginx:alpine", "domains": []map[string]any{
			{"host": "private.test", "port": 80, "https": false, "access": "password", "open": []string{"/50x.html"}, "headers": map[string]string{"X-Robots-Tag": "noindex"}, "uptime": map[string]any{}},
			{"host": "www.private.test", "https": false, "redirect": map[string]any{"to": "http://private.test"}},
		}}}, &c); code != 201 {
		t.Fatalf("create: %d", code)
	}
	d.wait(c.Operation, "succeeded")
	if code := d.call("PUT", "/api/v1/services/"+c.Service.ID+"/access", map[string]any{"password": "open sesame"}, nil); code != 200 {
		t.Fatalf("password: %d", code)
	}

	const page = "Welcome to nginx"
	until := func(what string, ok func() (bool, string)) {
		t.Helper()
		var last string
		for range 40 {
			var fine bool
			if fine, last = ok(); fine {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("%s: %s", what, last)
	}
	until("a stranger is sent to the sign-in page", func() (bool, string) {
		code, body, to := visit(t, nil, "GET", "http://private.test/a?b=1", nil)
		if strings.Contains(body, page) {
			t.Fatal("a stranger got the page")
		}
		return code == 302 && strings.Contains(to, "/__passify/access/"), fmt.Sprint(code, to, body)
	})
	// Its generated address: over HTTP it moves to HTTPS, which asks too.
	generated := ""
	routes, err := d.eng.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.ServiceID != c.Service.ID || r.Redirect != nil {
			continue
		}
		if r.Guard == nil || len(r.Before) == 0 {
			t.Errorf("%s has no protection", r.Host)
		}
		if r.Generated {
			generated = r.Host
		}
	}
	if generated == "" {
		t.Fatal("no generated address")
	}
	if code, body, _ := visit(t, nil, "GET", "http://"+generated+"/", nil); strings.Contains(body, page) || code == 200 {
		t.Errorf("the generated address answers a stranger: %d", code)
	}
	if code, _, _ := visit(t, nil, "GET", "http://private.test/50x.html", nil); code != 200 {
		t.Errorf("open path: %d", code)
	}
	if code, body, _ := visit(t, nil, "GET", "http://private.test/50x.html/../index.html", nil); strings.Contains(body, page) {
		t.Errorf("a way around through the open path: %d", code)
	}
	if code, _, to := visit(t, nil, "GET", "http://www.private.test/a/b%20c?x=1&y=%2F", nil); code != 307 || to != "http://private.test/a/b%20c?x=1&y=%2F" {
		t.Errorf("redirect: %d %s", code, to)
	}

	jar, _ := cookiejar.New(nil)
	auth := "http://private.test/__passify/access/" + c.Service.ID + "/auth"
	if code, body, _ := visit(t, jar, "POST", auth, url.Values{"password": {"wrong"}, "return": {"/"}}); code < 400 || strings.Contains(body, page) {
		t.Errorf("a wrong password: %d", code)
	}
	if code, _, to := visit(t, jar, "POST", auth, url.Values{"password": {"open sesame"}, "return": {"/"}}); code != 303 && code != 302 {
		t.Errorf("the password: %d %s", code, to)
	}
	if code, body, _ := visit(t, jar, "GET", "http://private.test/", nil); code != 200 || !strings.Contains(body, page) {
		t.Errorf("signed in: %d", code)
	}

	// The uptime check asks as someone who is let in.
	ts, err := d.eng.UptimeTargets(ctx)
	if err != nil || len(ts) != 1 {
		t.Fatalf("%v %+v", err, ts)
	}
	probe := uptime.Target{Host: ts[0].Host, Path: ts[0].Path, HTTPS: ts[0].HTTPS, Addr: d.eng.ProxyAddr(ts[0].HTTPS)}
	if r := uptime.Ask(ctx, probe); !r.OK || r.Status != 302 {
		t.Errorf("without its cookie the check sees the sign-in redirect: %+v", r)
	}
	probe.Cookie = &http.Cookie{Name: "passify_probe", Value: d.srv.ProbeToken(ctx, c.Service.ID, probe.Host)}
	probe.Status = 200
	if r := uptime.Ask(ctx, probe); !r.OK {
		t.Errorf("probe: %+v", r)
	}
	name := docker(t, "ps", "-q", "--filter", "label=dev.passify.service="+c.Service.ID)
	docker(t, "stop", name)
	if r := uptime.Ask(ctx, probe); r.OK || r.Status < 500 {
		t.Errorf("probe of a stopped container: %+v", r)
	}
	docker(t, "start", name)
	until("back up", func() (bool, string) { r := uptime.Ask(ctx, probe); return r.OK, fmt.Sprintf("%+v", r) })

	// Passify itself away: closed, not open.
	hook.Close()
	if code, body, _ := visit(t, jar, "GET", "http://private.test/", nil); code < 500 || strings.Contains(body, page) {
		t.Errorf("with Passify gone: %d", code)
	}
}
