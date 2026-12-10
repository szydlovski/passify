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
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Route sends Host (+ path prefixes) to Upstream ("container:port").
type Route struct {
	Host      string   `json:"host"`
	Paths     []string `json:"paths,omitempty"`
	Upstream  string   `json:"upstream"`
	TLS       bool     `json:"tls"`
	ServiceID string   `json:"serviceId"`
	// Stopped routes answer 503 instead of proxying, so a stopped service
	// says so instead of looking like a broken one.
	Stopped bool `json:"stopped,omitempty"`
	// Edge routes sit behind Cloudflare (the tunnel), which serves HTTPS:
	// the upstream is told the visitor used https.
	Edge bool `json:"edge,omitempty"`
}

type Config struct {
	AdminURL  string // where the daemon reaches Caddy, e.g. http://127.0.0.1:2019
	HTTPPort  int
	HTTPSPort int
	ACMEEmail string
}

type Caddy struct {
	cfg    Config
	client *http.Client

	mu      sync.Mutex
	trusted []string // CIDRs whose X-Forwarded-For Caddy keeps (cloudflared)
}

// SetTrustedProxies names the peers (CIDRs) that may tell Caddy the real
// client address in X-Forwarded-For: the tunnel agent, which forwards
// Cloudflare's. Anyone else's X-Forwarded-For is replaced by Caddy.
func (c *Caddy) SetTrustedProxies(cidrs []string) {
	c.mu.Lock()
	c.trusted = append([]string(nil), cidrs...)
	c.mu.Unlock()
}

func New(cfg Config) *Caddy {
	return &Caddy{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}}
}

// Render builds the Caddy config document for routes.
func (c *Caddy) Render(routes []Route) map[string]any {
	rs := append([]Route(nil), routes...)
	// Within a host, the most specific path prefix must match first.
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Host != rs[j].Host {
			return rs[i].Host < rs[j].Host
		}
		return specificity(rs[i]) > specificity(rs[j])
	})
	var tlsRoutes, plainRoutes []any
	for _, r := range rs {
		m := map[string]any{"host": []string{r.Host}}
		if ps := pathMatchers(r.Paths); len(ps) > 0 {
			m["path"] = ps
		}
		handler := map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": r.Upstream}}}
		if r.Edge {
			handler["headers"] = map[string]any{"request": map[string]any{"set": map[string]any{"X-Forwarded-Proto": []string{"https"}}}}
		}
		if r.Stopped {
			handler = staticResponse(503, "This service is stopped.\n")
		}
		route := map[string]any{"match": []any{m}, "handle": []any{handler}, "terminal": true}
		if r.TLS {
			tlsRoutes = append(tlsRoutes, route)
		} else {
			plainRoutes = append(plainRoutes, route)
		}
	}
	// Without a fallback Caddy answers unmatched requests with an empty 200,
	// which looks like success.
	fallback := map[string]any{"handle": []any{staticResponse(404, "No service is routed here.\n")}}
	plain := map[string]any{"listen": []string{fmt.Sprintf(":%d", c.cfg.HTTPPort)}, "routes": append(plainRoutes, fallback)}
	c.mu.Lock()
	if len(c.trusted) > 0 {
		// Tunnel traffic arrives from cloudflared over plain HTTP: keep the
		// visitor's address it forwards, so upstreams see who connected.
		plain["trusted_proxies"] = map[string]any{"source": "static", "ranges": append([]string(nil), c.trusted...)}
	}
	c.mu.Unlock()
	servers := map[string]any{
		// Caddy adds HTTP→HTTPS redirects for TLS hosts to this server itself.
		"http": plain,
	}
	if len(tlsRoutes) > 0 {
		servers["https"] = map[string]any{"listen": []string{fmt.Sprintf(":%d", c.cfg.HTTPSPort)}, "routes": append(tlsRoutes, fallback)}
	}
	httpApp := map[string]any{"http_port": c.cfg.HTTPPort, "https_port": c.cfg.HTTPSPort, "servers": servers}
	doc := map[string]any{
		"admin": map[string]any{"listen": "0.0.0.0:2019", "origins": []string{"localhost:2019", "127.0.0.1:2019", "passify-caddy:2019"}},
		"apps":  map[string]any{"http": httpApp},
	}
	if c.cfg.ACMEEmail != "" {
		doc["apps"].(map[string]any)["tls"] = map[string]any{"automation": map[string]any{"policies": []any{
			map[string]any{"issuers": []any{map[string]any{"module": "acme", "email": c.cfg.ACMEEmail}}},
		}}}
	}
	return doc
}

func specificity(r Route) int {
	best := 0
	for _, p := range r.Paths {
		if p != "/" && len(p) > best {
			best = len(p)
		}
	}
	return best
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
// error the old config keeps serving.
func (c *Caddy) Load(ctx context.Context, routes []Route) error {
	body, err := json.Marshal(c.Render(routes))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.AdminURL+"/load", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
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
