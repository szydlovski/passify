package traffic

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"passify/internal/proxy"

	_ "modernc.org/sqlite"
)

func newCollector(t *testing.T) *Collector {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	c, err := New(db, func() Resolver { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func resolver(host, path string) string {
	switch {
	case host == "app.example.com" && (path == "/api" || len(path) > 4 && path[:5] == "/api/"):
		return "svc_api"
	case host == "app.example.com":
		return "svc_web"
	}
	return ""
}

func TestCollectAndReport(t *testing.T) {
	c := newCollector(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	browser := "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0"
	for i := 0; i < 100; i++ {
		st := 200
		switch {
		case i%10 == 0:
			st = 500
		case i%5 == 0:
			st = 404
		}
		c.Add(Event{Time: now.Add(-time.Duration(i) * time.Minute / 4), Host: "app.example.com", Path: fmt.Sprintf("/api/users/%d", i),
			Status: st, Bytes: 1000, Duration: time.Duration(i) * time.Millisecond, ClientIP: fmt.Sprintf("10.0.0.%d", i%20), Agent: browser,
			Referer: "https://news.example.org/item?id=1"}, resolver)
	}
	c.Add(Event{Time: now, Host: "app.example.com", Path: "/", Status: 200, Agent: "Googlebot/2.1", ClientIP: "1.2.3.4"}, resolver)
	c.Add(Event{Time: now, Host: "other.example.com", Path: "/", Status: 200}, resolver) // not ours
	if err := c.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	// A second batch in the same minute merges with what is stored.
	c.Add(Event{Time: now, Host: "app.example.com", Path: "/api/users/7", Status: 200, Agent: browser, ClientIP: "10.0.0.1"}, resolver)

	r, err := c.Report(ctx, []string{"svc_api"}, "1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Totals.Requests != 101 || r.Totals.S5xx != 10 || r.Totals.S4xx != 10 || r.Totals.Bytes != 100000 {
		t.Fatalf("totals %+v", r.Totals)
	}
	if r.Totals.Visitors < 19 || r.Totals.Visitors > 21 {
		t.Fatalf("visitors %d, want about 20", r.Totals.Visitors)
	}
	if r.Totals.P50 != 50 || r.Totals.P95 != 100 {
		t.Fatalf("percentiles %+v", r.Totals)
	}
	if len(r.Series) != 60 || r.Series[len(r.Series)-1].T != now.Unix() {
		t.Fatalf("series %d points, last %d", len(r.Series), r.Series[len(r.Series)-1].T)
	}
	var sum int64
	for _, p := range r.Series {
		sum += p.Requests
	}
	if sum != 101 {
		t.Fatalf("series adds up to %d", sum)
	}
	if len(r.Paths) != 1 || r.Paths[0].Path != "/api/users/:id" || r.Paths[0].Requests != 101 || r.Paths[0].Errors != 10 {
		t.Fatalf("paths %+v", r.Paths)
	}
	if len(r.Referrers) != 1 || r.Referrers[0].Host != "news.example.org" {
		t.Fatalf("referrers %+v", r.Referrers)
	}
	web, _ := c.Report(ctx, []string{"svc_web"}, "24h", now)
	if web.Totals.Requests != 1 || web.Totals.Bots != 1 || web.Totals.Visitors != 0 {
		t.Fatalf("web %+v", web.Totals)
	}
	both, _ := c.Report(ctx, []string{"svc_web", "svc_api"}, "7d", now)
	if both.Totals.Requests != 102 || len(both.Series) != 168 {
		t.Fatalf("project %+v %d", both.Totals, len(both.Series))
	}

	// Off: nothing more is counted.
	c.SetEnabled(false)
	c.Add(Event{Time: now, Host: "app.example.com", Path: "/", Status: 200}, resolver)
	web, _ = c.Report(ctx, []string{"svc_web"}, "1h", now)
	if web.Totals.Requests != 1 || web.Enabled {
		t.Fatalf("counted while off: %+v", web)
	}

	// Pruning drops old minutes, keeps hours.
	if err := c.Prune(ctx, now.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r, _ = c.Report(ctx, []string{"svc_api"}, "7d", now.Add(72*time.Hour))
	if r.Totals.Requests != 101 {
		t.Fatalf("hours pruned too early: %+v", r.Totals)
	}
	r, _ = c.Report(ctx, []string{"svc_api"}, "24h", now.Add(72*time.Hour))
	if r.Totals.Requests != 0 {
		t.Fatalf("minutes kept: %+v", r.Totals)
	}
	if err := c.Forget(ctx, "svc_api"); err != nil {
		t.Fatal(err)
	}
	r, _ = c.Report(ctx, []string{"svc_api"}, "30d", now)
	if r.Totals.Requests != 0 {
		t.Fatalf("forgotten service still has traffic: %+v", r.Totals)
	}
	if _, err := c.Report(ctx, []string{"svc_api"}, "2y", now); err == nil {
		t.Fatal("accepted range 2y")
	}
}

func TestHLL(t *testing.T) {
	for _, n := range []int{0, 1, 10, 1000, 50000} {
		h := NewHLL()
		for i := 0; i < n; i++ {
			h.Add([]byte("salt"), fmt.Sprint(i))
			h.Add([]byte("salt"), fmt.Sprint(i)) // twice: counted once
		}
		got := h.Count()
		if d := float64(got-int64(n)) / float64(max(n, 1)); d > 0.05 || d < -0.05 {
			t.Errorf("%d distinct: estimated %d", n, got)
		}
		b := h.Bytes()
		h2, err := ParseHLL(b)
		if err != nil || h2.Count() != got {
			t.Fatalf("round trip: %v", err)
		}
	}
}

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{
		"":               "/",
		"/":              "/",
		"/users/123?x=1": "/users/:id",
		"/orders/3fa85f64-5717-4562-b3fc-2c963f66afa6/items": "/orders/:id/items",
		"/assets/index-4f9a8b7c6d5e4f3a.js":                  "/assets/index-4f9a8b7c6d5e4f3a.js",
		"/blog/hello-world":                                  "/blog/hello-world",
		"/a%20b":                                             "/a b",
	} {
		if got := NormalizePath(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
	if !IsBot("Mozilla/5.0 (compatible; Googlebot/2.1)") || !IsBot("curl/8.5.0") || IsBot("Mozilla/5.0 (iPhone) Safari/604.1") {
		t.Fatal("bot detection")
	}
}

func TestResolver(t *testing.T) {
	r := NewResolver([]proxy.Route{
		{Host: "App.example.com", ServiceID: "web"},
		{Host: "app.example.com", Paths: []string{"/api"}, ServiceID: "api"},
		{Host: "app.example.com", Paths: []string{"/api/admin/*"}, ServiceID: "admin"},
		{Host: "panel.example.com"},
	})
	for _, c := range [][3]string{
		{"app.example.com", "/", "web"}, {"app.example.com", "/apix", "web"}, {"app.example.com", "/api", "api"},
		{"app.example.com", "/api/x", "api"}, {"app.example.com", "/api/admin/y", "admin"}, {"panel.example.com", "/", ""}, {"nope", "/", ""},
	} {
		if got := r(c[0], c[1]); got != c[2] {
			t.Errorf("%s%s → %q, want %q", c[0], c[1], got, c[2])
		}
	}
}
