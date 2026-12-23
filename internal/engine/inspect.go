package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// ContainerStats is one sample of a container's resource use. Counters
// (block and network I/O) are totals since the container started; the panel
// turns consecutive samples into rates.
type ContainerStats struct {
	Name       string  `json:"name"`
	Service    string  `json:"service,omitempty"` // compose service
	Running    bool    `json:"running"`
	CPU        float64 `json:"cpu"` // percent of one core
	CPUs       int     `json:"cpus"`
	Memory     uint64  `json:"memory"`
	MemLimit   uint64  `json:"memLimit"`
	BlockRead  uint64  `json:"blockRead"`
	BlockWrite uint64  `json:"blockWrite"`
	NetRx      uint64  `json:"netRx"`
	NetTx      uint64  `json:"netTx"`
	Pids       uint64  `json:"pids"`
}

// Stats samples every container of a service. Only containers that serve
// (the live one, or every compose container) are included.
func (e *Engine) Stats(ctx context.Context, serviceID string) ([]ContainerStats, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			// A server that was just cut off isn't known to be yet.
			cctx, cancel := context.WithTimeout(cctx, 4*time.Second)
			defer cancel()
			return x.Stats(cctx, serviceID)
		}
		ctx = cctx
	}
	cs, err := e.serving(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	out := make([]ContainerStats, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		out[i] = ContainerStats{Name: containerName(c), Service: c.Labels["com.docker.compose.service"], Running: c.State == "running"}
		if !out[i].Running {
			continue
		}
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			e.sample(sctx, id, &out[i])
		}(i, c.ID)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Service+out[i].Name < out[j].Service+out[j].Name })
	return out, nil
}

// cpuSamples remembers each container's CPU counters. The use is the
// difference of two samples, and Docker takes a second or two when it has to
// make both.
type cpuSamples struct {
	mu  sync.Mutex
	was map[string]cpuSample
}

type cpuSample struct {
	at  time.Time
	cpu container.CPUStats
	use float64 // as it was worked out with it
}

const (
	sampleMin = time.Second     // closer together they say little
	sampleMax = 2 * time.Minute // the average of a longer time isn't "now"
)

// sample reads what a container uses now.
func (e *Engine) sample(ctx context.Context, id string, o *ContainerStats) bool {
	m := &e.main.samples
	m.mu.Lock()
	was, ok := m.was[id]
	m.mu.Unlock()
	ok = ok && time.Since(was.at) < sampleMax
	res, err := e.docker.ContainerStats(ctx, id, client.ContainerStatsOptions{IncludePreviousSample: !ok})
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var st container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		return false
	}
	if ok {
		st.PreCPUStats = was.cpu
	}
	fill(o, &st)
	if ok && time.Since(was.at) < sampleMin {
		o.CPU = was.use
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.was == nil {
		m.was = map[string]cpuSample{}
	}
	for id, s := range m.was {
		if time.Since(s.at) > sampleMax {
			delete(m.was, id)
		}
	}
	m.was[id] = cpuSample{time.Now(), st.CPUStats, o.CPU}
	return true
}

func fill(o *ContainerStats, st *container.StatsResponse) {
	cpus := st.CPUStats.OnlineCPUs
	if cpus == 0 {
		cpus = uint32(len(st.CPUStats.CPUUsage.PercpuUsage))
	}
	o.CPUs = int(cpus)
	cpuDelta := float64(st.CPUStats.CPUUsage.TotalUsage) - float64(st.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(st.CPUStats.SystemUsage) - float64(st.PreCPUStats.SystemUsage)
	if cpuDelta > 0 && sysDelta > 0 {
		o.CPU = cpuDelta / sysDelta * float64(cpus) * 100
	}
	// Like `docker stats`: page cache isn't the app's memory.
	mem := st.MemoryStats.Usage
	if v, ok := st.MemoryStats.Stats["inactive_file"]; ok && v < mem {
		mem -= v
	} else if v, ok := st.MemoryStats.Stats["total_inactive_file"]; ok && v < mem {
		mem -= v
	}
	o.Memory, o.MemLimit = mem, st.MemoryStats.Limit
	for _, b := range st.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(b.Op) {
		case "read":
			o.BlockRead += b.Value
		case "write":
			o.BlockWrite += b.Value
		}
	}
	for _, n := range st.Networks {
		o.NetRx += n.RxBytes
		o.NetTx += n.TxBytes
	}
	o.Pids = st.PidsStats.Current
}

