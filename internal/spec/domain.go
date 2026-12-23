package spec

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// DomainOptions is what a domain does besides routing to a port. All of it
// is off unless set.
type DomainOptions struct {
	// Redirect sends every visitor to another address; the domain then needs
	// no port.
	Redirect *Redirect `json:"redirect,omitempty"`
	// Access is who gets in: "public" (the default), "password" or "signin"
	// (a Passify sign-in). The password itself is never part of a spec, since
	// specs live in repositories: Passify keeps it per service.
	Access string `json:"access,omitempty"`
	// Allow limits the domain to these addresses or ranges, on top of Access.
	Allow []string `json:"allow,omitempty"`
	// Open are path prefixes everyone may use on a protected domain, e.g.
	// /api/webhooks.
	Open []string `json:"open,omitempty"`
	// Headers are set on every response.
	Headers map[string]string `json:"headers,omitempty"`
	// StrictHTTPS tells browsers to use HTTPS only here for a year (HSTS).
	StrictHTTPS bool `json:"strictHttps,omitempty"`
	// Uptime has Passify ask the domain for a page every minute.
	Uptime *Uptime `json:"uptime,omitempty"`
}

// Redirect is where a domain sends its visitors. Path and query are kept.
type Redirect struct {
	To        string `json:"to"`                  // a host, or http://host for a target without HTTPS
	Permanent bool   `json:"permanent,omitempty"` // browsers and search engines remember it
}

// Uptime is one domain's uptime check.
type Uptime struct {
	Path   string `json:"path,omitempty"`   // default: the domain's first path, or /
	Status int    `json:"status,omitempty"` // expected answer; 0 = any below 400
}

const (
	AccessPublic   = "public"
	AccessPassword = "password"
	AccessSignin   = "signin"
)

// URL is the redirect's target without a path: https://host.
func (r Redirect) URL() string {
	if strings.HasPrefix(r.To, "http://") {
		return r.To
	}
	return "https://" + strings.TrimPrefix(r.To, "https://")
}

// Host is the target's host name.
func (r Redirect) Host() string {
	u, err := url.Parse(r.URL())
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Serves reports whether the domain answers with the service itself, not
// with a redirect.
func (d Domain) Serves() bool { return d.Redirect == nil }

// Served is the domains that reach the service: all but the redirects.
// Anything that reads a domain's port or target goes through it.
func (s *Service) Served() []Domain {
	if !slices.ContainsFunc(s.Domains, func(d Domain) bool { return !d.Serves() }) {
		return s.Domains
	}
	var out []Domain
	for _, d := range s.Domains {
		if d.Serves() {
			out = append(out, d)
		}
	}
	return out
}

// Guard is who may open a domain.
type Guard struct {
	Mode  string   `json:"mode,omitempty"` // password, signin, or "" when only Allow limits it
	Allow []string `json:"allow,omitempty"`
	Open  []string `json:"open,omitempty"`
}

// Guard is the domain's protection, nil when it is open to everyone.
func (d Domain) Guard() *Guard {
	mode := d.Access
	if mode == AccessPublic {
		mode = ""
	}
	if !d.Serves() || mode == "" && len(d.Allow) == 0 {
		return nil
	}
	return &Guard{Mode: mode, Allow: d.Allow, Open: d.Open}
}

// nobody is a range no visitor has: two address lists with nothing in
// common.
const nobody = "255.255.255.255/32"

// Stricter combines two guards into one that lets nobody through whom
// either would stop. nil is no guard.
func (g *Guard) Stricter(o *Guard) *Guard {
	if g == nil {
		return o
	}
	if o == nil {
		return g
	}
	out := &Guard{Mode: g.Mode, Allow: g.Allow}
	if o.Mode == AccessSignin || g.Mode == "" {
		out.Mode = o.Mode
	}
	switch {
	case len(g.Allow) == 0:
		out.Allow = o.Allow
	case len(o.Allow) > 0:
		out.Allow = both(g.Allow, o.Allow)
		if len(out.Allow) == 0 {
			out.Allow = []string{nobody}
		}
	}
	out.Open = both(g.Open, o.Open)
	return out
}

func both(a, b []string) []string {
	var out []string
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// normalizeDomains writes down which page an uptime check asks for, so that
// turning one on is a change a plan shows.
func (s *Service) normalizeDomains() {
	for i := range s.Domains {
		d := &s.Domains[i]
		if d.Uptime == nil || d.Uptime.Path != "" {
			continue
		}
		u := *d.Uptime
		if u.Path = "/"; len(d.Paths) > 0 {
			u.Path = d.Paths[0]
		}
		d.Uptime = &u
	}
}

// StrictestGuard is the protection an address needs that stands in for all
// of a service's domains (its generated one): enough that it is never a way
// around any of them.
func (s *Service) StrictestGuard() *Guard {
	var g *Guard
	for _, d := range s.Domains {
		if !d.Platform() {
			g = g.Stricter(d.Guard())
		}
	}
	return g
}

// KeepAccess puts cur's protection on an earlier revision of the service,
// so that going back to it never opens what has been closed since. A host
// both have keeps its protection of today; any other gets the strictest one
// on top of its own.
func (s *Service) KeepAccess(cur *Service) {
	if cur == nil {
		return
	}
	now := map[string]*Domain{}
	for i := range cur.Domains {
		if d := &cur.Domains[i]; d.Serves() && now[strings.ToLower(d.Host)] == nil {
			now[strings.ToLower(d.Host)] = d
		}
	}
	for i := range s.Domains {
		d := &s.Domains[i]
		if !d.Serves() {
			continue
		}
		if c := now[strings.ToLower(d.Host)]; c != nil {
			d.Access, d.Allow, d.Open = c.Access, c.Allow, c.Open
		} else {
			d.SetGuard(d.Guard().Stricter(cur.StrictestGuard()))
		}
	}
}

// SetGuard puts g on the domain.
func (d *Domain) SetGuard(g *Guard) {
	d.Access, d.Allow, d.Open = "", nil, nil
	if g != nil {
		d.Access, d.Allow, d.Open = g.Mode, g.Allow, g.Open
	}
}

func (d *Domain) normalizeOptions() {
	if r := d.Redirect; r != nil {
		r.To = strings.ToLower(strings.TrimSpace(r.To))
		r.To = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(r.To, "https://"), "/"), ".")
		d.Port, d.Target = 0, ""
	}
	for i := range d.Allow {
		d.Allow[i] = strings.TrimSpace(d.Allow[i])
	}
	for i, p := range d.Open {
		if len(p) > 1 {
			d.Open[i] = strings.TrimSuffix(p, "/")
		}
	}
}

