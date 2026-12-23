// Package proxy renders the whole routing table into a Caddy JSON config
// and loads it through Caddy's admin API. The config is always regenerated
// from scratch, so applying it twice is the same as applying it once.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Route sends Host (+ path prefixes) to Upstream ("container:port").
type Route struct {
	Host     string   `json:"host"`
	Paths    []string `json:"paths,omitempty"`
	Upstream string   `json:"upstream"`
	// UpstreamHost is the host name the upstream is asked for, when it isn't
	// the visitor's (a shared bucket's files).
	UpstreamHost string `json:"upstreamHost,omitempty"`
	TLS          bool   `json:"tls"`
	ServiceID    string `json:"serviceId"`
	// Stopped routes answer 503 instead of proxying, so a stopped service
	// says so instead of looking like a broken one.
	Stopped bool `json:"stopped,omitempty"`
	// Edge routes sit behind Cloudflare (the tunnel), which serves HTTPS:
	// the upstream is told the visitor used https.
	Edge bool `json:"edge,omitempty"`
	// Generated hosts live under the platform domain (no DNS work).
	Generated bool `json:"generated,omitempty"`
	// Handlers run before the reverse proxy: preview protection.
	Before []map[string]any `json:"-"`
	// Handle replaces the reverse proxy (an asleep preview's waker).
	Handle map[string]any `json:"-"`
	// Static serves a static site's files instead of proxying.
	Static *StaticSite `json:"static,omitempty"`
	// First goes before every other route of its host, whatever their paths:
	// Passify's own pages and the panel, which no service may answer for.
	First bool `json:"-"`
	// AccessLog logs requests to this host (previews: idle detection).
	AccessLog bool `json:"-"`
	// Redirect answers with another address instead of the service.
	Redirect *Redirect `json:"redirect,omitempty"`
	// Guard is who may use the route; nil is everyone.
	Guard *Guard `json:"guard,omitempty"`
	// Headers are set on every response but Passify's own pages.
	Headers map[string]string `json:"headers,omitempty"`
	// HideCookies keeps the cookies Passify itself sets on this host from
	// the service.
	HideCookies bool `json:"-"`
	// Uptime is what Passify's uptime check asks this route for.
	Uptime *Uptime `json:"-"`
}

// PEMCert is a certificate Passify obtained itself (the platform
// domain's wildcard) and hands to Caddy instead of letting it issue one.
type PEMCert struct {
	Cert  string
	Key   string
	Names []string // the names it covers, e.g. *.passify.example.com
}

// Covers reports whether the certificate is valid for host.
func (c PEMCert) Covers(host string) bool {
	for _, n := range c.Names {
		if strings.EqualFold(n, host) {
			return true
		}
		if rest, ok := strings.CutPrefix(n, "*."); ok {
			if i := strings.IndexByte(host, '.'); i > 0 && strings.EqualFold(host[i+1:], rest) {
				return true
			}
		}
	}
	return false
}

type Config struct {
	// AdminSocket is the host path of Caddy's admin socket. Caddy's admin
	// API can rewrite every route, so it is never on a network: apps share
	// the edge network with Caddy and could otherwise reach it.
	AdminSocket string
	// AdminURL replaces the socket with a TCP address (Docker Desktop,
	// where a bind-mounted socket can't cross the VM). Anything on Caddy's
	// networks can then reach the admin API: development only.
	AdminURL  string
	HTTPPort  int
	HTTPSPort int
	ACMEEmail string
}

type Caddy struct {
	cfg    Config
	client *http.Client

	mu      sync.Mutex
	trusted []string // CIDRs whose X-Forwarded-For Caddy keeps (cloudflared)
	front   []string // the same, over HTTPS too: proxies the owner put in front
	certs   []PEMCert
}

// SetCertificates replaces the certificates Passify loads into Caddy.
// Hosts they cover are not issued certificates of their own.
func (c *Caddy) SetCertificates(certs []PEMCert) {
	c.mu.Lock()
	c.certs = append([]PEMCert(nil), certs...)
	c.mu.Unlock()
}

// SetTrustedProxies names the peers (CIDRs) that may tell Caddy the real
// client address in X-Forwarded-For: the tunnel agent, which forwards
// Cloudflare's. Anyone else's X-Forwarded-For is replaced by Caddy.
func (c *Caddy) SetTrustedProxies(cidrs []string) {
	c.mu.Lock()
	c.trusted = append([]string(nil), cidrs...)
	c.mu.Unlock()
}

