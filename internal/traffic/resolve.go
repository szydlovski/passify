package traffic

import (
	"sort"
	"strings"

	"passify/internal/proxy"
)

// NewResolver matches requests to services the way the proxy routes
// them: by host, then the most specific path prefix.
func NewResolver(routes []proxy.Route) Resolver {
	type pr struct {
		paths   []string
		service string
		best    int
	}
	byHost := map[string][]pr{}
	for _, r := range routes {
		if r.ServiceID == "" {
			continue
		}
		best := 0
		var paths []string
		for _, p := range r.Paths {
			p = strings.TrimSuffix(strings.TrimSuffix(p, "*"), "/")
			if p == "" {
				paths = nil
				best = 0
				break
			}
			paths = append(paths, p)
			best = max(best, len(p))
		}
		h := strings.ToLower(r.Host)
		byHost[h] = append(byHost[h], pr{paths, r.ServiceID, best})
	}
	for h := range byHost {
		rs := byHost[h]
		sort.SliceStable(rs, func(i, j int) bool { return rs[i].best > rs[j].best })
	}
	return func(host, path string) string {
		for _, r := range byHost[host] {
			if len(r.paths) == 0 {
				return r.service
			}
			for _, p := range r.paths {
				if path == p || strings.HasPrefix(path, p+"/") {
					return r.service
				}
			}
		}
		return ""
	}
}
