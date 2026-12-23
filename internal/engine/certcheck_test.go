package engine

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func TestServedCertificate(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	end := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"a.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: end}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	crt := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if h.ServerName == "a.test" || h.ServerName == "passify-check.w.test" {
			return crt, nil
		}
		return nil, errors.New("none")
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { _ = c.(*tls.Conn).Handshake(); c.Close() }(c)
		}
	}()
	ctx, addr := context.Background(), ln.Addr().String()
	for _, h := range []string{"a.test", "*.w.test"} {
		if c, err := servedCertificate(ctx, addr, h); err != nil || !c.NotAfter.Equal(end) {
			t.Errorf("%s: %+v %v", h, c, err)
		}
	}
	if c, err := servedCertificate(ctx, addr, "b.test"); err != nil || !c.NotAfter.IsZero() {
		t.Errorf("no certificate: %+v %v", c, err)
	}
	if _, err := servedCertificate(ctx, "127.0.0.1:1", "a.test"); err == nil {
		t.Error("a proxy that doesn't answer isn't a missing certificate")
	}
}

func TestCertErrors(t *testing.T) {
	got := certErrors(strings.NewReader(`{"level":"info","logger":"tls.obtain","msg":"obtaining certificate","identifier":"a.test"}
not json
{"level":"error","ts":1.1,"logger":"tls.obtain","msg":"could not get certificate from issuer","identifier":"a.test","issuer":"x","error":"first"}
{"level":"error","ts":1.2,"logger":"tls.obtain","msg":"will retry","identifier":"a.test","error":"HTTP 400 - DNS problem: NXDOMAIN"}
{"level":"error","logger":"http.log.error","error":"dial tcp"}
`))
	if len(got) != 1 || got["a.test"] != "HTTP 400 - DNS problem: NXDOMAIN" {
		t.Errorf("%v", got)
	}
}
