package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"

	"passify/internal/ops"
	"passify/internal/s3"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// Shared buckets live on one storage server Passify runs for the whole
// instance, on the main server, as shared databases live on one Postgres
// (sharedpg.go). Each bucket service gets a bucket and a key there that
// opens nothing else. The server joins every environment that has one,
// under one host name (spec.SharedBucketHost).

const (
	// SharedStorageName is the shared storage server's container.
	SharedStorageName    = "passify-storage"
	sharedStorageNetwork = "passify-storage"
	sharedStorageVolume  = "passify_storage_data"
	sharedStorageSecret  = "shared_storage_secret"
	// SharedStorageMeshID holds its address in the mesh, in place of a
	// service id.
	SharedStorageMeshID = "shared-storage"
	sharedBucketImage   = "shared:storage"
)

var sharedStorageMu sync.Mutex

// ensureSharedStorage starts the shared storage server if it isn't running,
// creating it on first use, and waits until it answers.
func (e *Engine) ensureSharedStorage(ctx context.Context, rep *ops.Reporter) error {
	e = e.main
	sharedStorageMu.Lock()
	defer sharedStorageMu.Unlock()
	key, err := e.st.Setting(ctx, sharedStorageSecret)
	if errors.Is(err, store.ErrNotFound) || err == nil && len(key) == 0 {
		key = []byte(secret.Token(32))
		err = e.st.SetSetting(ctx, sharedStorageSecret, key)
	}
	if err != nil {
		return err
	}
	start := func(id string, addr netip.Addr) error {
		// Every time: making it may have been cut short before the file was in.
		conf := storageConfig(string(key), spec.BucketRegion, addr.String())
		if err := copyFile(ctx, e.docker, id, "/etc", "garage.toml", []byte(conf)); err != nil {
			return fmt.Errorf("set up the shared storage server: %w", err)
		}
		if _, err := e.docker.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
			return fmt.Errorf("start the shared storage server: %w", err)
		}
		return e.storageReady(ctx, rep, SharedStorageName)
	}
	if c, err := e.docker.ContainerInspect(ctx, SharedStorageName, client.ContainerInspectOptions{}); err == nil {
		if c.Container.State.Running {
			return e.storageReady(ctx, rep, SharedStorageName)
		}
		addr := e.storageAddr(ctx)
		if !addr.IsValid() {
			return errors.New("the shared storage server lost its network; remove the container passify-storage (the files are in a volume) and deploy again")
		}
		rep.Logf("starting the shared storage server")
		return start(SharedStorageName, addr)
	}
	image := (&spec.Bucket{Version: spec.GarageVersion}).Image()
	if !e.imageExists(ctx, image) {
		rep.Logf("downloading the storage server")
		if err := e.pull(ctx, image, io.Discard); err != nil {
			return fmt.Errorf("download the storage server: %s", strings.ReplaceAll(err.Error(), image, "it"))
		}
	}
	addr, err := e.storageNetwork(ctx)
	if err != nil {
		return err
	}
	grace := 30
	rep.Logf("creating the shared storage server")
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:   SharedStorageName,
		Config: &container.Config{Image: image, Labels: map[string]string{LabelManaged: "true", LabelKind: "shared-storage"}, StopTimeout: &grace},
		HostConfig: &container.HostConfig{
			Mounts:        []mountT{namedVolume(sharedStorageVolume, spec.BucketDataDir)},
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			LogConfig:     logConfig(),
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			sharedStorageNetwork: {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: addr}}}},
	})
	if err != nil {
		return fmt.Errorf("create the shared storage server: %w", err)
	}
	if err := start(res.ID, addr); err != nil {
		return err
	}
	rep.Logf("shared storage server ready")
	return nil
}

