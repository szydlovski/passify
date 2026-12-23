package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

// The platform domain gives every routed service an address with no DNS
// work: one wildcard record (*.<domain>) and one wildcard certificate
// cover <service>-<environment>-<project>.<domain> for every service.

const (
	keyPlatformDomain = "platform.domain"
	keyPlatformCert   = "platform.cert"
	keyPlatformStatus = "platform.certStatus"
	// PlatformServiceID marks the wildcard record in DNS status.
	PlatformServiceID = "platform"
)

var platformDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// ValidPlatformDomain reports whether d can be a platform domain.
func ValidPlatformDomain(d string) bool { return platformDomainRe.MatchString(d) }

// PlatformDomain is the platform domain, or "" when none is set.
func (e *Engine) PlatformDomain(ctx context.Context) string {
	b, err := e.st.Setting(ctx, keyPlatformDomain)
	if err != nil {
		return ""
	}
	return string(b)
}

// SetPlatformDomain saves the platform domain ("" removes it) and applies
// routes and DNS. The wildcard certificate follows separately.
func (e *Engine) SetPlatformDomain(ctx context.Context, domain string) error {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	domain = strings.TrimPrefix(domain, "*.")
	if domain != "" && !ValidPlatformDomain(domain) {
		return fmt.Errorf("%q is not a domain name", domain)
	}
	var v []byte
	if domain != "" {
		v = []byte(domain)
	}
	if err := e.st.SetSetting(ctx, keyPlatformDomain, v); err != nil {
		return err
	}
	_, err := e.syncRoutes(ctx, true)
	return err
}

// PlatformHost is the generated host for label (a service name) in an
// environment of a project: <label>-<env>-<project>.<domain>. A wildcard
// certificate covers one DNS label, so names longer than 63 characters
// are shortened and made unique with a hash.
func PlatformHost(label, env, project, domain string) string {
	name := slug(label, env, project)
	if len(name) > 63 {
		sum := sha256.Sum256([]byte(name))
		name = strings.TrimRight(name[:56], "-") + "-" + hex.EncodeToString(sum[:])[:6]
	}
	return name + "." + domain
}

// UnderPlatform reports whether host is one label under the platform domain.
func UnderPlatform(host, domain string) bool {
	if domain == "" {
		return false
	}
	label, rest, ok := strings.Cut(host, ".")
	return ok && label != "" && rest == domain
}

// HostOwners maps each custom host routed in one environment to the
// service whose name its generated host takes: the one serving "/" on it,
// else the first by name. Several services sharing a host by path then
// share its generated host too, so same-origin calls keep working.
func HostOwners(svcs []store.Service) map[string]string {
	type cand struct {
		name string
		root bool
	}
	best := map[string]cand{}
	sorted := append([]store.Service(nil), svcs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, s := range sorted {
		if s.Spec == nil {
			continue
		}
		for _, d := range s.Spec.Domains {
			if d.Platform() || !d.Serves() {
				continue
			}
			root := len(d.Paths) == 0 || (len(d.Paths) == 1 && d.Paths[0] == "/")
			if b, ok := best[d.Host]; !ok || (root && !b.root) {
				best[d.Host] = cand{s.Name, root}
			}
		}
	}
	out := make(map[string]string, len(best))
	for h, c := range best {
		out[h] = c.name
	}
	return out
}

// platformRoutes adds the generated hosts: a service's platform URL
// (a domain with no host) and an alias for every custom host. Aliases
// never replace a route the specs set themselves.
func (e *Engine) platformRoutes(ctx context.Context, svcs []store.Service, routes []proxy.Route, domain string) []proxy.Route {
	if domain == "" {
		return routes
	}
	byEnv := map[string][]store.Service{}
	for _, s := range svcs {
		byEnv[s.EnvID] = append(byEnv[s.EnvID], s)
	}
	owners := map[string]map[string]string{}
	for env, list := range byEnv {
		owners[env] = HostOwners(list)
	}
	byID := map[string]store.Service{}
	for _, s := range svcs {
		byID[s.ID] = s
	}
	taken := map[string]bool{}
	for _, r := range routes {
		for _, p := range pathsOrRoot(r.Paths) {
			taken[r.Host+p] = true
		}
	}
	var extra []proxy.Route
	for _, r := range routes {
		s, ok := byID[r.ServiceID]
		if !ok || r.Generated || r.Redirect != nil || UnderPlatform(r.Host, domain) || isLocalHost(r.Host) {
			continue
		}
		owner := owners[s.EnvID][r.Host]
		if owner == "" {
			continue
		}
		alias := r
		alias.Host = PlatformHost(owner, s.Environment, s.Project, domain)
		alias.Edge = e.cfg.DNS != nil && e.cfg.DNS.ThroughTunnel(ctx, alias.Host)
		alias.Generated, alias.TLS = true, !alias.Edge
		alias.Uptime = nil // the host itself is checked
		alias.Guard = guard(s.Spec.StrictestGuard())
		free := true
		for _, p := range pathsOrRoot(r.Paths) {
			if taken[alias.Host+p] {
				free = false
			}
		}
		if !free {
			continue
		}
		for _, p := range pathsOrRoot(r.Paths) {
			taken[alias.Host+p] = true
		}
		extra = append(extra, alias)
	}
	return append(routes, extra...)
}

func pathsOrRoot(ps []string) []string {
	if len(ps) == 0 {
		return []string{"/"}
	}
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = strings.TrimSuffix(p, "/")
		if out[i] == "" {
			out[i] = "/"
		}
	}
	return out
}

func isLocalHost(h string) bool { return h == "localhost" || strings.HasSuffix(h, ".localhost") }