// ParseAllow reads an address ("203.0.113.7") or a range ("10.0.0.0/8").
func ParseAllow(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("%q is not an address or range", s)
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// fixedHeaders belong to the connection or to Passify's own handling, so a
// domain can't set them.
var fixedHeaders = []string{"connection", "content-length", "content-encoding", "location", "set-cookie", "transfer-encoding", "upgrade", "trailer"}

func (d Domain) checkOptions(add func(string, ...any), at string) {
	add2 := func(f string, a ...any) { add(at+": "+f, a...) }
	if r := d.Redirect; r != nil {
		u, err := url.Parse(r.URL())
		switch {
		case r.To == "":
			add2("redirect.to is required: the host to send visitors to")
		case err != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || !hostRe.MatchString(u.Hostname()) || strings.HasPrefix(u.Hostname(), "*"):
			add2("redirect.to: %q must be a host name such as example.com (the path and query are kept)", r.To)
		case HostCovers(d.Host, u.Hostname()):
			add2("%s can't redirect to itself", d.Host)
		}
		if d.Platform() {
			add2("a redirect needs a host")
		}
		if d.Access != "" && d.Access != AccessPublic || len(d.Allow) > 0 || len(d.Open) > 0 || d.Uptime != nil {
			add2("a redirect takes no access, allow, open or uptime: set them on %s", r.Host())
		}
	}
	switch d.Access {
	case "", AccessPublic, AccessPassword, AccessSignin:
	default:
		add2("access must be public, password or signin")
	}
	if len(d.Allow) > 200 || len(d.Open) > 50 || len(d.Headers) > 50 {
		add2("too many entries in allow (200), open (50) or headers (50)")
	}
	for _, a := range d.Allow {
		if _, err := ParseAllow(a); err != nil {
			add2("allow: %v", err)
		}
	}
	if len(d.Open) > 0 && d.Guard() == nil && d.Serves() {
		add2("open only applies to a protected domain")
	}
	for _, p := range d.Open {
		if !strings.HasPrefix(p, "/") || p == "/" || strings.ContainsAny(p, "%\\?#;*") || strings.Contains(p, "//") || strings.Contains(p, "/.") {
			add2("open: %q must be a path such as /api/webhooks", p)
		}
	}
	for k, v := range d.Headers {
		if !headerRe.MatchString(k) || slices.Contains(fixedHeaders, strings.ToLower(k)) {
			add2("headers: %q can't be set", k)
		}
		if v == "" || len(v) > 4096 || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			add2("headers: the value of %s must be one line of text", k)
		}
	}
	if d.StrictHTTPS && !d.TLS() && !d.Platform() {
		add2("strictHttps needs https")
	}
	if u := d.Uptime; u != nil {
		if strings.HasPrefix(d.Host, "*.") {
			add2("uptime: a wildcard host can't be checked")
		}
		if u.Path != "" && (!strings.HasPrefix(u.Path, "/") || strings.ContainsAny(u.Path, " \r\n\t#") || len(u.Path) > 1024) {
			add2("uptime: path %q must start with /", u.Path)
		}
		if u.Status != 0 && (u.Status < 100 || u.Status > 599) {
			add2("uptime: status must be 100-599, or 0 for any below 400")
		}
	}
}

