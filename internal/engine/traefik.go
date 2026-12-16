package engine

import (
	"cmp"
	"errors"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"passify/internal/spec"
)

// The routes Dokploy gives Traefik: a file per app, labels on the
// containers of a stack. Both are machine-written and have one shape.

var traefikRule = regexp.MustCompile("^Host\\(`([^`]+)`\\)(?:\\s*&&\\s*PathPrefix\\(`([^`]+)`\\))?$")

type traefikRoute struct {
	rule        string
	secure      bool
	middlewares []string
	port        int
}

// traefikFile reads an app's domains from the file Dokploy keeps for it.
func (src *dokploySource) traefikFile(it *DokployItem) []spec.Domain {
	b, err := src.file(dokployDir + "/traefik/dynamic/" + it.Name + ".yml")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var doc struct {
		HTTP struct {
			Routers map[string]struct {
				Rule        string   `yaml:"rule"`
				Service     string   `yaml:"service"`
				EntryPoints []string `yaml:"entryPoints"`
				Middlewares []string `yaml:"middlewares"`
			} `yaml:"routers"`
			Services map[string]struct {
				LoadBalancer struct {
					Servers []struct {
						URL string `yaml:"url"`
					} `yaml:"servers"`
				} `yaml:"loadBalancer"`
			} `yaml:"services"`
		} `yaml:"http"`
	}
	if err == nil {
		err = yaml.Unmarshal(b, &doc)
	}
	if err != nil {
		it.warn("its domains can't be read, add them by hand: %v", err)
		return nil
	}
	var routes []traefikRoute
	for _, k := range sortedKeys(doc.HTTP.Routers) {
		r := doc.HTTP.Routers[k]
		rt := traefikRoute{rule: r.Rule, secure: slices.Contains(r.EntryPoints, "websecure"), middlewares: r.Middlewares}
		if sv := doc.HTTP.Services[r.Service].LoadBalancer.Servers; len(sv) == 1 {
			if u, err := url.Parse(sv[0].URL); err == nil && u.Hostname() == it.Name {
				rt.port, _ = strconv.Atoi(u.Port())
			}
		}
		routes = append(routes, rt)
	}
	return traefikDomains(it, routes)
}

// traefikLabels reads the domains Dokploy wrote into a stack's labels.
func traefikLabels(it *DokployItem, l map[string]string) []spec.Domain {
	var routes []traefikRoute
	for _, k := range sortedKeys(l) {
		name, ok := strings.CutPrefix(k, "traefik.http.routers.")
		name, isRule := strings.CutSuffix(name, ".rule")
		if !ok || !isRule {
			continue
		}
		at := "traefik.http.routers." + name + "."
		rt := traefikRoute{rule: l[k], secure: strings.Contains(l[at+"entrypoints"], "websecure")}
		if m := l[at+"middlewares"]; m != "" {
			rt.middlewares = strings.Split(m, ",")
		}
		rt.port, _ = strconv.Atoi(l["traefik.http.services."+l[at+"service"]+".loadbalancer.server.port"])
		routes = append(routes, rt)
	}
	return traefikDomains(it, routes)
}

// traefikDomains merges routes into domains: the http and https routes of
// a host are one domain, and so are its paths to the same port.
func traefikDomains(it *DokployItem, routes []traefikRoute) []spec.Domain {
	type at struct {
		host string
		port int
	}
	paths, secure := map[at][]string{}, map[at]bool{}
	for _, r := range routes {
		m := traefikRule.FindStringSubmatch(strings.TrimSpace(r.rule))
		if m == nil || r.port == 0 {
			it.warn("the route %s isn't one Passify understands: add it by hand", r.rule)
			continue
		}
		for _, mw := range r.middlewares {
			if strings.TrimSuffix(mw, "@file") != "redirect-to-https" {
				it.warn("%s goes through the Traefik middleware %s, which Passify doesn't have", m[1], mw)
			}
		}
		k, p := at{strings.ToLower(m[1]), r.port}, cmp.Or(m[2], "/")
		if !slices.Contains(paths[k], p) {
			paths[k] = append(paths[k], p)
		}
		secure[k] = secure[k] || r.secure
	}
	var out []spec.Domain
	for k, ps := range paths {
		d := spec.Domain{Host: k.host, Port: k.port, Paths: ps}
		if slices.Sort(d.Paths); slices.Contains(d.Paths, "/") {
			d.Paths = nil // everything
		}
		if !secure[k] {
			off := false
			d.HTTPS = &off
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b spec.Domain) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
	})
	return out
}

func domainNames(ds []spec.Domain) []string {
	var out []string
	for _, d := range ds {
		if len(d.Paths) == 0 {
			out = append(out, d.Host)
		}
		for _, p := range d.Paths {
			out = append(out, d.Host+p)
		}
	}
	return out
}
