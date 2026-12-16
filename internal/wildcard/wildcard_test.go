package wildcard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/dns"
	"passify/internal/secret"
	"passify/internal/store"
)

// fakeCF is just enough of Cloudflare's API for one zone.
type fakeCF struct {
	mu   sync.Mutex
	recs []dns.Record
	seen []string
	n    int
}

func (f *fakeCF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(v any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": v, "result_info": map[string]any{"page": 1, "total_pages": 1}})
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) == 1:
		reply([]dns.Zone{{ID: "z1", Name: "example.com", Status: "active"}})
	case r.Method == "POST":
		var rec dns.Record
		_ = json.NewDecoder(r.Body).Decode(&rec)
		f.n++
		rec.ID = fmt.Sprint(f.n)
		f.recs = append(f.recs, rec)
		f.seen = append(f.seen, rec.Type+" "+rec.Name)
		reply(rec)
	case r.Method == "DELETE":
		for i, rec := range f.recs {
			if rec.ID == parts[3] {
				f.recs = append(f.recs[:i], f.recs[i+1:]...)
			}
		}
		reply(map[string]string{})
	default:
		var out []dns.Record
		for _, rec := range f.recs {
			if n := r.URL.Query().Get("name"); n == "" || n == rec.Name {
				out = append(out, rec)
			}
		}
		reply(out)
	}
}

// With PEBBLE set to a pebble binary (and PEBBLE_DIR to its source, for
// its test certificate), get a wildcard certificate end to end. Pebble
// accepts every challenge (PEBBLE_VA_ALWAYS_VALID), so this checks the
// ACME exchange and the DNS writes, not DNS itself.
func TestObtainWithPebble(t *testing.T) {
	bin, dir := os.Getenv("PEBBLE"), os.Getenv("PEBBLE_DIR")
	if bin == "" || dir == "" {
		t.Skip("set PEBBLE and PEBBLE_DIR")
	}
	cmd := exec.Command(bin, "-config", "test/config/pebble-config.json")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PEBBLE_VA_ALWAYS_VALID=1", "PEBBLE_VA_NOSLEEP=1", "PEBBLE_WFE_NONCEREJECT=0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	for i := 0; ; i++ {
		if _, err := cl.Get("https://127.0.0.1:14000/dir"); err == nil {
			break
		}
		if i > 50 {
			t.Fatal("pebble did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}

	tmp := t.TempDir()
	box, _ := secret.Open(filepath.Join(tmp, "key"))
	st, err := store.Open(filepath.Join(tmp, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cf := &fakeCF{}
	srv := httptest.NewServer(cf)
	defer srv.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := dns.New(st, log)
	m.SetCloudflareBase(srv.URL)
	ctx := context.Background()
	if _, err := m.AddConnection(ctx, "cloudflare", "cf", "tok"); err != nil {
		t.Fatal(err)
	}
	iss := &Issuer{St: st, DNS: m, Log: log, Directory: "https://127.0.0.1:14000/dir", HTTPClient: cl, Propagation: time.Millisecond}
	c, err := iss.Obtain(ctx, "apps.example.com")
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode([]byte(c.CertPEM))
	leaf, err := x509.ParseCertificate(blk.Bytes)
	if err != nil || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "*.apps.example.com" {
		t.Fatalf("certificate: %v %v", err, leaf.DNSNames)
	}
	if _, err := tls.X509KeyPair([]byte(c.CertPEM), []byte(c.KeyPEM)); err != nil {
		t.Fatal("key does not match:", err)
	}
	if len(cf.seen) != 1 || cf.seen[0] != "TXT _acme-challenge.apps.example.com" || len(cf.recs) != 0 {
		t.Fatalf("dns: wrote %v, left %v", cf.seen, cf.recs)
	}
	// A single host gets a certificate for exactly that name.
	one, err := iss.ObtainHost(ctx, "shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	blk, _ = pem.Decode([]byte(one.CertPEM))
	if leaf, err = x509.ParseCertificate(blk.Bytes); err != nil || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "shop.example.com" || one.Domain != "shop.example.com" {
		t.Fatalf("certificate: %v %+v", err, leaf)
	}
	if cf.seen[1] != "TXT _acme-challenge.shop.example.com" || len(cf.recs) != 0 {
		t.Fatalf("dns: wrote %v, left %v", cf.seen, cf.recs)
	}
	// The account is kept: a renewal reuses it.
	if _, err := iss.Obtain(ctx, "apps.example.com"); err != nil {
		t.Fatal("renewal:", err)
	}
}