// storageNetwork makes the network only the proxy and the storage server are
// on, and says which address the server has there. Public files are served
// on that address alone, so nothing gets around the proxy and what protects
// a domain there; and the proxy finds the server by it, not by a name that a
// service could take.
func (e *Engine) storageNetwork(ctx context.Context) (netip.Addr, error) {
	in, err := e.docker.NetworkInspect(ctx, sharedStorageNetwork, client.NetworkInspectOptions{})
	if err == nil {
		for _, c := range in.Network.IPAM.Config {
			if c.IPRange.IsValid() {
				return lastAddr(c.Subnet), nil
			}
		}
		return netip.Addr{}, fmt.Errorf("a Docker network named %s exists already", sharedStorageNetwork)
	}
	// Docker gives a fixed address only in a subnet that was asked for, so it
	// picks a free one first.
	probe := sharedStorageNetwork + "-probe"
	_, _ = e.docker.NetworkRemove(ctx, probe, client.NetworkRemoveOptions{})
	if err := e.ensureNetwork(ctx, probe); err != nil {
		return netip.Addr{}, err
	}
	in, err = e.docker.NetworkInspect(ctx, probe, client.NetworkInspectOptions{})
	_, _ = e.docker.NetworkRemove(context.WithoutCancel(ctx), probe, client.NetworkRemoveOptions{})
	if err != nil {
		return netip.Addr{}, err
	}
	for _, c := range in.Network.IPAM.Config {
		if !c.Subnet.Addr().Is4() || c.Subnet.Bits() > 28 {
			continue
		}
		// The proxy gets an address from the lower half, the server the last one.
		low := netip.PrefixFrom(c.Subnet.Addr(), c.Subnet.Bits()+1)
		_, err := e.docker.NetworkCreate(ctx, sharedStorageNetwork, client.NetworkCreateOptions{
			Driver: "bridge", Labels: map[string]string{LabelManaged: "true"},
			IPAM: &network.IPAM{Config: []network.IPAMConfig{{Subnet: c.Subnet, IPRange: low}}},
		})
		if err != nil {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", sharedStorageNetwork, err)
		}
		return lastAddr(c.Subnet), nil
	}
	return netip.Addr{}, errors.New("Docker has no free IPv4 network for the shared storage server")
}

// lastAddr is the last address of an IPv4 network a machine can have.
func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	n := binary.BigEndian.Uint32(a[:]) | (1<<(32-p.Bits()) - 1)
	binary.BigEndian.PutUint32(a[:], n-1)
	return netip.AddrFrom4(a)
}

// storageAddr is the storage server's address on the network it shares with
// the proxy; not valid when there is no server.
func (e *Engine) storageAddr(ctx context.Context) netip.Addr {
	c, err := e.main.docker.ContainerInspect(ctx, SharedStorageName, client.ContainerInspectOptions{})
	if err != nil || c.Container.NetworkSettings == nil {
		return netip.Addr{}
	}
	n := c.Container.NetworkSettings.Networks[sharedStorageNetwork]
	if n == nil || n.IPAMConfig == nil {
		return netip.Addr{}
	}
	return n.IPAMConfig.IPv4Address
}

func (e *Engine) storageRunning(ctx context.Context) bool {
	c, err := e.main.docker.ContainerInspect(ctx, SharedStorageName, client.ContainerInspectOptions{})
	return err == nil && c.Container.State.Running
}

// deploySharedBucket gives a service its bucket and key on the shared
// server and joins the server to the service's environment.
func (e *Engine) deploySharedBucket(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) error {
	e = e.main
	rep.Step("Prepare shared server")
	if err := e.ensureSharedStorage(ctx, rep); err != nil {
		return err
	}
	rep.Step("Create bucket")
	if err := e.setupOne(ctx, rep, s, SharedStorageName, sp); err != nil {
		return err
	}
	rep.Logf("bucket %s ready", sp.Bucket.Name)
	rep.Step("Connect environment")
	if err := e.joinShared(ctx, s.EnvID, SharedStorageName, spec.SharedBucketHost); err != nil {
		return err
	}
	rep.Logf("services in %s reach it at http://%s:%d", s.Environment, spec.SharedBucketHost, spec.BucketAPIPort)
	if e.meshActive(ctx) {
		addr, err := e.ensureMeshAddr(ctx, SharedStorageMeshID, []int{spec.BucketAPIPort})
		if err != nil {
			return err
		}
		rep.Logf("services on other servers reach it through the mesh (%s)", addr)
		if s.DeployedRevision == 0 {
			if stale := e.staleCallers(ctx, s, time.Now()); len(stale) > 0 {
				rep.Logf("redeploy %s on other servers so they know %s", strings.Join(stale, ", "), spec.SharedBucketHost)
			}
		}
	}
	if err := e.st.MarkDeployed(ctx, s.ID, rev, sharedBucketImage); err != nil {
		return err
	}
	_ = e.st.SetOpImage(ctx, rep.OpID(), sharedBucketImage)
	if err := e.SyncRoutesLogged(ctx, rep, s.ID); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	return nil
}

