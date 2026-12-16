package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

// Passify as a small OAuth 2.1 authorization server, so an assistant can
// connect to /mcp with nothing but its address: it finds the metadata,
// registers itself, and sends the person to the panel's consent page. Only
// public clients with PKCE (S256) and the authorization-code flow exist.
// Access tokens (pfa_) last an hour; refresh tokens (pfr_) rotate on use and
// keep a grant alive for 30 days after its last refresh. Rotating the API
// token ends every grant, like every session.

const (
	accessTTL      = time.Hour
	refreshTTL     = 30 * 24 * time.Hour
	codeTTL        = 5 * time.Minute
	maxPendingApps = 200
	mcpPath        = "/mcp"
)

// ---------- who is calling ----------

// identity is who a request acts as. Every operation records its Actor.
type identity struct {
	Kind    string // token, session, app
	Who     string // session or grant owner: provider email, or "token"
	Actor   string // what the activity feed shows
	GrantID string
	// ReadOnly identities may look but not change (role "viewer").
	ReadOnly bool
	// Services, when set, is all a deploy token may deploy (service ids).
	Services []string
}

type identityKey struct{}

// internalKey marks requests the MCP server makes to the API in-process.
// Most app tokens are issued for /mcp and work only there, so an assistant
// can't skip the MCP's redaction of secrets by calling the API directly.
// Tokens for the API itself (resource …/api: the CLI) work everywhere.
type internalKey struct{}

func identityOf(ctx context.Context) (identity, bool) {
	id, ok := ctx.Value(identityKey{}).(identity)
	return id, ok
}

func bearer(r *http.Request) string {
	t, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(t)
}

// identify works out who a request is from: the API token, an approved app's
// access token, or a panel session cookie.
func (s *Server) identify(r *http.Request, allowApp bool) (identity, bool) {
	if t := bearer(r); t != "" {
		if subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1 {
			a := strings.TrimSpace(r.Header.Get("X-Passify-Actor"))
			if a == "" || len(a) >= 80 {
				a = "API token"
			}
			return identity{Kind: "token", Who: "token", Actor: a}, true
		}
		if s.isViewerToken(r.Context(), t) {
			a := strings.TrimSpace(r.Header.Get("X-Passify-Actor"))
			if a == "" || len(a) >= 80 {
				a = "read-only token"
			} else {
				a += " (read-only)"
			}
			return identity{Kind: "token", Who: viewerTokenWho, Actor: a, ReadOnly: true}, true
		}
		if strings.HasPrefix(t, "pfa_") {
			return s.appIdentity(r.Context(), t, allowApp)
		}
		return identity{}, false
	}
	se, ok := s.current(r)
	if !ok || !sameOrigin(r) {
		return identity{}, false
	}
	a := "you"
	if se.Method == "oidc" {
		a = se.Who
	}
	if se.Method == viewerMethod {
		a = viewerTokenWho
	}
	return identity{Kind: "session", Who: se.Who, Actor: a, ReadOnly: se.Role == store.RoleViewer}, true
}

func (s *Server) appIdentity(ctx context.Context, token string, mcp bool) (identity, bool) {
	if s.st == nil {
		return identity{}, false
	}
	now := time.Now()
	g, err := s.st.GrantByAccess(ctx, hashSecret(token), now)
	if err != nil || subtle.ConstantTimeCompare([]byte(g.TokenFP), []byte(s.tokenFP())) != 1 || (!mcp && g.Audience != "api") {
		return identity{}, false
	}
	if now.Sub(g.LastUsed) > 5*time.Minute {
		_ = s.st.TouchOAuthGrant(ctx, g.ID, now)
	}
	return identity{Kind: "app", Who: g.Who, Actor: appActor(g), GrantID: g.ID, ReadOnly: g.Role == store.RoleViewer}, true
}

// appActor names an app and whoever approved it: "Claude for ana@example.com".
func appActor(g store.OAuthGrant) string {
	a := g.ClientName
	if g.Who != "" && g.Who != "token" && g.Who != "password" {
		a += " for " + g.Who
	}
	if len(a) > 79 {
		a = a[:79]
	}
	return a
}

// ---------- metadata ----------

func (s *Server) resourceMetadata(w http.ResponseWriter, r *http.Request) error {
	o := s.publicOrigin(r)
	writeJSON(w, 200, map[string]any{
		"resource":                 o + mcpPath,
		"authorization_servers":    []string{o},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Passify",
	})
	return nil
}

