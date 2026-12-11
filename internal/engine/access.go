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
)

// FollowAccessLogs reads the proxy's access log (written only for hosts
// whose routes ask for it, i.e. previews) and calls seen with each
// request's host. It reconnects when the proxy restarts, until ctx ends.
func (e *Engine) FollowAccessLogs(ctx context.Context, seen func(host string)) {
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

func readAccess(r io.Reader, seen func(host string)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			Logger  string `json:"logger"`
			Request struct {
				Host string `json:"host"`
			} `json:"request"`
		}
		if json.Unmarshal(line, &ev) != nil || !strings.HasPrefix(ev.Logger, "http.log.access") {
			continue
		}
		h := ev.Request.Host
		if hh, _, err := net.SplitHostPort(h); err == nil {
			h = hh
		}
		if h != "" {
			seen(strings.ToLower(h))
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
