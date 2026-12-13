package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"passify/internal/store"
)

func newViewerToken(t *testing.T, s *Server, h http.Handler) string {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/v1/auth/viewer-token", nil)
	req.Header.Set("Authorization", "Bearer tok_123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out struct {
		Token string `json:"token"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || !strings.HasPrefix(out.Token, "pfv_") {
		t.Fatalf("create read-only token: %d %s", rec.Code, rec.Body)
	}
	return out.Token
}

// TestReadOnlyRefusesEveryWrite reads every authenticated route from
// api.go and checks a read-only token and a read-only session can't make
// any change, whatever the route.
func TestReadOnlyRefusesEveryWrite(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`(?m)^\s*h\("([A-Z]+) ([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	st := testStore(t)
	s := New(st, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(Options{})
	h := s.Handler()
	tok := newViewerToken(t, s, h)
	cookie := sessionOf(t, login(s, tok))
	param := regexp.MustCompile(`\{[^}]+\}`)
	writes := 0
	for _, m := range routes {
		pattern := m[1] + " " + m[2]
		if m[1] == "GET" && !viewerReadDenied[pattern] || viewerWrites[pattern] {
			continue
		}
		writes++
		path := param.ReplaceAllString(m[2], "x")
		for name, set := range map[string]func(*http.Request){
			"token":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) },
			"session": func(r *http.Request) { r.AddCookie(cookie) },
		} {
			req := httptest.NewRequest(m[1], path, strings.NewReader("{}"))
			set(req)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != 403 || !strings.Contains(rec.Body.String(), "read_only") {
				t.Errorf("%s with read-only %s: %d, want 403 read_only", pattern, name, rec.Code)
			}
		}
	}
	if writes < 90 {
		t.Fatalf("only %d write routes checked", writes)
	}

	// Reads work, and the session says what it is.
	req := httptest.NewRequest("GET", "/api/v1/auth/session", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"role": "viewer"`) {
		t.Fatalf("session info: %s", rec.Body)
	}
	req = httptest.NewRequest("GET", "/api/v1/auth/viewer-token", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("read with read-only token: %d %s", rec.Code, rec.Body)
	}

	// The admin token still changes things.
	req = httptest.NewRequest("GET", "/api/v1/auth/session", nil)
	req.Header.Set("Authorization", "Bearer tok_123")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"role": "admin"`) {
		t.Fatalf("admin session info: %s", rec.Body)
	}

	// Replacing the token signs out its sessions and retires the old one.
	newViewerToken(t, s, h)
	for _, c := range []func(*http.Request){
		func(r *http.Request) { r.AddCookie(cookie) },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) },
	} {
		req = httptest.NewRequest("GET", "/api/v1/auth/viewer-token", nil)
		c(req)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("old read-only access after rotation: %d", rec.Code)
		}
	}
}

func TestReadOnlyAnswersHideSecrets(t *testing.T) {
	s := testServer(t)
	h := s.Handler()
	tok := newViewerToken(t, s, h)
	inner := s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"spec": map[string]any{"env": map[string]string{"DATABASE_URL": "postgres://u:p@db/x"}, "image": "nginx"}})
	}))
	for _, c := range []struct {
		bearer string
		hidden bool
	}{{tok, true}, {"tok_123", false}} {
		req := httptest.NewRequest("GET", "/x", nil)
		req.Header.Set("Authorization", "Bearer "+c.bearer)
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != 200 || strings.Contains(body, "u:p@") == c.hidden || !strings.Contains(body, "nginx") {
			t.Fatalf("hidden=%v: %d %s", c.hidden, rec.Code, body)
		}
	}
}

func TestProviderRoles(t *testing.T) {
	c := &oidcSettings{Name: "ID", Groups: []string{"admin"}, ReadOnlyGroups: []string{"staff"}}
	for _, tc := range []struct {
		groups []string
		role   string
	}{
		{[]string{"admin"}, store.RoleAdmin},
		{[]string{"staff", "admin"}, store.RoleAdmin},
		{[]string{"staff"}, store.RoleViewer},
		{[]string{"other"}, ""},
		{nil, ""},
	} {
		role, err := c.roleFor(idClaims{Sub: "x", Groups: tc.groups})
		if role != tc.role || (tc.role == "") != (err != nil) {
			t.Errorf("groups %v: role %q err %v, want %q", tc.groups, role, err, tc.role)
		}
	}
	if role, _ := (&oidcSettings{AllowAnyone: true}).roleFor(idClaims{Sub: "x"}); role != store.RoleAdmin {
		t.Errorf("allowAnyone: %q", role)
	}
	if _, err := (&oidcSettings{ReadOnlyGroups: []string{"staff"}}).roleFor(idClaims{Sub: "x", Groups: []string{"staff"}}); err != nil {
		t.Errorf("read-only groups alone: %v", err)
	}
}

// TestReadOnlyAppApproval: an app approved as read-only, or by someone
// signed in read-only, gets a viewer grant.
func TestReadOnlyAppApproval(t *testing.T) {
	s, hs := oauthServer(t)
	vtok := newViewerToken(t, s, s.Handler())
	for _, c := range []struct {
		secret   string
		readOnly bool
	}{{"tok_123", true}, {vtok, false}} {
		code, reg := postJSON(t, hs.URL+"/oauth/register", `{"client_name":"Claude","redirect_uris":["https://claude.ai/cb"]}`, nil)
		if code != 201 {
			t.Fatalf("register: %d %v", code, reg)
		}
		clientID := reg["client_id"].(string)
		cookie := sessionOf(t, login(s, c.secret))
		ro := "false"
		if c.readOnly {
			ro = "true"
		}
		body := `{"clientId":"` + clientID + `","redirectUri":"https://claude.ai/cb","codeChallenge":"` + challenge(verifier) +
			`","codeChallengeMethod":"S256","approve":true,"readOnly":` + ro + `}`
		code, ans := postJSON(t, hs.URL+"/api/v1/oauth/authorize", body, cookie)
		if code != 200 {
			t.Fatalf("authorize: %d %v", code, ans)
		}
		to, _ := url.Parse(ans["redirect"].(string))
		code, toks := postForm(t, hs.URL+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {to.Query().Get("code")},
			"client_id": {clientID}, "redirect_uri": {"https://claude.ai/cb"}, "code_verifier": {verifier}})
		if code != 200 {
			t.Fatalf("token: %d %v", code, toks)
		}
		id, ok := s.appIdentity(t.Context(), toks["access_token"].(string), true)
		if !ok || !id.ReadOnly {
			t.Fatalf("%s approval: identity %+v ok=%v, want read-only", c.secret[:4], id, ok)
		}
	}
}
