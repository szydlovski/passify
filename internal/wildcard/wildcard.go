// Package wildcard gets the platform domain's wildcard certificate from an
// ACME CA (Let's Encrypt) with a DNS-01 challenge, written through the DNS
// connection Passify already has. A wildcard certificate can only be had
// through DNS-01, and doing it here keeps the stock Caddy image: Passify
// hands Caddy the finished certificate.
package wildcard

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"passify/internal/dns"
	"passify/internal/engine"
	"passify/internal/store"
)

const keyAccount = "platform.acmeAccount"

// Issuer obtains and renews the wildcard.
type Issuer struct {
	St        *store.Store
	Eng       *engine.Engine
	DNS       *dns.Manager
	Log       *slog.Logger
	Email     string
	Directory string // ACME directory URL; default Let's Encrypt
	// Propagation is how long to wait after writing the TXT record.
	Propagation time.Duration
	// HTTPClient talks to the CA (tests: a client trusting Pebble).
	HTTPClient *http.Client

	mu      sync.Mutex
	running bool
	hosts   map[string]bool // single hosts being issued
	one     sync.Mutex      // one exchange with the CA at a time
}

// RenewBefore is how long before expiry a new certificate is fetched.
const RenewBefore = 30 * 24 * time.Hour

// Due reports whether the platform domain needs a (new) certificate.
func (i *Issuer) Due(ctx context.Context) (string, bool) {
	domain := i.Eng.PlatformDomain(ctx)
	if domain == "" || i.DNS == nil || !i.DNS.Covers(ctx, "*."+domain) {
		return domain, false
	}
	c, err := i.Eng.PlatformCertificate(ctx)
	if err != nil || c == nil || c.Domain != domain || time.Until(c.NotAfter) < RenewBefore {
		return domain, true
	}
	return domain, false
}

// Start issues in the background unless an issuance is already running.
// force skips the "still valid" check.
func (i *Issuer) Start(force bool) bool {
	i.mu.Lock()
	if i.running {
		i.mu.Unlock()
		return false
	}
	i.running = true
	i.mu.Unlock()
	go func() {
		defer func() {
			i.mu.Lock()
			i.running = false
			i.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		domain, due := i.Due(ctx)
		if domain == "" {
			return
		}
		if !due && !force {
			return
		}
		if i.DNS == nil || !i.DNS.Covers(ctx, "*."+domain) {
			i.Eng.SetPlatformCertStatus(ctx, engine.CertStatus{State: "error",
				Message: "no connected DNS zone covers " + domain + "; connect Cloudflare under Settings → Domains"})
			return
		}
		i.Eng.SetPlatformCertStatus(ctx, engine.CertStatus{State: "issuing", Message: "asking the CA for *." + domain})
		c, err := i.Obtain(ctx, domain)
		if err != nil {
			i.Log.Warn("wildcard certificate", "domain", domain, "err", err)
			i.Eng.SetPlatformCertStatus(ctx, engine.CertStatus{State: "error", Message: err.Error()})
			return
		}
		if err := i.Eng.SavePlatformCertificate(ctx, c); err != nil {
			i.Eng.SetPlatformCertStatus(ctx, engine.CertStatus{State: "error", Message: "saved, but the proxy refused it: " + err.Error()})
			return
		}
		i.Log.Info("wildcard certificate issued", "domain", domain, "notAfter", c.NotAfter)
		i.Eng.SetPlatformCertStatus(ctx, engine.CertStatus{State: "ok", NotAfter: c.NotAfter, Issuer: issuerName(c.CertPEM)})
	}()
	return true
}

// Run checks twice a day and renews when due.
func (i *Issuer) Run(ctx context.Context) {
	t := time.NewTimer(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, due := i.Due(ctx); due {
				i.Start(false)
			}
			i.renewHosts(ctx)
			t.Reset(12 * time.Hour)
		}
	}
}

// Running reports whether an issuance is in progress.
func (i *Issuer) Running() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.running
}

func (i *Issuer) account(ctx context.Context) (*ecdsa.PrivateKey, error) {
	if b, err := i.St.Setting(ctx, keyAccount); err == nil && len(b) > 0 {
		blk, _ := pem.Decode(b)
		if blk != nil {
			if k, err := x509.ParseECPrivateKey(blk.Bytes); err == nil {
				return k, nil
			}
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, _ := x509.MarshalECPrivateKey(k)
	if err := i.St.SetSetting(ctx, keyAccount, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})); err != nil {
		return nil, err
	}
	return k, nil
}

// Obtain gets the certificate for *.domain.
func (i *Issuer) Obtain(ctx context.Context, domain string) (engine.PlatformCert, error) {
	return i.obtain(ctx, "*."+domain)
}

// ObtainHost gets the certificate for a single host. Its DNS may still
// point elsewhere: the CA only looks at the TXT record.
func (i *Issuer) ObtainHost(ctx context.Context, host string) (engine.PlatformCert, error) {
	return i.obtain(ctx, host)
}

