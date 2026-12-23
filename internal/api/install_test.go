package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
)

// fakeBin is a passifyd that names its version and touches marker when asked.
func fakeBin(marker string) []byte {
	return []byte("#!/bin/sh\necho 9.9.9\ntouch " + marker + "\nexit 0\n" + strings.Repeat("#padding\n", 3<<17))
}

func installServer(t *testing.T) (*Server, string) {
	s := testServer(t)
	s.runner = ops.NewRunner(s.st, ops.NewHub(), s.log)
	exe := filepath.Join(t.TempDir(), "passifyd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return s, exe
}

func isCode(err error, code string) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Code == code
}

// nothingLeft: only the program, its old version and its mark are there.
func nothingLeft(t *testing.T, exe string) {
	t.Helper()
	if left, _ := filepath.Glob(exe + ".new*"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Passify starts docker, ip and iptables all the time, also while an update
// is written.
func TestInstallWhileForking(t *testing.T) {
	s, exe := installServer(t)
	stop := make(chan struct{})
	defer close(stop)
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
	bin := fakeBin("/dev/null")
	for i := range 100 {
		if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(bin), "upload", "", "t", time.Second, false); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		s.installed = ""
		s.runner.Reopen()
	}
}

// gated gives half a file, and the end when wait is closed.
type gated struct {
	first io.Reader
	wait  chan struct{}
}

func (g *gated) Read(p []byte) (int, error) {
	n, err := g.first.Read(p)
	if err == io.EOF {
		<-g.wait
	}
	return n, err
}

// One update arrives slowly while another one is installed: that one is
// whole, and the slow one is told.
func TestTwoUpdatesAtOnce(t *testing.T) {
	s, exe := installServer(t)
	full := fakeBin("/dev/null")
	slow := &gated{first: bytes.NewReader(full), wait: make(chan struct{})}
	done := make(chan error)
	go func() {
		_, err := s.installBinary(context.Background(), exe, slow, "upload", "", "slow", time.Second, false)
		done <- err
	}()
	for range 100 {
		if f, _ := filepath.Glob(exe + ".new-*"); len(f) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(full), "upload", "", "fast", time.Second, false); err != nil {
		t.Errorf("the fast one: %v", err)
	}
	close(slow.wait)
	if err := <-done; !isCode(err, "restarting") {
		t.Errorf("the slow one: %v", err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, full) {
		t.Errorf("%d of %d bytes are installed", len(got), len(full))
	}
	if got, _ := os.ReadFile(exe + ".prev"); string(got) != "old" {
		t.Error("the old version isn't kept")
	}
	nothingLeft(t, exe)
}

// An update that is refused leaves the program as it is.
func TestRefusedUpdateChangesNothing(t *testing.T) {
	bin := fakeBin("/dev/null")
	for name, c := range map[string]struct {
		body []byte
		sum  string
		code string
	}{
		"wrong checksum": {bin, strings.Repeat("0", 64), "checksum"},
		"too small":      {[]byte("#!/bin/sh\necho 9.9.9\n"), "", "invalid"},
		"doesn't run":    {bytes.Repeat([]byte("x"), 2<<20), "", "invalid"},
	} {
		s, exe := installServer(t)
		if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(c.body), "upload", c.sum, "t", time.Second, false); !isCode(err, c.code) {
			t.Errorf("%s: %v", name, err)
		}
		if got, _ := os.ReadFile(exe); string(got) != "old" {
			t.Errorf("%s: it is installed", name)
		}
		nothingLeft(t, exe)
	}
}

// The database can't be written (a full disk): an update that reports an
// error isn't installed.
func TestUnrecordedUpdateIsNotInstalled(t *testing.T) {
	s, exe := installServer(t)
	s.st.Close()
	if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(fakeBin("/dev/null")), "upload", "", "t", time.Second, false); err == nil {
		t.Error("no error")
	}
	if got, _ := os.ReadFile(exe); string(got) != "old" {
		t.Error("it starts with the next restart")
	}
	if _, err := os.Stat(exe + ".pending"); err == nil {
		t.Error("marked as pending")
	}
	nothingLeft(t, exe)
}

// An operation that began while an update arrived isn't cut off by it, and
// none starts between the swap and the restart.
func TestUpdateWaitsForOperations(t *testing.T) {
	s, exe := installServer(t)
	bin := fakeBin("/dev/null")
	end := make(chan struct{})
	if _, err := s.runner.Start(t.Context(), ops.Request{ServiceID: "svc_a", Kind: "deploy"}, func(context.Context, *ops.Reporter) error { <-end; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(bin), "upload", "", "t", 100*time.Millisecond, false); !isCode(err, "busy") {
		t.Errorf("beside a deploy: %v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old" {
		t.Error("installed beside a deploy")
	}
	op, err := s.runner.Start(t.Context(), ops.Request{ServiceID: "svc_b", Kind: "deploy"}, func(context.Context, *ops.Reporter) error { return nil })
	if err != nil {
		t.Errorf("a deploy after an update that wasn't installed: %v (%s)", err, op.State)
	}
	time.AfterFunc(200*time.Millisecond, func() { close(end) })
	if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(bin), "upload", "", "t", 10*time.Second, false); err != nil {
		t.Errorf("after the deploy: %v", err)
	}
	if _, err := s.runner.Start(t.Context(), ops.Request{ServiceID: "svc_a", Kind: "deploy"}, func(context.Context, *ops.Reporter) error { return nil }); !errors.Is(err, ops.ErrClosed) {
		t.Errorf("a deploy just before the restart: %v", err)
	}
}