// serving returns the containers that make up the running service: the live
// container for apps and databases, all of them for compose stacks.
func (e *Engine) serving(ctx context.Context, serviceID string) ([]container.Summary, error) {
	cs, err := e.containers(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	live := e.Live(serviceID)
	if live == "" {
		return cs, nil // compose: every container belongs to the stack
	}
	for _, c := range cs {
		if containerName(c) == live || c.ID == live {
			return []container.Summary{c}, nil
		}
	}
	return nil, nil
}

func containerName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return c.ID[:12]
}

// Mount is a volume or bind mount of a service's containers.
type Mount struct {
	Kind      string   `json:"kind"` // volume | bind
	Name      string   `json:"name,omitempty"`
	Source    string   `json:"source"`
	Target    string   `json:"target"`
	ReadOnly  bool     `json:"readOnly"`
	Size      int64    `json:"size"` // -1 when unknown
	CreatedAt string   `json:"createdAt,omitempty"`
	Driver    string   `json:"driver,omitempty"`
	Used      []string `json:"usedBy"`
}

// Mounts lists what the service's containers mount, with volume sizes when
// withSize is set (that asks Docker to walk every volume, so it's slower).
func (e *Engine) Mounts(ctx context.Context, serviceID string, withSize bool) ([]Mount, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			return x.Mounts(cctx, serviceID, withSize)
		}
		ctx = cctx
	}
	cs, err := e.serving(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Mount{}
	var order []string
	for _, c := range cs {
		who := containerName(c)
		if s := c.Labels["com.docker.compose.service"]; s != "" {
			who = s
		}
		for _, m := range c.Mounts {
			kind := string(m.Type)
			if kind != "volume" && kind != "bind" {
				continue
			}
			key := kind + ":" + m.Name + m.Source + ":" + m.Destination
			if byKey[key] == nil {
				byKey[key] = &Mount{Kind: kind, Name: m.Name, Source: m.Source, Target: m.Destination, ReadOnly: !m.RW, Size: -1, Driver: m.Driver}
				order = append(order, key)
			}
			byKey[key].Used = append(byKey[key].Used, who)
		}
	}
	for _, k := range order {
		m := byKey[k]
		if m.Kind != "volume" {
			continue
		}
		if v, err := e.docker.VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{}); err == nil {
			m.CreatedAt = v.Volume.CreatedAt
		}
	}
	if withSize {
		sizes := e.volumeSizes(ctx)
		for _, k := range order {
			if m := byKey[k]; m.Kind == "volume" {
				if n, ok := sizes[m.Name]; ok {
					m.Size = n
				}
			}
		}
	}
	out := make([]Mount, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

// Shell is an interactive process inside one of a service's containers.
type Shell struct {
	e    *Engine
	id   string
	conn client.HijackedResponse
}

// Containers names the running containers a terminal can open in.
func (e *Engine) Containers(ctx context.Context, serviceID string) ([]string, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			return x.Containers(cctx, serviceID)
		}
		ctx = cctx
	}
	cs, err := e.serving(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range cs {
		if c.State == "running" {
			out = append(out, containerName(c))
		}
	}
	sort.Strings(out)
	return out, nil
}

