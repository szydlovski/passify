package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memStore struct {
	mu   sync.Mutex
	rows map[int]map[int64][]byte
}

func (m *memStore) SaveMetric(_ context.Context, _ string, res int, ts time.Time, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[int]map[int64][]byte{}
	}
	if m.rows[res] == nil {
		m.rows[res] = map[int64][]byte{}
	}
	m.rows[res][ts.Unix()] = data
	return nil
}

func (m *memStore) Metrics(_ context.Context, _ string, res int, from, to time.Time) ([][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []int64
	for k := range m.rows[res] {
		if k >= from.Unix() && k <= to.Unix() {
			keys = append(keys, k)
		}
	}
	for i := range keys { // tiny sort
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	var out [][]byte
	for _, k := range keys {
		out = append(out, m.rows[res][k])
	}
	return out, nil
}

func (m *memStore) PruneMetrics(context.Context, int, time.Time) error { return nil }

// fakeProc writes a /proc with counters that grow by step each call.
type fakeProc struct {
	dir  string
	busy uint64
	idle uint64
	disk uint64
	net  uint64
}

func (f *fakeProc) advance(t *testing.T, busy, idle uint64) {
	f.busy += busy
	f.idle += idle
	f.disk += 2000 // sectors
	f.net += 15000
	w := func(name, body string) {
		p := filepath.Join(f.dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0 0 0\ncpu0 1 2 3 4\n", f.busy, f.idle))
	w("meminfo", "MemTotal:        4000000 kB\nMemFree:          100000 kB\nMemAvailable:    1000000 kB\n")
	w("loadavg", "0.50 0.40 0.30 1/200 1234\n")
	w("diskstats", fmt.Sprintf("   8       0 sda 10 0 %d 0 20 0 %d 0 0 0 0\n   8       1 sda1 10 0 999999 0 20 0 999999 0 0 0 0\n   7       0 loop0 1 0 999999 0 0 0 0 0 0 0 0\n", f.disk, f.disk))
	w("net/dev", fmt.Sprintf("Inter-|   Receive\n face |bytes packets\n    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n  eth0: %d 1 0 0 0 0 0 0 %d 1 0 0 0 0 0 0\nveth12: 999999 1 0 0 0 0 0 0 999999 1 0 0 0 0 0 0\n", f.net, f.net/3))
}

func TestSamplesRatesAndAlerts(t *testing.T) {
	fp := &fakeProc{dir: t.TempDir()}
	var alerts []Alert
	restarting := []string{}
	c := New()
	c.proc = procReader{root: fp.dir}
	c.Store = &memStore{}
	c.Disks = func(context.Context) []string { return []string{"/data"} }
	c.DiskUsage = func(string) (uint64, uint64, error) { return 25, 100, nil }
	c.Containers = func(context.Context) (Containers, error) {
		return Containers{Usage: map[string]Usage{"svc_1": {CPU: 50, Memory: 1 << 20}}, Restarting: restarting}, nil
	}
	c.Rules = func(context.Context) Rules { return Rules{CPUPercent: 80, MemoryPercent: 95, Restarts: true} }
	c.Names = func(context.Context) map[string]string { return map[string]string{"svc_1": "acme.prod.api"} }
	c.Alert = func(_ context.Context, a Alert) { alerts = append(alerts, a) }

	ctx := context.Background()
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	fp.advance(t, 0, 0)
	c.Tick(ctx, t0) // first reading: no rates yet
	if c.Latest() != nil {
		t.Fatal("a sample from one reading")
	}
	// 5 minutes at 90 % CPU, then the bucket closes.
	for i := 1; i <= 21; i++ {
		fp.advance(t, 90, 10)
		if i == 10 {
			restarting = []string{"svc_1"}
		}
		c.Tick(ctx, t0.Add(time.Duration(i)*Interval))
	}
	s := c.Latest()
	if s == nil || s.CPU < 89 || s.CPU > 91 {
		t.Fatalf("cpu = %+v", s)
	}
	if s.MemUsed != 3000000*1024 || s.Load1 != 0.5 {
		t.Errorf("memory/load = %d %v", s.MemUsed, s.Load1)
	}
	if s.DiskRead != 2000*512/15.0 || s.NetRx != 1000 || len(s.Net) != 1 {
		t.Errorf("rates: read %v rx %v net %v", s.DiskRead, s.NetRx, s.Net)
	}
	if s.Disks["/data"].Used != 75 || s.Services["svc_1"].CPU != 50 {
		t.Errorf("disks/services: %+v %+v", s.Disks, s.Services)
	}
	var kinds []string
	for _, a := range alerts {
		kinds = append(kinds, a.Kind+":"+a.Title)
	}
	got := strings.Join(kinds, ", ")
	if !strings.Contains(got, "cpu_high:CPU at 90%") || !strings.Contains(got, "container_restarting:acme.prod.api keeps restarting") || strings.Contains(got, "memory") {
		t.Errorf("alerts: %s", got)
	}
	if n := strings.Count(got, "container_restarting"); n != 1 {
		t.Errorf("restart alert sent %d times", n)
	}

	// History: raw samples for 1h, averaged into steps.
	pts, step, err := c.History(ctx, "1h", t0.Add(30*time.Minute))
	if err != nil || step != 15*time.Second || len(pts) != 21 {
		t.Errorf("1h history: %d points, step %v, %v", len(pts), step, err)
	}
	pts, step, _ = c.History(ctx, "24h", t0.Add(30*time.Minute))
	if step != 4*time.Minute || len(pts) == 0 || len(pts) > 3 {
		t.Errorf("24h history: %d points, step %v", len(pts), step)
	}
	b, _ := json.Marshal(pts[0])
	if !strings.Contains(string(b), `"svc_1":{"cpu":50`) {
		t.Errorf("averaged point lost services: %s", b)
	}
	if _, _, err := c.History(ctx, "2y", t0); err == nil {
		t.Error("bad range accepted")
	}
}

func TestWholeDisk(t *testing.T) {
	root := t.TempDir() + "/proc" // no sys/block beside it: names decide
	for name, want := range map[string]bool{"sda": true, "sda1": false, "nvme0n1": true, "nvme0n1p2": false, "vdb": true, "loop3": false, "dm-0": false} {
		if wholeDisk(name, root) != want {
			t.Errorf("wholeDisk(%s) != %v", name, want)
		}
	}
}