// closeBucket takes a bucket's key away from it and ends its website.
func (e *Engine) closeBucket(ctx context.Context, s store.Service, b *spec.Bucket) error {
	websiteMu.Lock()
	defer websiteMu.Unlock()
	e.websiteState(s.ID, websiteClosed)
	if _, err := e.garage(ctx, SharedStorageName, "bucket", "website", "--deny", b.Name); err != nil {
		return err
	}
	_, err := e.garage(ctx, SharedStorageName, "bucket", "deny", "--read", "--write", "--owner", b.Name, "--key", b.AccessKey)
	return err
}

func (e *Engine) stopSharedBucket(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	// Only the server can close the key: it must run for that, or the key
	// opens the bucket again as soon as it does.
	if err := e.ensureSharedStorage(ctx, rep); err != nil {
		return fmt.Errorf("its key can't be closed: %w", err)
	}
	if err := e.st.SetDesired(ctx, s.ID, "stopped"); err != nil {
		return err
	}
	rep.Step("Close bucket")
	if err := e.SyncRoutes(ctx); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	if err := e.closeBucket(ctx, s, sp.Bucket); err != nil {
		return err
	}
	rep.Logf("the key of %s opens nothing until it is started; its files stay", sp.Bucket.Name)
	return nil
}

func (e *Engine) startSharedBucket(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	rep.Step("Open bucket")
	if err := e.ensureSharedStorage(ctx, rep); err != nil {
		return err
	}
	if err := e.setupOne(ctx, rep, s, SharedStorageName, sp); err != nil {
		return err
	}
	if err := e.st.SetDesired(ctx, s.ID, "running"); err != nil {
		return err
	}
	return e.SyncRoutes(ctx)
}

func (e *Engine) restartSharedBucket(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	rep.Step("Check bucket")
	if err := e.ensureSharedStorage(ctx, rep); err != nil {
		return err
	}
	rep.Logf("the shared server keeps running for the other buckets on it")
	return e.setupOne(ctx, rep, s, SharedStorageName, sp)
}

// removeSharedBucket deletes a bucket's files only with purge; without it
// they stay on the server and nothing can open them.
func (e *Engine) removeSharedBucket(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, purge bool) error {
	b := sp.Bucket
	if s.DeployedRevision == 0 && !e.storageRunning(ctx) {
		return nil
	}
	// It holds the files and the key: without it neither can go.
	if err := e.ensureSharedStorage(ctx, rep); err != nil {
		return fmt.Errorf("its key can't be closed: %w", err)
	}
	all, err := e.bucketNames(ctx)
	if err != nil {
		return err
	}
	if !all[b.Name] {
		return nil // never made, or gone already
	}
	rep.Step("Close bucket")
	if err := e.closeBucket(ctx, s, b); err != nil {
		return err
	}
	if purge {
		rep.Step("Delete files")
		n, err := e.purgeBucket(ctx, b.Name)
		if err != nil {
			return err
		}
		rep.Logf("bucket %s and its %d files deleted", b.Name, n)
	} else {
		rep.Logf("bucket %s stays on the shared server, closed", b.Name)
	}
	if _, err := e.garage(ctx, SharedStorageName, "key", "delete", "--yes", b.AccessKey); err != nil {
		rep.Logf("warning: %v", err)
	}
	return nil
}

func (e *Engine) bucketNames(ctx context.Context) (map[string]bool, error) {
	var list []struct {
		GlobalAliases []string `json:"globalAliases"`
	}
	if err := e.garageJSON(ctx, SharedStorageName, "ListBuckets", "", &list); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, b := range list {
		for _, a := range b.GlobalAliases {
			out[a] = true
		}
	}
	return out, nil
}

