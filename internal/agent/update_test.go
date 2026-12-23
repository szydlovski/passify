package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestShouldUpdate(t *testing.T) {
	for _, c := range []struct {
		ours, main string
		want       bool
	}{
		{"1.0.0", "1.0.0", false},
		{"0.9.0", "1.0.0", true},
		{"1.0.1", "1.0.0", true}, // follow the main server, even down
		{"dev", "1.0.0", true},
		{"1.0.0", "dev", false},
		{"1.0.0", "", false},
		{"1.0.0", "1.0.0-rc1", false},
	} {
		if got := ShouldUpdate(c.ours, c.main); got != c.want {
			t.Errorf("%s → %s: %v, want %v", c.ours, c.main, got, c.want)
		}
	}
}

// selfUpdate downloads the main server's binary, checks its version,
// swaps it in keeping .prev, and exits for systemd to restart it; a
// binary that says the wrong version is thrown away.
func TestSelfUpdate(t *testing.T) {
	bin := map[string]string{
		"1.2.3": "#!/bin/sh\necho 1.2.3\n",
		"1.2.4": "#!/bin/sh\necho 9.9.9\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agent/binary" || r.Header.Get("Authorization") != "Bearer "+TokenPrefix+"abc" || r.URL.Query().Get("arch") != runtime.GOARCH {
			http.Error(w, "nope", http.StatusForbidden)
			return
		}
		b, ok := bin[r.URL.Query().Get("version")]
		if !ok {
			http.Error(w, "no such version", 404)
			return
		}
		_, _ = io.WriteString(w, b)
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "passifyd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	exited := make(chan int, 1)
	oldExe, oldExit := executable, exit
	executable = func() (string, error) { return exe, nil }
	exit = func(code int) { exited <- code }
	defer func() { executable, exit = oldExe, oldExit }()

	a := testAgent(srv.URL)
	ctx := context.Background()
	if err := a.selfUpdate(ctx, "1.2.4"); err == nil || !strings.Contains(err.Error(), "9.9.9") {
		t.Fatalf("wrong version: %v", err)
	}
	if err := a.selfUpdate(ctx, "7.0.0"); err == nil || !strings.Contains(err.Error(), "no such version") {
		t.Fatalf("missing version: %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatal("a failed update touched the binary")
	}
	if _, err := os.Stat(exe + ".new"); err == nil {
		t.Fatal(".new left behind")
	}

	if err := a.selfUpdate(ctx, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != bin["1.2.3"] {
		t.Errorf("binary now %q", b)
	}
	if b, _ := os.ReadFile(exe + ".prev"); string(b) != "old" {
		t.Errorf(".prev %q", b)
	}
	select {
	case code := <-exited:
		if code != 0 {
			t.Errorf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Error("didn't exit for the restart")
	}

	a.Server = "http://127.0.0.1:1"
	if err := a.selfUpdate(ctx, "1.2.3"); err == nil {
		t.Error("an unreachable server updated")
	}
}

// The agent runs ip and iptables while it writes its new version. A child
// that hasn't got to its own program yet holds the file open.
func TestSelfUpdateWhileForking(t *testing.T) {
	bin := "#!/bin/sh\necho 1.2.3\n" + strings.Repeat("#padding\n", 100000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(bin)) }))
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "passifyd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldExe, oldExit := executable, exit
	const updates = 150
	exited, done := make(chan struct{}, updates), 0
	executable, exit = func() (string, error) { return exe, nil }, func(int) { exited <- struct{}{} }
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		for range done { // each update still calls exit
			<-exited
		}
		executable, exit = oldExe, oldExit
	})
	for range 2 {
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = exec.Command("true").Run()
				}
			}
		}()
	}
	a := testAgent(srv.URL)
	for i := range updates {
		if err := a.selfUpdate(t.Context(), "1.2.3"); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		done++
	}
}

// Agents only update themselves under systemd, at most once an hour.
func TestFlushUpdatesUnderSystemdOnly(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/agent/binary" {
			asked.Add(1)
			http.Error(w, "not built", 404)
			return
		}
		w.Header().Set(VersionHeader, "2.0.0")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	oldExe := executable
	executable = func() (string, error) { return filepath.Join(t.TempDir(), "passifyd"), nil }
	defer func() { executable = oldExe }()
	a := testAgent(srv.URL)
	t.Setenv("INVOCATION_ID", "")
	a.flush(context.Background())
	if asked.Load() != 0 {
		t.Fatal("updated outside systemd")
	}
	t.Setenv("INVOCATION_ID", "x")
	a.flush(context.Background())
	a.flush(context.Background())
	if asked.Load() != 1 {
		t.Fatalf("asked for the binary %d times, want once an hour", asked.Load())
	}
}

func TestUpdateWait(t *testing.T) {
	for tries, want := range map[int]time.Duration{0: 0, 1: time.Minute, 2: 2 * time.Minute, 6: 32 * time.Minute, 7: time.Hour, 500: time.Hour} {
		if got := updateWait(tries); got != want {
			t.Errorf("after %d tries: %s, want %s", tries, got, want)
		}
	}
}
