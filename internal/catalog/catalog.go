// Package catalog describes every operation of Passify's HTTP API: name,
// method, path, description. The MCP server and the CLI are generated from
// it, and a test keeps it in step with the API's router.
package catalog

import (
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Route is one API operation.
type Route struct {
	Name        string `json:"name"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description"`
	Destructive bool   `json:"destructive,omitempty"`
}

// Routes is every authenticated API route an agent may call. {id} accepts a
// service id or "project.environment.name"; {ref} a project id or name. Each
// area has its own file; Search lists equally good matches in this order.
var Routes = slices.Concat(accessRoutes, servicesRoutes, edgeRoutes, alertsRoutes, backupsRoutes, dataRoutes, systemRoutes)

// Search ranks routes by how many query words appear in their method,
// path or description. An empty query lists everything.
func Search(query string) []Route {
	words := strings.Fields(strings.ToLower(query))
	type scored struct {
		r Route
		n int
		i int
	}
	var hits []scored
	for i, r := range Routes {
		hay := strings.ToLower(r.Name + " " + r.Method + " " + r.Path + " " + r.Description)
		n := 0
		for _, w := range words {
			if strings.Contains(hay, w) {
				n++
			}
		}
		if len(words) == 0 || n > 0 {
			hits = append(hits, scored{r, n, i})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].n != hits[b].n {
			return hits[a].n > hits[b].n
		}
		return hits[a].i < hits[b].i
	})
	out := make([]Route, len(hits))
	for i, h := range hits {
		out[i] = h.r
	}
	return out
}

var paramRe = regexp.MustCompile(`\{([a-z]+)\}`)

// Params lists a route's path parameters, e.g. [id] or [ref env].
func (r Route) Params() []string {
	var out []string
	for _, m := range paramRe.FindAllStringSubmatch(r.Path, -1) {
		out = append(out, m[1])
	}
	return out
}

// Fill puts args into the path parameters (escaped) and returns the path
// without the /api/v1 prefix, the args left over, and any missing parameter.
func (r Route) Fill(args map[string]string) (path string, rest map[string]string, missing []string) {
	rest = map[string]string{}
	used := map[string]bool{}
	path = strings.TrimPrefix(r.Path, "/api/v1")
	path = paramRe.ReplaceAllStringFunc(path, func(m string) string {
		k := m[1 : len(m)-1]
		v := strings.TrimSpace(args[k])
		if v == "" {
			missing = append(missing, k)
			return m
		}
		used[k] = true
		return url.PathEscape(v)
	})
	for k, v := range args {
		if !used[k] {
			rest[k] = v
		}
	}
	return path, rest, missing
}

// ByName finds an operation.
func ByName(name string) (Route, bool) {
	name = strings.TrimSpace(name)
	for _, r := range Routes {
		if r.Name == name {
			return r, true
		}
	}
	return Route{}, false
}

// Stream reports operations that answer with a stream or a download
// rather than one value.
func (r Route) Stream() bool {
	return r.Name == "services.terminal" || r.Name == "events" || r.Name == "backups.download"
}