// SetFrontProxies names the proxies someone runs in front of this one
// (PASSIFY_TRUSTED_PROXIES), whose X-Forwarded-* Caddy passes on.
func (c *Caddy) SetFrontProxies(cidrs []string) {
	c.mu.Lock()
	c.front = append([]string(nil), cidrs...)
	c.mu.Unlock()
}

// AdminSocketMount is where Caddy's container sees the admin socket's
// directory.
const AdminSocketMount = "/run/passify-admin"

const adminSocketName = "admin.sock"

// AdminSocketPath is the socket inside dir, the host directory mounted at
// AdminSocketMount.
func AdminSocketPath(dir string) string { return filepath.Join(dir, adminSocketName) }

func New(cfg Config) *Caddy {
	c := &Caddy{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}}
	if cfg.AdminURL == "" {
		sock := cfg.AdminSocket
		c.cfg.AdminURL = "http://caddy-admin"
		c.client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}
	}
	return c
}

// UsesSocket reports whether the admin API is reached over the socket.
func (c *Caddy) UsesSocket() bool {
	return c.cfg.AdminSocket != "" && c.cfg.AdminURL == "http://caddy-admin"
}

// adminConfig is the admin section of every config: a unix socket only
// the daemon's data directory exposes (0666 inside a 0700 directory), or,
// in TCP mode, the old listener.
func (c *Caddy) adminConfig() map[string]any {
	if c.UsesSocket() {
		return map[string]any{"listen": "unix/" + AdminSocketMount + "/" + adminSocketName + "|0666"}
	}
	return map[string]any{"listen": "0.0.0.0:2019", "origins": []string{"localhost:2019", "127.0.0.1:2019", "passify-caddy:2019"}}
}

