package alert

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

func notifier(t *testing.T) *Notifier {
	t.Helper()
	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "k"))
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

type captured struct {
	mu   sync.Mutex
	reqs []*http.Request
	body []string
}

func (c *captured) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reqs = append(c.reqs, r)
		c.body = append(c.body, string(b))
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNtfyAndWebhook(t *testing.T) {
	n := notifier(t)
	var ntfy, hook captured
	ns, hs := ntfy.server(t), hook.server(t)
	ctx := context.Background()
	if _, err := n.SetConfig(ctx, Config{NtfyURL: ns.URL + "/passify", NtfyToken: "tk_1", WebhookURL: hs.URL, FailedOperations: true, DiskFreePercent: 10}); err != nil {
		t.Fatal(err)
	}
	a := Alert{Kind: "operation_failed", Severity: "warning", Title: "deploy of acme.production.api failed — again", Message: "health check timed out", Link: "https://p.example/deployments"}
	if err := n.Send(ctx, a, "", 0); err != nil {
		t.Fatal(err)
	}
	r := ntfy.reqs[0]
	if r.URL.Path != "/passify" || ntfy.body[0] != "health check timed out" || r.Header.Get("Priority") != "high" ||
		r.Header.Get("Authorization") != "Bearer tk_1" || r.Header.Get("Click") != a.Link {
		t.Fatalf("ntfy request %v %q", r.Header, ntfy.body[0])
	}
	if got := r.Header.Get("Title"); got == a.Title || got[:10] != "=?UTF-8?B?" {
		t.Fatalf("non-ASCII title sent raw: %q", got)
	}
	var j map[string]any
	if err := json.Unmarshal([]byte(hook.body[0]), &j); err != nil || j["title"] != a.Title || j["kind"] != "operation_failed" || j["text"] == "" {
		t.Fatalf("webhook body %s", hook.body[0])
	}
	if rec := n.Recent(); len(rec) != 1 || rec[0].Error != "" {
		t.Fatalf("recent %+v", rec)
	}

	// The token stays when the form sends it blank.
	c, _ := n.SetConfig(ctx, Config{NtfyURL: ns.URL + "/passify", FailedOperations: true})
	if c.NtfyToken != "tk_1" {
		t.Fatal("token dropped")
	}
	// Dedup.
	n.Send(ctx, a, "k", time.Hour)
	n.Send(ctx, a, "k", time.Hour)
	if len(ntfy.reqs) != 2 {
		t.Fatalf("dedup failed: %d", len(ntfy.reqs))
	}
}

func TestConfigValidation(t *testing.T) {
	n := notifier(t)
	ctx := context.Background()
	if c, err := n.Config(ctx); err != nil || !c.FailedOperations || c.DiskFreePercent != 10 || c.Configured() {
		t.Fatalf("defaults %+v %v", c, err)
	}
	for _, bad := range []Config{{NtfyURL: "ntfy.sh/topic"}, {WebhookURL: "ftp://x"}, {DiskFreePercent: 95}} {
		if _, err := n.SetConfig(ctx, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := n.Test(ctx, Config{}); err == nil {
		t.Fatal("test with no destination succeeded")
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer failing.Close()
	if err := n.Test(ctx, Config{WebhookURL: failing.URL}); err == nil {
		t.Fatal("HTTP 403 counted as delivered")
	}
}

func TestDiskWatchAlertsOnceAndOnRecovery(t *testing.T) {
	n := notifier(t)
	var hook captured
	hs := hook.server(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.SetConfig(ctx, Config{WebhookURL: hs.URL, DiskFreePercent: 10})
	var mu sync.Mutex
	free := uint64(50)
	usage := func(string) (uint64, uint64, error) {
		mu.Lock()
		defer mu.Unlock()
		return free, 1000, nil
	}
	done := make(chan struct{})
	go func() {
		n.WatchDisk(ctx, func(context.Context) []string { return []string{"/data"} }, usage, 5*time.Millisecond)
		close(done)
	}()
	waitFor := func(n int) {
		deadline := time.Now().Add(2 * time.Second)
		for {
			hook.mu.Lock()
			got := len(hook.reqs)
			hook.mu.Unlock()
			if got >= n || time.Now().After(deadline) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor(1)
	time.Sleep(30 * time.Millisecond) // more checks while still low
	mu.Lock()
	free = 120 // 12 %: above threshold but under the +5 hysteresis
	mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	free = 200
	mu.Unlock()
	waitFor(2)
	cancel()
	<-done
	hook.mu.Lock()
	defer hook.mu.Unlock()
	if len(hook.reqs) != 2 {
		t.Fatalf("want low + recovered, got %d: %v", len(hook.reqs), hook.body)
	}
	var a, b map[string]any
	json.Unmarshal([]byte(hook.body[0]), &a)
	json.Unmarshal([]byte(hook.body[1]), &b)
	if a["kind"] != "disk_low" || b["kind"] != "disk_ok" {
		t.Fatalf("kinds %v %v", a["kind"], b["kind"])
	}
}