// checkHosts looks at a service's domains together.
func checkHosts(ds []Domain, add func(string, ...any)) {
	guards := map[string]string{}
	overTLS := map[string]bool{}
	for i, d := range ds {
		// One host, one protection: with a public and a protected entry for
		// the same service, an oddly written path could reach the protected
		// part through the public one. Open paths are checked strictly.
		if d.Serves() {
			g := fmt.Sprintf("%+v", d.Guard())
			if d.Guard() != nil {
				g = fmt.Sprintf("%+v", *d.Guard())
			}
			if was, ok := guards[d.Host]; ok && was != g {
				add("domains[%d]: every entry for %s needs the same access, allow and open; list paths that need no protection under open", i, hostName(d))
			}
			if was, ok := overTLS[d.Host]; ok && was != d.TLS() && d.Guard() != nil {
				add("domains[%d]: every entry for %s needs the same https while it is protected: a sign-in counts for one of them only", i, hostName(d))
			}
			guards[d.Host], overTLS[d.Host] = g, d.TLS()
		}
	}
	if loop := RedirectLoop(ds); loop != "" {
		add("domains: %s redirects in a circle", loop)
	}
}

func hostName(d Domain) string {
	if d.Platform() {
		return "the platform address"
	}
	return d.Host
}

// HostCovers reports whether a domain for pattern (a host, or *.host)
// receives requests for host.
func HostCovers(pattern, host string) bool {
	if pattern == host {
		return pattern != ""
	}
	rest, wild := strings.CutPrefix(pattern, "*.")
	if !wild {
		return false
	}
	_, parent, ok := strings.Cut(host, ".")
	return ok && parent == rest
}

// RedirectLoop follows the redirects among ds and returns a host visitors
// would never get away from, or "".
func RedirectLoop(ds []Domain) string {
	next := func(host string) (string, bool) {
		for _, d := range ds {
			if d.Host == host && !d.Serves() {
				return d.Redirect.Host(), true
			}
		}
		for _, d := range ds {
			if d.Host == host {
				return "", false // it serves something itself
			}
		}
		for _, d := range ds {
			if !d.Serves() && HostCovers(d.Host, host) {
				return d.Redirect.Host(), true
			}
		}
		return "", false
	}
	for _, d := range ds {
		if d.Serves() {
			continue
		}
		h, ok := d.Redirect.Host(), true
		for i := 0; ok && i <= len(ds); i++ {
			if h == d.Host {
				return d.Host
			}
			h, ok = next(h)
		}
		if ok {
			return d.Host
		}
	}
	return ""
}

// MergeDomains lists every host and path once. When a service is copied,
// several of its hosts can become one generated host, which is then as
// protected as the strictest of them.
func MergeDomains(ds []Domain) []Domain {
	guards := map[string]*Guard{}
	for _, d := range ds {
		guards[d.Host] = guards[d.Host].Stricter(d.Guard())
	}
	seen := map[string]bool{}
	var out []Domain
	for _, d := range ds {
		paths := d.Paths
		if len(paths) == 0 {
			paths = []string{"/"}
		}
		var fresh []string
		for _, p := range paths {
			if !seen[d.Host+p] {
				seen[d.Host+p] = true
				fresh = append(fresh, p)
			}
		}
		if len(fresh) == 0 {
			continue
		}
		if len(fresh) < len(paths) {
			d.Paths = fresh
		}
		if g := guards[d.Host]; g != nil {
			d.SetGuard(g)
		}
		out = append(out, d)
	}
	return out
}
