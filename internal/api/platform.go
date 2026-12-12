package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"passify/internal/dns"
	"passify/internal/engine"
)

// The platform domain: one wildcard record and certificate give every
// routed service <service>-<environment>-<project>.<domain>.

type platformView struct {
	Domain string `json:"domain"`
	// Example is what a service's generated address looks like.
	Example     string             `json:"example,omitempty"`
	Certificate engine.CertStatus  `json:"certificate"`
	DNS         *dns.HostStatus    `json:"dns,omitempty"`
	Covered     bool               `json:"covered"` // a connected DNS zone holds the wildcard
	Issuing     bool               `json:"issuing"`
	Hosts       []platformHostView `json:"hosts"`
}

type platformHostView struct {
	Host      string `json:"host"`
	ServiceID string `json:"serviceId"`
	// Shadowed: a record Passify didn't make answers this name, so the
	// wildcard never reaches it.
	Shadowed bool `json:"shadowed,omitempty"`
}

func (s *Server) platformState(ctx context.Context) (platformView, error) {
	v := platformView{Domain: s.eng.PlatformDomain(ctx), Hosts: []platformHostView{}}
	v.Certificate = s.eng.PlatformCertStatus(ctx)
	if c, err := s.eng.PlatformCertificate(ctx); err == nil && c != nil && c.Domain == v.Domain && v.Certificate.State != "issuing" {
		if time.Now().Before(c.NotAfter) {
			v.Certificate.State, v.Certificate.NotAfter = "ok", c.NotAfter
		} else {
			v.Certificate.State, v.Certificate.Message = "error", "the wildcard certificate expired; renew it"
		}
	}
	if v.Domain == "" {
		return v, nil
	}
	v.Example = engine.PlatformHost("web", "production", "shop", v.Domain)
	if s.dns != nil {
		v.Covered = s.dns.Covers(ctx, "*."+v.Domain)
		for _, st := range s.dns.Status() {
			if st.Host == "*."+v.Domain {
				st := st
				v.DNS = &st
			}
		}
	}
	if s.wildcard != nil {
		v.Issuing = s.wildcard.Running()
	}
	routes, err := s.eng.Routes(ctx)
	if err != nil {
		return v, err
	}
	shadowed := map[string]bool{}
	if v.DNS != nil {
		for _, h := range v.DNS.Shadowed {
			shadowed[h] = true
		}
	}
	seen := map[string]bool{}
	for _, r := range routes {
		if r.Generated && !seen[r.Host] {
			seen[r.Host] = true
			v.Hosts = append(v.Hosts, platformHostView{Host: r.Host, ServiceID: r.ServiceID, Shadowed: shadowed[r.Host]})
		}
	}
	return v, nil
}

func (s *Server) getPlatform(w http.ResponseWriter, r *http.Request) error {
	v, err := s.platformState(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// putPlatform sets the platform domain: PUT {"domain": "apps.example.com"};
// "" removes it. With a DNS connection for the domain, Passify writes the
// wildcard record and gets the wildcard certificate.
func (s *Server) putPlatform(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Domain string `json:"domain"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(req.Domain)), "*.")
	if d != "" && !engine.ValidPlatformDomain(d) {
		return errf(400, "invalid", "a domain like apps.example.com; services get <name>-<env>-<project>.apps.example.com", "%q isn't a domain name", req.Domain)
	}
	if err := s.eng.SetPlatformDomain(r.Context(), d); err != nil {
		return errf(400, "invalid", "", "%v", err)
	}
	s.log.Info("platform domain set", "domain", d, "by", actor(r))
	if d != "" && s.wildcard != nil {
		s.wildcard.Start(false)
	}
	s.notify("dns")
	return s.getPlatform(w, r)
}

// renewPlatformCert asks for a new wildcard certificate now.
func (s *Server) renewPlatformCert(w http.ResponseWriter, r *http.Request) error {
	if s.eng.PlatformDomain(r.Context()) == "" {
		return errf(409, "no_platform_domain", "set a platform domain first", "there is no platform domain")
	}
	if s.wildcard == nil {
		return errf(409, "unavailable", "", "certificates are not managed here")
	}
	if s.dns == nil || !s.dns.Covers(r.Context(), "*."+s.eng.PlatformDomain(r.Context())) {
		return errf(409, "no_zone", "connect the DNS provider that holds the domain under Settings → Domains", "no connected DNS zone covers the platform domain")
	}
	s.wildcard.Start(true)
	return s.getPlatform(w, r)
}
