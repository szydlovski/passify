package engine

import (
	"context"
	"maps"
	"net"
	"slices"
	"strconv"

	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

// domainOptions puts what a domain sets besides its port on its route:
// redirect, protection and response headers.
func domainOptions(r proxy.Route, s store.Service, d spec.Domain) proxy.Route {
	if d.Redirect != nil {
		r.Redirect = &proxy.Redirect{URL: d.Redirect.URL(), Permanent: d.Redirect.Permanent}
	}
	if d.Platform() && d.Access == "" && s.Spec != nil {
		// The generated address is one more way to the same app: unless its
		// own access is set, it is as protected as the other domains.
		r.Guard = guard(d.Guard().Stricter(s.Spec.StrictestGuard()))
	} else {
		r.Guard = guard(d.Guard())
	}
	r.Uptime = uptimeCheck(d)
	if len(d.Headers) > 0 || d.StrictHTTPS {
		r.Headers = maps.Clone(d.Headers)
		if r.Headers == nil {
			r.Headers = map[string]string{}
		}
		if d.StrictHTTPS && (r.TLS || r.Edge) {
			r.Headers["Strict-Transport-Security"] = "max-age=31536000"
		}
	}
	return r
}

// shutPreviews keeps previews closed until the API, which knows how they
// are protected, has its hook in place: Passify loads routes once before
// that when it starts.
func (e *Engine) shutPreviews(ctx context.Context, svcs []store.Service, routes []proxy.Route) []proxy.Route {
	envs, err := e.st.Previews(ctx)
	if err != nil {
		// Which ones are previews isn't known, only that they all have
		// generated addresses.
		for i := range routes {
			if routes[i].Generated {
				routes[i].Handle, routes[i].Before = proxy.Refuse(), nil
			}
		}
		return routes
	}
	preview := map[string]bool{}
	for _, v := range envs {
		preview[v.ID] = true
	}
	shut := map[string]bool{}
	for _, s := range svcs {
		shut[s.ID] = preview[s.EnvID]
	}
	for i := range routes {
		if shut[routes[i].ServiceID] {
			routes[i].Handle = proxy.Refuse()
		}
	}
	return routes
}

func uptimeCheck(d spec.Domain) *proxy.Uptime {
	if d.Uptime == nil {
		return nil
	}
	u := &proxy.Uptime{Path: d.Uptime.Path, Status: d.Uptime.Status}
	if u.Path == "" {
		u.Path = "/"
		if len(d.Paths) > 0 {
			u.Path = d.Paths[0]
		}
	}
	return u
}

// UptimeTarget is a domain with an uptime check of a service that should
// be running.
type UptimeTarget struct {
	Service store.Service
	Host    string
	Path    string
	Status  int
	HTTPS   bool // the proxy serves it over TLS itself
	Edge    bool // Cloudflare does, and the proxy answers plain HTTP
	// Routed is false when nothing of the service runs to send traffic to.
	Routed bool
	// Asleep: a preview that wakes on demand.
	Asleep bool
}

// UptimeTargets lists what the uptime check asks for.
func (e *Engine) UptimeTargets(ctx context.Context) ([]UptimeTarget, error) {
	svcs, err := e.main.st.AllDeployed(ctx)
	if err != nil {
		return nil, err
	}
	wanted := false
	for _, s := range svcs {
		for _, d := range s.Spec.Domains {
			wanted = wanted || d.Uptime != nil
		}
	}
	if !wanted {
		return nil, nil // the usual case costs one query
	}
	routes, err := e.Routes(ctx)
	if err != nil {
		return nil, err
	}
	platform := e.PlatformDomain(ctx)
	var out []UptimeTarget
	for _, s := range svcs {
		if s.Desired != "running" {
			continue
		}
		for _, d := range s.Spec.Served() {
			u, host := uptimeCheck(d), domainHost(d, s, platform)
			if u == nil || host == "" {
				continue
			}
			t := UptimeTarget{Service: s, Host: host, Path: u.Path, Status: u.Status}
			for _, r := range routes {
				if r.ServiceID == s.ID && r.Host == host && slices.Equal(r.Paths, d.Paths) {
					t.Routed, t.HTTPS, t.Edge, t.Asleep = true, r.TLS, r.Edge, r.Handle != nil
				}
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// UptimeTargetsOf lists one service's checked domains, running or not.
func (e *Engine) UptimeTargetsOf(ctx context.Context, s store.Service) []UptimeTarget {
	if s.Spec == nil {
		return nil
	}
	var out []UptimeTarget
	platform := e.PlatformDomain(ctx)
	for _, d := range s.Spec.Served() {
		if u, host := uptimeCheck(d), domainHost(d, s, platform); u != nil && host != "" {
			out = append(out, UptimeTarget{Service: s, Host: host, Path: u.Path, Status: u.Status})
		}
	}
	return out
}

// ProxyAddr is where this host reaches the proxy.
func (e *Engine) ProxyAddr(tls bool) string {
	port := e.cfg.HTTPPort
	if tls {
		port = e.cfg.HTTPSPort
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

func guard(g *spec.Guard) *proxy.Guard {
	if g == nil {
		return nil
	}
	return &proxy.Guard{Mode: g.Mode, Allow: g.Allow, Open: g.Open}
}
