package proxy

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// StaticSite is a directory of built files the proxy serves itself.
type StaticSite struct {
	Root string `json:"root"` // inside the proxy container
	// SPA answers paths with no file with /index.html (client routers).
	SPA bool `json:"spa,omitempty"`
	// AssetsDir holds files with content hashes in their names, relative
	// to Root (e.g. "assets"): browsers may cache them for a year.
	AssetsDir string            `json:"assetsDir,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// handler renders the site as a Caddy subroute:
//
//	/about → about, about/index.html, about.html, then /index.html (SPA)
//	or /404.html with status 404, else a plain 404.
//
// HTML is revalidated on every visit so a deploy or rollback shows at
// once; hashed assets are immutable.
func (s *StaticSite) handler() map[string]any {
	root := s.Root
	file := func(try ...string) map[string]any {
		return map[string]any{"file": map[string]any{"root": root, "try_files": try}}
	}
	serve := func(status int) map[string]any {
		fs := map[string]any{"handler": "file_server", "root": root, "hide": []string{".git"}}
		if status != 0 {
			fs["status_code"] = status
		}
		return fs
	}
	rewrite := map[string]any{"handler": "rewrite", "uri": "{http.matchers.file.relative}"}

	hdr := map[string][]string{
		"X-Content-Type-Options": {"nosniff"},
		"Referrer-Policy":        {"strict-origin-when-cross-origin"},
	}
	keys := make([]string, 0, len(s.Headers))
	for k := range s.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		hdr[k] = []string{literal(s.Headers[k])}
	}
	routes := []any{
		map[string]any{"handle": []any{map[string]any{"handler": "headers", "response": map[string]any{"set": hdr, "deferred": true}}}},
	}
	cache := func(v string) map[string]any {
		return map[string]any{"handler": "headers", "response": map[string]any{
			"set": map[string][]string{"Cache-Control": {v}}, "deferred": true,
			"require": map[string]any{"status_code": []int{200}}}}
	}
	revalidate := "public, max-age=0, must-revalidate"
	var assets map[string]any
	if a := strings.Trim(s.AssetsDir, "/"); a != "" {
		assets = map[string]any{"path": []string{path.Join("/", a) + "/*"}}
		routes = append(routes,
			map[string]any{"match": []any{assets}, "handle": []any{cache("public, max-age=31536000, immutable")}},
			map[string]any{"match": []any{map[string]any{"not": []any{assets}}}, "handle": []any{cache(revalidate)}})
	} else {
		routes = append(routes, map[string]any{"handle": []any{cache(revalidate)}})
	}
	routes = append(routes, map[string]any{
		"match":    []any{file("{http.request.uri.path}", "{http.request.uri.path}/index.html", "{http.request.uri.path}.html")},
		"handle":   []any{rewrite, serve(0)},
		"terminal": true,
	})
	if s.SPA {
		// A missing hashed asset is a 404, not the app's HTML cached for a year.
		m := file("/index.html")
		if assets != nil {
			m["not"] = []any{assets}
		}
		routes = append(routes, map[string]any{
			"match":    []any{m},
			"handle":   []any{rewrite, serve(0)},
			"terminal": true,
		})
	} else {
		routes = append(routes, map[string]any{
			"match":    []any{file("/404.html")},
			"handle":   []any{rewrite, serve(404)},
			"terminal": true,
		})
	}
	routes = append(routes, map[string]any{"handle": []any{staticResponse(404, "Not found.\n")}})
	return map[string]any{"handler": "subroute", "routes": routes}
}

// SiteServerConfig is a whole Caddy config that serves one site on port,
// the same way the proxy would: for a site that lives on another server,
// where a small Caddy serves it and the main proxy forwards to it.
func SiteServerConfig(s StaticSite, port int) map[string]any {
	return map[string]any{
		"admin": map[string]any{"disabled": true},
		"apps": map[string]any{"http": map[string]any{"servers": map[string]any{"site": map[string]any{
			"listen":          []string{fmt.Sprintf(":%d", port)},
			"automatic_https": map[string]any{"disable": true},
			"routes":          []any{map[string]any{"handle": []any{s.handler()}}},
		}}}},
	}
}