func (s *Server) authServerMetadata(w http.ResponseWriter, r *http.Request) error {
	o := s.publicOrigin(r)
	writeJSON(w, 200, map[string]any{
		"issuer":                                o,
		"authorization_endpoint":                o + "/oauth/authorize",
		"token_endpoint":                        o + "/oauth/token",
		"registration_endpoint":                 o + "/oauth/register",
		"revocation_endpoint":                   o + "/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"passify"},
	})
	return nil
}

// ---------- registration (RFC 7591) ----------

type oauthError struct {
	Status      int
	Code        string
	Description string
}

func writeOAuthError(w http.ResponseWriter, e oauthError) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, e.Status, map[string]string{"error": e.Code, "error_description": e.Description})
}

// validRedirect accepts https addresses, http only on this machine (native
// apps, RFC 8252), and app schemes like cursor:// — never script or file URLs.
func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || len(raw) > 1000 {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.Host != ""
	case "http":
		return loopbackHost(u.Hostname())
	case "", "javascript", "data", "file", "vbscript", "about", "blob", "ftp", "ws", "wss":
		return false
	}
	return true
}

func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// redirectMatches compares a requested redirect with a registered one; for
// loopback addresses the port may differ (RFC 8252 §7.3).
func redirectMatches(registered, got string) bool {
	if registered == got {
		return true
	}
	a, err1 := url.Parse(registered)
	b, err2 := url.Parse(got)
	if err1 != nil || err2 != nil || a.Scheme != "http" || b.Scheme != "http" || !loopbackHost(a.Hostname()) {
		return false
	}
	return a.Hostname() == b.Hostname() && a.Path == b.Path && a.RawQuery == b.RawQuery
}