// purgeBucket deletes a closed shared bucket and its files.
func (e *Engine) purgeBucket(ctx context.Context, name string) (int, error) {
	n, err := e.emptyBucket(ctx, &spec.Bucket{Name: name, Region: spec.BucketRegion})
	if err != nil {
		return n, fmt.Errorf("delete the files of %s: %w", name, err)
	}
	_, err = e.garage(ctx, SharedStorageName, "bucket", "delete", "--yes", name)
	return n, err
}

// ErrNoBucket: no such bucket is left on the shared storage server.
var ErrNoBucket = errors.New("no such bucket on the shared storage server")

// DropBucket deletes a shared bucket whose service was deleted without its
// files. The caller makes sure that no service has it.
func (e *Engine) DropBucket(ctx context.Context, name string) (int, error) {
	e = e.main
	if !e.storageRunning(ctx) {
		return 0, errors.New("the shared storage server isn't running")
	}
	all, err := e.bucketNames(ctx)
	if err != nil {
		return 0, err
	}
	if !all[name] {
		return 0, ErrNoBucket
	}
	return e.purgeBucket(ctx, name)
}

// emptyBucket deletes everything in a bucket nobody else can write to any
// more, and says how many files that were.
func (e *Engine) emptyBucket(ctx context.Context, b *spec.Bucket) (n int, err error) {
	if _, err := e.garage(ctx, SharedStorageName, "bucket", "cleanup-incomplete-uploads", "--older-than", "0s", b.Name); err != nil {
		return 0, err
	}
	c, done, err := e.openBucket(ctx, SharedStorageName, b)
	if err != nil {
		return 0, err
	}
	defer done()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(bucketConns)
	err = c.Walk(gctx, func(o s3.Object) error {
		n++
		g.Go(func() error { return c.Delete(gctx, o.Key) })
		return gctx.Err()
	})
	if gerr := g.Wait(); gerr != nil {
		err = gerr
	}
	return n, err
}

// bucketConns is how many requests Passify sends a storage server at once.
const bucketConns = 4

// openBucket gives Passify itself access to a bucket on this view's server,
// with a key of its own that done deletes: the service's may be closed.
func (e *Engine) openBucket(ctx context.Context, ctr string, b *spec.Bucket) (*s3.Client, func(), error) {
	key, sec := "GK"+secret.Hex(12), secret.Hex(32)
	if _, err := e.garage(ctx, ctr, "key", "import", "--yes", "-n", "passify-tmp", key, sec); err != nil {
		return nil, nil, err
	}
	t := &http.Transport{MaxConnsPerHost: bucketConns, ResponseHeaderTimeout: 2 * time.Minute, MaxIdleConnsPerHost: bucketConns, DisableCompression: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return e.dialContainer(ctx, ctr, spec.BucketAPIPort)
	}}
	done := func() {
		t.CloseIdleConnections()
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := e.garage(dctx, ctr, "key", "delete", "--yes", key); err != nil {
			e.log.Warn("delete a temporary storage key", "container", ctr, "err", err)
		}
	}
	if _, err := e.garage(ctx, ctr, "bucket", "allow", "--read", "--write", b.Name, "--key", key); err != nil {
		done()
		return nil, nil, err
	}
	return &s3.Client{Endpoint: "http://storage", Region: b.RegionName(), Bucket: b.Name, Key: key, Secret: sec, HTTP: &http.Client{Transport: t}}, done, nil
}

