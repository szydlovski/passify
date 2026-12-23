package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

// Sign-in with an OpenID Connect provider (any, e.g. Pipeville ID). The panel runs the
// authorization code flow with PKCE as a confidential client. Who may sign in
// is decided by the provider (Pipeville ID only lets groups granted the app
// through); Passify can narrow it further to some groups.
//
// The ID token comes straight from the provider's token endpoint over TLS,
// in exchange for the client secret, so its signature is not checked again
// (OpenID Connect Core 3.1.3.7, step 6). Issuer, audience, expiry and nonce
// are.

const (
	settingOIDC = "oidc"
	oidcCookie  = "passify_oidc"
	oidcPath    = "/api/v1/auth/oidc"
	oidcFlowTTL = 10 * time.Minute
)

type oidcSettings struct {
	Name         string   `json:"name"`
	Issuer       string   `json:"issuer"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret"`
	Groups       []string `json:"groups,omitempty"`
	// ReadOnlyGroups may sign in read-only (role viewer). Someone in both
	// lists is an admin.
	ReadOnlyGroups []string `json:"readOnlyGroups,omitempty"`
	// AllowAnyone lets in everyone the provider lets through when Groups
	// is empty. It must be chosen on purpose: without it and without
	// groups, nobody signs in through the provider.
	AllowAnyone bool `json:"allowAnyone,omitempty"`
}

// errNoGroups is why a provider with no groups (admin or read-only) and
// without allowAnyone signs nobody in.
const errNoGroups = "nobody can sign in with %s: no groups are set"

type oidcDiscovery struct {
	Issuer           string   `json:"issuer"`
	AuthEndpoint     string   `json:"authorization_endpoint"`
	TokenEndpoint    string   `json:"token_endpoint"`
	EndSession       string   `json:"end_session_endpoint"`
	TokenAuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	Scopes           []string `json:"scopes_supported"`
	ChallengeMethods []string `json:"code_challenge_methods_supported"`
	fetched          time.Time
}

type oidcCache struct {
	mu   sync.Mutex
	docs map[string]*oidcDiscovery
}

var oidcHTTP = &http.Client{Timeout: 10 * time.Second}

func (s *Server) oidcConfig(ctx context.Context) (*oidcSettings, error) {
	if s.withOIDC != nil {
		return s.withOIDC, nil
	}
	if s.st == nil {
		return nil, nil
	}
	b, err := s.st.Setting(ctx, settingOIDC)
	if err != nil || len(b) == 0 {
		return nil, nil // not set up
	}
	var c oidcSettings
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// discover fetches the provider's metadata, kept for an hour.
func (s *Server) discover(ctx context.Context, issuer string) (*oidcDiscovery, error) {
	s.oidc.mu.Lock()
	if d := s.oidc.docs[issuer]; d != nil && time.Since(d.fetched) < time.Hour {
		s.oidc.mu.Unlock()
		return d, nil
	}
	s.oidc.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	res, err := oidcHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach %s: %w", issuer, err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s has no OpenID configuration (HTTP %d)", issuer, res.StatusCode)
	}
	var d oidcDiscovery
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("%s sent an unreadable OpenID configuration: %w", issuer, err)
	}
	if d.Issuer != issuer {
		return nil, fmt.Errorf("the provider calls itself %q, not %q", d.Issuer, issuer)
	}
	if d.AuthEndpoint == "" || d.TokenEndpoint == "" {
		return nil, fmt.Errorf("%s does not list its authorization and token endpoints", issuer)
	}
	if len(d.ChallengeMethods) > 0 && !slices.Contains(d.ChallengeMethods, "S256") {
		return nil, fmt.Errorf("%s does not support PKCE (S256)", issuer)
	}
	d.fetched = time.Now()
	s.oidc.mu.Lock()
	if s.oidc.docs == nil {
		s.oidc.docs = map[string]*oidcDiscovery{}
	}
	s.oidc.docs[issuer] = &d
	s.oidc.mu.Unlock()
	return &d, nil
}

// validIssuer allows https, and http only for a provider on this machine.
func validIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q is not a URL", issuer)
	}
	if u.Scheme == "https" {
		return nil
	}
	if h := u.Hostname(); u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1") {
		return nil
	}
	return fmt.Errorf("the issuer must be an https:// URL")
}

