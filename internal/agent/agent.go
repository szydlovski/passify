// Package agent runs passifyd on another server: it samples that machine
// (CPU, memory, disks, network, Docker) every 15 seconds and sends the
// samples to the main Passify, which stores and charts them like its own.
// The reply to each report carries the agent's side of the WireGuard mesh;
// over the mesh the main server runs services here through the agent's
// control API, and this server pulls their images from the main server.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/metrics"
)

// TokenPrefix marks agent tokens.
const TokenPrefix = "pfs_"

// Info is what an agent says about its machine.
type Info struct {
	Hostname          string `json:"hostname"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	CPUs              int    `json:"cpus"`
	MemoryBytes       int64  `json:"memoryBytes"`
	Docker            string `json:"docker,omitempty"`
	Containers        int    `json:"containers"`
	ContainersRunning int    `json:"containersRunning"`
	Images            int    `json:"images"`
	Version           string `json:"version"`
	// Mesh is this server's side of the WireGuard mesh (agents from v0.9).
	Mesh *mesh.Info `json:"mesh,omitempty"`
	// SharedHost: the server is itself such a container (lxc, openvz).
	SharedHost string `json:"sharedHost,omitempty"`
}

// Sample is one metrics row as sent.
type Sample struct {
	Res  int             `json:"res"`
	TS   int64           `json:"ts"`
	Data json.RawMessage `json:"data"`
}

// Report is one POST to /api/v1/agent/report.
type Report struct {
	Info    Info     `json:"info"`
	Samples []Sample `json:"samples"`
}

// Agent sends reports to the main server.
type Agent struct {
	Server  string // https://passify.example.com
	Token   string
	Version string
	Log     *slog.Logger
	Disks   []string
	Usage   func(path string) (free, total uint64, err error)
	// DataDir keeps the WireGuard key and the last mesh configuration.
	DataDir string
	// NoMesh turns the mesh off: the agent only reports.
	NoMesh bool

	mu      sync.Mutex
	pending []Sample
	docker  *client.Client

	m meshState

	mainVersion string    // the main server's version, from its replies
	triedUpdate time.Time // the last self-update attempt
	triedFor    string    // the version it was for
	tries       int       // attempts for that version so far
}

// buffered samples kept while the main server can't be reached: an hour.
const maxPending = 300

// Run reports until ctx ends.
func (a *Agent) Run(ctx context.Context) error {
	a.Server = strings.TrimSuffix(a.Server, "/")
	if !strings.HasPrefix(a.Token, TokenPrefix) {
		return errors.New("the token should start with " + TokenPrefix + ": copy it from Add server in the panel")
	}
	if dc, err := client.New(client.FromEnv); err == nil {
		a.docker = dc
	}
	c := metrics.New()
	c.Store, c.Log = a, a.Log
	c.Disks = func(context.Context) []string { return a.Disks }
	c.DiskUsage = a.Usage
	a.Log.Info("reporting to", "server", a.Server)
	a.meshBoot()
	defer a.meshClose()
	t := time.NewTicker(metrics.Interval)
	defer t.Stop()
	for {
		c.Tick(ctx, time.Now())
		a.flush(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// SaveMetric queues a sample for the next report (metrics.Store).
func (a *Agent) SaveMetric(_ context.Context, _ string, res int, ts time.Time, data []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending = append(a.pending, Sample{Res: res, TS: ts.Unix(), Data: append(json.RawMessage{}, data...)})
	if len(a.pending) > maxPending {
		a.pending = a.pending[len(a.pending)-maxPending:]
	}
	return nil
}

// Metrics and PruneMetrics: the main server keeps the history.
func (a *Agent) Metrics(context.Context, string, int, time.Time, time.Time) ([][]byte, error) {
	return nil, nil
}
func (a *Agent) PruneMetrics(context.Context, int, time.Time) error { return nil }

func (a *Agent) info(ctx context.Context) Info {
	in := Info{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Version: a.Version, SharedHost: metrics.SharedHost()}
	in.Hostname, _ = os.Hostname()
	in.Mesh = a.meshInfo()
	if a.docker != nil {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if res, err := a.docker.Info(cctx, client.InfoOptions{}); err == nil {
			d := res.Info
			in.Docker, in.Containers, in.ContainersRunning, in.Images = d.ServerVersion, d.Containers, d.ContainersRunning, d.Images
			in.MemoryBytes, in.CPUs = d.MemTotal, d.NCPU
			if d.OperatingSystem != "" {
				in.OS = d.OperatingSystem
			}
		}
	}
	return in
}

func (a *Agent) flush(ctx context.Context) {
	a.mu.Lock()
	batch := a.pending
	a.mu.Unlock()
	if batch == nil {
		batch = []Sample{}
	}
	cfg, err := a.post(ctx, Report{Info: a.info(ctx), Samples: batch})
	if err != nil {
		a.Log.Warn("report failed; samples kept for the next try", "err", err, "pending", len(batch))
		return
	}
	if cfg != nil {
		a.meshApply(*cfg, true)
	}
	a.mu.Lock()
	a.pending = a.pending[min(len(batch), len(a.pending)):]
	want := a.mainVersion
	due := want != a.triedFor || time.Since(a.triedUpdate) >= updateWait(a.tries)
	a.mu.Unlock()
	if ShouldUpdate(a.Version, want) && due && os.Getenv("INVOCATION_ID") != "" {
		a.mu.Lock()
		if want != a.triedFor {
			a.triedFor, a.tries = want, 0
		}
		a.triedUpdate = time.Now()
		a.tries++
		wait := updateWait(a.tries)
		a.mu.Unlock()
		if err := a.selfUpdate(ctx, want); err != nil {
			a.Log.Warn("self-update failed; trying again later", "to", want, "in", wait, "err", err)
		}
	}
}

// post sends a report; the reply may carry the mesh configuration.
func (a *Agent) post(ctx context.Context, r Report) (*mesh.AgentConfig, error) {
	b, _ := json.Marshal(r)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", a.Server+"/api/v1/agent/report", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(ci httptrace.GotConnInfo) {
			if ap, err := netip.ParseAddrPort(ci.Conn.RemoteAddr().String()); err == nil {
				a.m.mu.Lock()
				a.m.serverAddr = ap.Addr().Unmap().String()
				a.m.mu.Unlock()
			}
		},
	}))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return nil, fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(body)))
	}
	if v := res.Header.Get(VersionHeader); v != "" {
		a.mu.Lock()
		a.mainVersion = v
		a.mu.Unlock()
	}
	if res.StatusCode != 200 {
		return nil, nil // an older main server: report only
	}
	var cfg mesh.AgentConfig
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("read reply: %w", err)
	}
	return &cfg, nil
}
