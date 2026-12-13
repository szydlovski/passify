package api

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

func testStore(t *testing.T) *store.Store {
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
	return st
}

func testServer(t *testing.T) *Server {
	st := testStore(t)
	s := &Server{st: st, sessions: st, token: "tok_123", log: slog.New(slog.NewTextHandler(io.Discard, nil)), limit: &limiter{fails: map[string]*failState{}}}
	return s.With(Options{})
}

func protected(s *Server) http.Handler {
	return s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
}

func loginFrom(s *Server, secret, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"secret":"`+secret+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	s.wrap(s.login).ServeHTTP(rec, req)
	return rec
}

func login(s *Server, secret string) *httptest.ResponseRecorder {
	return loginFrom(s, secret, "10.0.0.1:5555", nil)
}

func sessionOf(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatalf("no session cookie: %d %s", rec.Code, rec.Body)
	return nil
}

func get(s *Server, h http.Handler, c *http.Cookie) int {
	req := httptest.NewRequest("GET", "/x", nil)
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestSignInWithToken(t *testing.T) {
	s := testServer(t)
	// There is one secret: a password is just a wrong token.
	if rec := login(s, "open sesame"); rec.Code != 401 {
		t.Fatalf("non-token secret: %d", rec.Code)
	}
	s.limit = &limiter{fails: map[string]*failState{}}
	for _, secret := range []string{"tok_123"} {
		rec := login(s, secret)
		if rec.Code != 200 {
			t.Fatalf("%q: %d %s", secret, rec.Code, rec.Body)
		}
		cookie := sessionOf(t, rec)
		if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatalf("cookie flags %+v", cookie)
		}
		if cookie.Secure {
			t.Fatal("plain-HTTP sign-in got a Secure cookie")
		}
		if strings.Contains(cookie.Value, secret) {
			t.Fatal("cookie carries the secret")
		}
		if get(s, protected(s), cookie) != 200 {
			t.Fatal("session refused")
		}
		// Another site sending the cookie is refused.
		req := httptest.NewRequest("GET", "/api/v1/projects", nil)
		req.AddCookie(cookie)
		req.Header.Set("Origin", "https://evil.example")
		out := httptest.NewRecorder()
		protected(s).ServeHTTP(out, req)
		if out.Code != 401 {
			t.Fatalf("cross-origin request allowed: %d", out.Code)
		}
	}
}

func TestBadCookiesAndBearer(t *testing.T) {
	s := testServer(t)
	for _, v := range []string{"", "garbage", "99999999999.deadbeef", "pfs_madeup"} {
		if get(s, protected(s), &http.Cookie{Name: sessionCookie, Value: v}) != 401 {
			t.Fatalf("cookie %q accepted", v)
		}
	}
	// Rotating the token signs sessions out.
	good := sessionOf(t, login(s, "tok_123"))
	s.token = "rotated"
	if get(s, protected(s), good) != 401 {
		t.Fatal("old session survived token rotation")
	}
	s.token = "tok_123"
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer tok_123")
	rec := httptest.NewRecorder()
	protected(s).ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal("bearer refused")
	}
}

