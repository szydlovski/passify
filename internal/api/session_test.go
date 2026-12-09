package api

import (
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer() *Server {
	s := &Server{token: "tok_123", log: slog.New(slog.NewTextHandler(io.Discard, nil)), limit: &limiter{fails: map[string]*failState{}}}
	return s.With(Options{Password: "open sesame"})
}

func protected(s *Server) http.Handler {
	return s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
}

func login(s *Server, secret string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"secret":"`+secret+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "10.0.0.1:5555"
	s.wrap(s.login).ServeHTTP(rec, req)
	return rec
}

func TestSignInWithPasswordOrToken(t *testing.T) {
	s := testServer()
	for _, secret := range []string{"open sesame", "tok_123"} {
		rec := login(s, secret)
		if rec.Code != 200 {
			t.Fatalf("%q: %d %s", secret, rec.Code, rec.Body)
		}
		cookie := rec.Result().Cookies()[0]
		if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatalf("cookie flags %+v", cookie)
		}
		req := httptest.NewRequest("GET", "/api/v1/projects", nil)
		req.AddCookie(cookie)
		out := httptest.NewRecorder()
		protected(s).ServeHTTP(out, req)
		if out.Code != 200 {
			t.Fatalf("session refused: %d", out.Code)
		}
		// Another site sending the cookie is refused.
		req.Header.Set("Origin", "https://evil.example")
		out = httptest.NewRecorder()
		protected(s).ServeHTTP(out, req)
		if out.Code != 401 {
			t.Fatalf("cross-origin request allowed: %d", out.Code)
		}
	}
}

func TestBadCookiesAndBearer(t *testing.T) {
	s := testServer()
	for _, v := range []string{"", "garbage", "99999999999.deadbeef", s.signSession(timeAgo(), "token") /* expired */} {
		req := httptest.NewRequest("GET", "/x", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: v})
		rec := httptest.NewRecorder()
		protected(s).ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("cookie %q accepted", v)
		}
	}
	// Rotating the token signs sessions out.
	good := s.signSession(timeAhead(), "token")
	s2 := testServer()
	s2.token = "rotated"
	req := httptest.NewRequest("GET", "/x", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: good})
	rec := httptest.NewRecorder()
	protected(s2).ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatal("old session survived token rotation")
	}
	req = httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer tok_123")
	rec = httptest.NewRecorder()
	protected(s).ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal("bearer refused")
	}
}

func TestLoginBackoff(t *testing.T) {
	s := testServer()
	for i := 0; i < 5; i++ {
		if rec := login(s, "wrong"); rec.Code != 401 {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	// Even the right password waits once the limit is hit.
	if rec := login(s, "open sesame"); rec.Code != 429 {
		t.Fatalf("want 429 after 5 failures, got %d", rec.Code)
	}
}

func timeAgo() time.Time   { return time.Now().Add(-time.Hour) }
func timeAhead() time.Time { return time.Now().Add(time.Hour) }

func idToken(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(claims)) + ".sig"
}

func TestCheckIDToken(t *testing.T) {
	c := &oidcSettings{Issuer: "https://id.example", ClientID: "passify"}
	now := time.Unix(1000, 0)
	good := `{"iss":"https://id.example","sub":"u1","aud":"passify","exp":2000,"nonce":"n1","email":"a@b.c","groups":["admin"]}`
	if cl, err := checkIDToken(idToken(good), c, "n1", now); err != nil || cl.Email != "a@b.c" {
		t.Fatalf("good token refused: %v", err)
	}
	bad := map[string]string{
		"issuer":   `{"iss":"https://evil","sub":"u1","aud":"passify","exp":2000,"nonce":"n1"}`,
		"audience": `{"iss":"https://id.example","sub":"u1","aud":["other"],"exp":2000,"nonce":"n1"}`,
		"azp":      `{"iss":"https://id.example","sub":"u1","aud":["passify","x"],"azp":"x","exp":2000,"nonce":"n1"}`,
		"expired":  `{"iss":"https://id.example","sub":"u1","aud":"passify","exp":10,"nonce":"n1"}`,
		"nonce":    `{"iss":"https://id.example","sub":"u1","aud":"passify","exp":2000,"nonce":"n2"}`,
	}
	for name, claims := range bad {
		if _, err := checkIDToken(idToken(claims), c, "n1", now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c.Groups = []string{"ops"}
	if _, err := checkIDToken(idToken(good), c, "n1", now); err == nil {
		t.Error("user outside the allowed groups accepted")
	}
}

func TestSessionCarriesWho(t *testing.T) {
	s := testServer()
	req := httptest.NewRequest("GET", "/x", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: s.signSession(timeAhead(), "kamil@example.com")})
	if who, ok := s.session(req); !ok || who != "kamil@example.com" {
		t.Fatalf("got %q %v", who, ok)
	}
}

func TestFlowCookieTamper(t *testing.T) {
	s := testServer()
	v := s.sealFlow(oidcFlow{State: "s", Exp: timeAhead().Unix()})
	req := httptest.NewRequest("GET", "/x", nil)
	req.AddCookie(&http.Cookie{Name: oidcCookie, Value: v})
	if f, err := s.openFlow(req); err != nil || f.State != "s" {
		t.Fatalf("flow refused: %v", err)
	}
	req = httptest.NewRequest("GET", "/x", nil)
	req.AddCookie(&http.Cookie{Name: oidcCookie, Value: "e30." + strings.Split(v, ".")[1]})
	if _, err := s.openFlow(req); err == nil {
		t.Fatal("tampered flow accepted")
	}
}