// dialContainer connects to a port of a container on this view's server:
// straight to its address where this machine can, else through a small
// helper container next to it.
func (e *Engine) dialContainer(ctx context.Context, ctr string, port int) (net.Conn, error) {
	if !e.Remote() && e.cfg.ProbeDirect {
		in, err := e.docker.ContainerInspect(ctx, ctr, client.ContainerInspectOptions{})
		if err != nil {
			return nil, err
		}
		if in.Container.NetworkSettings != nil {
			for _, n := range in.Container.NetworkSettings.Networks {
				if n != nil && n.IPAddress.IsValid() {
					d := net.Dialer{Timeout: 2 * time.Second}
					if c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(n.IPAddress.String(), fmt.Sprint(port))); err == nil {
						return c, nil
					}
				}
			}
		}
	}
	// The connection outlives the request that opened it.
	cctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cctx, err := e.withCLI(cctx)
	if err == nil {
		err = e.volumeHelper(cctx)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	name := "passify-pipe-" + strings.ToLower(secret.Hex(6))
	cmd := exec.CommandContext(cctx, "docker", "run", "--rm", "-i", "--name", name, "--label", LabelManaged+"=true",
		"--network", "container:"+ctr, volumeHelperImage, "nc", "127.0.0.1", fmt.Sprint(port))
	cmd.Env = cliEnvOf(cctx)
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	return &pipeConn{in: in, out: out, close: func() {
		defer cancel()
		_ = in.Close()
		gone := make(chan struct{})
		go func() { _ = cmd.Wait(); close(gone) }()
		// A connection that was never used may still be starting its helper:
		// giving up on it here would leave the container behind.
		for range 60 {
			rm := exec.Command("docker", "rm", "-f", name)
			rm.Env = cmd.Env
			_ = rm.Run()
			select {
			case <-gone:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}}, nil
}

// pipeConn is a connection over a helper container's input and output.
type pipeConn struct {
	in    io.WriteCloser
	out   io.ReadCloser
	once  sync.Once
	close func()
}

func (c *pipeConn) Read(p []byte) (int, error)  { return c.out.Read(p) }
func (c *pipeConn) Write(p []byte) (int, error) { return c.in.Write(p) }
func (c *pipeConn) Close() error {
	c.once.Do(func() { go c.close() })
	return nil
}
func (c *pipeConn) LocalAddr() net.Addr              { return pipeAddr{} }
func (c *pipeConn) RemoteAddr() net.Addr             { return pipeAddr{} }
func (c *pipeConn) SetDeadline(time.Time) error      { return nil }
func (c *pipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *pipeConn) SetWriteDeadline(time.Time) error { return nil }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "container" }

// BucketUse is what a shared bucket holds.
type BucketUse struct {
	Objects int64 `json:"objects"`
	Bytes   int64 `json:"bytes"`
}

// SharedStorage says whether the shared storage server runs, and what each
// bucket on it holds.
func (e *Engine) SharedStorage(ctx context.Context) (running bool, use map[string]BucketUse) {
	e = e.main
	use = map[string]BucketUse{}
	if !e.storageRunning(ctx) {
		return false, use
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	names, err := e.bucketNames(ctx)
	if err != nil {
		return true, use
	}
	var mu sync.Mutex
	var g errgroup.Group
	g.SetLimit(bucketConns)
	for n := range names {
		g.Go(func() error {
			if info, err := e.bucketInfo(ctx, SharedStorageName, n); err == nil {
				mu.Lock()
				use[n] = BucketUse{info.Objects, info.Bytes}
				mu.Unlock()
			}
			return nil
		})
	}
	_ = g.Wait()
	return true, use
}

// DumpBucket writes a backup of a bucket service's files to w, read over S3
// while the service runs.
func (e *Engine) DumpBucket(ctx context.Context, serviceID string, b *spec.Bucket, w io.Writer) error {
	c, done, err := e.bucketOf(ctx, serviceID, b)
	if err != nil {
		return err
	}
	defer done()
	return s3.Dump(ctx, c, w)
}

// RestoreBucket writes the files of a backup into a bucket. Files that
// aren't in the backup stay.
func (e *Engine) RestoreBucket(ctx context.Context, serviceID string, b *spec.Bucket, r io.Reader, log io.Writer) error {
	c, done, err := e.bucketOf(ctx, serviceID, b)
	if err != nil {
		return err
	}
	defer done()
	n, err := s3.Restore(ctx, c, r)
	fmt.Fprintf(log, "%s files, %s written\n", commas(n.Files), humanBytes(n.Bytes))
	return err
}

func (e *Engine) bucketOf(ctx context.Context, serviceID string, b *spec.Bucket) (*s3.Client, func(), error) {
	if b.Shared {
		if !e.storageRunning(ctx) {
			return nil, nil, errors.New("the shared storage server isn't running")
		}
		return e.main.openBucket(ctx, SharedStorageName, b)
	}
	x, err := e.at(ctx, serviceID)
	if err != nil {
		return nil, nil, err
	}
	ctr := e.Live(serviceID)
	if ctr == "" {
		return nil, nil, errors.New("the bucket isn't running")
	}
	return x.openBucket(ctx, ctr, b)
}
