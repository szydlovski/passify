package engine

import (
	"context"
	"testing"
	"time"
)

func TestHostCertificates(t *testing.T) {
	e, _ := testEngine(t, Config{})
	ctx := context.Background()
	set := func(host string, notAfter time.Time) {
		t.Helper()
		err := e.updateHostCert(ctx, host, func(c *HostCert) bool {
			c.PlatformCert = PlatformCert{Domain: host, CertPEM: "cert " + host, KeyPEM: "key", NotAfter: notAfter}
			c.Status = CertStatus{State: "ok"}
			return true
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	set("shop.example.com", time.Now().Add(time.Hour))
	set("old.example.com", time.Now().Add(-time.Hour))
	if err := e.SetHostCertStatus(ctx, "new.example.com", CertStatus{State: "issuing"}); err != nil {
		t.Fatal(err)
	}
	// Only a certificate that can be served reaches the proxy: for the
	// others the proxy keeps getting its own.
	got := e.loadedCerts(ctx, "")
	if len(got) != 1 || !got[0].Covers("shop.example.com") || got[0].Covers("www.shop.example.com") {
		t.Fatalf("loaded %+v", got)
	}
	// A failed renewal keeps the certificate that still works.
	if err := e.SetHostCertStatus(ctx, "shop.example.com", CertStatus{State: "error", Message: "no"}); err != nil {
		t.Fatal(err)
	}
	if got := e.loadedCerts(ctx, ""); len(got) != 1 {
		t.Fatalf("a failed renewal dropped the certificate: %+v", got)
	}
	all, _ := e.HostCerts(ctx)
	if c := all["shop.example.com"].certificate(); c.State != "error" || !c.DNS || c.NotAfter.IsZero() {
		t.Fatalf("listed as %+v", c)
	}
}
