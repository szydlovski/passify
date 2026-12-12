package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMain is the main server's report endpoint.
type fakeMain struct {
	mu      sync.Mutex
	status  int
	reports []Report
	auth    []string
}

func (f *fakeMain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/api/v1/agent/report" || r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	w.Header().Set(VersionHeader, "9.9.9")
	if f.status >= 300 {
		http.Error(w, "server token revoked", f.status)
		return
	}
	var rep Report
	_ = json.NewDecoder(r.Body).Decode(&rep)
	f.reports = append(f.reports, rep)
	w.WriteHeader(f.status)
}

func testAgent(url string) *Agent {
	return &Agent{Server: url, Token: TokenPrefix + "abc", Version: "1.0.0", NoMesh: true,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// Samples are kept while the main server refuses reports and sent once it
// takes them; the token goes along, and the main server's version is
// remembered for self-update.
func TestReportsKeepSamplesUntilDelivered(t *testing.T) {
	m := &fakeMain{status: http.StatusUnauthorized}
	srv := httptest.NewServer(m)
	defer srv.Close()
	a := testAgent(srv.URL)
	ctx := context.Background()

	t0 := time.Unix(1_700_000_000, 0)
	_ = a.SaveMetric(ctx, "local", 15, t0, []byte(`{"cpu":1}`))
	a.flush(ctx)
	if len(a.pending) != 1 {
		t.Fatalf("pending after a refused report = %d, want 1", len(a.pending))
	}
	if _, err := a.post(ctx, Report{}); err == nil || !strings.Contains(err.Error(), "server token revoked") {
		t.Fatalf("refusal not explained: %v", err)
	}

	m.mu.Lock()
	m.status = http.StatusAccepted // an older main server: report only
	m.mu.Unlock()
	_ = a.SaveMetric(ctx, "local", 15, t0.Add(15*time.Second), []byte(`{"cpu":2}`))
	a.flush(ctx)
	if len(a.pending) != 0 {
		t.Fatalf("pending after delivery = %d", len(a.pending))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	last := m.reports[len(m.reports)-1]
	if len(last.Samples) != 2 || last.Samples[0].TS != t0.Unix() || string(last.Samples[1].Data) != `{"cpu":2}` {
		t.Fatalf("delivered samples = %+v", last.Samples)
	}
	if last.Info.Version != "1.0.0" || last.Info.Mesh != nil {
		t.Fatalf("info = %+v (no mesh with NoMesh)", last.Info)
	}
	for _, h := range m.auth {
		if h != "Bearer "+TokenPrefix+"abc" {
			t.Fatalf("auth header %q", h)
		}
	}
	if a.mainVersion != "9.9.9" {
		t.Fatalf("main version = %q", a.mainVersion)
	}
}

func TestPendingSamplesAreCapped(t *testing.T) {
	a := testAgent("http://127.0.0.1:1")
	for i := range maxPending + 50 {
		_ = a.SaveMetric(context.Background(), "local", 15, time.Unix(int64(i), 0), []byte(`{}`))
	}
	if len(a.pending) != maxPending || a.pending[0].TS != 50 {
		t.Fatalf("pending = %d from %d; want the newest %d", len(a.pending), a.pending[0].TS, maxPending)
	}
}

func TestRunNeedsAnAgentToken(t *testing.T) {
	a := testAgent("http://127.0.0.1:1")
	a.Token = "api-token-from-elsewhere"
	if err := a.Run(context.Background()); err == nil || !strings.Contains(err.Error(), TokenPrefix) {
		t.Fatalf("Run with a wrong token: %v", err)
	}
}

// With a mesh reply, the agent decodes its configuration.
func TestReportReplyCarriesConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"controlKey":"k","registry":"10.209.0.1:5000","relays":[]}`))
	}))
	defer srv.Close()
	cfg, err := testAgent(srv.URL).post(context.Background(), Report{})
	if err != nil || cfg == nil || cfg.ControlKey != "k" || cfg.Registry != "10.209.0.1:5000" {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
}
