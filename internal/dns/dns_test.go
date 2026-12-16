package dns

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"passify/internal/secret"
	"passify/internal/store"
)

// fakeCF is a tiny in-memory Cloudflare: zones, records, comment filters.
type fakeCF struct {
	mu      sync.Mutex
	token   string
	zones   []Zone
	records map[string][]Record // zone id → records
	n       int
}

func (f *fakeCF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(code int, result any) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"success": code < 300, "errors": []any{}, "result": result,
			"result_info": map[string]any{"page": 1, "total_pages": 1}})
	}
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(403)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": 9109, "message": "Invalid access token"}}})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) == 1 && parts[0] == "zones":
		var zs []map[string]any
		for _, z := range f.zones {
			zs = append(zs, map[string]any{"id": z.ID, "name": z.Name, "status": z.Status, "account": map[string]string{"id": z.AccountID}})
		}
		reply(200, zs)
	case len(parts) == 3 && parts[2] == "dns_records" && r.Method == "GET":
		var out []Record
		for _, rec := range f.records[parts[1]] {
			if n := r.URL.Query().Get("name"); n != "" && rec.Name != n {
				continue
			}
			if c := r.URL.Query().Get("comment.contains"); c != "" && !strings.Contains(rec.Comment, c) {
				continue
			}
			out = append(out, rec)
		}
		reply(200, out)
	case len(parts) == 3 && parts[2] == "dns_records" && r.Method == "POST":
		var rec Record
		json.NewDecoder(r.Body).Decode(&rec)
		f.n++
		rec.ID = fmt.Sprintf("rec%d", f.n)
		f.records[parts[1]] = append(f.records[parts[1]], rec)
		reply(200, rec)
	case len(parts) == 4 && r.Method == "PATCH":
		var patch Record
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &patch)
		for i, rec := range f.records[parts[1]] {
			if rec.ID == parts[3] {
				rec.Content, rec.Proxied, rec.Comment = patch.Content, patch.Proxied, patch.Comment
				f.records[parts[1]][i] = rec
				reply(200, rec)
				return
			}
		}
		reply(404, nil)
	case len(parts) == 4 && r.Method == "DELETE":
		rs := f.records[parts[1]]
		for i, rec := range rs {
			if rec.ID == parts[3] {
				f.records[parts[1]] = append(rs[:i], rs[i+1:]...)
				reply(200, map[string]string{"id": rec.ID})
				return
			}
		}
		reply(404, nil)
	default:
		reply(404, nil)
	}
}

func (f *fakeCF) find(zone, name, typ string) []Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Record
	for _, r := range f.records[zone] {
		if r.Name == name && r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

func newManager(t *testing.T) (*Manager, *fakeCF) {
	t.Helper()
	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "key"))
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cf := &fakeCF{token: "cf-token", zones: []Zone{{ID: "z1", Name: "pipeville.dev", Status: "active"}, {ID: "z2", Name: "dev.pipeville.dev", Status: "active"}},
		records: map[string][]Record{
			// Production, made by hand or another tool: Passify must not touch it.
			"z1": {{ID: "prod1", Type: "A", Name: "id.pipeville.dev", Content: "203.0.113.9"}},
		}}
	srv := httptest.NewServer(cf)
	t.Cleanup(srv.Close)
	m := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.cfBase = srv.URL
	return m, cf
}

