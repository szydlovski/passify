package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/alert"
	"passify/internal/engine"
	"passify/internal/fleet"
	"passify/internal/uptime"
)

// inbox is a webhook that keeps the alerts it gets.
type inbox struct {
	mu  sync.Mutex
	got []alert.Alert
}

func (f *full) inbox(t *testing.T, rules map[string]any) *inbox {
	t.Helper()
	in := &inbox{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var a alert.Alert
		_ = json.Unmarshal(b, &a)
		in.mu.Lock()
		in.got = append(in.got, a)
		in.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	rules["webhookUrl"] = srv.URL
	f.want(200, "PUT", "/api/v1/system/alerts", rules, nil)
	return in
}

func (in *inbox) take() []alert.Alert {
	in.mu.Lock()
	defer in.mu.Unlock()
	out := in.got
	in.got = nil
	return out
}

func kinds(as []alert.Alert) string {
	var out []string
	for _, a := range as {
		out = append(out, a.Kind)
	}
	return strings.Join(out, ",")
}

func TestServerOfflineAlert(t *testing.T) {
	f := fullServer(t)
	in := f.inbox(t, map[string]any{"failedOperations": false})
	ctx := context.Background()
	r, err := f.st.CreateServer(ctx, "node2", "hash")
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := f.st.CreateServer(ctx, "node3", "hash3")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.TouchServer(ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	step := func(after time.Duration, want string) []alert.Alert {
		t.Helper()
		f.s.checkServers(ctx, now.Add(after))
		got := in.take()
		if kinds(got) != want {
			t.Fatalf("after %s: %q, want %q", after, kinds(got), want)
		}
		return got
	}
	step(10*time.Minute, "") // off by default
	f.want(200, "PUT", "/api/v1/system/alerts", map[string]any{"webhookUrl": f.hookURL(t), "failedOperations": false, "serverOffline": true}, nil)
	step(90*time.Second, "")
	got := step(3*time.Minute, "server_offline")
	if !strings.Contains(got[0].Title, "node2") || !strings.Contains(got[0].Message, "No services run there") {
		t.Errorf("%+v", got[0])
	}
	step(4*time.Minute, "")
	if err := f.st.TouchServer(ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got = step(time.Second, "server_online"); !strings.Contains(got[0].Message, "offline for") {
		t.Errorf("%+v", got[0])
	}
	step(time.Second, "")
	// It reports, but its services are out of reach.
	reach := fleet.Reach{Known: true, Since: now.Add(-90 * time.Second)}
	f.s.reachOf = func(string) fleet.Reach { return reach }
	step(time.Second, "")
	if got = step(time.Minute, "server_offline"); !strings.Contains(got[0].Title, "can't be reached") {
		t.Errorf("%+v", got[0])
	}
	step(70*time.Second, "")
	reach = fleet.Reach{Known: true, OK: true}
	step(80*time.Second, "server_online")
	// A server removed while it is offline is forgotten.
	step(5*time.Minute, "server_offline")
	if err := f.st.DeleteServer(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	step(5*time.Minute, "")
	if _, open := f.s.alerts.Open(ctx, serverProblem+r.ID); open {
		t.Error("a removed server is still an open problem")
	}
	_ = waiting // never joined: never offline
}

// hookURL is the saved webhook.
func (f *full) hookURL(t *testing.T) string {
	t.Helper()
	c, err := f.s.alerts.Config(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c.WebhookURL
}

// The names of what runs on a server are in its alert.
func TestListed(t *testing.T) {
	if got := listed([]string{"a", "b", "c"}, 2); got != "a, b and 1 more" {
		t.Error(got)
	}
	for d, want := range map[time.Duration]string{20 * time.Second: "under a minute", time.Minute: "1 minute", 61 * time.Minute: "1 hour 1 minute", 2 * time.Hour: "2 hours", 72 * time.Hour: "3 days"} {
		if got := lasted(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

func TestSiteDownAndUp(t *testing.T) {
	f := fullServer(t)
	in := f.inbox(t, map[string]any{"failedOperations": false})
	id := protectedApp(t, f, map[string]any{"access": "password", "uptime": map[string]any{"path": "/health"}})
	ctx := context.Background()
	ts, err := f.eng.UptimeTargets(ctx)
	if err != nil || len(ts) != 1 || ts[0].Host != "web.acme.dev" || ts[0].Path != "/health" || !ts[0].Routed || !ts[0].HTTPS {
		t.Fatalf("%v %+v", err, ts)
	}
	// Nothing listens where the proxy should be: down after three checks,
	// told once.
	for range 5 {
		f.s.checkSites(ctx)
	}
	got := in.take()
	if kinds(got) != "site_down" || got[0].Title != "web.acme.dev is down" || !strings.Contains(got[0].Message, "acme.production.web") {
		t.Fatalf("%+v", got)
	}
	var rep struct{ Targets []uptime.Report }
	f.want(200, "GET", "/api/v1/services/"+id+"/uptime?range=24h", nil, &rep)
	if len(rep.Targets) != 1 || rep.Targets[0].Checks == 0 || rep.Targets[0].LastError == "" {
		t.Fatalf("%d targets", len(rep.Targets))
	}
	f.want(400, "GET", "/api/v1/services/"+id+"/uptime?range=1y", nil, nil)
	target := uptime.Target{ServiceID: id, Service: "acme.production.web", Host: "web.acme.dev", Path: "/health", HTTPS: true}
	f.s.siteUp(ctx, target, uptime.Result{At: time.Now().Add(5 * time.Minute), OK: true})
	f.s.siteUp(ctx, target, uptime.Result{At: time.Now(), OK: true})
	if got = in.take(); kinds(got) != "site_up" || !strings.Contains(got[0].Message, "down for 5 minutes") {
		t.Fatalf("%+v", got)
	}
	// Stopped on purpose: neither checked nor a problem any more.
	for range 3 {
		f.s.checkSites(ctx)
	}
	if got = in.take(); kinds(got) != "site_down" {
		t.Fatalf("%+v", got)
	}
	if err := f.st.SetDesired(ctx, id, "stopped"); err != nil {
		t.Fatal(err)
	}
	f.s.checkSites(ctx)
	if _, open := f.s.alerts.Open(ctx, siteProblem+id+" web.acme.dev/health"); open || len(in.take()) != 0 {
		t.Error("a stopped service is still down")
	}
}

func TestCertificateExpiresSoon(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	for _, c := range []struct {
		name       string
		life, left time.Duration
		want       bool
	}{
		{"fresh", 90 * day, 80 * day, false}, {"in its renewal window", 90 * day, 20 * day, false}, {"two weeks left", 90 * day, 13 * day, true},
		{"expired", 90 * day, -day, true}, {"six-day certificate, fresh", 6 * day, 5 * day, false}, {"six-day certificate, late", 6 * day, day, true},
		{"the proxy's own twelve-hour one", 12 * time.Hour, 6 * time.Hour, false},
	} {
		s := engine.ServedCertificate{NotBefore: now.Add(c.left - c.life), NotAfter: now.Add(c.left)}
		if got := expiresSoon(s, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
