package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

// A gate is the protection in front of a host Passify routes: previews
// (previewauth.go) and protected domains (access.go) both use it. The
// proxy asks <base>/check on the host itself before every request (forward
// auth); a visitor without a valid cookie is sent to sign in, and
// <base>/auth sets the cookie.
//
// Panel sign-in can't use the panel's cookie (it belongs to the panel's
// host and must never reach apps), so the panel hands the host a one-time
// code, and the host sets a cookie of its own.
//
// Everything under gatePath belongs to Passify. A request there for a host
// no gate is known for is refused, never answered: any 2xx would let the
// visitor through.
const gatePath = "/__passify"

const gateDays = 7 * 24 * time.Hour

type gate struct {
	base     string // where its pages live: previewPath, or accessPath/<service>
	host     string // the host it stands in front of, set by on
	service  string // set for a protected domain
	cookie   string // the cookie's name
	scope    string // what a cookie must be signed for
	what     string // "preview" or "site", for people
	mode     string // signin, password, or "" (only addresses)
	plain    bool   // the host is served without HTTPS
	allow    []netip.Prefix
	limited  bool // only allow gets in
	open     []string
	password func(ctx context.Context, got string) bool
	missing  string // why no password can work yet
}

// gateCode is a one-time sign-in code the panel made for a host.
type gateCode struct {
	scope  string
	host   string
	signer string // the panel sign-in it stands for
	exp    time.Time
}

// on is the gate in front of one host. What it signs counts only there.
func (g gate) on(host string) gate {
	g.host, g.scope = host, g.scope+"@"+host
	return g
}

func (g gate) url(host string) string {
	if g.plain {
		return "http://" + host
	}
	return "https://" + host
}

// forwardAuth is Caddy's forward_auth directive in JSON: a 2xx answer
// lets the request through; anything else is returned to the visitor.
func forwardAuth(up, base string) map[string]any {
	return map[string]any{
		"handler":   "reverse_proxy",
		"upstreams": []any{map[string]any{"dial": up}},
		"rewrite":   map[string]any{"method": "GET", "uri": base + "/check"},
		"headers": map[string]any{"request": map[string]any{"set": map[string]any{
			"X-Forwarded-Method": []string{"{http.request.method}"},
			"X-Forwarded-Uri":    []string{"{http.request.uri}"},
		}}},
		"handle_response": []any{map[string]any{
			"match":  map[string]any{"status_code": []int{2}},
			"routes": []any{map[string]any{"handle": []any{map[string]any{"handler": "vars"}}}},
		}},
	}
}

func reverseProxy(up string) map[string]any {
	return map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": up}}}
}

// gateRoute sends a host's gatePath to passifyd.
func gateRoute(r proxy.Route, up string) proxy.Route {
	return proxy.Route{Host: r.Host, Paths: []string{gatePath}, TLS: r.TLS, Generated: r.Generated,
		ServiceID: PreviewRouteID, First: true, Upstream: up, Handle: reverseProxy(up)}
}

func hostOnly(h string) string {
	if x, _, err := net.SplitHostPort(h); err == nil {
		h = x
	}
	return strings.ToLower(h)
}

// passes is the whole decision for one request; the string is why not:
// "address" or "signin".
func (s *Server) passes(r *http.Request, g gate, uri string) (bool, string) {
	if openPath(g.open, uri) || g.service != "" && s.validGateCookie(r, probeCookie, probeScope(g.service, g.host)) {
		return true, ""
	}
	if !s.allowed(r, g) {
		return false, "address"
	}
	if g.mode == "" || g.mode != spec.AccessSignin && s.validGateCookie(r, g.cookie, g.scope) {
		return true, ""
	}
	if g.mode == spec.AccessSignin && s.validSigninCookie(r, g) {
		return true, ""
	}
	return false, "signin"
}

