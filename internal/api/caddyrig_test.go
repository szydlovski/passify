package api

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/proxy"
)

// caddyRig is a real Caddy (CADDY_BIN) serving the routes the engine makes,
// with passifyd's own handler and an app that echoes requests behind it. Its
// way out is a dead proxy, so it never asks anyone for a certificate.
type caddyRig struct {
	t             *testing.T
	http, tls     int
	admin         string
	caddy         *proxy.Caddy
	app, passifyd string
	data          string
}

func newRig(t *testing.T, passifyd http.Handler, certHosts string, routes []proxy.Route) *caddyRig {
	t.Helper()
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("set CADDY_BIN to a caddy binary")
	}
	r := &caddyRig{t: t, http: freePort(t), tls: freePort(t), data: t.TempDir(), app: echoApp(t, "APP"),
		admin: fmt.Sprintf("127.0.0.1:%d", freePort(t))}
	if passifyd != nil {
		p := httptest.NewServer(passifyd)
		t.Cleanup(p.Close)
		r.passifyd = strings.TrimPrefix(p.URL, "http://")
	}
	r.caddy = proxy.New(proxy.Config{HTTPPort: r.http, HTTPSPort: r.tls, AdminURL: "http://" + r.admin})
	if certHosts != "" {
		r.caddy.SetCertificates([]proxy.PEMCert{testCert(t, strings.Fields(certHosts)...)})
	}
	file := filepath.Join(r.data, "caddy.json")
	if err := os.WriteFile(file, r.config(routes), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "--config", file)
	const dead = "http://127.0.0.1:1"
	cmd.Env = append(os.Environ(), "HTTPS_PROXY="+dead, "https_proxy="+dead, "HTTP_PROXY="+dead, "http_proxy="+dead, "NO_PROXY=", "no_proxy=",
		"XDG_DATA_HOME="+r.data, "XDG_CONFIG_HOME="+r.data)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for range 200 {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.http)); err == nil {
			c.Close()
			return r
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("caddy didn't start")
	return nil
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func testCert(t *testing.T, names ...string) proxy.PEMCert {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(k)
	return proxy.PEMCert{Cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Key: string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})), Names: names}
}

// echoApp answers with its name and what reached it.
func echoApp(t *testing.T, name string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s uri=%s cookie=%q xff=%v", name, r.RequestURI, r.Header.Get("Cookie"), r.Header["X-Forwarded-For"])
	}))
	t.Cleanup(s.Close)
	return strings.TrimPrefix(s.URL, "http://")
}

// config is what the proxy would be given, with upstreams that exist here:
// containers become the echo app, loopback addresses stay.
func (r *caddyRig) config(routes []proxy.Route) []byte {
	rs := append([]proxy.Route(nil), routes...)
	for i := range rs {
		if rs[i].ServiceID != PreviewRouteID && !strings.HasPrefix(rs[i].Upstream, "127.") {
			rs[i].Upstream = r.app
		}
	}
	doc := r.caddy.Render(rs)
	doc["admin"] = map[string]any{"listen": r.admin}
	b, err := json.Marshal(doc)
	if err != nil {
		r.t.Fatal(err)
	}
	return []byte(strings.ReplaceAll(string(b), "host.docker.internal:7171", r.passifyd))
}

func (r *caddyRig) load(routes []proxy.Route) {
	r.t.Helper()
	res, err := http.Post("http://"+r.admin+"/load", "application/json", strings.NewReader(string(r.config(routes))))
	if err != nil {
		r.t.Fatal(err)
	}
	msg, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		r.t.Fatalf("load: %d %s", res.StatusCode, msg)
	}
}

// get asks over HTTPS, plain over HTTP; both return "status location body".
func (r *caddyRig) get(host, uri string, headers ...string) string {
	r.t.Helper()
	c, err := tls.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.tls), &tls.Config{ServerName: strings.TrimSuffix(host, "."), InsecureSkipVerify: true})
	if err != nil {
		return "no TLS: " + err.Error()
	}
	return r.ask(c, host, uri, headers)
}

func (r *caddyRig) plain(host, uri string, headers ...string) string {
	r.t.Helper()
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.http))
	if err != nil {
		r.t.Fatal(err)
	}
	return r.ask(c, host, uri, headers)
}

func (r *caddyRig) ask(c net.Conn, host, uri string, headers []string) string {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", uri, host)
	for _, h := range headers {
		fmt.Fprintf(c, "%s\r\n", h)
	}
	fmt.Fprint(c, "\r\n")
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return "no answer: " + err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return fmt.Sprintf("%d %s %s", res.StatusCode, res.Header.Get("Location"), b)
}
