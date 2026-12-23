package engine

import (
	"maps"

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
	if d.Platform() && d.Access == "" && len(d.Allow) == 0 && s.Spec != nil {
		// The generated address is one more way to the same app: unless its
		// own access is set, it is as protected as the other domains.
		r.Guard = guard(s.Spec.StrictestGuard())
	} else {
		r.Guard = guard(d.Guard())
	}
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

func guard(g *spec.Guard) *proxy.Guard {
	if g == nil {
		return nil
	}
	return &proxy.Guard{Mode: g.Mode, Allow: g.Allow, Open: g.Open}
}
