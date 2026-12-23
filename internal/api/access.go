package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/engine"
	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

// Protected domains: domain.access and domain.allow in a service's spec.
// The gate (gate.go) does the work. A service has one password for all its
// domains, kept as a bcrypt hash in a setting of its own and never in the
// spec, which may live in a repository.

const (
	accessPath   = gatePath + "/access"
	keyAccess    = "access." // + service id
	probeCookie  = "passify_probe"
	noPassword   = "No password is set yet, so nobody can sign in. Set one in Passify, on the service's Domains tab."
	minAccessPwd = 8
)

// accessSecret is what the setting holds.
type accessSecret struct {
	Hash    string `json:"hash"`
	Version string `json:"version"` // new with every password, so old sign-ins end
}

func (s *Server) accessSecret(ctx context.Context, serviceID string) (accessSecret, error) {
	var a accessSecret
	b, err := s.st.Setting(ctx, keyAccess+serviceID)
	if errors.Is(err, store.ErrNotFound) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal(b, &a)
}

// probeScope is what the uptime check's cookie is signed for: it asks for
// pages as a visitor who is let in.
func probeScope(serviceID, host string) string { return "probe:" + serviceID + "@" + host }

// ProbeToken is a cookie value that lets the uptime check through a
// protected domain of the service for a minute.
func (s *Server) ProbeToken(ctx context.Context, serviceID, host string) string {
	return s.gateToken(ctx, probeScope(serviceID, host), time.Now().Add(time.Minute))
}

// accessRoutes puts the check in front of every protected domain. When the
// proxy can't reach passifyd the guarded routes keep no check, and the
// proxy answers 503 for them (proxy.Refuse).
func (s *Server) accessRoutes(ctx context.Context, routes []proxy.Route) []proxy.Route {
	gates := map[string]gate{}
	var extra []proxy.Route
	up := s.eng.ProxyUpstream()
	// One route for Passify's own pages per host, for HTTPS and for plain
	// HTTP each.
	type side struct {
		host string
		tls  bool
	}
	has := map[side]bool{}
	for _, r := range routes {
		if r.ServiceID == PreviewRouteID {
			has[side{r.Host, r.TLS}] = true
		}
	}
	// One check per host and service, so routes that ask for different things
	// (an entry for the generated address and the copies of other domains)
	// all get the strictest of them.
	guards := map[string]*spec.Guard{}
	for _, r := range routes {
		if r.Guard != nil && len(r.Before) == 0 {
			k := r.Host + " " + r.ServiceID
			guards[k] = guards[k].Stricter(&spec.Guard{Mode: r.Guard.Mode, Allow: r.Guard.Allow, Open: r.Guard.Open})
		}
	}
	secrets := map[string]accessSecret{}
	failed := false
	for i := range routes {
		r := &routes[i]
		if r.Guard == nil || len(r.Before) > 0 || up == "" {
			continue // open, or a preview with protection of its own
		}
		all := guards[r.Host+" "+r.ServiceID]
		r.Guard = &proxy.Guard{Mode: all.Mode, Allow: all.Allow, Open: all.Open}
		sec, ok := secrets[r.ServiceID]
		if !ok {
			var err error
			if sec, err = s.accessSecret(ctx, r.ServiceID); err != nil {
				s.log.Warn("read access password", "service", r.ServiceID, "err", err)
				failed = true
			}
			secrets[r.ServiceID] = sec
		}
		g := gate{base: accessPath + "/" + r.ServiceID, service: r.ServiceID, cookie: "passify_access_" + r.ServiceID, what: "site",
			mode: r.Guard.Mode, plain: !r.TLS && !r.Edge, open: r.Guard.Open, limited: len(r.Guard.Allow) > 0,
			scope: strings.Join([]string{"access", r.ServiceID, r.Guard.Mode}, ":")}
		for _, a := range r.Guard.Allow {
			if p, err := spec.ParseAllow(a); err == nil {
				g.allow = append(g.allow, p)
			}
		}
		if g.mode == spec.AccessPassword {
			g.scope += ":" + sec.Version
			g.password = func(_ context.Context, got string) bool {
				bcrypts <- struct{}{} // guesses can't take every core
				defer func() { <-bcrypts }()
				return bcrypt.CompareHashAndPassword([]byte(sec.Hash), []byte(got)) == nil
			}
			if sec.Hash == "" {
				g.missing = noPassword
			}
		}
		gates[r.Host+" "+r.ServiceID] = g
		r.Before = []map[string]any{forwardAuth(up, g.base)}
		if at := (side{r.Host, r.TLS}); !has[at] {
			has[at] = true
			extra = append(extra, gateRoute(*r, up))
		}
	}
	// Which service each host by name belongs to, "" for several.
	owners := map[string]string{strings.ToLower(s.eng.PanelHost(ctx)): engine.PanelServiceID}
	for _, r := range routes {
		h := strings.ToLower(r.Host)
		if r.ServiceID == PreviewRouteID || strings.HasPrefix(h, "*") {
			continue
		}
		if o, ok := owners[h]; !ok {
			owners[h] = r.ServiceID
		} else if o != r.ServiceID {
			owners[h] = ""
		}
	}
	s.previews.mu.Lock()
	s.previews.owners = owners
	s.previews.mu.Unlock()
	if !failed { // else the gates known so far keep working
		s.previews.mu.Lock()
		s.previews.gates = gates
		s.previews.mu.Unlock()
	}
	hideGateCookies(routes, gates)
	return append(routes, extra...)
}

