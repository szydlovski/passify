package api

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/engine"
	"passify/internal/proxy"
	"passify/internal/store"
)

// Previews sit behind protection and wake on demand, both through
// passifyd: the proxy asks /__passify/check on the preview's own host
// before every request (forward auth, see gate.go), and sends a sleeping
// preview's traffic to passifyd, which starts it and shows a short "waking
// up" page.

const (
	previewCookie = "passify_preview"
	keyCookieKey  = "previews.cookieKey"
	previewPath   = gatePath
)

// PreviewRouteID marks the routes that send /__passify on previews and
// protected domains to passifyd.
const PreviewRouteID = "passify-preview"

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
	if err == nil && len(envs) == 0 {
		s.setPreviewHosts(nil)
		return routes
	}
	byEnv := map[string]store.Environment{}
	byService := map[string]store.Environment{}
	cfgs := map[string]PreviewSettings{}
	if err == nil {
		var svcs []store.Service
		svcs, err = s.st.Services(ctx, store.ServiceFilter{})
		for _, e := range envs {
			byEnv[e.ID] = e
		}
		for _, v := range svcs {
			if e, ok := byEnv[v.EnvID]; ok {
				byService[v.ID] = e
			}
		}
	}
	for _, e := range envs {
		if _, ok := cfgs[e.ProjectID]; !ok && err == nil {
			cfgs[e.ProjectID], err = s.previewSettings(ctx, e.ProjectID)
		}
	}
	if err != nil {
		// Which hosts are previews, or how they are protected, can't be
		// told: shut what might be one. Previews only have generated
		// hosts. The next sync, a minute later at most, puts it right.
		s.log.Warn("read previews", "err", err)
		platform := s.eng.PlatformDomain(ctx)
		for i := range routes {
			_, known := byService[routes[i].ServiceID]
			if known || len(byService) == 0 && (routes[i].Generated || engine.UnderPlatform(routes[i].Host, platform)) {
				routes[i].Handle = proxy.Refuse()
			}
		}
		return routes
	}
	up := s.eng.ProxyUpstream()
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
		protected := cfg.Protection == "signin" || cfg.Protection == "password"
		if up == "" {
			// passifyd can't be reached by the proxy: no waking, and a
			// protected preview stays shut.
			if protected {
				r.Handle = proxy.Refuse()
			}
			continue
		}
		if ph.asleep {
			r.Handle = reverseProxy(up)
		}
		if protected {
			r.Before = []map[string]any{forwardAuth(up, previewPath)}
		}
		if _, seen := hosts[r.Host]; !seen {
			extra = append(extra, gateRoute(*r, up))
		}
		hosts[r.Host] = ph
	}
	s.setPreviewHosts(hosts)
	return append(routes, extra...)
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
	s.previews.mu.Lock()
	defer s.previews.mu.Unlock()
	ph, ok := s.previews.hosts[hostOnly(host)]
	return ph, ok
}

// previewFront answers requests the proxy sends for preview hosts.
func (s *Server) previewFront(w http.ResponseWriter, r *http.Request, ph previewHost) {
	host := hostOnly(r.Host)
	w.Header().Set("Cache-Control", "no-store")
	switch r.URL.Path {
	case previewPath + "/check":
		s.gateCheck(w, r, s.previewGate(r.Context(), ph).on(host), host)
	case previewPath + "/auth":
		s.gateAuth(w, r, s.previewGate(r.Context(), ph).on(host), host)
	default:
		s.previewWaking(w, r, ph)
	}
}

// previewGate is the protection a project set for its previews; cookies
// are good for one preview environment.
func (s *Server) previewGate(ctx context.Context, ph previewHost) gate {
	cfg, err := s.previewSettings(ctx, ph.projectID)
	g := gate{base: previewPath, cookie: previewCookie, what: "preview",
		scope:    strings.Join([]string{"preview", ph.envID, ph.protection}, ":"),
		password: func(_ context.Context, got string) bool { return err == nil && cfg.passwordOK(got) }}
	if ph.protection == "signin" || ph.protection == "password" {
		g.mode = ph.protection
	}
	if g.mode == "password" {
		// A new password ends the sign-ins with the old one.
		g.scope += ":" + hashSecret(cfg.PasswordHash + "|" + cfg.Password)[:16]
	}
	if err != nil {
		g.scope = "unknown:" + randomString(16) // nobody is signed in to it
	}
	return g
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

// passwordOK checks a visitor's preview password against the stored hash
// (or the plain password settings from before 1.0.4 kept).
func (c PreviewSettings) passwordOK(got string) bool {
	if c.PasswordHash != "" {
		return bcrypt.CompareHashAndPassword([]byte(c.PasswordHash), []byte(got)) == nil
	}
	return c.Password != "" && subtle.ConstantTimeCompare([]byte(got), []byte(c.Password)) == 1
}
