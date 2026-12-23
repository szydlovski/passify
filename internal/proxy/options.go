package proxy

import (
	"sort"
	"strings"
)

// Redirect sends a route's visitors to another host, keeping path and query.
type Redirect struct {
	URL       string `json:"url"` // scheme and host, no path
	Permanent bool   `json:"permanent,omitempty"`
}

// Guard says who may use a route. The proxy itself doesn't decide: it asks
// passifyd through the handler the route hook puts in Before. A guarded
// route that has none answers 503, so protection never fails open.
type Guard struct {
	Mode  string   `json:"mode,omitempty"`
	Allow []string `json:"allow,omitempty"`
	Open  []string `json:"open,omitempty"`
}

// Uptime is a page to ask for and the status it should answer with (0: any
// below 400).
type Uptime struct {
	Path   string
	Status int
}

// handler answers with 308 or 307, which keep the method and body too.
func (r *Redirect) handler() map[string]any {
	code := 307
	if r.Permanent {
		code = 308
	}
	return map[string]any{"handler": "static_response", "status_code": code,
		"headers": map[string]any{"Location": []string{r.URL + "{http.request.uri}"}}}
}

// Refuse answers every request to a protected route that can't be checked.
func Refuse() map[string]any {
	return staticResponse(503, "This address is protected, and Passify can't check who you are right now. Try again in a minute.\n")
}

// responseHeaders is the handler that sets a route's extra headers.
func responseHeaders(h map[string]string) map[string]any {
	set := map[string][]string{}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		set[k] = []string{literal(h[k])}
	}
	return map[string]any{"handler": "headers", "response": map[string]any{"set": set, "deferred": true}}
}

// literal keeps Caddy from filling in {placeholders}, which can read files
// and the environment.
func literal(v string) string { return strings.ReplaceAll(v, "{", `\{`) }

// hideCookies takes Passify's own cookies out of a request before a service
// gets it: they are for passifyd, and would let whoever has them in.
func hideCookies() map[string]any {
	drop := func(re string) any { return map[string]any{"search_regexp": re, "replace": ""} }
	return map[string]any{"handler": "headers", "request": map[string]any{"replace": map[string]any{
		"Cookie": []any{drop(`(^|;\s*)passify_(access_[A-Za-z0-9_-]+|preview|probe)=[^;]*`), drop(`^;\s*`)},
	}}}
}