func (s *Server) allowed(r *http.Request, g gate) bool {
	if !g.limited {
		return true
	}
	ip, err := netip.ParseAddr(s.clientIP(r))
	if err != nil {
		return false
	}
	ip = ip.Unmap().WithZone("")
	for _, p := range g.allow {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// openPath reports whether a request's raw URI is under one of the paths
// that need no protection. Apps and frameworks read odd paths differently
// (dots, encoded slashes, backslashes), so one that could mean another
// place counts as protected.
func openPath(open []string, uri string) bool {
	p, _, _ := strings.Cut(uri, "?")
	low := strings.ToLower(p)
	for _, bad := range []string{"..", "/./", "//", "\\", ";", "%2e", "%2f", "%5c", "%25", "%3b", "%00", "#"} {
		if strings.Contains(low, bad) {
			return false
		}
	}
	for _, o := range open {
		if p == o || strings.HasPrefix(p, o+"/") {
			return true
		}
	}
	return false
}

func (s *Server) gateCheck(w http.ResponseWriter, r *http.Request, g gate, host string) {
	uri := r.Header.Get("X-Forwarded-Uri")
	ok, why := s.passes(r, g, uri)
	if ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if why == "address" {
		http.Error(w, "This "+g.what+" is only open to certain addresses, and yours isn't one of them.", http.StatusForbidden)
		return
	}
	if !localPath(uri) {
		uri = "/"
	}
	if m := r.Header.Get("X-Forwarded-Method"); m != "" && m != http.MethodGet && m != http.MethodHead {
		http.Error(w, "This "+g.what+" needs you to sign in first: open it in a browser.", http.StatusUnauthorized)
		return
	}
	if g.mode != spec.AccessSignin {
		http.Redirect(w, r, g.url(host)+g.base+"/auth?return="+url.QueryEscape(uri), http.StatusFound)
		return
	}
	panel := s.eng.PanelHost(r.Context())
	if panel == "" {
		http.Error(w, "This "+g.what+" is protected by Passify sign-in, but the panel has no domain to sign in at. Set one in Settings, or protect it with a password instead.", http.StatusUnauthorized)
		return
	}
	q := url.Values{"host": {host}, "return": {uri}}
	if g.service != "" {
		q.Set("service", g.service)
	}
	http.Redirect(w, r, "https://"+panel+"/api/v1/previews/signin?"+q.Encode(), http.StatusFound)
}

func (s *Server) gateAuth(w http.ResponseWriter, r *http.Request, g gate, host string) {
	if !s.allowed(r, g) {
		http.Error(w, "This "+g.what+" is only open to certain addresses, and yours isn't one of them.", http.StatusForbidden)
		return
	}
	ret := r.URL.Query().Get("return")
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		ret = r.PostFormValue("return")
	}
	if !localPath(ret) {
		ret = "/"
	}
	if code := r.URL.Query().Get("code"); code != "" {
		s.previews.mu.Lock()
		c, ok := s.previews.codes[code]
		delete(s.previews.codes, code)
		s.previews.mu.Unlock()
		if !ok || time.Now().After(c.exp) || c.scope != g.scope || c.host != host || g.mode != spec.AccessSignin {
			http.Error(w, "This sign-in link expired. Open the "+g.what+" again.", http.StatusUnauthorized)
			return
		}
		g.scope += signerMark + c.signer
		s.setGateCookie(w, g)
		http.Redirect(w, r, ret, http.StatusFound)
		return
	}
	if g.mode != spec.AccessPassword {
		http.Redirect(w, r, ret, http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	title := strings.ToUpper(g.what[:1]) + g.what[1:]
	if g.missing != "" {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, previewPage, title, `<h1>This `+g.what+` is private</h1><p>`+html.EscapeString(g.missing)+`</p>`)
		return
	}
	msg := ""
	if r.Method == http.MethodPost {
		key := g.what + ":" + g.service + ":" + guessKey(s.clientIP(r))
		if wait := s.limit.take(key); wait > 0 {
			http.Error(w, "Too many wrong passwords. Try again in a minute.", http.StatusTooManyRequests)
			return
		}
		if g.password(r.Context(), r.PostFormValue("password")) {
			s.limit.record(key, true)
			s.setGateCookie(w, g)
			http.Redirect(w, r, ret, http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		msg = `<p class="err">That's not the password.</p>`
	}
	fmt.Fprintf(w, previewPage, title, `<h1>This `+g.what+` is private</h1><p>Enter the `+g.what+` password to continue.</p>`+msg+
		`<form method="post" action="`+g.base+`/auth"><input type="hidden" name="return" value="`+html.EscapeString(ret)+`">`+
		`<input type="password" name="password" autofocus autocomplete="current-password" placeholder="Password">`+
		`<button type="submit">Continue</button></form>`)
}

// previewSignin runs on the panel's host: a signed-in person gets a
// one-time code for the preview or protected domain; anyone else signs in
// first.
func (s *Server) previewSignin(w http.ResponseWriter, r *http.Request) error {
	host := hostOnly(r.URL.Query().Get("host"))
	ret := r.URL.Query().Get("return")
	if !localPath(ret) {
		ret = "/"
	}
	var g gate
	if id := r.URL.Query().Get("service"); id != "" {
		var ok bool
		if g, ok = s.accessGate(host, id); !ok {
			return errf(404, "not_found", "", "%s is not a protected domain", host)
		}
	} else {
		ph, ok := s.previewHostInfo(host)
		if !ok {
			return errf(404, "not_found", "", "%s is not a preview", host)
		}
		g = s.previewGate(r.Context(), ph).on(host)
	}
	signer, ok := s.signer(r)
	if !ok {
		http.Redirect(w, r, "/preview-signin?"+r.URL.RawQuery, http.StatusFound)
		return nil
	}
	code := randomString(24)
	s.previews.mu.Lock()
	for k, c := range s.previews.codes {
		if time.Now().After(c.exp) {
			delete(s.previews.codes, k)
		}
	}
	s.previews.codes[code] = gateCode{scope: g.scope, host: host, signer: signer, exp: time.Now().Add(time.Minute)}
	s.previews.mu.Unlock()
	q := url.Values{"code": {code}, "return": {ret}}
	http.Redirect(w, r, g.url(host)+g.base+"/auth?"+q.Encode(), http.StatusFound)
	return nil
}

// ---- cookies ----

// cookieKey signs the cookies; nil when it can't be read or saved, and
// then nothing is signed or accepted.
func (s *Server) cookieKey(ctx context.Context) []byte {
	s.previews.cookieMu.Lock()
	defer s.previews.cookieMu.Unlock()
	if s.previews.key != nil {
		return s.previews.key
	}
	b, err := s.st.Setting(ctx, keyCookieKey)
	if errors.Is(err, store.ErrNotFound) || err == nil && len(b) < 32 {
		b = make([]byte, 32)
		_, _ = rand.Read(b)
		if err := s.st.SetSetting(ctx, keyCookieKey, b); err != nil {
			return nil
		}
	} else if err != nil {
		return nil
	}
	s.previews.key = b
	return b
}

// gateToken is a signed "scope until exp".
func (s *Server) gateToken(ctx context.Context, scope string, exp time.Time) string {
	key := s.cookieKey(ctx)
	if key == nil {
		return ""
	}
	payload := scope + "|" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) setGateCookie(w http.ResponseWriter, g gate) {
	exp := time.Now().Add(gateDays)
	http.SetCookie(w, &http.Cookie{Name: g.cookie, Value: s.gateToken(context.Background(), g.scope, exp), Path: "/",
		Expires: exp, Secure: !g.plain, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (s *Server) validGateCookie(r *http.Request, name, scope string) bool {
	// Every cookie of the name counts: an app on a parent domain can set
	// one of its own that comes first.
	for _, c := range r.CookiesNamed(name) {
		if s.validGateToken(r.Context(), c.Value, scope) {
			return true
		}
	}
	return false
}

// signerMark separates a gate's scope from the panel sign-in behind it.
const signerMark = "@@"

// validSigninCookie accepts a cookie as long as the panel sign-in it came
// from counts: signing out there, or losing access, ends it here too.
func (s *Server) validSigninCookie(r *http.Request, g gate) bool {
	for _, c := range r.CookiesNamed(g.cookie) {
		scope, ok := s.gateTokenScope(r.Context(), c.Value)
		if !ok {
			continue
		}
		if signer, ok := strings.CutPrefix(scope, g.scope+signerMark); ok && s.stillSigned(r.Context(), signer) {
			return true
		}
	}
	return false
}

func (s *Server) validGateToken(ctx context.Context, token, scope string) bool {
	got, ok := s.gateTokenScope(ctx, token)
	return ok && got == scope
}

// gateTokenScope is what a token was signed for, if it is ours and hasn't
// expired.
func (s *Server) gateTokenScope(ctx context.Context, token string) (string, bool) {
	p64, sig, ok := strings.Cut(token, ".")
	if !ok {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return "", false
	}
	key := s.cookieKey(ctx)
	if key == nil {
		return "", false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return "", false
	}
	i := strings.LastIndexByte(string(payload), '|')
	if i < 0 {
		return "", false
	}
	exp, err := strconv.ParseInt(string(payload[i+1:]), 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return "", false
	}
	return string(payload[:i]), true
}