// publicOrigin is where the provider sends people back: the panel domain
// when there is one (always https, it sits behind the proxy), else the
// address this request came in on.
func (s *Server) publicOrigin(r *http.Request) string {
	if s.eng != nil {
		if h := s.eng.PanelHost(r.Context()); h != "" {
			return "https://" + h
		}
	}
	scheme := "http"
	if s.isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) redirectURI(r *http.Request) string {
	return s.publicOrigin(r) + oidcPath + "/callback"
}

// ---------- the flow ----------

type oidcFlow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Redirect string `json:"r"`
	Exp      int64  `json:"e"`
	Next     string `json:"x,omitempty"` // panel path to return to
}

// localPath accepts only a path on this panel ("/oauth/authorize?…"),
// never another site ("//evil", "https://…", "/\\evil").
func localPath(p string) bool {
	return len(p) < 2048 && strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") &&
		// Browsers drop tabs and line breaks, so "/\t/evil" is "//evil".
		!strings.ContainsFunc(p, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f })
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) sealFlow(f oidcFlow) string {
	b, _ := json.Marshal(f)
	v := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, s.sessionKey())
	m.Write([]byte("oidc flow." + v))
	return v + "." + hex.EncodeToString(m.Sum(nil))
}

func (s *Server) openFlow(r *http.Request) (oidcFlow, error) {
	var f oidcFlow
	c, err := r.Cookie(oidcCookie)
	if err != nil {
		return f, errors.New("the sign-in took too long or was started in another browser; try again")
	}
	v, sig, ok := strings.Cut(c.Value, ".")
	m := hmac.New(sha256.New, s.sessionKey())
	m.Write([]byte("oidc flow." + v))
	if !ok || !hmac.Equal([]byte(hex.EncodeToString(m.Sum(nil))), []byte(sig)) {
		return f, errors.New("the sign-in state is not valid; try again")
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || json.Unmarshal(b, &f) != nil {
		return f, errors.New("the sign-in state is not valid; try again")
	}
	if time.Now().Unix() > f.Exp {
		return f, errors.New("the sign-in took too long; try again")
	}
	return f, nil
}

func pkceChallenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// signinFailed sends the browser back to the sign-in screen with a reason.
func (s *Server) signinFailed(w http.ResponseWriter, r *http.Request, msg string) {
	s.log.Warn("provider sign-in failed", "reason", msg, "ip", s.clientIP(r))
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: "", Path: oidcPath, MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/?signin_error="+url.QueryEscape(msg), http.StatusSeeOther)
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) error {
	c, err := s.oidcConfig(r.Context())
	if err != nil || c == nil {
		s.signinFailed(w, r, "sign-in with an identity provider is not set up; use the API token")
		return nil
	}
	// The flow's cookie must be set on the host the provider returns to.
	origin := s.publicOrigin(r)
	if u, _ := url.Parse(origin); u != nil && u.Host != r.Host {
		to := origin + oidcPath + "/start"
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return nil
	}
	d, err := s.discover(r.Context(), c.Issuer)
	if err != nil {
		s.signinFailed(w, r, c.Name+" is not answering: "+err.Error()+". Use the API token for now.")
		return nil
	}
	f := oidcFlow{State: randomString(24), Nonce: randomString(24), Verifier: randomString(48),
		Redirect: s.redirectURI(r), Exp: time.Now().Add(oidcFlowTTL).Unix()}
	if n := r.URL.Query().Get("next"); localPath(n) {
		f.Next = n
	}
	// Lax, not Strict: the provider's redirect back is a cross-site navigation.
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: s.sealFlow(f), Path: oidcPath,
		MaxAge: int(oidcFlowTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.isHTTPS(r)})

	scope := []string{"openid", "email", "profile"}
	if len(c.Groups) > 0 || len(c.ReadOnlyGroups) > 0 || slices.Contains(d.Scopes, "groups") {
		scope = append(scope, "groups")
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {c.ClientID},
		"redirect_uri":          {f.Redirect},
		"scope":                 {strings.Join(scope, " ")},
		"state":                 {f.State},
		"nonce":                 {f.Nonce},
		"code_challenge":        {pkceChallenge(f.Verifier)},
		"code_challenge_method": {"S256"},
	}
	sep := "?"
	if strings.Contains(d.AuthEndpoint, "?") {
		sep = "&"
	}
	http.Redirect(w, r, d.AuthEndpoint+sep+q.Encode(), http.StatusSeeOther)
	return nil
}

