package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"passify/internal/routetest"
)

// TestEveryRouteNeedsSignIn reads the routes Handler registers with h(…)
// (the signed-in ones) straight from the source, so a new route is covered
// the day it is added, and checks that each refuses a caller with no
// credentials, a wrong token, a revoked-looking app token, or a session
// cookie sent from another site.
func TestEveryRouteNeedsSignIn(t *testing.T) {
	routes := routetest.SignedIn(t, ".", 159)
	st := testStore(t)
	s := New(st, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(Options{})
	h := s.Handler()
	param := regexp.MustCompile(`\{[^}]+\}`)

	login := loginFrom(s, "tok_123", "10.0.0.1:5555", nil)
	cookie := sessionOf(t, login)

	for _, m := range routes {
		method, path := m.Method, param.ReplaceAllString(m.Path, "x")
		for _, c := range []struct {
			name string
			set  func(*http.Request)
		}{
			{"nothing", func(*http.Request) {}},
			{"wrong token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer tok_1234") }},
			{"unknown app token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer pfa_nope") }},
			{"agent token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer pfg_agent") }},
			{"cookie from another site", func(r *http.Request) {
				r.AddCookie(cookie)
				r.Header.Set("Origin", "https://evil.example")
			}},
		} {
			req := httptest.NewRequest(method, path, strings.NewReader("{}"))
			c.set(req)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with %s: %d, want 401", method, m.Path, c.name, rec.Code)
			}
		}
	}

	// The same cookie from the panel's own origin gets through.
	req := httptest.NewRequest("GET", "/api/v1/auth/sessions", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("signed-in session: %d %s", rec.Code, rec.Body)
	}
}

func TestInternalErrorsStayInTheLogForStrangers(t *testing.T) {
	s := testServer(t)
	boom := s.wrap(func(http.ResponseWriter, *http.Request) error { return os.ErrPermission })
	rec := httptest.NewRecorder()
	boom.ServeHTTP(rec, httptest.NewRequest("POST", "/oauth/token", nil))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "permission") || !strings.Contains(rec.Body.String(), "ref ") {
		t.Fatalf("anonymous: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/x", nil)
	req.Header.Set("Authorization", "Bearer tok_123")
	s.auth(boom).ServeHTTP(rec, req)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "permission") {
		t.Fatalf("signed in sees the cause: %d %s", rec.Code, rec.Body)
	}
}

func TestAgentEndpointsHaveNoCORS(t *testing.T) {
	s := New(testStore(t), nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(Options{})
	for _, p := range []string{"/api/v1/agent/report", "/api/v1/agent/binary"} {
		method := "GET"
		if strings.HasSuffix(p, "report") {
			method = "POST"
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(method, p, nil))
		if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Code != 401 {
			t.Errorf("%s: %d, CORS %q", p, rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

func TestRegistrationLimitPerAddress(t *testing.T) {
	var l regLimit
	now := time.Now()
	for i := range regPerHour {
		if !l.allow("1.2.3.4", now.Add(time.Duration(i)*time.Second)) {
			t.Fatalf("registration %d refused", i)
		}
	}
	if l.allow("1.2.3.4", now.Add(time.Minute)) {
		t.Fatal("one address filled the quota")
	}
	if !l.allow("5.6.7.8", now.Add(time.Minute)) {
		t.Fatal("another address was refused")
	}
	if !l.allow("1.2.3.4", now.Add(61*time.Minute)) {
		t.Fatal("the limit never lifts")
	}
}

func TestWebhookDeliveryReplay(t *testing.T) {
	var d deliverySeen
	now := time.Now()
	if d.seenBefore("abc", now) {
		t.Fatal("first delivery counted as a replay")
	}
	if !d.seenBefore("abc", now.Add(time.Minute)) {
		t.Fatal("replay within the window went through")
	}
	d.forget("abc")
	if d.seenBefore("abc", now.Add(time.Minute)) {
		t.Error("a delivery that wasn't carried out can't come again")
	}
	if d.seenBefore("abc", now.Add(deliveryWindow+2*time.Minute)) {
		t.Fatal("a delivery long after is new again")
	}
}

// TestPublicRoutesAreListed: a route registered without h(…) answers anyone,
// so each one is named here on purpose.
func TestPublicRoutesAreListed(t *testing.T) {
	public := map[string]bool{
		"GET /api/v1/health": true, "GET /api/v1/appearance": true, "GET /brand/{file}": true,
		"GET /manifest.json": true, "/": true, "GET /install.sh": true, // the panel's files and the installer
		"GET /api/v1/auth/session": true, "POST /api/v1/auth/login": true, "POST /api/v1/auth/logout": true,
		"GET /api/v1/auth/oidc/start": true, "GET /api/v1/auth/oidc/callback": true, "GET /api/v1/previews/signin": true,
		"GET /.well-known/oauth-protected-resource": true, "GET /.well-known/oauth-protected-resource/mcp": true,
		"GET /.well-known/oauth-authorization-server": true, "POST /oauth/register": true, "POST /oauth/token": true, "POST /oauth/revoke": true,
		`"OPTIONS " + p`: true,
		// These check a credential of their own.
		"POST /api/v1/hooks/github": true, "POST /api/v1/agent/report": true, "GET /api/v1/agent/binary": true,
		"PUT /api/v1/uploads/{token}": true, "POST /api/v1/uploads/{token}": true, "mcpPath": true,
		// The helpers h and open themselves.
		"pattern": true,
	}
	found := map[string]bool{}
	for _, r := range routetest.All(t, ".") {
		if r.SignedIn {
			continue
		}
		found[r.Pattern] = true
		if !public[r.Pattern] {
			t.Errorf("%s: %s answers callers who are not signed in; register it with h(…)", r.Pos, r.Pattern)
		}
	}
	for p := range public {
		if !found[p] {
			t.Errorf("%s is listed as public but no longer registered", p)
		}
	}
}