// Render builds the Caddy config document for routes.
func (c *Caddy) Render(routes []Route) map[string]any {
	rs := onePathEach(routes)
	// The first match wins: a host by name before a wildcard that covers it
	// too (it may be protected or a redirect), and within a host the most
	// specific path prefix.
	wild := func(r Route) bool { return strings.HasPrefix(r.Host, "*") }
	sort.SliceStable(rs, func(i, j int) bool {
		if wild(rs[i]) != wild(rs[j]) {
			return wild(rs[j])
		}
		if rs[i].Host != rs[j].Host {
			return rs[i].Host < rs[j].Host
		}
		if rs[i].First != rs[j].First {
			return rs[i].First
		}
		return specificity(rs[i]) > specificity(rs[j])
	})
	var tlsRoutes, plainRoutes []any
	redirected := map[string]bool{}
	for i, r := range rs {
		if r.Edge && !redirected[r.Host] {
			// Behind the tunnel Caddy only sees plain HTTP, so it can't add
			// its usual HTTP→HTTPS redirect. cloudflared passes on how the
			// visitor connected (Cf-Visitor); send http visitors to https.
			redirected[r.Host] = true
			plainRoutes = append(plainRoutes, map[string]any{
				"match": []any{map[string]any{
					"host":   []string{r.Host},
					"header": map[string]any{"Cf-Visitor": []string{`*"scheme":"http"*`}},
				}},
				"handle":   []any{toHTTPS()},
				"terminal": true,
			})
		}
		m := map[string]any{"host": []string{r.Host}}
		if ps := pathMatchers(r.Paths); len(ps) > 0 {
			m["path"] = ps
		}
		handler := map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": r.Upstream}},
			"stream_close_delay": streamCloseDelay}
		set := map[string]any{}
		if r.Edge {
			set["X-Forwarded-Proto"] = []string{"https"}
		}
		if r.UpstreamHost != "" {
			set["Host"] = []string{r.UpstreamHost}
		}
		if len(set) > 0 {
			handler["headers"] = map[string]any{"request": map[string]any{"set": set}}
		}
		switch {
		case r.Guard != nil && len(r.Before) == 0:
			handler = Refuse()
		case r.Redirect != nil:
			handler = r.Redirect.handler()
		case r.Handle != nil:
			handler = r.Handle
		case r.Stopped:
			handler = staticResponse(503, "This service is stopped.\n")
		case r.Static != nil:
			handler = r.Static.handler()
		}
		handlers := make([]any, 0, len(r.Before)+2)
		for _, b := range r.Before {
			handlers = append(handlers, b)
		}
		if r.HideCookies {
			handlers = append(handlers, hideCookies())
		}
		// After the check: a Cache-Control meant for the app must not make
		// browsers keep Passify's own redirect to the sign-in page.
		if len(r.Headers) > 0 && (r.Guard == nil || len(r.Before) > 0) {
			handlers = append(handlers, responseHeaders(r.Headers))
		}
		handlers = append(handlers, handler)
		route := map[string]any{"match": []any{m}, "handle": handlers, "terminal": true}
		if r.TLS {
			tlsRoutes = append(tlsRoutes, route)
		} else {
			plainRoutes = append(plainRoutes, route)
		}
		// After what the host serves over plain HTTP, and before any wildcard
		// that would answer for it. Caddy's own redirects come last, and only
		// exist while it gets some certificate itself.
		if i == len(rs)-1 || rs[i+1].Host != r.Host {
			if overTLS(rs, i) {
				plainRoutes = append(plainRoutes, map[string]any{
					"match": []any{map[string]any{"host": []string{r.Host}}}, "handle": []any{toHTTPS()}, "terminal": true})
			}
		}
	}
	// Without a fallback Caddy answers unmatched requests with an empty 200,
	// which looks like success. The 404 is bare (no body, no Server header)
	// so probing random hosts doesn't reveal what runs here.
	fallback := map[string]any{"handle": []any{
		map[string]any{"handler": "headers", "response": map[string]any{"delete": []string{"Server"}}},
		map[string]any{"handler": "static_response", "status_code": 404},
	}}
	plain := map[string]any{"listen": []string{fmt.Sprintf(":%d", c.cfg.HTTPPort)}, "routes": append(plainRoutes, fallback)}
	c.mu.Lock()
	certs := append([]PEMCert(nil), c.certs...)
	front := append([]string(nil), c.front...)
	if ranges := append(append([]string(nil), c.trusted...), front...); len(ranges) > 0 {
		// Tunnel traffic arrives from cloudflared over plain HTTP: keep the
		// visitor's address it forwards, so upstreams see who connected.
		plain["trusted_proxies"] = map[string]any{"source": "static", "ranges": ranges}
	}
	c.mu.Unlock()
	var automate []string
	servers := map[string]any{"http": plain}
	if len(tlsRoutes) > 0 {
		https := map[string]any{"listen": []string{fmt.Sprintf(":%d", c.cfg.HTTPSPort)}, "routes": append(tlsRoutes, fallback)}
		if len(front) > 0 {
			https["trusted_proxies"] = map[string]any{"source": "static", "ranges": front}
		}
		// Hosts a loaded certificate covers need no certificate of their own.
		var skip []string
		seen := map[string]bool{}
		for _, r := range rs {
			if !r.TLS || seen[r.Host] {
				continue
			}
			for _, ct := range certs {
				if ct.Covers(r.Host) {
					skip = append(skip, r.Host)
					seen[r.Host] = true
					break
				}
			}
		}
		automate = underWildcard(rs, seen)
		auto := map[string]any{"disable_redirects": true} // they are in plainRoutes
		if len(skip) > 0 {
			auto["skip_certificates"] = skip
		}
		https["automatic_https"] = auto
		servers["https"] = https
	}
	// Access logs only for hosts that ask (previews), so idle previews can
	// be told apart from busy ones.
	logged := map[string]string{}
	for _, r := range rs {
		if r.AccessLog {
			logged[r.Host] = "passify_access"
		}
	}
	if len(logged) > 0 {
		for _, srv := range servers {
			srv.(map[string]any)["logs"] = map[string]any{"logger_names": logged, "skip_unmapped_hosts": true}
		}
	}
	httpApp := map[string]any{"http_port": c.cfg.HTTPPort, "https_port": c.cfg.HTTPSPort, "servers": servers}
	doc := map[string]any{
		"admin": c.adminConfig(),
		"apps":  map[string]any{"http": httpApp},
	}
	tlsApp := map[string]any{}
	if c.cfg.ACMEEmail != "" {
		tlsApp["automation"] = map[string]any{"policies": []any{
			map[string]any{"issuers": []any{map[string]any{"module": "acme", "email": c.cfg.ACMEEmail}}},
		}}
	}
	certificates := map[string]any{}
	if len(automate) > 0 {
		certificates["automate"] = automate
	}
	if len(certs) > 0 {
		var pems []any
		for _, ct := range certs {
			pems = append(pems, map[string]any{"certificate": ct.Cert, "key": ct.Key, "tags": []string{"passify"}})
		}
		certificates["load_pem"] = pems
	}
	if len(certificates) > 0 {
		tlsApp["certificates"] = certificates
	}
	if len(tlsApp) > 0 {
		doc["apps"].(map[string]any)["tls"] = tlsApp
	}
	if len(logged) > 0 {
		doc["logging"] = map[string]any{"logs": map[string]any{
			"default":        map[string]any{"exclude": []string{"http.log.access.passify_access"}},
			"passify_access": map[string]any{"writer": map[string]any{"output": "stdout"}, "encoder": map[string]any{"format": "json"}, "include": []string{"http.log.access.passify_access"}},
		}}
	}
	return doc
}