type idClaims struct {
	Iss    string          `json:"iss"`
	Sub    string          `json:"sub"`
	Aud    json.RawMessage `json:"aud"`
	Azp    string          `json:"azp"`
	Exp    int64           `json:"exp"`
	Nonce  string          `json:"nonce"`
	Email  string          `json:"email"`
	Name   string          `json:"name"`
	Groups []string        `json:"groups"`
}

func (c idClaims) audiences() []string {
	var one string
	if json.Unmarshal(c.Aud, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(c.Aud, &many)
	return many
}

// checkIDToken reads the ID token's claims and checks they are meant for
// this client and this sign-in.
func checkIDToken(raw string, c *oidcSettings, nonce string, now time.Time) (idClaims, string, error) {
	cl, err := checkIDClaims(raw, c, nonce, now)
	if err != nil {
		return cl, "", err
	}
	role, err := c.roleFor(cl)
	return cl, role, err
}

// roleFor decides what someone the provider let in may do here: admin when
// in an admin group (or anyone is let in), viewer when only in a read-only
// group, nothing otherwise.
func (c *oidcSettings) roleFor(cl idClaims) (string, error) {
	in := func(groups []string) bool {
		return slices.ContainsFunc(cl.Groups, func(g string) bool { return slices.Contains(groups, g) })
	}
	switch {
	case len(c.Groups) == 0 && len(c.ReadOnlyGroups) == 0 && !c.AllowAnyone:
		return "", fmt.Errorf(errNoGroups, c.Name)
	case len(c.Groups) == 0 && len(c.ReadOnlyGroups) == 0:
		return store.RoleAdmin, nil // allowAnyone
	case in(c.Groups):
		return store.RoleAdmin, nil
	case in(c.ReadOnlyGroups):
		return store.RoleViewer, nil
	}
	who := cl.Email
	if who == "" {
		who = cl.Sub
	}
	return "", fmt.Errorf("%s is not in %s, which may use this panel", who, strings.Join(append(slices.Clone(c.Groups), c.ReadOnlyGroups...), " or "))
}

// checkIDClaims reads the ID token's claims and checks they are meant for
// this client and this sign-in.
func checkIDClaims(raw string, c *oidcSettings, nonce string, now time.Time) (idClaims, error) {
	var cl idClaims
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return cl, errors.New("the provider sent no usable ID token")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(b, &cl) != nil {
		return cl, errors.New("the provider sent an unreadable ID token")
	}
	aud := cl.audiences()
	switch {
	case cl.Iss != c.Issuer:
		return cl, fmt.Errorf("the ID token comes from %q, not %q", cl.Iss, c.Issuer)
	case !slices.Contains(aud, c.ClientID):
		return cl, errors.New("the ID token is meant for another app")
	case len(aud) > 1 && cl.Azp != c.ClientID:
		return cl, errors.New("the ID token was issued to another app")
	case now.Unix() > cl.Exp+60:
		return cl, errors.New("the ID token has expired; check this server's clock")
	case subtle.ConstantTimeCompare([]byte(cl.Nonce), []byte(nonce)) != 1:
		return cl, errors.New("the ID token belongs to another sign-in; try again")
	case cl.Sub == "":
		return cl, errors.New("the ID token names nobody")
	}
	return cl, nil
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	f, err := s.openFlow(r)
	if err != nil {
		s.signinFailed(w, r, err.Error())
		return nil
	}
	c, err := s.oidcConfig(r.Context())
	if err != nil || c == nil {
		s.signinFailed(w, r, "sign-in with an identity provider is not set up any more")
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		s.signinFailed(w, r, "the sign-in state does not match; try again")
		return nil
	}
	if e := q.Get("error"); e != "" {
		msg := q.Get("error_description")
		if msg == "" {
			msg = e
		}
		if e == "access_denied" {
			msg = c.Name + " did not let you in: " + msg
		}
		s.signinFailed(w, r, msg)
		return nil
	}
	if iss := q.Get("iss"); iss != "" && iss != c.Issuer { // RFC 9207
		s.signinFailed(w, r, "the answer came from another identity provider")
		return nil
	}
	d, err := s.discover(r.Context(), c.Issuer)
	if err != nil {
		s.signinFailed(w, r, err.Error())
		return nil
	}
	idToken, err := exchangeCode(r.Context(), d, c, q.Get("code"), f)
	if err != nil {
		s.signinFailed(w, r, err.Error())
		return nil
	}
	cl, role, err := checkIDToken(idToken, c, f.Nonce, time.Now())
	if err != nil {
		s.signinFailed(w, r, err.Error())
		return nil
	}
	who := cl.Email
	if who == "" {
		who = cl.Name
	}
	if who == "" {
		who = cl.Sub
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: "", Path: oidcPath, MaxAge: -1, HttpOnly: true})
	if err := s.setSession(w, r, "oidc", who, role); err != nil {
		s.signinFailed(w, r, "can't save the session: "+err.Error())
		return nil
	}
	s.log.Info("panel sign-in", "method", "oidc", "issuer", c.Issuer, "user", who, "role", role, "ip", s.clientIP(r))
	next := "/"
	if localPath(f.Next) {
		next = f.Next
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
	return nil
}

func exchangeCode(ctx context.Context, d *oidcDiscovery, c *oidcSettings, code string, f oidcFlow) (string, error) {
	if code == "" {
		return "", errors.New("the provider sent no authorization code")
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {f.Redirect},
		"code_verifier": {f.Verifier},
	}
	basic := len(d.TokenAuthMethods) == 0 || slices.Contains(d.TokenAuthMethods, "client_secret_basic")
	if !basic {
		form.Set("client_id", c.ClientID)
		form.Set("client_secret", c.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(c.ClientSecret))
	}
	res, err := oidcHTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("can't reach the token endpoint: %w", err)
	}
	defer res.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out)
	if res.StatusCode != 200 || out.Error != "" {
		msg := out.Desc
		if msg == "" {
			msg = out.Error
		}
		if msg == "" {
			msg = res.Status
		}
		if out.Error == "invalid_client" {
			msg += " (check the client ID and secret in Settings)"
		}
		return "", fmt.Errorf("the provider refused the sign-in: %s", msg)
	}
	if out.IDToken == "" {
		return "", errors.New("the provider sent no ID token; is the openid scope allowed for this app?")
	}
	return out.IDToken, nil
}

