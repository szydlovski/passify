// Package uptime asks domains for a page every minute, through the proxy as
// a visitor would, and keeps 30 days of results.
package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"passify/internal/traffic"
)

const (
	keep = 30 * 24 * time.Hour
	// failures in a row before a site counts as down.
	failures = 3
	timeout  = 10 * time.Second
	parallel = 8
)

const schema = `
CREATE TABLE IF NOT EXISTS uptime_results (
  service_id TEXT NOT NULL, target TEXT NOT NULL, ts INTEGER NOT NULL,
  ok INTEGER NOT NULL, status INTEGER NOT NULL, ms INTEGER NOT NULL, error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(service_id, target, ts)) WITHOUT ROWID;
`

// Target is one page to ask for.
type Target struct {
	ServiceID string
	Service   string // project.environment.name
	Host      string
	Path      string
	Status    int    // expected; 0 is any below 400
	HTTPS     bool   // ask the proxy over TLS, and check the certificate
	Edge      bool   // Cloudflare serves HTTPS in front of the proxy
	Addr      string // the proxy
	Cookie    *http.Cookie
	// Down says why there is no need to ask: nothing runs.
	Down string
}

// Key names the target within its service.
func (t Target) Key() string { return t.Host + t.Path }

// URL is what a visitor would open.
func (t Target) URL() string {
	if t.HTTPS || t.Edge {
		return "https://" + t.Host + t.Path
	}
	return "http://" + t.Host + t.Path
}

// Result is one check.
type Result struct {
	At     time.Time
	OK     bool
	Status int
	Took   time.Duration
	Error  string
}

// Changes hears about a site that went down (since its first failure) and
// about every good answer.
type Changes struct {
	Down func(ctx context.Context, t Target, since time.Time, r Result)
	Up   func(ctx context.Context, t Target, r Result)
}

// Checker runs the checks.
type Checker struct {
	db      *sql.DB
	changes Changes

	mu    sync.Mutex
	fails map[string][]time.Time // target → failures since the last good answer (the first and the count)
}

// New prepares the table in db.
func New(db *sql.DB, c Changes) (*Checker, error) {
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return &Checker{db: db, changes: c, fails: map[string][]time.Time{}}, nil
}

// Check asks every target once, records the answers and reports changes.
// Targets left out (stopped, deploying) start counting again.
func (c *Checker) Check(ctx context.Context, ts []Target) {
	seen := map[string]bool{}
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for _, t := range ts {
		id := t.ServiceID + " " + t.Key()
		if seen[id] {
			continue
		}
		seen[id] = true
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			r := Ask(ctx, t)
			if ctx.Err() == nil {
				c.record(ctx, id, t, r)
			}
		}()
	}
	wg.Wait()
	c.mu.Lock()
	for id := range c.fails {
		if !seen[id] {
			delete(c.fails, id)
		}
	}
	c.mu.Unlock()
}

func (c *Checker) record(ctx context.Context, id string, t Target, r Result) {
	_, _ = c.db.ExecContext(ctx, `INSERT OR REPLACE INTO uptime_results(service_id,target,ts,ok,status,ms,error) VALUES(?,?,?,?,?,?,?)`,
		t.ServiceID, t.Key(), r.At.Unix(), r.OK, r.Status, r.Took.Milliseconds(), r.Error)
	c.mu.Lock()
	if r.OK {
		delete(c.fails, id)
		c.mu.Unlock()
		if c.changes.Up != nil {
			c.changes.Up(ctx, t, r)
		}
		return
	}
	f := c.fails[id]
	if len(f) < failures {
		f = append(f, r.At)
		c.fails[id] = f
	}
	c.mu.Unlock()
	if len(f) >= failures && c.changes.Down != nil {
		c.changes.Down(ctx, t, f[0], r)
	}
}

// Ask asks a target for its page.
func Ask(ctx context.Context, t Target) Result {
	res := Result{At: time.Now().UTC()}
	if t.Down != "" {
		res.Error = t.Down
		return res
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	scheme := "http://"
	if t.HTTPS {
		scheme = "https://"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+t.Host+t.Path, nil)
	if err != nil {
		res.Error = "the address can't be asked for: " + err.Error()
		return res
	}
	req.Header.Set("User-Agent", traffic.ProbeAgent)
	req.Header.Set("Cache-Control", "no-cache")
	if t.Cookie != nil {
		req.AddCookie(t.Cookie)
	}
	tr := &http.Transport{
		DisableKeepAlives: true, // a visitor's first request, every time
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", t.Addr)
		},
		TLSClientConfig: &tls.Config{ServerName: t.Host},
	}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	start := time.Now()
	resp, err := client.Do(req)
	res.Took = time.Since(start)
	if err != nil {
		res.Error = reason(err)
		return res
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
	resp.Body.Close()
	res.Status = resp.StatusCode
	switch {
	case t.Status != 0 && resp.StatusCode != t.Status:
		res.Error = fmt.Sprintf("answered %d, expected %d", resp.StatusCode, t.Status)
	case t.Status == 0 && resp.StatusCode >= 400:
		res.Error = fmt.Sprintf("answered %d", resp.StatusCode)
	default:
		res.OK = true
	}
	return res
}

// reason says in a few words why there was no answer.
func reason(err error) string {
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var name x509.HostnameError
	var alert tls.AlertError
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("no answer within %d seconds", int(timeout.Seconds()))
	case errors.As(err, &unknown):
		return "browsers don't trust its certificate"
	case errors.As(err, &invalid):
		return "its certificate has expired or isn't valid"
	case errors.As(err, &name):
		return "its certificate is for another name"
	case errors.As(err, &alert), strings.Contains(err.Error(), "remote error: tls:"):
		return "it has no certificate yet"
	case errors.As(err, &op) && op.Op == "dial":
		return "the proxy doesn't answer"
	}
	return "the connection was cut off"
}

// Prune drops results older than 30 days.
func (c *Checker) Prune(ctx context.Context, now time.Time) error {
	_, err := c.db.ExecContext(ctx, `DELETE FROM uptime_results WHERE ts<?`, now.Add(-keep).Unix())
	return err
}

// Forget drops a deleted service's results.
func (c *Checker) Forget(ctx context.Context, serviceID string) error {
	_, err := c.db.ExecContext(ctx, `DELETE FROM uptime_results WHERE service_id=?`, serviceID)
	return err
}
