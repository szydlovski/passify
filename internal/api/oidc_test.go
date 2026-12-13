package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"passify/internal/store"
)

// TestOIDCFlow runs start → provider → callback against a fake provider and
// checks the browser ends up with a session for the provider's user.
func TestOIDCFlow(t *testing.T) {
	var issuer string
	var gotVerifier, gotAuth string
	nonces := map[string]string{} // code → nonce
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/auth",
				"token_endpoint": issuer + "/token", "code_challenge_methods_supported": []string{"S256"},
				"token_endpoint_auth_methods_supported": []string{"client_secret_basic"}, "scopes_supported": []string{"openid", "groups"}})
		case "/token":
			r.ParseForm()
			gotVerifier, gotAuth = r.PostForm.Get("code_verifier"), r.Header.Get("Authorization")
			claims, _ := json.Marshal(map[string]any{"iss": issuer, "aud": "passify", "sub": "u1", "email": "kamil@example.com",
				"exp": time.Now().Add(time.Minute).Unix(), "nonce": nonces[r.PostForm.Get("code")], "groups": []string{"admin"}})
			enc := base64.RawURLEncoding.EncodeToString
			json.NewEncoder(w).Encode(map[string]any{"id_token": enc([]byte(`{}`)) + "." + enc(claims) + ".x"})
		}
	}))
	defer idp.Close()
	issuer = idp.URL

	s := testServer(t)
	cfg := &oidcSettings{Name: "Pipeville ID", Issuer: issuer, ClientID: "passify", ClientSecret: "shh", Groups: []string{"admin"}}

	// start
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://panel.test/api/v1/auth/oidc/start", nil)
	s.withOIDC = cfg
	s.wrap(s.oidcStart).ServeHTTP(rec, req)
	if rec.Code != 303 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	q := loc.Query()
	if !strings.HasPrefix(loc.String(), issuer+"/auth?") || q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != "http://panel.test/api/v1/auth/oidc/callback" || !strings.Contains(q.Get("scope"), "groups") {
		t.Fatalf("bad authorization request %s", loc)
	}
	flow := rec.Result().Cookies()[0]
	if flow.SameSite != http.SameSiteLaxMode {
		t.Fatal("flow cookie must be Lax to survive the redirect back")
	}
	nonces["c1"] = q.Get("nonce")

	callback := func(state string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "http://panel.test/api/v1/auth/oidc/callback?code=c1&state="+url.QueryEscape(state)+"&iss="+url.QueryEscape(issuer), nil)
		req.AddCookie(flow)
		s.wrap(s.oidcCallback).ServeHTTP(rec, req)
		return rec
	}
	// A forged state is refused.
	if rec := callback("forged"); !strings.Contains(rec.Header().Get("Location"), "signin_error") {
		t.Fatalf("forged state accepted: %v", rec.Header())
	}
	// A flow cookie rewritten to carry another state (its signature kept)
	// is refused too: only cookies Passify signed start a session.
	v64, sig, _ := strings.Cut(flow.Value, ".")
	rawFlow, _ := base64.RawURLEncoding.DecodeString(v64)
	var fl oidcFlow
	if err := json.Unmarshal(rawFlow, &fl); err != nil || fl.State != q.Get("state") {
		t.Fatalf("flow cookie %s: %v", rawFlow, err)
	}
	fl.State = "chosen-by-attacker"
	rewritten, _ := json.Marshal(fl)
	for _, bad := range []string{base64.RawURLEncoding.EncodeToString(rewritten) + "." + sig, v64 + ".", v64} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "http://panel.test/api/v1/auth/oidc/callback?code=c1&state=chosen-by-attacker&iss="+url.QueryEscape(issuer), nil)
		req.AddCookie(&http.Cookie{Name: flow.Name, Value: bad})
		s.wrap(s.oidcCallback).ServeHTTP(rec, req)
		if !strings.Contains(rec.Header().Get("Location"), "signin_error") {
			t.Fatalf("a rewritten flow cookie %q was accepted: %d %v", bad, rec.Code, rec.Header())
		}
	}
	rec = callback(q.Get("state"))
	if rec.Code != 303 || rec.Header().Get("Location") != "/" {
		t.Fatalf("callback: %d %v", rec.Code, rec.Header())
	}
	if gotVerifier == "" || pkceChallenge(gotVerifier) != q.Get("code_challenge") {
		t.Fatal("PKCE verifier does not match the challenge")
	}
	if !strings.HasPrefix(gotAuth, "Basic ") {
		t.Fatal("client secret not sent with basic auth")
	}
	var sess *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			sess = c
		}
	}
	if sess == nil {
		t.Fatal("no session cookie")
	}
	r := httptest.NewRequest("GET", "/x", nil)
	r.AddCookie(sess)
	if who, ok := s.session(r); !ok || who != "kamil@example.com" {
		t.Fatalf("session %q %v", who, ok)
	}
}

// TestOIDCSessionFollowsGroups: a role comes from the provider's groups at
// sign-in. Someone taken out of the admin group (or moved to read-only)
// must not keep that role for the 30 days a session lasts: provider
// sessions end after oidcSessionTTL, and saving the provider's groups
// signs every provider session out.
func TestOIDCSessionFollowsGroups(t *testing.T) {
	s := testServer(t)
	mk := func(method string, age time.Duration) *http.Cookie {
		secret := "pfs_" + randomString(32)
		now := time.Now()
		if _, err := s.sessions.CreateSession(context.Background(), hashSecret(secret), store.Session{Who: "kamil@example.com",
			Method: method, Role: store.RoleAdmin, TokenFP: s.tokenFP(), CreatedAt: now.Add(-age), LastSeen: now,
			ExpiresAt: now.Add(sessionTTL - age)}); err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: sessionCookie, Value: secret}
	}
	valid := func(c *http.Cookie) bool {
		r := httptest.NewRequest("GET", "/x", nil)
		r.AddCookie(c)
		_, ok := s.current(r)
		return ok
	}
	if old := mk("oidc", 2*24*time.Hour); valid(old) {
		t.Error("a provider session from two days ago still carries the role its groups gave then")
	}
	if fresh := mk("oidc", time.Hour); !valid(fresh) {
		t.Error("a fresh provider session was refused")
	}
	if tok := mk("token", 2*24*time.Hour); !valid(tok) {
		t.Error("a session signed in with the API token should last its 30 days")
	}

	// Changing who the provider lets in signs provider sessions out.
	fresh := mk("oidc", time.Hour)
	tok := mk("token", time.Hour)
	s.endProviderSessions(context.Background(), "groups changed")
	if valid(fresh) {
		t.Error("a provider session outlived a change of the provider's groups")
	}
	if !valid(tok) {
		t.Error("a token session was signed out with the provider's")
	}
}