// ---------- settings ----------

type oidcView struct {
	Configured     bool     `json:"configured"`
	Name           string   `json:"name,omitempty"`
	Issuer         string   `json:"issuer,omitempty"`
	ClientID       string   `json:"clientId,omitempty"`
	HasSecret      bool     `json:"hasSecret"`
	Groups         []string `json:"groups"`
	ReadOnlyGroups []string `json:"readOnlyGroups"`
	AllowAnyone    bool     `json:"allowAnyone"`
	RedirectURI    string   `json:"redirectUri"`
	SignedInAs     string   `json:"signedInAs,omitempty"`
	// Warning says why the setup is risky or doesn't work as it stands.
	Warning string `json:"warning,omitempty"`
}

func (s *Server) oidcView(r *http.Request, c *oidcSettings) oidcView {
	v := oidcView{RedirectURI: s.redirectURI(r), Groups: []string{}, ReadOnlyGroups: []string{}}
	v.SignedInAs, _ = s.session(r)
	if c != nil {
		v.Configured, v.Name, v.Issuer, v.ClientID, v.HasSecret = true, c.Name, c.Issuer, c.ClientID, c.ClientSecret != ""
		if c.Groups != nil {
			v.Groups = c.Groups
		}
		if c.ReadOnlyGroups != nil {
			v.ReadOnlyGroups = c.ReadOnlyGroups
		}
		noGroups := len(c.Groups) == 0 && len(c.ReadOnlyGroups) == 0
		v.AllowAnyone = c.AllowAnyone && noGroups
		switch {
		case noGroups && !c.AllowAnyone:
			v.Warning = fmt.Sprintf(errNoGroups, c.Name)
		case v.AllowAnyone:
			v.Warning = "anyone " + c.Name + " lets in can control this server; limit it to a group"
		}
	}
	return v
}