// underWildcard lists the HTTPS hosts that a wildcard host of the same
// config covers and no loaded certificate does. Caddy would leave them to
// the wildcard's certificate, which it can't get over HTTP, so they are
// asked for by name.
func underWildcard(rs []Route, loaded map[string]bool) []string {
	wild := map[string]bool{}
	for _, r := range rs {
		if rest, ok := strings.CutPrefix(r.Host, "*."); ok && r.TLS {
			wild[rest] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range rs {
		_, parent, _ := strings.Cut(r.Host, ".")
		if r.TLS && !strings.HasPrefix(r.Host, "*") && wild[parent] && !loaded[r.Host] && !seen[r.Host] &&
			parent != "localhost" && !strings.HasSuffix(parent, ".localhost") {
			seen[r.Host] = true
			out = append(out, r.Host)
		}
	}
	return out
}

// streamCloseDelay is how long an open websocket outlives a new config.
// Caddy would close every one at once, whichever service the change is for.
// Those of a container that is replaced end with it.
const streamCloseDelay = "1h"

func toHTTPS() map[string]any {
	return map[string]any{
		"handler":     "static_response",
		"status_code": 308,
		"headers":     map[string]any{"Location": []string{"https://{http.request.host}{http.request.uri}"}},
	}
}

// overTLS reports whether the host whose last route is rs[i] serves
// anything over HTTPS.
func overTLS(rs []Route, i int) bool {
	for j := i; j >= 0 && rs[j].Host == rs[i].Host; j-- {
		if rs[j].TLS {
			return true
		}
	}
	return false
}

// onePathEach splits routes with several paths, so that each path is
// ordered by its own length.
func onePathEach(routes []Route) []Route {
	out := make([]Route, 0, len(routes))
	for _, r := range routes {
		if len(r.Paths) < 2 {
			out = append(out, r)
			continue
		}
		for _, p := range r.Paths {
			r.Paths = []string{p}
			out = append(out, r)
		}
	}
	return out
}

// specificity is the length of a route's path, as pathMatchers reads it.
func specificity(r Route) int {
	if m := pathMatchers(r.Paths); len(m) > 0 {
		return len(m[0])
	}
	return 0
}

// pathMatchers turns prefixes into Caddy matchers: "/api" matches "/api"
// and everything under "/api/". "/" (or none) matches everything.
func pathMatchers(paths []string) []string {
	var out []string
	for _, p := range paths {
		p = strings.TrimSuffix(p, "*")
		if p == "/" || p == "" {
			return nil
		}
		p = strings.TrimSuffix(p, "/")
		out = append(out, p, p+"/*")
	}
	return out
}

func staticResponse(code int, body string) map[string]any {
	return map[string]any{"handler": "static_response", "status_code": code, "body": body,
		"headers": map[string]any{"Content-Type": []string{"text/plain; charset=utf-8"}}}
}

// Load replaces Caddy's running config. Caddy applies it atomically: on
// error the old config keeps serving. The config it already runs changes
// nothing.
func (c *Caddy) Load(ctx context.Context, routes []Route) error {
	return c.load(ctx, routes, false)
}

// Reload is Load, but starts afresh even with the same config: Caddy lets go
// of the idle connections it kept to services.
func (c *Caddy) Reload(ctx context.Context, routes []Route) error {
	return c.load(ctx, routes, true)
}

func (c *Caddy) load(ctx context.Context, routes []Route, force bool) error {
	body, err := json.Marshal(c.Render(routes))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.AdminURL+"/load", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if force {
		req.Header.Set("Cache-Control", "must-revalidate")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("caddy admin: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("caddy rejected config (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Ready reports whether the admin API answers.
func (c *Caddy) Ready(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.AdminURL+"/config/", nil)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("caddy admin returned %d", resp.StatusCode)
	}
	return nil
}
