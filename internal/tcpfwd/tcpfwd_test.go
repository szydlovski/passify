package tcpfwd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func echoServer(t *testing.T, reply string) string {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = c.Write([]byte(reply)) }()
		}
	}()
	return ln.Addr().String()
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func read(t *testing.T, port int) (string, error) {
	c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", itoa(port)), time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(c)
	return string(b), err
}

func itoa(n int) string { return (&net.TCPAddr{Port: n}).String()[1:] }

func TestForwardAndSwitch(t *testing.T) {
	a, b := echoServer(t, "blue"), echoServer(t, "green")
	port := freePort(t)
	f := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer f.Close()
	to := func(addr string) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return addr, nil }
	}
	f.Sync([]Rule{{Network: "tcp4", Port: port, Upstream: to(a)}})
	if got, _ := read(t, port); got != "blue" {
		t.Fatalf("got %q, want blue", got)
	}
	// A deploy switches upstreams without re-binding.
	f.Sync([]Rule{{Network: "tcp4", Port: port, Upstream: to(b)}})
	if got, _ := read(t, port); got != "green" {
		t.Fatalf("got %q, want green", got)
	}
	// A stopped service refuses: the connection closes with nothing.
	f.Sync([]Rule{{Network: "tcp4", Port: port, Upstream: func(context.Context) (string, error) { return "", errors.New("stopped") }}})
	if got, _ := read(t, port); got != "" {
		t.Fatalf("stopped: got %q", got)
	}
	st := f.Statuses()
	if len(st) != 1 || !st[0].Listening || st[0].Total != 2 {
		t.Fatalf("statuses: %+v", st)
	}
	f.Sync(nil)
	if _, err := read(t, port); err == nil {
		t.Fatal("port still open after removal")
	}
}

// Closing right after opening (relays replaced in quick succession) must
// not crash the goroutine that accepts connections.
func TestCloseRightAfterSync(t *testing.T) {
	for range 200 {
		f := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
		f.Sync([]Rule{{Network: "tcp4", Host: "127.0.0.1", Port: 0, Upstream: func(context.Context) (string, error) { return "", nil }}})
		f.Close()
	}
	time.Sleep(50 * time.Millisecond) // a panicking goroutine would take the test down
}

// A taken port moves elsewhere on the same address when the rule allows it.
func TestPortTaken(t *testing.T) {
	taken, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port
	f := New(slog.New(slog.DiscardHandler))
	defer f.Close()
	r := Rule{Network: "tcp4", Host: "127.0.0.1", Port: port, Upstream: func(context.Context) (string, error) { return "", errors.New("none") }}
	f.Sync([]Rule{r})
	if st := f.Statuses()[0]; st.Listening || st.Actual != 0 {
		t.Errorf("without leave: %+v", st)
	}
	f.Sync(nil)
	r.Elsewhere = true
	f.Sync([]Rule{r})
	st := f.Statuses()[0]
	if !st.Listening || st.Actual == 0 || st.Actual == port {
		t.Fatalf("%+v", st)
	}
	c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", st.Actual))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}
