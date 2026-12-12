package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/proxy"
	"passify/internal/store"
)

// Previews sit behind protection and wake on demand, both through
// passifyd: the proxy asks /__passify/check on the preview's own host
// before every request (forward auth), and sends a sleeping preview's
// traffic to passifyd, which starts it and shows a short "waking up" page.
//
// Panel sign-in can't use the panel's cookie (it belongs to the panel's
// host and must never reach apps), so the panel hands the preview host a
// one-time code, and the preview host sets a cookie of its own.

const (
	previewCookie = "passify_preview"
	keyCookieKey  = "previews.cookieKey"
	previewPath   = "/__passify"
)

// PreviewRouteID marks the routes that send /__passify on preview hosts
// to passifyd.
const PreviewRouteID = "passify-preview"

type previewCode struct {
	envID string
	host  string
	exp   time.Time
}

// previewHost is what the routes say about one preview host.
type previewHost struct {
	envID      string
	projectID  string
	protection string
	asleep     bool
}

// previewRoutes adjusts the routes of preview environments: access logs
// (idle detection), protection, and waking when asleep.
func (s *Server) previewRoutes(ctx context.Context, routes []proxy.Route) []proxy.Route {
	envs, err := s.st.Previews(ctx)
	if err != nil || len(envs) == 0 {
		s.setPreviewHosts(nil)
		return routes
	}
	up := s.eng.ProxyUpstream()
	byService := map[string]store.Environment{}
	cfgs := map[string]PreviewSettings{}
	for _, e := range envs {
		svcs, err := s.st.Services(ctx, store.ServiceFilter{EnvID: e.ID})
		if err != nil {
			continue
		}
		for _, v := range svcs {
			byService[v.ID] = e
		}
		if _, ok := cfgs[e.ProjectID]; !ok {
			cfgs[e.ProjectID], _ = s.previewSettings(ctx, e.ProjectID)
		}
	}
	hosts := map[string]previewHost{}
	var extra []proxy.Route
	for i := range routes {
		r := &routes[i]
		e, ok := byService[r.ServiceID]
		if !ok {
			continue
		}
		cfg := cfgs[e.ProjectID]
		ph := previewHost{envID: e.ID, projectID: e.ProjectID, protection: cfg.Protection,
			asleep: e.Preview.State == "sleeping" || e.Preview.State == "waking"}
		r.AccessLog = true
		if up == "" {
			continue // passifyd can't be reached by the proxy: no waking or protection
		}
		if ph.asleep {
			r.Handle = reverseProxy(up)
		}
		if cfg.Protection == "signin" || cfg.Protection == "password" {
			r.Before = []map[string]any{forwardAuth(up)}
		}
		if _, seen := hosts[r.Host]; !seen {
			extra = append(extra, proxy.Route{Host: r.Host, Paths: []string{previewPath}, TLS: r.TLS, Generated: r.Generated,
				ServiceID: PreviewRouteID, Upstream: up, Handle: reverseProxy(up)})
		}
		hosts[r.Host] = ph
	}
	s.setPreviewHosts(hosts)
	return append(routes, extra...)
}

func reverseProxy(up string) map[string]any {
	return map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": up}}}
}