func (s *Server) getOIDC(w http.ResponseWriter, r *http.Request) error {
	c, err := s.oidcConfig(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.oidcView(r, c))
	return nil
}

func (s *Server) putOIDC(w http.ResponseWriter, r *http.Request) error {
	var req oidcSettings
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Issuer = strings.TrimSuffix(strings.TrimSpace(req.Issuer), "/")
	req.ClientID = strings.TrimSpace(req.ClientID)
	req.ClientSecret = strings.TrimSpace(req.ClientSecret)
	if req.Name == "" {
		// Named after the issuer's host until it is given a name.
		if u, err := url.Parse(req.Issuer); err == nil && u.Host != "" {
			req.Name = u.Host
		} else {
			req.Name = "your identity provider"
		}
	}
	clean := func(in []string, skip []string) []string {
		var out []string
		for _, g := range in {
			if g = strings.TrimSpace(g); g != "" && !slices.Contains(out, g) && !slices.Contains(skip, g) {
				out = append(out, g)
			}
		}
		return out
	}
	req.Groups = clean(req.Groups, nil)
	req.ReadOnlyGroups = clean(req.ReadOnlyGroups, req.Groups) // in both: admin
	if len(req.Groups) > 0 || len(req.ReadOnlyGroups) > 0 {
		req.AllowAnyone = false
	} else if !req.AllowAnyone {
		return errf(400, "groups_required", "name the groups that may use this panel (e.g. admin) or see it read-only, or set allowAnyone to let in everyone the provider lets through",
			"choose who may sign in with %s", req.Name)
	}
	if err := validIssuer(req.Issuer); err != nil {
		return errf(400, "bad_issuer", "the issuer is the provider's base URL, e.g. https://id.example.com", "%s", err)
	}
	if req.ClientID == "" {
		return errf(400, "missing_client_id", "create an app for Passify in the provider and copy its client ID", "the client ID is missing")
	}
	old, err := s.oidcConfig(r.Context())
	if err != nil {
		return err
	}
	if req.ClientSecret == "" && old != nil && old.ClientID == req.ClientID && old.Issuer == req.Issuer {
		req.ClientSecret = old.ClientSecret // left blank: keep it
	}
	if req.ClientSecret == "" {
		return errf(400, "missing_client_secret", "the provider shows the secret once, when the app is created", "the client secret is missing")
	}
	s.oidc.mu.Lock()
	delete(s.oidc.docs, req.Issuer)
	s.oidc.mu.Unlock()
	if _, err := s.discover(r.Context(), req.Issuer); err != nil {
		return errf(400, "bad_issuer", "check the issuer URL", "%s", err)
	}
	b, _ := json.Marshal(req)
	if err := s.st.SetSetting(r.Context(), settingOIDC, b); err != nil {
		return err
	}
	if old != nil && (old.Issuer != req.Issuer || old.AllowAnyone != req.AllowAnyone ||
		!slices.Equal(old.Groups, req.Groups) || !slices.Equal(old.ReadOnlyGroups, req.ReadOnlyGroups)) {
		// Roles came from the old rules: sign in again under the new ones.
		s.endProviderSessions(r.Context(), "provider settings changed")
	}
	s.log.Info("identity provider saved", "issuer", req.Issuer, "client", req.ClientID, "actor", actor(r))
	writeJSON(w, 200, s.oidcView(r, &req))
	return nil
}

func (s *Server) deleteOIDC(w http.ResponseWriter, r *http.Request) error {
	if err := s.st.SetSetting(r.Context(), settingOIDC, nil); err != nil {
		return err
	}
	s.endProviderSessions(r.Context(), "provider removed")
	s.log.Info("identity provider removed", "actor", actor(r))
	writeJSON(w, 200, s.oidcView(r, nil))
	return nil
}