// StartHost gets host's certificate in the background, unless that is
// already under way. The outcome is in the engine's HostCerts.
func (i *Issuer) StartHost(host string) bool {
	i.mu.Lock()
	if i.hosts[host] {
		i.mu.Unlock()
		return false
	}
	if i.hosts == nil {
		i.hosts = map[string]bool{}
	}
	i.hosts[host] = true
	i.mu.Unlock()
	_ = i.Eng.SetHostCertStatus(context.Background(), host, engine.CertStatus{State: "issuing", Message: "asking the CA for " + host})
	go func() {
		defer func() {
			i.mu.Lock()
			delete(i.hosts, host)
			i.mu.Unlock()
		}()
		i.one.Lock()
		defer i.one.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		c, err := i.ObtainHost(ctx, host)
		if err == nil {
			err = i.Eng.SaveHostCertificate(ctx, c, engine.CertStatus{State: "ok", NotAfter: c.NotAfter, Issuer: issuerName(c.CertPEM)})
		}
		if err != nil {
			i.Log.Warn("certificate through DNS", "host", host, "err", err)
			_ = i.Eng.SetHostCertStatus(context.WithoutCancel(ctx), host, engine.CertStatus{State: "error", Message: err.Error()})
			return
		}
		i.Log.Info("certificate through DNS issued", "host", host, "notAfter", c.NotAfter)
	}()
	return true
}

// renewHosts renews the single hosts that are still served here, picks up
// an attempt a restart cut off, and forgets expired certificates of hosts
// that are gone.
func (i *Issuer) renewHosts(ctx context.Context) {
	all, err := i.Eng.HostCerts(ctx)
	if err != nil || i.DNS == nil {
		return
	}
	for h, c := range all {
		if c.Status.State == "issuing" {
			i.StartHost(h)
			continue
		}
		if time.Until(c.NotAfter) >= RenewBefore {
			continue
		}
		switch {
		case i.Eng.RoutesHost(ctx, h) && c.CertPEM != "" && i.DNS.Covers(ctx, h):
			i.StartHost(h)
		case c.CertPEM != "" && time.Now().After(c.NotAfter):
			if err := i.Eng.RemoveHostCertificate(ctx, h); err != nil {
				i.Log.Warn("forget expired certificate", "host", h, "err", err)
			}
		}
	}
}

// obtain runs the whole ACME exchange for name, a host or a wildcard.
func (i *Issuer) obtain(ctx context.Context, name string) (engine.PlatformCert, error) {
	domain := strings.TrimPrefix(name, "*.")
	var out engine.PlatformCert
	key, err := i.account(ctx)
	if err != nil {
		return out, err
	}
	dir := i.Directory
	if dir == "" {
		dir = acme.LetsEncryptURL
	}
	cl := &acme.Client{Key: key, DirectoryURL: dir, UserAgent: "passify", HTTPClient: i.HTTPClient}
	acct := &acme.Account{}
	if i.Email != "" {
		acct.Contact = []string{"mailto:" + i.Email}
	}
	if _, err := cl.Register(ctx, acct, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return out, fmt.Errorf("ACME account: %w", err)
	}
	order, err := cl.AuthorizeOrder(ctx, acme.DomainIDs(name))
	if err != nil {
		return out, fmt.Errorf("ACME order: %w", err)
	}
	for _, u := range order.AuthzURLs {
		z, err := cl.GetAuthorization(ctx, u)
		if err != nil {
			return out, err
		}
		if z.Status == acme.StatusValid {
			continue
		}
		var ch *acme.Challenge
		for _, c := range z.Challenges {
			if c.Type == "dns-01" {
				ch = c
			}
		}
		if ch == nil {
			return out, errors.New("the CA offered no dns-01 challenge")
		}
		val, err := cl.DNS01ChallengeRecord(ch.Token)
		if err != nil {
			return out, err
		}
		cleanup, err := i.DNS.SetTXT(ctx, "_acme-challenge."+domain, val)
		if err != nil {
			return out, err
		}
		wait := i.Propagation
		if wait == 0 {
			wait = 20 * time.Second
		}
		select {
		case <-ctx.Done():
			cleanup(context.WithoutCancel(ctx))
			return out, ctx.Err()
		case <-time.After(wait):
		}
		_, err = cl.Accept(ctx, ch)
		if err == nil {
			_, err = cl.WaitAuthorization(ctx, z.URI)
		}
		cleanup(context.WithoutCancel(ctx))
		if err != nil {
			return out, fmt.Errorf("DNS challenge for %s: %w", name, err)
		}
	}
	if order, err = cl.WaitOrder(ctx, order.URI); err != nil {
		return out, fmt.Errorf("ACME order: %w", err)
	}
	ck, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return out, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
	}, ck)
	if err != nil {
		return out, err
	}
	ders, _, err := cl.CreateCertFromOrder(ctx, order, csr, true)
	if err != nil {
		return out, fmt.Errorf("ACME certificate: %w", err)
	}
	var chain strings.Builder
	for _, d := range ders {
		_ = pem.Encode(&chain, &pem.Block{Type: "CERTIFICATE", Bytes: d})
	}
	leaf, err := x509.ParseCertificate(ders[0])
	if err != nil {
		return out, err
	}
	kder, _ := x509.MarshalECPrivateKey(ck)
	return engine.PlatformCert{
		Domain: domain, CertPEM: chain.String(),
		KeyPEM:   string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})),
		NotAfter: leaf.NotAfter, IssuedAt: time.Now().UTC(),
		Staging: strings.Contains(dir, "staging"),
	}, nil
}

func issuerName(certPEM string) string {
	blk, _ := pem.Decode([]byte(certPEM))
	if blk == nil {
		return ""
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return ""
	}
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return c.Issuer.CommonName
}
