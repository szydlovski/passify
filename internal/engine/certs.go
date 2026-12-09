package engine

import (
	"archive/tar"
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"
)

// Certificate is what Caddy holds for one host.
type Certificate struct {
	Host      string    `json:"host"`
	Issuer    string    `json:"issuer"`
	NotBefore time.Time `json:"notBefore"`
	NotAfter  time.Time `json:"notAfter"`
	Staging   bool      `json:"staging,omitempty"`
}

var certCache struct {
	sync.Mutex
	at    time.Time
	certs map[string]Certificate
}

// Certificates reads the certificates Caddy has obtained, keyed by host.
// Caddy renews them on its own about 30 days before they expire; this only
// reports. Results are cached for a minute.
func (e *Engine) Certificates(ctx context.Context) (map[string]Certificate, error) {
	certCache.Lock()
	defer certCache.Unlock()
	if certCache.certs != nil && time.Since(certCache.at) < time.Minute {
		return certCache.certs, nil
	}
	res, err := e.docker.CopyFromContainer(ctx, CaddyName, client.CopyFromContainerOptions{SourcePath: "/data/caddy/certificates"})
	out := map[string]Certificate{}
	if err != nil {
		// No certificates directory yet: nothing has been issued.
		certCache.certs, certCache.at = out, time.Now()
		return out, nil
	}
	defer res.Content.Close()
	tr := tar.NewReader(res.Content)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if !strings.HasSuffix(h.Name, ".crt") || h.Size > 1<<20 {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			break
		}
		blk, _ := pem.Decode(b)
		if blk == nil {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			continue
		}
		// certificates/<issuer dir>/<host>/<host>.crt
		dir := path.Base(path.Dir(path.Dir(h.Name)))
		host := strings.TrimSuffix(path.Base(h.Name), ".crt")
		issuer := c.Issuer.Organization
		name := c.Issuer.CommonName
		if len(issuer) > 0 {
			name = issuer[0]
		}
		cert := Certificate{Host: host, Issuer: name, NotBefore: c.NotBefore, NotAfter: c.NotAfter, Staging: strings.Contains(dir, "staging")}
		if old, ok := out[host]; !ok || cert.NotAfter.After(old.NotAfter) {
			out[host] = cert
		}
	}
	certCache.certs, certCache.at = out, time.Now()
	return out, nil
}