func TestConnectAndSync(t *testing.T) {
	m, cf := newManager(t)
	ctx := context.Background()

	if _, err := m.AddConnection(ctx, "cloudflare", "", "wrong"); err == nil || !strings.Contains(err.Error(), "Invalid access token") {
		t.Fatalf("bad token must be refused with Cloudflare's reason, got %v", err)
	}
	conn, err := m.AddConnection(ctx, "cloudflare", "", "cf-token")
	if err != nil {
		t.Fatal(err)
	}
	if conn.Name != "Cloudflare (2 zones)" || len(conn.Zones) != 2 {
		t.Fatalf("connection %+v", conn)
	}

	wants := []Want{
		{Host: "api.dev.pipeville.dev", ServiceID: "svc_api"},
		{Host: "api.dev.pipeville.dev", ServiceID: "svc_api"}, // second path route
		{Host: "id.pipeville.dev", ServiceID: "svc_id"},
		{Host: "web.localhost", ServiceID: "svc_web"},
		{Host: "elsewhere.example.com", ServiceID: "svc_x"},
	}
	// No address yet.
	if _, err := m.Sync(ctx, wants, true); err != nil {
		t.Fatal(err)
	}
	if st := status(m, "api.dev.pipeville.dev"); st.State != "no_address" {
		t.Fatalf("%+v", st)
	}

	if err := m.SetAddress(ctx, Address{IPv4: "198.51.100.7"}); err != nil {
		t.Fatal(err)
	}
	changes, err := m.Sync(ctx, wants, false)
	if err != nil {
		t.Fatal(err)
	}
	// Most specific zone wins: dev.pipeville.dev, not pipeville.dev.
	if rs := cf.find("z2", "api.dev.pipeville.dev", "A"); len(rs) != 1 || rs[0].Content != "198.51.100.7" {
		t.Fatalf("api record %+v", rs)
	}
	if len(changes) != 2 || changes[0].ServiceID != "svc_api" || changes[0].Warning || !changes[1].Warning {
		t.Fatalf("changes %+v", changes)
	}
	for host, state := range map[string]string{
		"api.dev.pipeville.dev": "created", "id.pipeville.dev": "conflict",
		"web.localhost": "local", "elsewhere.example.com": "no_zone",
	} {
		if st := status(m, host); st.State != state {
			t.Fatalf("%s: %+v", host, st)
		}
	}
	if rs := cf.find("z1", "id.pipeville.dev", "A"); rs[0].Content != "203.0.113.9" {
		t.Fatal("production record was changed")
	}

	// Nothing changed: the next sync is skipped; a forced one finds it ok.
	if ch, _ := m.Sync(ctx, wants, false); ch != nil {
		t.Fatalf("unchanged sync did work: %+v", ch)
	}
	m.Sync(ctx, wants, true)
	if st := status(m, "api.dev.pipeville.dev"); st.State != "ok" {
		t.Fatalf("%+v", st)
	}

	// New address: our record follows.
	m.SetAddress(ctx, Address{IPv4: "198.51.100.8"})
	m.Sync(ctx, wants, false)
	if rs := cf.find("z2", "api.dev.pipeville.dev", "A"); rs[0].Content != "198.51.100.8" {
		t.Fatalf("not updated: %+v", rs)
	}

	// Taking over replaces the foreign record and tags it.
	if err := m.TakeOver(ctx, "id.pipeville.dev"); err != nil {
		t.Fatal(err)
	}
	m.Sync(ctx, wants, false)
	if rs := cf.find("z1", "id.pipeville.dev", "A"); len(rs) != 1 || rs[0].Content != "198.51.100.8" || !strings.Contains(rs[0].Comment, "passify:") {
		t.Fatalf("take over: %+v", rs)
	}

	// A domain removed from every service: its record goes, others stay.
	ch, _ := m.Sync(ctx, wants[2:], false)
	if rs := cf.find("z2", "api.dev.pipeville.dev", "A"); len(rs) != 0 {
		t.Fatalf("stale record kept: %+v", rs)
	}
	if len(ch) != 1 || !strings.Contains(ch[0].Message, "removed A api.dev.pipeville.dev") {
		t.Fatalf("changes %+v", ch)
	}

	// Records from another Passify (another tag) are never removed.
	cf.mu.Lock()
	cf.records["z2"] = append(cf.records["z2"], Record{ID: "other", Type: "A", Name: "old.dev.pipeville.dev", Content: "192.0.2.1", Comment: "passify:someoneelse svc_1"})
	cf.mu.Unlock()
	m.Sync(ctx, wants[2:], true)
	if len(cf.find("z2", "old.dev.pipeville.dev", "A")) != 1 {
		t.Fatal("deleted another installation's record")
	}
}

