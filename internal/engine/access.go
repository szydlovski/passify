package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"passify/internal/traffic"
)

// FollowAccessLogs reads the proxy's access log (written for every routed
// host while traffic analytics are on, else only for previews) and calls
// seen with each request. It reconnects when the proxy restarts, until ctx
// ends.
func (e *Engine) FollowAccessLogs(ctx context.Context, seen func(traffic.Event)) {
	since := time.Now()
	for ctx.Err() == nil {
		rc, err := e.docker.ContainerLogs(ctx, CaddyName, client.ContainerLogsOptions{
			ShowStdout: true, Follow: true, Since: strconv.FormatInt(since.Unix(), 10),
		})
		if err == nil {
			pr, pw := io.Pipe()
			go func() {
				_, err := stdcopy.StdCopy(pw, io.Discard, rc)
				pw.CloseWithError(err)
			}()
			readAccess(pr, seen)
			rc.Close()
			since = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// accessLine is the part of Caddy's JSON access log Passify reads.
type accessLine struct {
	Logger  string  `json:"logger"`
	TS      float64 `json:"ts"`
	Request struct {
		Host     string              `json:"host"`
		URI      string              `json:"uri"`
		Method   string              `json:"method"`
		RemoteIP string              `json:"remote_ip"`
		ClientIP string              `json:"client_ip"`
		Headers  map[string][]string `json:"headers"`
		TLS      *struct{}           `json:"tls"`
	} `json:"request"`
	RespHeaders map[string][]string `json:"resp_headers"`
	Duration    float64             `json:"duration"` // seconds
	Size        int64               `json:"size"`
	Status      int                 `json:"status"`
}

// ParseAccess reads one access log line; ok is false for anything else.
func ParseAccess(line []byte) (traffic.Event, bool) {
	if len(line) == 0 || line[0] != '{' {
		return traffic.Event{}, false
	}
	var ev accessLine
	if json.Unmarshal(line, &ev) != nil || !strings.HasPrefix(ev.Logger, "http.log.access") {
		return traffic.Event{}, false
	}
	h := ev.Request.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	if h == "" {
		return traffic.Event{}, false
	}
	// Caddy's own HTTP → HTTPS redirect isn't the service's traffic.
	if ev.Request.TLS == nil && ev.Status == 308 {
		if loc := ev.RespHeaders["Location"]; len(loc) > 0 && strings.HasPrefix(loc[0], "https://") {
			return traffic.Event{}, false
		}
	}
	path := ev.Request.URI
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	first := func(k string) string {
		if v := ev.Request.Headers[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	ip := ev.Request.ClientIP
	if ip == "" {
		ip = ev.Request.RemoteIP
	}
	t := time.Now()
	if ev.TS > 0 {
		sec := int64(ev.TS)
		t = time.Unix(sec, int64((ev.TS-float64(sec))*1e9))
	}
	return traffic.Event{Time: t, Host: strings.ToLower(h), Path: path, Method: ev.Request.Method, Status: ev.Status,
		Bytes: ev.Size, Duration: time.Duration(ev.Duration * float64(time.Second)), ClientIP: ip,
		Agent: first("User-Agent"), Referer: first("Referer")}, true
}

func readAccess(r io.Reader, seen func(traffic.Event)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ev, ok := ParseAccess(sc.Bytes()); ok {
			seen(ev)
		}
	}
}

// ProxyUpstream is how the proxy reaches passifyd (preview sign-in and
// waking), or "" when it can't.
func (e *Engine) ProxyUpstream() string {
	if e.PanelReachable() != nil {
		return ""
	}
	return hostGateway + ":" + e.proxyUpstreamPort()
}
