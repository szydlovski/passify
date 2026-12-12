package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"passify/internal/mcp"
)

type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func oauthServer(t *testing.T) (*Server, *httptest.Server) {
	s := testServer(t).With(Options{MCP: mcp.HTTPHandler})
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return s, hs
}

func postForm(t *testing.T, u string, v url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(u, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func postJSON(t *testing.T, u, body string, c *http.Cookie) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", u, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

const verifier = "a-very-long-pkce-verifier-that-is-at-least-43-characters-long"

func challenge(v string) string {
	h := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// connect runs the whole flow an assistant does and returns its tokens.
func connect(t *testing.T, s *Server, hs *httptest.Server) (clientID, access, refresh string) {
	t.Helper()
	code, reg := postJSON(t, hs.URL+"/oauth/register", `{"client_name":"Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`, nil)
	if code != 201 {
		t.Fatalf("register: %d %v", code, reg)
	}
	clientID = reg["client_id"].(string)
	cookie := sessionOf(t, login(s, "tok_123"))
	body := `{"clientId":"` + clientID + `","redirectUri":"https://claude.ai/api/mcp/auth_callback","state":"st8",
		"codeChallenge":"` + challenge(verifier) + `","codeChallengeMethod":"S256","approve":true}`
	code, ans := postJSON(t, hs.URL+"/api/v1/oauth/authorize", body, cookie)
	if code != 200 {
		t.Fatalf("authorize: %d %v", code, ans)
	}
	to, _ := url.Parse(ans["redirect"].(string))
	if to.Host != "claude.ai" || to.Query().Get("state") != "st8" || to.Query().Get("code") == "" {
		t.Fatalf("redirect = %s", to)
	}
	authCode := to.Query().Get("code")
	tok := url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "client_id": {clientID},
		"redirect_uri": {"https://claude.ai/api/mcp/auth_callback"}, "code_verifier": {verifier}}
	code, toks := postForm(t, hs.URL+"/oauth/token", tok)
	if code != 200 {
		t.Fatalf("token: %d %v", code, toks)
	}
	if again, _ := postForm(t, hs.URL+"/oauth/token", tok); again != 400 {
		t.Errorf("a code worked twice: %d", again)
	}
	return clientID, toks["access_token"].(string), toks["refresh_token"].(string)
}

func TestOAuthMetadata(t *testing.T) {
	_, hs := oauthServer(t)
	resp, err := http.Post(hs.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	wa := resp.Header.Get("WWW-Authenticate")
	if resp.StatusCode != 401 || !strings.Contains(wa, `resource_metadata="`+hs.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("/mcp without a token: %d %q", resp.StatusCode, wa)
	}
	var prm, asm map[string]any
	for u, out := range map[string]*map[string]any{"/.well-known/oauth-protected-resource/mcp": &prm, "/.well-known/oauth-authorization-server": &asm} {
		r, err := http.Get(hs.URL + u)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewDecoder(r.Body).Decode(out)
		r.Body.Close()
		if r.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s lacks CORS", u)
		}
	}
	if prm["resource"] != hs.URL+"/mcp" || asm["token_endpoint"] != hs.URL+"/oauth/token" || asm["issuer"] != hs.URL {
		t.Errorf("metadata: %v %v", prm, asm)
	}
}

func TestOAuthRegisterChecksRedirects(t *testing.T) {
	_, hs := oauthServer(t)
	for _, u := range []string{"http://evil.example/cb", "javascript:alert(1)", "https://x.dev/cb#frag"} {
		if code, _ := postJSON(t, hs.URL+"/oauth/register", `{"redirect_uris":["`+u+`"]}`, nil); code != 400 {
			t.Errorf("%s accepted: %d", u, code)
		}
	}
	for _, u := range []string{"http://127.0.0.1:33418/callback", "http://localhost/cb", "cursor://anysphere.cursor-mcp/oauth/callback"} {
		if code, out := postJSON(t, hs.URL+"/oauth/register", `{"redirect_uris":["`+u+`"]}`, nil); code != 201 {
			t.Errorf("%s refused: %d %v", u, code, out)
		}
	}
	if !redirectMatches("http://127.0.0.1/callback", "http://127.0.0.1:5555/callback") || redirectMatches("https://a.dev/cb", "https://a.dev/cb2") {
		t.Error("redirect matching is off")
	}
}

func TestOAuthFlowAndMCP(t *testing.T) {
	s, hs := oauthServer(t)
	_, access, _ := connect(t, s, hs)

	// The access token works at /mcp, not on the REST API directly.
	req, _ := http.NewRequest("GET", hs.URL+"/api/v1/projects", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 401 {
		t.Errorf("app token on the REST API: %v %v", resp.StatusCode, err)
	}

	ctx := context.Background()
	tr := &sdk.StreamableClientTransport{Endpoint: hs.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerRT{access}}}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) == 0 || len(tools.Tools) > 15 {
		t.Fatalf("tools: %v %d", err, len(tools.Tools))
	}
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "call_operation", Arguments: map[string]any{"operation": "auth.apps.list"}})
	if err != nil || res.IsError {
		t.Fatalf("call_operation: %v %+v", err, res)
	}
	txt := res.Content[0].(*sdk.TextContent).Text
	if !strings.Contains(txt, `"name": "Claude"`) || !strings.Contains(txt, `"current": true`) {
		t.Errorf("the call should run as the app:\n%s", txt)
	}
	// What the activity feed records for it.
	g, err := s.st.GrantByAccess(ctx, hashSecret(access), time.Now())
	if err != nil || appActor(g) != "Claude" {
		t.Errorf("actor = %q (%v)", appActor(g), err)
	}
}