func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name         string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
		GrantTypes   []string `json:"grant_types"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeOAuthError(w, oauthError{400, "invalid_client_metadata", "the body must be JSON"})
		return nil
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		writeOAuthError(w, oauthError{400, "invalid_redirect_uri", "give between 1 and 10 redirect_uris"})
		return nil
	}
	for _, u := range req.RedirectURIs {
		if !validRedirect(u) {
			writeOAuthError(w, oauthError{400, "invalid_redirect_uri", "redirect URIs must be https, http on localhost, or an app scheme: " + u})
			return nil
		}
	}
	if req.AuthMethod != "" && req.AuthMethod != "none" {
		writeOAuthError(w, oauthError{400, "invalid_client_metadata", "only public clients (token_endpoint_auth_method none) with PKCE are supported"})
		return nil
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		u, _ := url.Parse(req.RedirectURIs[0])
		name = u.Hostname()
	}
	if len([]rune(name)) > 60 {
		name = string([]rune(name)[:60])
	}
	if !s.registrations.allow(s.clientIP(r), time.Now()) {
		writeOAuthError(w, oauthError{429, "temporarily_unavailable", "too many apps registered from this address; try again in an hour"})
		return nil
	}
	if n, err := s.st.PendingOAuthClients(r.Context()); err == nil && n >= maxPendingApps {
		writeOAuthError(w, oauthError{429, "temporarily_unavailable", "too many apps are waiting for approval; try again tomorrow"})
		return nil
	}
	c, err := s.st.CreateOAuthClient(r.Context(), store.OAuthClient{Name: name, RedirectURIs: req.RedirectURIs})
	if err != nil {
		return err
	}
	s.log.Info("oauth app registered", "app", c.ID, "name", c.Name, "ip", s.clientIP(r))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, map[string]any{
		"client_id":                  c.ID,
		"client_id_issued_at":        c.CreatedAt.Unix(),
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	return nil
}

// ---------- consent (panel) ----------

type authCode struct {
	Audience  string
	ClientID  string
	Redirect  string
	Challenge string
	Who       string
	Role      string
	Exp       time.Time
}

type codeStore struct {
	mu sync.Mutex
	m  map[string]authCode // by hash
}

func (c *codeStore) put(hash string, a authCode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]authCode{}
	}
	now := time.Now()
	for k, v := range c.m {
		if now.After(v.Exp) {
			delete(c.m, k)
		}
	}
	c.m[hash] = a
}

// take returns a code once.
func (c *codeStore) take(hash string) (authCode, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.m[hash]
	delete(c.m, hash)
	return a, ok && time.Now().Before(a.Exp)
}

type authorizeReq struct {
	ClientID            string `json:"clientId"`
	RedirectURI         string `json:"redirectUri"`
	State               string `json:"state"`
	CodeChallenge       string `json:"codeChallenge"`
	CodeChallengeMethod string `json:"codeChallengeMethod"`
	Resource            string `json:"resource"`
	Approve             bool   `json:"approve"`
	// ReadOnly approves the app as a viewer: it can look, not change.
	// Someone signed in read-only can only approve apps this way.
	ReadOnly bool `json:"readOnly"`
}

// audience reads the resource an app asks for (RFC 8707): …/api is the
// whole API (the CLI); anything else, or nothing, is /mcp.
func audience(resource string) string {
	u, err := url.Parse(resource)
	if err == nil && (strings.HasSuffix(u.Path, "/api") || strings.HasSuffix(u.Path, "/api/v1")) {
		return "api"
	}
	return "mcp"
}

// checkAuthorize validates a request from the consent page. Errors here are
// shown on the page and never sent to the redirect URI, which isn't trusted yet.
func (s *Server) checkAuthorize(ctx context.Context, q authorizeReq) (store.OAuthClient, error) {
	c, err := s.st.OAuthClient(ctx, q.ClientID)
	if err != nil {
		return c, errf(400, "unknown_app", "connect the app again from the assistant", "this app is not registered with Passify")
	}
	ok := false
	for _, u := range c.RedirectURIs {
		if redirectMatches(u, q.RedirectURI) {
			ok = true
		}
	}
	if !ok {
		return c, errf(400, "bad_redirect", "", "the app asked to return to an address it did not register")
	}
	if q.CodeChallenge == "" || q.CodeChallengeMethod != "S256" {
		return c, errf(400, "pkce_required", "", "the app must use PKCE with S256")
	}
	return c, nil
}

// GET /api/v1/oauth/authorize?client_id=…&redirect_uri=…: what the consent
// page shows.
func (s *Server) authorizeInfo(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	c, err := s.checkAuthorize(r.Context(), authorizeReq{ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"),
		CodeChallenge: q.Get("code_challenge"), CodeChallengeMethod: q.Get("code_challenge_method")})
	if err != nil {
		return err
	}
	u, _ := url.Parse(q.Get("redirect_uri"))
	id, _ := identityOf(r.Context())
	writeJSON(w, 200, map[string]any{"name": c.Name, "redirectHost": u.Host, "redirectScheme": u.Scheme, "who": id.Who,
		"audience": audience(q.Get("resource")), "readOnly": id.ReadOnly})
	return nil
}

// POST /api/v1/oauth/authorize: the person approves or denies; the answer
// says where to send the browser.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) error {
	id, _ := identityOf(r.Context())
	if id.Kind != "session" {
		return errf(403, "people_only", "", "only a person signed in to the panel can approve an app")
	}
	var q authorizeReq
	if err := readJSON(r, &q); err != nil {
		return err
	}
	c, err := s.checkAuthorize(r.Context(), q)
	if err != nil {
		return err
	}
	u, _ := url.Parse(q.RedirectURI)
	v := u.Query()
	if q.State != "" {
		v.Set("state", q.State)
	}
	v.Set("iss", s.publicOrigin(r))
	if !q.Approve {
		v.Set("error", "access_denied")
		v.Set("error_description", "the request was denied in the Passify panel")
	} else {
		code := "pfc_" + randomString(32)
		role := roleOf(q.ReadOnly || id.ReadOnly)
		s.codes.put(hashSecret(code), authCode{Audience: audience(q.Resource), ClientID: c.ID, Redirect: q.RedirectURI, Challenge: q.CodeChallenge,
			Who: id.Who, Role: role, Exp: time.Now().Add(codeTTL)})
		v.Set("code", code)
		s.log.Info("oauth app approved", "app", c.ID, "name", c.Name, "audience", audience(q.Resource), "role", role, "by", id.Actor, "ip", s.clientIP(r))
	}
	u.RawQuery = v.Encode()
	writeJSON(w, 200, map[string]string{"redirect": u.String()})
	return nil
}

// ---------- tokens ----------

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	h := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(h[:])), []byte(challenge)) == 1
}

func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, oauthError{400, "invalid_request", "send the parameters form-encoded"})
		return nil
	}
	f := r.PostForm
	clientID := f.Get("client_id")
	now := time.Now()
	access, refresh := "pfa_"+randomString(32), "pfr_"+randomString(32)
	var g store.OAuthGrant
	switch f.Get("grant_type") {
	case "authorization_code":
		a, ok := s.codes.take(hashSecret(f.Get("code")))
		if !ok || a.ClientID != clientID || a.Redirect != f.Get("redirect_uri") {
			writeOAuthError(w, oauthError{400, "invalid_grant", "the code is wrong, used or expired"})
			return nil
		}
		if !pkceOK(f.Get("code_verifier"), a.Challenge) {
			writeOAuthError(w, oauthError{400, "invalid_grant", "code_verifier does not match the code_challenge"})
			return nil
		}
		var err error
		g, err = s.st.CreateOAuthGrant(r.Context(), store.OAuthGrant{ClientID: a.ClientID, Who: a.Who, Role: a.Role, TokenFP: s.tokenFP(), Audience: a.Audience,
			CreatedAt: now, LastUsed: now, ExpiresAt: now.Add(refreshTTL), AccessExpires: now.Add(accessTTL)},
			hashSecret(access), hashSecret(refresh))
		if err != nil {
			return err
		}
	case "refresh_token":
		old := hashSecret(f.Get("refresh_token"))
		var err error
		g, err = s.st.GrantByRefresh(r.Context(), old, now)
		if err != nil || g.ClientID != clientID || subtle.ConstantTimeCompare([]byte(g.TokenFP), []byte(s.tokenFP())) != 1 {
			writeOAuthError(w, oauthError{400, "invalid_grant", "the refresh token is wrong, revoked or expired; connect the app again"})
			return nil
		}
		if err := s.st.RotateOAuthGrant(r.Context(), g.ID, old, hashSecret(access), now.Add(accessTTL),
			hashSecret(refresh), now.Add(refreshTTL)); err != nil {
			writeOAuthError(w, oauthError{400, "invalid_grant", "the refresh token was already used"})
			return nil
		}
	default:
		writeOAuthError(w, oauthError{400, "unsupported_grant_type", "use authorization_code or refresh_token"})
		return nil
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(accessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         "passify",
	})
	return nil
}

// oauthRevoke ends the grant a token belongs to (RFC 7009): always 200.
func (s *Server) oauthRevoke(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err == nil {
		if t := r.PostForm.Get("token"); t != "" {
			_ = s.st.DeleteOAuthGrantByToken(r.Context(), hashSecret(t))
		}
	}
	w.WriteHeader(200)
	return nil
}

// ---------- connected apps (panel) ----------

// GET /api/v1/auth/apps
func (s *Server) listApps(w http.ResponseWriter, r *http.Request) error {
	gs, err := s.st.OAuthGrants(r.Context(), time.Now())
	if err != nil {
		return err
	}
	fp := s.tokenFP()
	id, _ := identityOf(r.Context())
	out := []map[string]any{}
	for _, g := range gs {
		if g.TokenFP != fp {
			continue
		}
		out = append(out, map[string]any{"id": g.ID, "name": g.ClientName, "who": g.Who, "audience": g.Audience, "role": g.Role, "createdAt": g.CreatedAt,
			"lastUsed": g.LastUsed, "expiresAt": g.ExpiresAt, "current": g.ID == id.GrantID})
	}
	writeJSON(w, 200, map[string]any{"apps": out, "mcpUrl": s.publicOrigin(r) + mcpPath})
	return nil
}

// DELETE /api/v1/auth/apps/{id}
func (s *Server) revokeApp(w http.ResponseWriter, r *http.Request) error {
	if err := s.st.DeleteOAuthGrant(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	s.log.Info("oauth app disconnected", "grant", r.PathValue("id"), "by", actor(r), "ip", s.clientIP(r))
	w.WriteHeader(204)
	return nil
}

// ---------- /mcp ----------

// cors lets browser-based MCP clients reach the OAuth endpoints and /mcp.
// They authenticate with bearer tokens only, never cookies, so any origin
// is fine.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Session-Id, Mcp-Protocol-Version, Last-Event-ID")
		h.Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		h.Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mcpAuth lets bearer tokens (an approved app's, or the API token) through
// to the MCP server and points everyone else at the sign-in metadata.
func (s *Server) mcpAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.identify(r, true)
		if !ok || id.Kind == "session" {
			v := `Bearer resource_metadata="` + s.publicOrigin(r) + `/.well-known/oauth-protected-resource` + mcpPath + `"`
			if bearer(r) != "" {
				v += `, error="invalid_token"`
			}
			w.Header().Set("WWW-Authenticate", v)
			writeJSON(w, 401, map[string]any{"error": errf(401, "unauthorized", "connect through OAuth, or send Authorization: Bearer <API token>", "not signed in")})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, id)))
	})
}

// regLimit caps app registrations per address, so one client can't fill
// the pending-apps quota (maxPendingApps) and lock everyone else out.
type regLimit struct {
	mu   sync.Mutex
	seen map[string][]time.Time
}

const regPerHour = 20

func (l *regLimit) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string][]time.Time{}
	}
	if len(l.seen) > 10000 {
		l.seen = map[string][]time.Time{} // sprayed addresses: start over
	}
	var recent []time.Time
	for _, t := range l.seen[ip] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if len(recent) >= regPerHour {
		l.seen[ip] = recent
		return false
	}
	l.seen[ip] = append(recent, now)
	return true
}
