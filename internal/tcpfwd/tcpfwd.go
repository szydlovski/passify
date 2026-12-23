// Package tcpfwd publishes container ports as raw TCP on the server.
// passifyd listens itself and dials the live container for every new
// connection, so a deploy switches over without the port ever being
// released, and IPv4 and IPv6 can use different port numbers (a NAT
// server forwards only a few high IPv4 ports, but has every IPv6 port).
package tcpfwd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Rule is one listening socket.
type Rule struct {
	// Network is "tcp4" or "tcp6".
	Network string
	// Host is the address to listen on; empty: every address.
	Host string
	Port int
	// ServiceID and Label say whose it is, for status and logs.
	ServiceID string
	Label     string
	// Upstream returns the address to dial for a new connection, or an
	// error when the service can't take one (stopped, not deployed).
	Upstream func(ctx context.Context) (string, error)
	// Allow, when set, says whether a connection from this address may
	// go through; the others are closed at once.
	Allow func(from net.Addr) bool
	// Elsewhere takes any free port of Host when Port is taken there. The
	// caller sends traffic for Port to the one Status names.
	Elsewhere bool
}

func (r Rule) key() string { return fmt.Sprintf("%s/%s/%d", r.Network, r.Host, r.Port) }

// Status of one listener, for the panel.
type Status struct {
	Network   string `json:"network"`
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port"`
	ServiceID string `json:"serviceId"`
	Label     string `json:"label"`
	Listening bool   `json:"listening"`
	Actual    int    `json:"actual,omitempty"` // the port it got instead, see Elsewhere
	Error     string `json:"error,omitempty"`
	Active    int64  `json:"active"`
	Total     int64  `json:"total"`
}

type listener struct {
	rule   Rule
	ln     net.Listener
	actual int // the port when it isn't the rule's
	err    error
	active atomic.Int64
	total  atomic.Int64
	mu     sync.Mutex
	cur    Rule // the rule new connections use; swapped without re-binding
	conns  map[net.Conn]struct{}
	retry  time.Time
}

// Forwarder owns every listener.
type Forwarder struct {
	log *slog.Logger
	mu  sync.Mutex
	ls  map[string]*listener
}

func New(log *slog.Logger) *Forwarder {
	return &Forwarder{log: log, ls: map[string]*listener{}}
}

// Sync makes the listeners match rules: new ones open, gone ones close
// (with their connections), changed ones take new connections at once.
func (f *Forwarder) Sync(rules []Rule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]Rule{}
	for _, r := range rules {
		want[r.key()] = r
	}
	for k, l := range f.ls {
		if _, ok := want[k]; !ok {
			l.close()
			delete(f.ls, k)
		}
	}
	for k, r := range want {
		if l, ok := f.ls[k]; ok {
			l.mu.Lock()
			l.cur = r
			failed := l.ln == nil && time.Now().After(l.retry)
			l.mu.Unlock()
			if !failed {
				continue
			}
			l.close()
		}
		l := &listener{rule: r, cur: r, conns: map[net.Conn]struct{}{}}
		f.ls[k] = l
		addr := fmt.Sprintf("0.0.0.0:%d", r.Port)
		if r.Network == "tcp6" {
			addr = fmt.Sprintf("[::]:%d", r.Port)
		}
		if r.Host != "" {
			addr = net.JoinHostPort(r.Host, fmt.Sprint(r.Port))
		}
		ln, err := net.Listen(r.Network, addr)
		if err != nil && r.Elsewhere && r.Host != "" && errors.Is(err, syscall.EADDRINUSE) {
			if other, oerr := net.Listen(r.Network, net.JoinHostPort(r.Host, "0")); oerr == nil {
				ln, err = other, nil
				l.actual = other.Addr().(*net.TCPAddr).Port
			}
		}
		if err != nil {
			l.err, l.retry = err, time.Now().Add(30*time.Second)
			if r.Network == "tcp6" && strings.Contains(err.Error(), "address family not supported") {
				// No IPv6 on this server: nothing to retry or warn about.
				l.retry = time.Now().Add(24 * time.Hour)
				continue
			}
			f.log.Warn("can't publish port", "port", r.Port, "network", r.Network, "service", r.Label, "err", err)
			continue
		}
		l.ln = ln
		// The listener goes along: a Sync or Close right after this one
		// can clear l.ln before the goroutine starts.
		go l.serve(ln, f.log)
	}
}

// Statuses lists every listener, by port.
func (f *Forwarder) Statuses() []Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []Status{}
	for _, l := range f.ls {
		l.mu.Lock()
		st := Status{Network: l.rule.Network, Host: l.rule.Host, Port: l.rule.Port, ServiceID: l.cur.ServiceID, Label: l.cur.Label,
			Listening: l.ln != nil, Actual: l.actual, Active: l.active.Load(), Total: l.total.Load()}
		if l.err != nil {
			st.Error = l.err.Error()
		}
		l.mu.Unlock()
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Network < out[j].Network
	})
	return out
}

// Close stops every listener.
func (f *Forwarder) Close() { f.Sync(nil) }

func (l *listener) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ln != nil {
		_ = l.ln.Close()
		l.ln = nil
	}
	for c := range l.conns {
		_ = c.Close()
	}
}

func (l *listener) serve(ln net.Listener, log *slog.Logger) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go l.handle(c, log)
	}
}

func (l *listener) handle(c net.Conn, log *slog.Logger) {
	l.mu.Lock()
	r := l.cur
	l.conns[c] = struct{}{}
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.conns, c)
		l.mu.Unlock()
		_ = c.Close()
	}()
	if r.Allow != nil && !r.Allow(c.RemoteAddr()) {
		log.Debug("port forward: caller not allowed", "port", r.Port, "service", r.Label, "from", c.RemoteAddr().String())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	up, err := r.Upstream(ctx)
	if err == nil {
		var d net.Dialer
		var uc net.Conn
		uc, err = d.DialContext(ctx, "tcp", up)
		cancel()
		if err == nil {
			l.active.Add(1)
			l.total.Add(1)
			defer l.active.Add(-1)
			l.mu.Lock()
			l.conns[uc] = struct{}{}
			l.mu.Unlock()
			defer func() {
				l.mu.Lock()
				delete(l.conns, uc)
				l.mu.Unlock()
				_ = uc.Close()
			}()
			pipe(c, uc)
			return
		}
	} else {
		cancel()
	}
	log.Debug("port forward refused", "port", r.Port, "service", r.Label, "err", err)
}

// pipe copies both ways until either side is done, passing half-closes on.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}
