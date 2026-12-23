package uptime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

func checker(t *testing.T, c Changes) *Checker {
	t.Helper()
	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "k"))
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for range 2 { // a second start finds the table there
		if _, err := New(st.DB(), c); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := New(st.DB(), c)
	return u
}

func TestAsk(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host != "shop.test":
			w.WriteHeader(404)
		case r.URL.Path == "/away":
			http.Redirect(w, r, "/login", http.StatusFound)
		case r.URL.Path == "/hang":
			panic(http.ErrAbortHandler)
		case r.URL.Path == "/cookie":
			if _, err := r.Cookie("c"); err != nil {
				w.WriteHeader(401)
			}
		case r.URL.Path == "/broken":
			w.WriteHeader(502)
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	tsrv := httptest.NewUnstartedServer(h)
	tsrv.Config.ErrorLog = slog.NewLogLogger(slog.NewTextHandler(io.Discard, nil), 0)
	tsrv.StartTLS()
	defer tsrv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	for _, c := range []struct {
		name string
		t    Target
		ok   bool
		err  string
	}{
		{"fine", Target{Path: "/"}, true, ""},
		{"a redirect is an answer", Target{Path: "/away"}, true, ""},
		{"expected status", Target{Path: "/broken", Status: 502}, true, ""},
		{"another status", Target{Path: "/", Status: 204}, false, "answered 200, expected 204"},
		{"broken", Target{Path: "/broken"}, false, "answered 502"},
		{"cut off", Target{Path: "/hang"}, false, "cut off"},
		{"let in with the cookie", Target{Path: "/cookie", Cookie: &http.Cookie{Name: "c", Value: "x"}}, true, ""},
		{"no proxy", Target{Path: "/", Addr: "127.0.0.1:1"}, false, "the proxy doesn't answer"},
		{"untrusted certificate", Target{Path: "/", HTTPS: true, Addr: strings.TrimPrefix(tsrv.URL, "https://")}, false, "certificate"},
		{"nothing runs", Target{Path: "/", Down: "nothing runs"}, false, "nothing runs"},
	} {
		c.t.Host = "shop.test"
		if c.t.Addr == "" {
			c.t.Addr = addr
		}
		if r := Ask(context.Background(), c.t); r.OK != c.ok || !strings.Contains(r.Error, c.err) || c.ok && r.Error != "" {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

// Three failures in a row are one outage; a site that is left out for a
// while (a deploy) starts counting again.
func TestThreeFailuresInARow(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(status.Load())) }))
	defer srv.Close()
	var log []string
	var since time.Time
	c := checker(t, Changes{
		Down: func(_ context.Context, _ Target, s time.Time, r Result) { log = append(log, "down"); since = s },
		Up:   func(context.Context, Target, Result) { log = append(log, "up") },
	})
	ts := []Target{{ServiceID: "s", Host: "a.test", Path: "/", Addr: strings.TrimPrefix(srv.URL, "http://")}}
	run := func(code int, ts []Target) string {
		status.Store(int32(code))
		log = nil
		c.Check(context.Background(), ts)
		return strings.Join(log, ",")
	}
	before := time.Now().Add(-time.Second)
	for i, step := range []struct {
		code int
		ts   []Target
		want string
	}{
		{200, ts, "up"}, {500, ts, ""}, {500, ts, ""}, {200, ts, "up"}, {500, ts, ""}, {500, ts, ""},
		{500, nil, ""}, // being deployed
		{500, ts, ""}, {500, ts, ""}, {500, ts, "down"}, {500, ts, "down"}, {200, ts, "up"},
	} {
		if got := run(step.code, step.ts); got != step.want {
			t.Errorf("step %d: %q, want %q", i, got, step.want)
		}
	}
	if since.Before(before) || since.IsZero() {
		t.Errorf("down since %s", since)
	}
}

func TestReport(t *testing.T) {
	c := checker(t, Changes{})
	ctx := context.Background()
	now := time.Date(2026, 3, 10, 12, 7, 0, 0, time.UTC)
	put := func(ago time.Duration, ok bool, ms int, msg string) {
		if _, err := c.db.Exec(`INSERT INTO uptime_results(service_id,target,ts,ok,status,ms,error) VALUES('s','a.test/',?,?,200,?,?)`, now.Add(-ago).Unix(), ok, ms, msg); err != nil {
			t.Fatal(err)
		}
	}
	for m := 1; m <= 60; m++ {
		switch {
		case m >= 30 && m < 35:
			put(time.Duration(m)*time.Minute, false, 0, fmt.Sprintf("answered %d", 470+m))
		case m == 10: // a single blip is no incident
			put(time.Duration(m)*time.Minute, false, 0, "blip")
		default:
			put(time.Duration(m)*time.Minute, true, 20, "")
		}
	}
	put(31*24*time.Hour, false, 0, "old")
	r, err := c.Report(ctx, "s", "a.test/", "24h", now)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "up" || r.Checks != 60 || r.Percent == nil || *r.Percent != 90 || r.AverageMS != 20 || len(r.Buckets) != 48 || r.LastError != "" {
		t.Errorf("%+v", r)
	}
	if len(r.Incidents) != 1 || !r.Incidents[0].From.Equal(now.Add(-34*time.Minute)) || r.Incidents[0].To == nil || !r.Incidents[0].To.Equal(now.Add(-29*time.Minute)) || r.Incidents[0].Error != "answered 500" {
		t.Errorf("incidents %+v", r.Incidents)
	}
	sum := 0
	for _, b := range r.Buckets {
		sum += b.Checks
	}
	if sum != 60 {
		t.Errorf("the bars hold %d checks", sum)
	}
	// Still down: the incident has no end.
	for i := range 3 {
		put(time.Duration(-1-i)*time.Minute, false, 0, "answered 502")
	}
	if r, _ = c.Report(ctx, "s", "a.test/", "7d", now.Add(4*time.Minute)); r.State != "down" || len(r.Incidents) != 2 || r.Incidents[0].To != nil || r.LastError != "answered 502" {
		t.Errorf("down: %+v", r)
	}
	if r, _ = c.Report(ctx, "s", "a.test/", "24h", now.Add(time.Hour)); r.State != "unknown" || r.Incidents[0].To == nil {
		t.Errorf("not checked for an hour: %s %+v", r.State, r.Incidents)
	}
	if r, _ = c.Report(ctx, "s", "b.test/", "24h", now); r.State != "unknown" || r.Percent != nil {
		t.Errorf("never checked: %+v", r)
	}
	if _, err := c.Report(ctx, "s", "a.test/", "1y", now); err == nil {
		t.Error("unknown range")
	}
	if err := c.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = c.db.QueryRow(`SELECT count(*) FROM uptime_results WHERE error='old'`).Scan(&n)
	if n != 0 {
		t.Error("results older than 30 days stay")
	}
	_ = c.Forget(ctx, "s")
	_ = c.db.QueryRow(`SELECT count(*) FROM uptime_results`).Scan(&n)
	if n != 0 {
		t.Error("a deleted service's results stay")
	}
}