func TestOAuthRefreshRotatesAndRevokes(t *testing.T) {
	s, hs := oauthServer(t)
	clientID, access, refresh := connect(t, s, hs)
	ref := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}
	code, toks := postForm(t, hs.URL+"/oauth/token", ref)
	if code != 200 || toks["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", code, toks)
	}
	if code, _ := postForm(t, hs.URL+"/oauth/token", ref); code != 400 {
		t.Error("a used refresh token worked again")
	}
	if _, ok := s.appIdentity(context.Background(), access, true); ok {
		t.Error("the old access token still works after a refresh")
	}
	newAccess := toks["access_token"].(string)
	id, ok := s.appIdentity(context.Background(), newAccess, true)
	if !ok {
		t.Fatal("new access token refused")
	}
	if err := s.st.DeleteOAuthGrant(context.Background(), id.GrantID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.appIdentity(context.Background(), newAccess, true); ok {
		t.Error("a disconnected app still gets in")
	}
}

func TestOAuthRejectsBadPKCEAndBearerApproval(t *testing.T) {
	s, hs := oauthServer(t)
	_, reg := postJSON(t, hs.URL+"/oauth/register", `{"client_name":"X","redirect_uris":["https://x.dev/cb"]}`, nil)
	clientID := reg["client_id"].(string)
	body := `{"clientId":"` + clientID + `","redirectUri":"https://x.dev/cb","codeChallenge":"` + challenge(verifier) + `","codeChallengeMethod":"S256","approve":true}`

	// Only a person in the panel approves; the API token can't.
	req, _ := http.NewRequest("POST", hs.URL+"/api/v1/oauth/authorize", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok_123")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 403 {
		t.Errorf("bearer approval: %d", resp.StatusCode)
	}
	cookie := sessionOf(t, login(s, "tok_123"))
	if code, _ := postJSON(t, hs.URL+"/api/v1/oauth/authorize", strings.Replace(body, "https://x.dev/cb", "https://evil.dev/cb", 1), cookie); code != 400 {
		t.Errorf("unregistered redirect approved: %d", code)
	}
	_, ans := postJSON(t, hs.URL+"/api/v1/oauth/authorize", body, cookie)
	to, _ := url.Parse(ans["redirect"].(string))
	code, out := postForm(t, hs.URL+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {to.Query().Get("code")},
		"client_id": {clientID}, "redirect_uri": {"https://x.dev/cb"}, "code_verifier": {verifier + "x"}})
	if code != 400 || out["error"] != "invalid_grant" {
		t.Errorf("wrong verifier: %d %v", code, out)
	}
	// Denying sends the error back to the app.
	_, ans = postJSON(t, hs.URL+"/api/v1/oauth/authorize", strings.Replace(body, `"approve":true`, `"approve":false`, 1), cookie)
	if to, _ := url.Parse(ans["redirect"].(string)); to.Query().Get("error") != "access_denied" || to.Query().Get("code") != "" {
		t.Errorf("deny redirect = %v", ans)
	}
}

func TestLocalPath(t *testing.T) {
	for p, ok := range map[string]bool{"/oauth/authorize?client_id=x": true, "/": true, "//evil.dev": false,
		"https://evil.dev": false, "/\\evil.dev": false, "": false} {
		if localPath(p) != ok {
			t.Errorf("localPath(%q) = %v", p, !ok)
		}
	}
}