// OpenShell starts a TTY shell in the named container of a service. It
// prefers bash and falls back to sh.
func (e *Engine) OpenShell(ctx context.Context, serviceID, name string, cols, rows uint) (*Shell, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			return x.OpenShell(cctx, serviceID, name, cols, rows)
		}
		ctx = cctx
	}
	names, err := e.Containers(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errNoLive
	}
	if name == "" {
		name = names[0]
	}
	found := false
	for _, n := range names {
		found = found || n == name
	}
	if !found {
		return nil, errors.New("no running container " + name + " in this service")
	}
	size := client.ConsoleSize{Height: rows, Width: cols}
	cmd := []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"}
	ex, err := e.docker.ExecCreate(ctx, name, client.ExecCreateOptions{
		TTY: true, AttachStdin: true, AttachStdout: true, AttachStderr: true, ConsoleSize: size,
		Env: []string{"TERM=xterm-256color"}, Cmd: cmd,
	})
	if err != nil {
		return nil, err
	}
	att, err := e.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		return nil, err
	}
	return &Shell{e: e, id: ex.ID, conn: att.HijackedResponse}, nil
}

func (s *Shell) Read(p []byte) (int, error)  { return s.conn.Reader.Read(p) }
func (s *Shell) Write(p []byte) (int, error) { return s.conn.Conn.Write(p) }
func (s *Shell) Close() error                { s.conn.Close(); return nil }

func (s *Shell) Resize(ctx context.Context, cols, rows uint) error {
	_, err := s.e.docker.ExecResize(ctx, s.id, client.ExecResizeOptions{Height: rows, Width: cols})
	return err
}

// ExitCode reports how the shell ended, once it has.
func (s *Shell) ExitCode(ctx context.Context) (int, bool) {
	r, err := s.e.docker.ExecInspect(ctx, s.id, client.ExecInspectOptions{})
	if err != nil || r.Running {
		return 0, false
	}
	return r.ExitCode, true
}

var _ io.ReadWriteCloser = (*Shell)(nil)

// Docker measures volumes by walking every one of them, which takes seconds,
// so sizes are cached for a few minutes and shared by concurrent callers.
var volSizes struct {
	sync.Mutex
	at    time.Time
	sizes map[string]int64
}

func (e *Engine) volumeSizes(ctx context.Context) map[string]int64 {
	volSizes.Lock()
	defer volSizes.Unlock()
	if volSizes.sizes != nil && time.Since(volSizes.at) < 3*time.Minute {
		return volSizes.sizes
	}
	du, err := e.docker.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return volSizes.sizes
	}
	out := map[string]int64{}
	for _, v := range du.Volumes.Items {
		if v.UsageData != nil {
			out[v.Name] = v.UsageData.Size
		}
	}
	volSizes.sizes, volSizes.at = out, time.Now()
	return out
}

// ServiceUsage is the CPU and memory of a service's running containers.
type ServiceUsage struct {
	CPU    float64 // percent of one core
	Memory uint64
}

// Usage samples every running Passify container once, summed per service,
// and lists the services that have a container restarting.
func (e *Engine) Usage(ctx context.Context) (map[string]ServiceUsage, []string, error) {
	list, _, err := e.localContainers(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]ServiceUsage{}
	var restarting []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range list {
		id := c.Labels[LabelService]
		if c.State == "restarting" && !slices.Contains(restarting, id) {
			restarting = append(restarting, id)
		}
		if c.State != "running" {
			continue
		}
		wg.Add(1)
		go func(id, cid string) {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var cs ContainerStats
			if !e.sample(sctx, cid, &cs) {
				return
			}
			mu.Lock()
			u := out[id]
			u.CPU += cs.CPU
			u.Memory += cs.Memory
			out[id] = u
			mu.Unlock()
		}(id, c.ID)
	}
	wg.Wait()
	return out, restarting, nil
}

// ServiceAddr is the http:// address of a service's live container on the
// edge network, which passifyd reaches directly.
func (e *Engine) ServiceAddr(ctx context.Context, serviceID string, port int) (string, error) {
	if a, ok := e.remoteUpstream(serviceID, e.meshAddrs(ctx)); ok {
		return fmt.Sprintf("http://%s:%d", a, port), nil
	}
	name := e.Live(serviceID)
	if name == "" {
		return "", errNoLive
	}
	in, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	if ip := containerIP(in.Container.NetworkSettings.Networks); ip != "" {
		return fmt.Sprintf("http://%s:%d", ip, port), nil
	}
	return "", errors.New("the container has no address")
}