func TestSessionExpires(t *testing.T) {
	s := testServer(t)
	_, err := s.st.CreateSession(t.Context(), hashSecret("pfs_old"), store.Session{Who: "token", Method: "token", TokenFP: s.tokenFP(),
		CreatedAt: timeAgo(), LastSeen: timeAgo(), ExpiresAt: time.Now().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if get(s, protected(s), &http.Cookie{Name: sessionCookie, Value: "pfs_old"}) != 401 {
		t.Fatal("expired session accepted")
	}
}

func TestLogoutRevokesServerSide(t *testing.T) {
	s := testServer(t)
	c := sessionOf(t, login(s, "tok_123"))
	req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	req.AddCookie(c)
	s.wrap(s.logout).ServeHTTP(httptest.NewRecorder(), req)
	// A copy of the cookie (another tab, a stolen one) no longer works.
	if get(s, protected(s), c) != 401 {
		t.Fatal("session survived sign-out")
	}
}

func TestRevokeOneAndEverywhere(t *testing.T) {
	s := testServer(t)
	a := sessionOf(t, login(s, "tok_123"))
	b := sessionOf(t, login(s, "tok_123"))
	c := sessionOf(t, login(s, "tok_123"))

	// List from a; it is marked current.
	req := httptest.NewRequest("GET", "/api/v1/auth/sessions", nil)
	req.AddCookie(a)
	rec := httptest.NewRecorder()
	s.wrap(s.listSessions).ServeHTTP(rec, req)
	var list []sessionView
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 3 {
		t.Fatalf("list: %v %s", err, rec.Body)
	}
	var bID string
	cur := 0
	for _, v := range list {
		if v.Current {
			cur++
		}
		if !v.Current && bID == "" {
			bID = v.ID
		}
	}
	if cur != 1 || bID == "" {
		t.Fatalf("current marks %d, other session %q", cur, bID)
	}

	// Revoke one of the others only.
	req = httptest.NewRequest("DELETE", "/api/v1/auth/sessions/"+bID, nil)
	req.SetPathValue("id", bID)
	rec = httptest.NewRecorder()
	s.wrap(s.revokeSession).ServeHTTP(rec, req)
	if get(s, protected(s), b) == 401 && get(s, protected(s), c) == 401 {
		t.Fatal("revoked both")
	}
	if rec.Code != 204 || (get(s, protected(s), b) != 401 && get(s, protected(s), c) != 401) || get(s, protected(s), a) != 200 {
		t.Fatalf("revoke one: %d", rec.Code)
	}

	// Everywhere else, from a.
	req = httptest.NewRequest("POST", "/api/v1/auth/sessions/revoke", strings.NewReader(`{"keepCurrent":true}`))
	req.AddCookie(a)
	rec = httptest.NewRecorder()
	s.wrap(s.revokeSessions).ServeHTTP(rec, req)
	if rec.Code != 200 || get(s, protected(s), c) != 401 || get(s, protected(s), a) != 200 {
		t.Fatalf("revoke others: %d %s", rec.Code, rec.Body)
	}
	// And everywhere, this one included.
	req = httptest.NewRequest("POST", "/api/v1/auth/sessions/revoke", nil)
	req.AddCookie(a)
	s.wrap(s.revokeSessions).ServeHTTP(httptest.NewRecorder(), req)
	if get(s, protected(s), a) != 401 {
		t.Fatal("current session survived sign-out everywhere")
	}
}

func TestLoginBackoff(t *testing.T) {
	s := testServer(t)
	for i := 0; i < 5; i++ {
		if rec := login(s, "wrong"); rec.Code != 401 {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	// Even the right token waits once the limit is hit.
	if rec := login(s, "tok_123"); rec.Code != 429 {
		t.Fatalf("want 429 after 5 failures, got %d", rec.Code)
	}
}

// Behind the proxy every request comes from Caddy: the backoff must follow
// the real client, so one person's typos don't lock everyone out.
func TestBackoffFollowsClientBehindProxy(t *testing.T) {
	s := testServer(t)
	caddy := netip.MustParseAddr("172.18.0.2")
	s.trustProxy = func(ip netip.Addr) bool { return ip == caddy }
	for i := 0; i < 6; i++ {
		loginFrom(s, "wrong", "172.18.0.2:4000", map[string]string{"X-Forwarded-For": "203.0.113.9"})
	}
	if rec := loginFrom(s, "wrong", "172.18.0.2:4000", map[string]string{"X-Forwarded-For": "203.0.113.9"}); rec.Code != 429 {
		t.Fatalf("attacker not slowed: %d", rec.Code)
	}
	if rec := loginFrom(s, "tok_123", "172.18.0.2:4000", map[string]string{"X-Forwarded-For": "198.51.100.7"}); rec.Code != 200 {
		t.Fatalf("owner locked out by someone else's attempts: %d", rec.Code)
	}
	// An untrusted peer can't pick its own address to dodge the backoff.
	for i := 0; i < 6; i++ {
		loginFrom(s, "wrong", "203.0.113.50:4000", map[string]string{"X-Forwarded-For": "10.9.9." + string(rune('0'+i))})
	}
	if rec := loginFrom(s, "wrong", "203.0.113.50:4000", map[string]string{"X-Forwarded-For": "10.9.9.9"}); rec.Code != 429 {
		t.Fatalf("spoofed X-Forwarded-For dodged the backoff: %d", rec.Code)
	}
}

func TestForwardedHeadersOnlyFromTrustedPeers(t *testing.T) {
	s := testServer(t)
	caddy := netip.MustParseAddr("172.18.0.2")
	tunnel := netip.MustParseAddr("172.18.0.3")
	s.trustProxy = func(ip netip.Addr) bool { return ip == caddy || ip == tunnel }
	cases := []struct {
		remote, xff, proto string
		ip                 string
		https              bool
	}{
		{"203.0.113.5:1", "1.2.3.4", "https", "203.0.113.5", false},               // internet client lying
		{"172.18.0.9:1", "1.2.3.4", "https", "172.18.0.9", false},                 // another container lying
		{"172.18.0.2:1", "203.0.113.5", "https", "203.0.113.5", true},             // Caddy
		{"172.18.0.2:1", "6.6.6.6, 203.0.113.5", "https", "203.0.113.5", true},    // client's own XFF ignored
		{"172.18.0.2:1", "203.0.113.5, 172.18.0.3", "https", "203.0.113.5", true}, // via cloudflared
		{"127.0.0.1:1", "", "", "127.0.0.1", false},                               // SSH tunnel
		{"[::1]:1", "", "https", "::1", true},                                     // local proxy
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/x", nil)
		req.RemoteAddr = c.remote
		if c.xff != "" {
			req.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.proto != "" {
			req.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if got := s.clientIP(req); got != c.ip {
			t.Errorf("%s xff=%q: client %s, want %s", c.remote, c.xff, got, c.ip)
		}
		if got := s.isHTTPS(req); got != c.https {
			t.Errorf("%s proto=%q: https %v, want %v", c.remote, c.proto, got, c.https)
		}
	}
}

func timeAgo() time.Time   { return time.Now().Add(-time.Hour) }
func timeAhead() time.Time { return time.Now().Add(time.Hour) }

func idToken(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(claims)) + ".sig"
}

func TestCheckIDToken(t *testing.T) {
	c := &oidcSettings{Name: "Pipeville ID", Issuer: "https://id.example", ClientID: "passify", AllowAnyone: true}
	now := time.Unix(1000, 0)
	good := `{"iss":"https://id.example","sub":"u1","aud":"passify","exp":2000,"nonce":"n1","email":"a@b.c","groups":["admin"]}`
	if cl, _, err := checkIDToken(idToken(good), c, "n1", now); err != nil || cl.Email != "a@b.c" {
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
		if _, _, err := checkIDToken(idToken(claims), c, "n1", now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c.Groups = []string{"ops"}
	if _, _, err := checkIDToken(idToken(good), c, "n1", now); err == nil {
		t.Error("user outside the allowed groups accepted")
	}
	// Neither groups nor an explicit "anyone": nobody gets in.
	c.Groups, c.AllowAnyone = nil, false
	if _, _, err := checkIDToken(idToken(good), c, "n1", now); err == nil || !strings.Contains(err.Error(), "no groups") {
		t.Errorf("provider without groups let someone in: %v", err)
	}
}

func TestSavingProviderNeedsGroups(t *testing.T) {
	s := testServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/api/v1/auth/oidc", strings.NewReader(
		`{"issuer":"https://id.example","clientId":"passify","clientSecret":"x","groups":[" "]}`))
	s.wrap(s.putOIDC).ServeHTTP(rec, req)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "groups_required") {
		t.Fatalf("saved without groups: %d %s", rec.Code, rec.Body)
	}
	v := s.oidcView(httptest.NewRequest("GET", "/", nil), &oidcSettings{Name: "Pipeville ID"})
	if v.Warning == "" {
		t.Fatal("no warning for a stored provider without groups")
	}
}

func TestSessionCarriesWho(t *testing.T) {
	s := testServer(t)
	req := httptest.NewRequest("GET", "/x", nil)
	rec := httptest.NewRecorder()
	if err := s.setSession(rec, req, "oidc", "kamil@example.com", "admin"); err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionOf(t, rec))
	if who, ok := s.session(req); !ok || who != "kamil@example.com" {
		t.Fatalf("got %q %v", who, ok)
	}
}

func TestFlowCookieTamper(t *testing.T) {
	s := testServer(t)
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
