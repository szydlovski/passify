package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderStaticSite(t *testing.T) {
	c := New(Config{HTTPPort: 80, HTTPSPort: 443})
	render := func(r Route) string {
		b, _ := json.Marshal(c.Render([]Route{r}))
		return string(b)
	}
	spa := render(Route{Host: "app.dev", TLS: true, Upstream: "static:80",
		Static: &StaticSite{Root: "/srv/passify-sites/svc_1/r3-abc/root", SPA: true, AssetsDir: "assets"}})
	for _, want := range []string{`"handler":"file_server"`, `"root":"/srv/passify-sites/svc_1/r3-abc/root"`,
		`"try_files":["/index.html"]`, `"/assets/*"`, `immutable`, `"{http.request.uri.path}.html"`} {
		if !strings.Contains(spa, want) {
			t.Errorf("spa config lacks %s", want)
		}
	}
	if strings.Contains(spa, "reverse_proxy") {
		t.Error("a static site must not be proxied")
	}
	// The proxy would fill in its own files and variables otherwise.
	headers := render(Route{Host: "app.dev", TLS: true, Upstream: "static:80",
		Static: &StaticSite{Root: "/srv/x", Headers: map[string]string{"X-File": "{file./etc/hostname}"}}})
	if !strings.Contains(headers, `"X-File":["\\{file./etc/hostname}"]`) {
		t.Errorf("placeholders in a site's headers aren't escaped: %s", headers)
	}
	plain := render(Route{Host: "site.dev", TLS: true, Upstream: "static:80", Static: &StaticSite{Root: "/srv/x"}})
	if !strings.Contains(plain, `"try_files":["/404.html"]`) || !strings.Contains(plain, `"status_code":404`) || strings.Contains(plain, `"/index.html"]`) {
		t.Errorf("plain site must answer unknown paths with 404.html: %s", plain)
	}
	stopped := render(Route{Host: "site.dev", TLS: true, Upstream: "stopped:80", Stopped: true, Static: &StaticSite{Root: "/srv/x"}})
	if !strings.Contains(stopped, "This service is stopped") || strings.Contains(stopped, "file_server") {
		t.Error("a stopped site answers 503")
	}
}

func TestSiteServerConfig(t *testing.T) {
	doc := SiteServerConfig(StaticSite{Root: "/srv/site", SPA: true}, 80)
	b, _ := json.Marshal(doc)
	s := string(b)
	for _, want := range []string{`"listen":[":80"]`, `"disabled":true`, `"root":"/srv/site"`, `"/index.html"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
}
