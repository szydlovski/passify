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
)

// TestEveryRouteNeedsSignIn reads the routes Handler registers with h(…)
// (the authenticated ones) straight from api.go, so a new route is covered
// the day it is added, and checks that each refuses a caller with no
// credentials, a wrong token, a revoked-looking app token, or a session
// cookie sent from another site.
func TestEveryRouteNeedsSignIn(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`(?m)^\s*h\("([A-Z]+) ([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 140 {
		t.Fatalf("found only %d authenticated routes in api.go; did the registration style change?", len(routes))
	}
	st := testStore(t)
	s := New(st, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(Options{})
	h := s.Handler()
	param := regexp.MustCompile(`\{[^}]+\}`)

	login := loginFrom(s, "tok_123", "10.0.0.1:5555", nil)
	cookie := sessionOf(t, login)

	for _, m := range routes {
		method, path := m[1], param.ReplaceAllString(m[2], "x")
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
				t.Errorf("%s %s with %s: %d, want 401", method, m[2], c.name, rec.Code)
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
	if d.seenBefore("abc", now.Add(deliveryWindow+2*time.Minute)) {
		t.Fatal("a delivery long after is new again")
	}
}