func status(m *Manager, host string) HostStatus {
	for _, s := range m.Status() {
		if s.Host == host {
			return s
		}
	}
	return HostStatus{}
}

func TestWildcardAndTXT(t *testing.T) {
	m, cf := newManager(t)
	ctx := context.Background()
	if _, err := m.AddConnection(ctx, "cloudflare", "cf", "cf-token"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAddress(ctx, Address{IPv4: "198.51.100.7"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Sync(ctx, []Want{{Host: "*.apps.pipeville.dev", ServiceID: "platform", Wildcard: true}}, true); err != nil {
		t.Fatal(err)
	}
	if rs := cf.find("z1", "*.apps.pipeville.dev", "A"); len(rs) != 1 || rs[0].Proxied || rs[0].Content != "198.51.100.7" {
		t.Fatalf("wildcard record: %+v", rs)
	}
	done, err := m.SetTXT(ctx, "_acme-challenge.apps.pipeville.dev", "tok")
	if err != nil {
		t.Fatal(err)
	}
	// A sync meanwhile must leave the challenge alone.
	if _, err := m.Sync(ctx, []Want{{Host: "*.apps.pipeville.dev", ServiceID: "platform", Wildcard: true}}, true); err != nil {
		t.Fatal(err)
	}
	if len(cf.find("z1", "_acme-challenge.apps.pipeville.dev", "TXT")) != 1 {
		t.Fatal("challenge record missing")
	}
	done(ctx)
	if len(cf.find("z1", "_acme-challenge.apps.pipeville.dev", "TXT")) != 0 {
		t.Fatal("challenge record not removed")
	}
}

// With the tunnel on, the platform wildcard is a proxied CNAME to it like
// any other host, custom hosts under the platform domain keep their own
// records, and a generated host that a hand-made record already answers
// is reported as shadowed.
func TestWildcardThroughTunnel(t *testing.T) {
	m, cf := newManager(t)
	ctx := context.Background()
	c, err := m.AddConnection(ctx, "cloudflare", "cf", "cf-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.putJSON(ctx, keyTunnel, Tunnel{ConnectionID: c.ID, ID: "tun1"}); err != nil {
		t.Fatal(err)
	}
	wants := []Want{
		{Host: "*.pipeville.dev", ServiceID: "platform", Wildcard: true,
			Generated: []string{"web-production-shop.pipeville.dev", "id.pipeville.dev", "site.pipeville.dev"}},
		{Host: "site.pipeville.dev", ServiceID: "s1", Proxied: true},
	}
	if _, err := m.Sync(ctx, wants, true); err != nil {
		t.Fatal(err)
	}
	if rs := cf.find("z1", "*.pipeville.dev", "CNAME"); len(rs) != 1 || !rs[0].Proxied || rs[0].Content != "tun1.cfargotunnel.com" {
		t.Fatalf("wildcard record: %+v", rs)
	}
	if rs := cf.find("z1", "site.pipeville.dev", "CNAME"); len(rs) != 1 || rs[0].Content != "tun1.cfargotunnel.com" {
		t.Fatalf("custom host under the platform domain: %+v", rs)
	}
	st := status(m, "*.pipeville.dev")
	if !st.Tunnel || st.State != "created" || len(st.Shadowed) != 1 || st.Shadowed[0] != "id.pipeville.dev" {
		t.Fatalf("wildcard status: %+v", st)
	}
	if strings.Contains(st.Message, "Advanced Certificate") {
		t.Fatalf("zone apex wildcard needs no extra certificate: %s", st.Message)
	}

	// One level deeper: Cloudflare's free certificate doesn't cover it.
	if _, err := m.Sync(ctx, []Want{{Host: "*.apps.pipeville.dev", ServiceID: "platform", Wildcard: true}}, true); err != nil {
		t.Fatal(err)
	}
	if st := status(m, "*.apps.pipeville.dev"); !strings.Contains(st.Message, "Advanced Certificate") {
		t.Fatalf("deep wildcard: %+v", st)
	}
	if len(cf.find("z1", "*.pipeville.dev", "CNAME")) != 0 || len(cf.find("z1", "site.pipeville.dev", "CNAME")) != 0 {
		t.Fatal("records nothing wants any more stay")
	}
}

// One token can see zones of several Cloudflare accounts, but a tunnel only
// serves its own account: other zones get an explanation, not a CNAME that
// answers error 1033.
func TestTunnelOtherAccount(t *testing.T) {
	m, cf := newManager(t)
	ctx := context.Background()
	cf.zones = []Zone{{ID: "z1", Name: "pipeville.dev", Status: "active", AccountID: "acc1"},
		{ID: "z3", Name: "opus.example", Status: "active", AccountID: "acc2"}}
	// Made by an earlier Passify that didn't check accounts.
	c, err := m.AddConnection(ctx, "cloudflare", "cf", "cf-token")
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := m.Tag(ctx)
	cf.records["z3"] = []Record{{ID: "old", Type: "CNAME", Name: "cms.opus.example", Content: "tun1.cfargotunnel.com", Proxied: true, Comment: tag + " s2 · managed by Passify (tunnel)"}}
	if err := m.putJSON(ctx, keyTunnel, Tunnel{ConnectionID: c.ID, AccountID: "acc1", ID: "tun1"}); err != nil {
		t.Fatal(err)
	}
	wants := []Want{{Host: "site.pipeville.dev", ServiceID: "s1", Proxied: true}, {Host: "cms.opus.example", ServiceID: "s2", Proxied: true}}
	if _, err := m.Sync(ctx, wants, true); err != nil {
		t.Fatal(err)
	}
	if rs := cf.find("z1", "site.pipeville.dev", "CNAME"); len(rs) != 1 {
		t.Fatalf("same account: %+v", rs)
	}
	if rs := cf.find("z3", "cms.opus.example", "CNAME"); len(rs) != 0 {
		t.Fatalf("other account keeps a tunnel CNAME: %+v %+v", rs, status(m, "cms.opus.example"))
	}
	st := status(m, "cms.opus.example")
	if st.State != "other_account" || !strings.Contains(st.Message, "1033") || st.Tunnel {
		t.Fatalf("other account status: %+v", st)
	}
	if m.ThroughTunnel(ctx, "cms.opus.example") || !m.ThroughTunnel(ctx, "site.pipeville.dev") {
		t.Fatal("ThroughTunnel ignores the account")
	}
	if w := m.HostWarning(ctx, "cms.opus.example"); !strings.Contains(w, "error 1033") {
		t.Fatalf("warning: %q", w)
	}
	if w := m.HostWarning(ctx, "api.pipeville.dev"); w != "" {
		t.Fatalf("same-account warning: %q", w)
	}
	if w := m.HostWarning(ctx, "nowhere.example.org"); !strings.Contains(w, "no connected DNS zone") {
		t.Fatalf("no zone warning: %q", w)
	}
}

func TestConnNote(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"ppvl.top", "blogalaxy.net +9"}:     " (zone ppvl.top)",
		{"ppvl.top", "ppvl.top"}:             " (zone ppvl.top)",
		{"ppvl.top", "Cloudflare (2 zones)"}: ` (zone ppvl.top, DNS connection "Cloudflare (2 zones)")`,
	} {
		if got := connNote(in[0], in[1]); got != want {
			t.Errorf("%v: %q", in, got)
		}
	}
}
