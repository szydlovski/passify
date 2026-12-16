package engine

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"time"

	"passify/internal/store"
)

// Caddy gets a custom domain's certificate by answering the CA on ports 80
// and 443, so only once the domain's DNS points here. For a domain that
// still serves from somewhere else, Passify can get the certificate ahead
// through the connected DNS zone (DNS-01), and the switch has no gap.

const keyHostCerts = "certs.hosts"

// HostCert is the certificate of one host that Passify got through DNS,
// and how the last attempt went.
type HostCert struct {
	PlatformCert
	Status CertStatus `json:"status"`
}

// HostCerts returns them by host.
func (e *Engine) HostCerts(ctx context.Context) (map[string]HostCert, error) {
	e = e.main
	out := map[string]HostCert{}
	b, err := e.st.Setting(ctx, keyHostCerts)
	if errors.Is(err, store.ErrNotFound) || len(b) == 0 {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b, &out)
}

// updateHostCert changes one host's entry; change returning false drops it.
func (e *Engine) updateHostCert(ctx context.Context, host string, change func(*HostCert) bool) error {
	e = e.main
	e.hostCertMu.Lock()
	defer e.hostCertMu.Unlock()
	all, err := e.HostCerts(ctx)
	if err != nil {
		return err
	}
	c := all[host]
	if change(&c) {
		all[host] = c
	} else {
		delete(all, host)
	}
	b, _ := json.Marshal(all)
	return e.st.SetSetting(ctx, keyHostCerts, b)
}

// SetHostCertStatus records how getting a host's certificate is going.
func (e *Engine) SetHostCertStatus(ctx context.Context, host string, st CertStatus) error {
	st.At = time.Now().UTC()
	return e.updateHostCert(ctx, host, func(c *HostCert) bool { c.Domain, c.Status = host, st; return true })
}

// SaveHostCertificate stores a host's certificate and loads it into the
// proxy.
func (e *Engine) SaveHostCertificate(ctx context.Context, c PlatformCert, st CertStatus) error {
	st.At = time.Now().UTC()
	if err := e.updateHostCert(ctx, c.Domain, func(h *HostCert) bool { h.PlatformCert, h.Status = c, st; return true }); err != nil {
		return err
	}
	return e.main.SyncRoutes(ctx)
}

// RemoveHostCertificate forgets a host's certificate: Caddy gets its own
// again while the host is routed.
func (e *Engine) RemoveHostCertificate(ctx context.Context, host string) error {
	if err := e.updateHostCert(ctx, host, func(*HostCert) bool { return false }); err != nil {
		return err
	}
	return e.main.SyncRoutes(ctx)
}

// RoutesHost reports whether a deployed service serves host over HTTPS.
func (e *Engine) RoutesHost(ctx context.Context, host string) bool {
	rs, err := e.Routes(ctx)
	if err != nil {
		return false
	}
	for _, r := range rs {
		if r.Host == host && r.TLS {
			return true
		}
	}
	return false
}

// valid reports whether there is a certificate that can be served.
func (c HostCert) valid() bool { return c.CertPEM != "" && time.Now().Before(c.NotAfter) }

// certificate is what the certificate list shows of it.
func (c HostCert) certificate() Certificate {
	out := Certificate{Host: c.Domain, NotAfter: c.NotAfter, Staging: c.Staging, DNS: true}
	if !slices.Contains([]string{"", "ok"}, c.Status.State) {
		out.State, out.Message = c.Status.State, c.Status.Message
	}
	if blk, _ := pem.Decode([]byte(c.CertPEM)); blk != nil {
		if x, err := x509.ParseCertificate(blk.Bytes); err == nil {
			out.NotBefore, out.Issuer = x.NotBefore, x.Issuer.CommonName
			if len(x.Issuer.Organization) > 0 {
				out.Issuer = x.Issuer.Organization[0]
			}
		}
	}
	return out
}
