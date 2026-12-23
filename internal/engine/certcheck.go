package engine

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// ServedCertificate is the certificate the proxy hands to visitors of an
// HTTPS host right now.
type ServedCertificate struct {
	Host      string
	NotBefore time.Time
	NotAfter  time.Time // zero: none
}

// CertificateHosts are the hosts the proxy serves HTTPS for itself (not
// those Cloudflare serves, nor names only this machine knows). A wildcard
// stands for one name under it.
func (e *Engine) CertificateHosts(ctx context.Context) ([]string, error) {
	routes, err := e.Routes(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range routes {
		if !r.TLS || isLocalHost(r.Host) || seen[r.Host] {
			continue
		}
		seen[r.Host] = true
		out = append(out, r.Host)
	}
	return out, nil
}

// ServedCertificate asks the proxy at addr for host's certificate. An
// error means the proxy itself didn't answer.
func (e *Engine) ServedCertificate(ctx context.Context, host string) (ServedCertificate, error) {
	return servedCertificate(ctx, e.ProxyAddr(true), host)
}

func servedCertificate(ctx context.Context, addr, host string) (ServedCertificate, error) {
	out := ServedCertificate{Host: host}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return out, err
	}
	defer conn.Close()
	name := host
	if rest, ok := strings.CutPrefix(host, "*."); ok {
		name = "passify-check." + rest
	}
	// Only the dates matter here: a certificate browsers don't trust is
	// what the uptime check reports.
	c := tls.Client(conn, &tls.Config{ServerName: name, InsecureSkipVerify: true})
	if err := c.HandshakeContext(ctx); err != nil {
		return out, nil // connected, but no certificate for this name
	}
	if cs := c.ConnectionState().PeerCertificates; len(cs) > 0 {
		out.NotBefore, out.NotAfter = cs[0].NotBefore, cs[0].NotAfter
	}
	return out, nil
}

// CertificateErrors is why the proxy last failed to get a certificate, by
// host, from its log of the last two days.
func (e *Engine) CertificateErrors(ctx context.Context) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rc, err := e.main.docker.ContainerLogs(ctx, CaddyName, client.ContainerLogsOptions{ShowStderr: true, Since: "48h", Tail: "5000"})
	if err != nil {
		return nil
	}
	defer rc.Close()
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		_, err := stdcopy.StdCopy(io.Discard, pw, rc)
		pw.CloseWithError(err)
	}()
	return certErrors(pr)
}

func certErrors(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l struct {
			Level, Logger, Identifier, Error string
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Level != "error" || !strings.HasPrefix(l.Logger, "tls") || l.Identifier == "" || l.Error == "" {
			continue
		}
		msg := l.Error
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		out[l.Identifier] = strings.ToValidUTF8(msg, "")
	}
	return out
}