// forwardAuth is Caddy's forward_auth directive in JSON: a 2xx answer
// lets the request through; anything else is returned to the visitor.
func forwardAuth(up string) map[string]any {
	return map[string]any{
		"handler":   "reverse_proxy",
		"upstreams": []any{map[string]any{"dial": up}},
		"rewrite":   map[string]any{"method": "GET", "uri": previewPath + "/check"},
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

func (s *Server) setPreviewHosts(h map[string]previewHost) {
	if s.previews == nil {
		return
	}
	s.previews.mu.Lock()
	s.previews.hosts = h
	s.previews.mu.Unlock()
}

func (s *Server) previewHostInfo(host string) (previewHost, bool) {
	if s.previews == nil {
		return previewHost{}, false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	s.previews.mu.Lock()
	defer s.previews.mu.Unlock()
	ph, ok := s.previews.hosts[strings.ToLower(host)]
	return ph, ok
}

// previewFront answers requests the proxy sends for preview hosts.
func (s *Server) previewFront(w http.ResponseWriter, r *http.Request, ph previewHost) {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.URL.Path {
	case previewPath + "/check":
		s.previewCheck(w, r, ph, host)
	case previewPath + "/auth":
		s.previewAuth(w, r, ph, host)
	default:
		s.previewWaking(w, r, ph)
	}
}

func (s *Server) previewCheck(w http.ResponseWriter, r *http.Request, ph previewHost, host string) {
	if ph.protection != "signin" && ph.protection != "password" {
		w.WriteHeader(204)
		return
	}
	if s.validPreviewCookie(r, ph.envID) {
		w.WriteHeader(204)
		return
	}
	uri := r.Header.Get("X-Forwarded-Uri")
	if !localPath(uri) {
		uri = "/"
	}
	if m := r.Header.Get("X-Forwarded-Method"); m != "" && m != http.MethodGet && m != http.MethodHead {
		http.Error(w, "This preview needs you to sign in first: open it in a browser.", http.StatusUnauthorized)
		return
	}
	if ph.protection == "password" {
		http.Redirect(w, r, "https://"+host+previewPath+"/auth?return="+url.QueryEscape(uri), http.StatusFound)
		return
	}
	panel := s.eng.PanelHost(r.Context())
	if panel == "" {
		http.Error(w, "This preview is protected by Passify sign-in, but the panel has no domain to sign in at. Set one in Settings, or switch the project's previews to a password.", http.StatusUnauthorized)
		return
	}
	q := url.Values{"host": {host}, "return": {uri}}
	http.Redirect(w, r, "https://"+panel+"/api/v1/previews/signin?"+q.Encode(), http.StatusFound)
}

func (s *Server) previewAuth(w http.ResponseWriter, r *http.Request, ph previewHost, host string) {
	ret := r.URL.Query().Get("return")
	if r.Method == http.MethodPost {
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
		if !ok || time.Now().After(c.exp) || c.envID != ph.envID || c.host != host {
			http.Error(w, "This sign-in link expired. Open the preview again.", http.StatusUnauthorized)
			return
		}
		s.setPreviewCookie(w, ph.envID)
		http.Redirect(w, r, ret, http.StatusFound)
		return
	}
	if ph.protection != "password" {
		http.Redirect(w, r, ret, http.StatusFound)
		return
	}
	wrong := false
	if r.Method == http.MethodPost {
		key := "preview:" + s.clientIP(r)
		if wait := s.limit.wait(key); wait > 0 {
			http.Error(w, "Too many wrong passwords. Try again in a minute.", http.StatusTooManyRequests)
			return
		}
		cfg, err := s.previewSettings(r.Context(), ph.projectID)
		if err == nil && cfg.passwordOK(r.PostFormValue("password")) {
			s.limit.record(key, true)
			s.setPreviewCookie(w, ph.envID)
			http.Redirect(w, r, ret, http.StatusSeeOther)
			return
		}
		s.limit.record(key, false)
		wrong = true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if wrong {
		w.WriteHeader(http.StatusUnauthorized)
	}
	msg := ""
	if wrong {
		msg = `<p class="err">That's not the password.</p>`
	}
	fmt.Fprintf(w, previewPage, "Preview", `<h1>This preview is private</h1><p>Enter the preview password to continue.</p>`+msg+
		`<form method="post" action="`+previewPath+`/auth"><input type="hidden" name="return" value="`+html.EscapeString(ret)+`">`+
		`<input type="password" name="password" autofocus autocomplete="current-password" placeholder="Password">`+
		`<button type="submit">Continue</button></form>`)
}

func (s *Server) previewWaking(w http.ResponseWriter, r *http.Request, ph previewHost) {
	if ph.asleep {
		s.wakePreview(ph.envID, "a visitor")
	}
	w.Header().Set("Retry-After", "5")
	accept := r.Header.Get("Accept")
	if r.Method != http.MethodGet || !strings.Contains(accept, "text/html") {
		http.Error(w, "This preview is waking up; try again in a few seconds.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprintf(w, previewPage, "Waking up…",
		`<meta http-equiv="refresh" content="4"><div class="spin"></div><h1>Waking up this preview</h1>`+
			`<p>It was asleep after a while without visitors. This page reloads by itself once it's running, usually in under a minute.</p>`)
}

const previewPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s · Passify</title><style>
body{font-family:system-ui,-apple-system,sans-serif;background:#0f1115;color:#e6e8ee;display:flex;min-height:100vh;align-items:center;justify-content:center;margin:0}
main{max-width:380px;padding:32px;text-align:center}h1{font-size:20px;margin:16px 0 8px}p{color:#a0a6b4;line-height:1.5}
input{width:100%%;box-sizing:border-box;padding:10px 12px;border-radius:8px;border:1px solid #2c313c;background:#171a21;color:#e6e8ee;font-size:15px;margin:8px 0}
button{width:100%%;padding:10px;border-radius:8px;border:0;background:#6d5efc;color:#fff;font-size:15px;cursor:pointer}
.err{color:#ff7b72}.spin{width:28px;height:28px;margin:0 auto;border:3px solid #2c313c;border-top-color:#6d5efc;border-radius:50%%;animation:s 1s linear infinite}
@keyframes s{to{transform:rotate(360deg)}}</style></head><body><main>%s</main></body></html>`

// previewSignin runs on the panel's host: a signed-in person gets a
// one-time code for the preview host; anyone else signs in first.
func (s *Server) previewSignin(w http.ResponseWriter, r *http.Request) error {
	host := strings.ToLower(r.URL.Query().Get("host"))
	ret := r.URL.Query().Get("return")
	if !localPath(ret) {
		ret = "/"
	}
	ph, ok := s.previewHostInfo(host)
	if !ok {
		return errf(404, "not_found", "", "%s is not a preview", host)
	}
	if _, ok := s.identify(r, false); !ok {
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
	s.previews.codes[code] = previewCode{envID: ph.envID, host: host, exp: time.Now().Add(time.Minute)}
	s.previews.mu.Unlock()
	q := url.Values{"code": {code}, "return": {ret}}
	http.Redirect(w, r, "https://"+host+previewPath+"/auth?"+q.Encode(), http.StatusFound)
	return nil
}

func (s *Server) cookieKey(ctx context.Context) []byte {
	s.previews.cookieMu.Lock()
	defer s.previews.cookieMu.Unlock()
	if s.previews.key != nil {
		return s.previews.key
	}
	b, err := s.st.Setting(ctx, keyCookieKey)
	if errors.Is(err, store.ErrNotFound) || len(b) < 32 {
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

func (s *Server) previewToken(ctx context.Context, envID string, exp time.Time) string {
	payload := envID + "|" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, s.cookieKey(ctx))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) setPreviewCookie(w http.ResponseWriter, envID string) {
	exp := time.Now().Add(7 * 24 * time.Hour)
	http.SetCookie(w, &http.Cookie{Name: previewCookie, Value: s.previewToken(context.Background(), envID, exp), Path: "/",
		Expires: exp, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (s *Server) validPreviewCookie(r *http.Request, envID string) bool {
	c, err := r.Cookie(previewCookie)
	if err != nil {
		return false
	}
	p64, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.cookieKey(r.Context()))
	mac.Write(payload)
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return false
	}
	id, expS, _ := strings.Cut(string(payload), "|")
	exp, err := strconv.ParseInt(expS, 10, 64)
	return err == nil && id == envID && time.Now().Unix() < exp
}

// passwordOK checks a visitor's preview password against the stored hash
// (or the plain password settings from before 1.0.4 kept).
func (c PreviewSettings) passwordOK(got string) bool {
	if c.PasswordHash != "" {
		return bcrypt.CompareHashAndPassword([]byte(c.PasswordHash), []byte(got)) == nil
	}
	return c.Password != "" && subtle.ConstantTimeCompare([]byte(got), []byte(c.Password)) == 1
}