// hideGateCookies keeps the cookies of hosts with protection from every
// service there: another one may share the host.
func hideGateCookies(routes []proxy.Route, gates map[string]gate) {
	hosts := map[string]bool{}
	add := func(host string) {
		_, parent, _ := strings.Cut(host, ".")
		hosts[host], hosts["*."+parent] = true, true
	}
	for k := range gates {
		host, _, _ := strings.Cut(k, " ")
		add(host)
	}
	for _, r := range routes {
		if len(r.Before) > 0 {
			add(r.Host) // a preview
		}
	}
	for i := range routes {
		r := &routes[i]
		_, parent, _ := strings.Cut(r.Host, ".")
		r.HideCookies = r.ServiceID != PreviewRouteID && (len(r.Before) > 0 || hosts[r.Host] || hosts["*."+parent])
	}
}

var bcrypts = make(chan struct{}, 4)

// hostLabel is what a wildcard host stands for. Anything else in a Host
// header or a sign-in link isn't a name under it.
var hostLabel = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?$`)

// accessGate is the gate of one service on a host, and only on that host:
// its codes and cookies are good nowhere else. A wildcard's gate doesn't
// count for a host another service has by name, on whatever paths: that
// service would share the host's cookies and pages.
func (s *Server) accessGate(host, serviceID string) (gate, bool) {
	if s.previews == nil {
		return gate{}, false
	}
	host = hostOnly(host)
	s.previews.mu.Lock()
	defer s.previews.mu.Unlock()
	if g, ok := s.previews.gates[host+" "+serviceID]; ok {
		return g.on(host), true
	}
	if label, rest, ok := strings.Cut(host, "."); ok && hostLabel.MatchString(label) {
		if o, named := s.previews.owners[host]; named && o != serviceID {
			return gate{}, false
		}
		if g, ok := s.previews.gates["*."+rest+" "+serviceID]; ok {
			return g.on(host), true
		}
	}
	return gate{}, false
}

// accessFront answers accessPath/<service>/check and /auth. Anything it
// doesn't know is refused.
func (s *Server) accessFront(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, page, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, accessPath+"/"), "/")
	g, ok := s.accessGate(r.Host, id)
	if !ok || page != "check" && page != "auth" {
		http.Error(w, "Passify can't check who you are right now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	if page == "check" {
		s.gateCheck(w, r, g, hostOnly(r.Host))
		return
	}
	s.gateAuth(w, r, g, hostOnly(r.Host))
}

type accessView struct {
	PasswordSet bool `json:"passwordSet"`
	// Domains that ask for a password while none is set let nobody in.
	Warnings []string `json:"warnings,omitempty"`
}

// getAccess: GET /api/v1/services/{id}/access
func (s *Server) getAccess(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	a, err := s.accessSecret(r.Context(), v.ID)
	if err != nil {
		return err
	}
	writeJSON(w, 200, accessView{PasswordSet: a.Hash != "", Warnings: s.accessWarnings(r.Context(), v.ID, v.Spec)})
	return nil
}

// putAccess: PUT /api/v1/services/{id}/access {"password": "…"}; "" removes
// it. Everyone signed in with the old password signs in again.
func (s *Server) putAccess(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var body struct {
		Password *string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.Password == nil {
		return errf(422, "invalid", "", `send {"password": "…"}, or "" to remove it`)
	}
	pw := *body.Password
	var raw []byte
	if pw != "" {
		if len(pw) < minAccessPwd || len(pw) > 72 {
			return errf(422, "invalid", "", "the password needs 8 to 72 characters")
		}
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		raw, _ = json.Marshal(accessSecret{Hash: string(h), Version: randomString(6)})
	}
	if err := s.st.SetSetting(r.Context(), keyAccess+v.ID, raw); err != nil {
		return err
	}
	if err := s.eng.SyncRoutes(r.Context()); err != nil {
		s.log.Warn("sync routes after a new access password", "err", err)
	}
	writeJSON(w, 200, accessView{PasswordSet: pw != "", Warnings: s.accessWarnings(r.Context(), v.ID, v.Spec)})
	return nil
}

// copyAccess gives a copy of a service (a preview, a cloned environment)
// the original's password, so a protected domain stays usable there.
func (s *Server) copyAccess(ctx context.Context, from, to string) {
	b, err := s.st.Setting(ctx, keyAccess+from)
	if err == nil {
		err = s.st.SetSetting(ctx, keyAccess+to, b)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Warn("copy access password", "err", err)
	}
}

// accessWarnings are the parts of a service's protection that don't do what
// someone may expect.
func (s *Server) accessWarnings(ctx context.Context, serviceID string, sp *spec.Service) []string {
	if sp == nil {
		return nil
	}
	var guarded, open []string
	var out []string
	password, signin := false, false
	for _, d := range sp.Served() {
		name := d.Host
		if d.Platform() {
			name = "the generated address"
		}
		g := d.Guard()
		switch {
		case g != nil:
			guarded = append(guarded, name)
			password = password || g.Mode == spec.AccessPassword
			signin = signin || g.Mode == spec.AccessSignin
			if len(g.Allow) > 0 && d.Proxied && !s.throughTunnel(ctx, d.Host) {
				out = append(out, fmt.Sprintf("%s goes through Cloudflare's proxy, so Passify sees Cloudflare's address instead of the visitor's: allow would shut everyone out", d.Host))
			}
		case !d.Platform() || d.Access == spec.AccessPublic:
			open = append(open, name)
		}
	}
	if len(guarded) == 0 {
		return out
	}
	if len(open) > 0 {
		out = append(out, fmt.Sprintf("%s is protected, but %s still opens the same service to everyone", strings.Join(guarded, ", "), strings.Join(slices.Compact(open), ", ")))
	}
	if password {
		if a, err := s.accessSecret(ctx, serviceID); err == nil && a.Hash == "" {
			out = append(out, "no password is set, so nobody can open the protected domains: set one on the Domains tab, or with passify domains password <service>")
		}
	}
	if signin && s.eng.PanelHost(ctx) == "" {
		out = append(out, "Passify sign-in needs the panel to have a domain (Settings → Domains)")
	}
	return out
}

func (s *Server) throughTunnel(ctx context.Context, host string) bool {
	return s.dns != nil && s.dns.ThroughTunnel(ctx, host)
}

// checkRedirects refuses a spec whose redirects would send visitors round in
// a circle through other services' redirects.
func (s *Server) checkRedirects(ctx context.Context, selfID string, sp *spec.Service) error {
	if !slices.ContainsFunc(sp.Domains, func(d spec.Domain) bool { return !d.Serves() }) {
		return nil
	}
	all, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	ds := slices.Clone(sp.Domains)
	for _, o := range all {
		if o.ID == selfID {
			continue
		}
		if osp, err := s.st.Spec(ctx, o.ID, o.Revision); err == nil && osp != nil {
			ds = append(ds, osp.Domains...)
		}
	}
	if h := spec.RedirectLoop(ds); h != "" {
		return &apiError{Status: 409, Code: "redirect_loop", Message: h + " would redirect in a circle",
			Hint: "point the redirect at a host that serves something"}
	}
	return nil
}

// copiedDomains are a copied service's domains (see spec.MergeDomains). A
// preview has no uptime check.
func copiedDomains(ds []spec.Domain, preview bool) []spec.Domain {
	ds = spec.MergeDomains(ds)
	for i := range ds {
		if preview {
			ds[i].Uptime = nil
		}
	}
	return ds
}