// routedDomains is what a service routes: its domains, or for a static
// site with none its platform address, so every site can be opened.
func routedDomains(s store.Service) []spec.Domain {
	if s.Spec == nil {
		return nil
	}
	if len(s.Spec.Served()) == 0 && s.Kind == spec.KindStatic {
		return append([]spec.Domain{{Port: 80}}, s.Spec.Domains...)
	}
	return s.Spec.Domains
}

// dropShadowed removes generated routes whose host and path a custom
// domain of some service also claims: the custom domain wins, since
// someone typed it.
func dropShadowed(routes []proxy.Route) []proxy.Route {
	custom := map[string]bool{}
	for _, r := range routes {
		if !r.Generated {
			for _, p := range pathsOrRoot(r.Paths) {
				custom[r.Host+p] = true
			}
		}
	}
	out := routes[:0]
	for _, r := range routes {
		if r.Generated {
			clash := false
			for _, p := range pathsOrRoot(r.Paths) {
				clash = clash || custom[r.Host+p]
			}
			if clash {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// domainHost is the host a spec domain routes: its own, or the service's
// platform URL ("" without a platform domain).
func domainHost(d spec.Domain, s store.Service, platform string) string {
	if !d.Platform() {
		return d.Host
	}
	if platform == "" {
		return ""
	}
	return PlatformHost(s.Name, s.Environment, s.Project, platform)
}

// ---- the wildcard certificate ----

// PlatformCert is the wildcard certificate Passify obtained for the
// platform domain (DNS-01 through the connected DNS provider).
type PlatformCert struct {
	Domain   string    `json:"domain"`
	CertPEM  string    `json:"certPem"`
	KeyPEM   string    `json:"keyPem"`
	NotAfter time.Time `json:"notAfter"`
	IssuedAt time.Time `json:"issuedAt"`
	Staging  bool      `json:"staging,omitempty"`
}

// CertStatus says how getting the wildcard certificate went.
type CertStatus struct {
	State    string    `json:"state"` // none, issuing, ok, error
	Message  string    `json:"message,omitempty"`
	At       time.Time `json:"at"`
	NotAfter time.Time `json:"notAfter,omitzero"`
	Issuer   string    `json:"issuer,omitempty"`
}

// PlatformCertificate returns the saved wildcard certificate, if any.
func (e *Engine) PlatformCertificate(ctx context.Context) (*PlatformCert, error) {
	b, err := e.st.Setting(ctx, keyPlatformCert)
	if errors.Is(err, store.ErrNotFound) || len(b) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c PlatformCert
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// SavePlatformCertificate stores a wildcard certificate and loads it
// into the proxy.
func (e *Engine) SavePlatformCertificate(ctx context.Context, c PlatformCert) error {
	b, _ := json.Marshal(c)
	if err := e.st.SetSetting(ctx, keyPlatformCert, b); err != nil {
		return err
	}
	return e.SyncRoutes(ctx)
}

// PlatformCertStatus is the last issuance attempt.
func (e *Engine) PlatformCertStatus(ctx context.Context) CertStatus {
	var st CertStatus
	if b, err := e.st.Setting(ctx, keyPlatformStatus); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.State == "" {
		st.State = "none"
	}
	return st
}

// SetPlatformCertStatus records how issuance is going.
func (e *Engine) SetPlatformCertStatus(ctx context.Context, st CertStatus) {
	st.At = time.Now().UTC()
	b, _ := json.Marshal(st)
	_ = e.st.SetSetting(ctx, keyPlatformStatus, b)
}

// loadedCerts is what the proxy should load: the certificates got through
// DNS for single hosts, and the wildcard when it still matches the platform
// domain. Expired ones are left out, so Caddy gets its own.
func (e *Engine) loadedCerts(ctx context.Context, domain string) []proxy.PEMCert {
	var out []proxy.PEMCert
	if hosts, err := e.HostCerts(ctx); err == nil {
		for _, h := range sortedKeys(hosts) {
			if c := hosts[h]; c.valid() {
				out = append(out, proxy.PEMCert{Cert: c.CertPEM, Key: c.KeyPEM, Names: []string{h}})
			}
		}
	}
	if domain == "" {
		return out
	}
	c, err := e.PlatformCertificate(ctx)
	if err != nil || c == nil || c.Domain != domain || time.Now().After(c.NotAfter) {
		return out
	}
	return append(out, proxy.PEMCert{Cert: c.CertPEM, Key: c.KeyPEM, Names: []string{"*." + domain}})
}

// RunIn runs a shell command in a service's live container (a preview's
// seed command) and returns its output.
func (e *Engine) RunIn(ctx context.Context, serviceID, command string) (string, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return "", err
		}
		if x != e {
			return x.RunIn(cctx, serviceID, command)
		}
		ctx = cctx
	}
	name := e.Live(serviceID)
	if name == "" {
		return "", errNoLive
	}
	out, code, err := e.execRun(ctx, name, []string{"sh", "-c", command}, nil)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, fmt.Errorf("exited with code %d", code)
	}
	return out, nil
}

// RemoveEnvNetwork removes an environment's private network once its
// services are gone.
func (e *Engine) RemoveEnvNetwork(ctx context.Context, envID string) {
	e.leaveSharedPG(ctx, envID)
	_, _ = e.main.docker.NetworkDisconnect(ctx, envNetwork(envID), client.NetworkDisconnectOptions{Container: CaddyName, Force: true})
	for _, v := range e.allViews(ctx) {
		_, _ = v.docker.NetworkRemove(ctx, envNetwork(envID), client.NetworkRemoveOptions{})
	}
}
