// Package engine converges Docker to the desired state in a spec: builds
// images, replaces containers without dropping traffic, runs Compose
// stacks and keeps the proxy's routes in step.
package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/dns"
	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
	"passify/internal/tcpfwd"
)

const (
	EdgeNetwork = "passify"
	CaddyName   = "passify-caddy"

	LabelManaged  = "dev.passify.managed"
	LabelService  = "dev.passify.service"
	LabelRevision = "dev.passify.revision"
	LabelKind     = "dev.passify.kind"
	LabelProject  = "dev.passify.project"
	LabelEnv      = "dev.passify.environment"
	LabelName     = "dev.passify.name"
)

type Config struct {
	DataDir    string
	CaddyImage string
	HTTPPort   int
	HTTPSPort  int
	AdminPort  int
	// AdminDir is the host directory holding Caddy's admin socket; empty
	// publishes the admin API on 127.0.0.1:AdminPort instead (development).
	AdminDir    string
	GitHubToken string
	// GitHubTokens returns a token for a repository owner (the GitHub App).
	GitHubTokens func(ctx context.Context, owner string) string
	// DNS keeps provider records for routed domains; nil turns it off.
	DNS *dns.Manager
	// ProbeDirect makes the daemon dial containers by IP for HTTP health
	// checks. True when the daemon runs inside Docker (production); on
	// Docker Desktop the host cannot reach container IPs.
	ProbeDirect bool
	// Drain is how long the old container keeps its in-flight requests
	// after traffic moves to the new one (0: 2 s).
	Drain time.Duration
	// Listen is passifyd's own address (PASSIFY_LISTEN), for the panel's
	// optional domain.
	Listen string
	// ProxyListen is the extra address passifyd listens on for the proxy
	// container (on the Docker bridge), when Listen is loopback only.
	ProxyListen string
}

// Engine drives Docker on one server. The engine New returns is the main
// server's; views of it (on) drive a remote server's Docker through its
// agent and share everything else.
type Engine struct {
	cfg    Config
	docker *client.Client
	st     *store.Store
	caddy  *proxy.Caddy
	log    *slog.Logger

	// server is the remote server this view drives; "" is the main server.
	server string

	*shared
}

// HoldRoutes keeps the proxy as it is until ReleaseRoutes: routes made before
// Boot knows which containers are live would leave out this server's
// services, and ones made before SetRouteHook would differ for a moment. A
// proxy that gets the routes it has doesn't reload, so a restart of Passify
// costs nobody a connection.
func (e *Engine) HoldRoutes() { e.held.Store(true) }

// ReleaseRoutes ends HoldRoutes and loads the routes.
func (e *Engine) ReleaseRoutes(ctx context.Context) error {
	e.held.Store(false)
	return e.SyncRoutes(ctx)
}

// shared is the state every view of the engine sees.
type shared struct {
	main *Engine

	mu   sync.Mutex
	live map[string]string // service id → container name serving traffic
	// placed says which server a service's live container is on (server
	// id; missing or "" is the main server).
	placed map[string]string
	// edgeLeft: services on other servers already off that server's edge network.
	edgeLeft map[string]string
	views    map[string]*Engine
	// stacks: for a compose stack on another server, compose service →
	// container name, which the mesh relays to.
	stacks map[string]map[string]string

	// lists: the containers of each remote server, as last read.
	lists map[string]*remoteList
	// here: the containers of this server, as last read.
	here hereList
	// aliased: compose containers known to answer to an alias ("id alias").
	aliased sync.Map
	samples cpuSamples
	liveMu  sync.Mutex // serializes changes to the stored live containers

	started  time.Time
	stopping stops

	// moved follows a database's move out of a stack (OnDatabaseMoved).
	moved func(ctx context.Context, stackID, composeService, db string)
	// relocated follows a move to another server (OnMoved).
	relocated func(ctx context.Context, serviceID string, callers []string)
	// routeHook lets previews adjust routes (protection, waking).
	routeHook func(context.Context, []proxy.Route) []proxy.Route

	renderMu sync.Mutex // one Routes at a time

	proxies proxyIPs

	fwd *tcpfwd.Forwarder // publishes TCP ports; nil: none

	fleet Fleet // nil: one server

	held atomic.Bool // see HoldRoutes

	websites   sync.Map     // service id → what its bucket's website was last set to
	upgradeMu  sync.Mutex   // serializes changes to the stored database upgrades
	addrMu     sync.Mutex   // serializes picking addresses in the mesh
	keptMu     sync.Mutex   // serializes changes to the stored old copies
	leftoverMu sync.Mutex   // serializes changes to the stored leftovers
	cleanMu    sync.Map     // server id → *sync.Mutex: one cleanup of leftovers at a time
	shipMu     sync.RWMutex // images on their way to a server; the registry cleanup takes it alone
	hostCertMu sync.Mutex   // serializes changes to the stored host certificates
	registryMu sync.Mutex   // and to the stored registry logins
}

func New(cfg Config, st *store.Store, caddy *proxy.Caddy, log *slog.Logger) (*Engine, error) {
	dc, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, docker: dc, st: st, caddy: caddy, log: log,
		shared: &shared{started: time.Now(), live: map[string]string{}, placed: map[string]string{}, views: map[string]*Engine{}, stacks: map[string]map[string]string{}, lists: map[string]*remoteList{}}}
	e.main = e
	return e, nil
}

// Docker is the main server's Docker client.
func (e *Engine) Docker() *client.Client { return e.main.docker }

// OnDatabaseMoved installs what follows once a compose stack runs without
// the database that moved into the service db.
func (e *Engine) OnDatabaseMoved(fn func(ctx context.Context, stackID, composeService, db string)) {
	e.main.moved = fn
}

// SetRouteHook installs a function that adjusts routes before they load.
func (e *Engine) SetRouteHook(fn func(context.Context, []proxy.Route) []proxy.Route) {
	e.routeHook = fn
}

// Boot prepares shared infrastructure, learns which containers are live
// and pushes routes (unless they are held). Safe to run on every boot.
func (e *Engine) Boot(ctx context.Context) error {
	e.loadPlacement(ctx)
	e.noteCutOff(ctx) // before anything new is recorded
	e.stopping.mu.Lock()
	e.loadStops(ctx)
	e.stopping.mu.Unlock()
	if _, err := e.docker.Ping(ctx, client.PingOptions{}); err != nil {
		return fmt.Errorf("docker is not reachable: %w", err)
	}
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		return err
	}
	if err := e.ensureCaddy(ctx); err != nil {
		return err
	}
	if err := e.discoverLive(ctx); err != nil {
		return err
	}
	// Measuring volumes is slow; do it once in the background so the
	// Volumes tab has sizes when someone opens it.
	go e.volumeSizes(context.Background())
	go e.sweepFolders(context.Background())
	if err := e.SyncTunnelAgent(ctx); err != nil {
		e.log.Warn("cloudflare tunnel", "err", err)
	}
	return e.SyncRoutes(ctx)
}

func (e *Engine) ensureNetwork(ctx context.Context, name string) error {
	if _, err := e.docker.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); err == nil {
		return nil
	}
	_, err := e.docker.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver: "bridge", Attachable: true, Labels: map[string]string{LabelManaged: "true"},
	})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("create network %s: %w", name, err)
	}
	return nil
}

// envNetwork is private to one environment: its services reach each other
// by service name, and nothing else can.
func envNetwork(envID string) string { return "pfy-" + envID }

func (e *Engine) ensureCaddy(ctx context.Context) error {
	sites := e.sitesDir()
	if err := os.MkdirAll(sites, 0o755); err != nil {
		return err
	}
	socket := e.cfg.AdminDir != ""
	if socket {
		// 0700: the socket itself is 0666, so this directory is the lock.
		if err := os.MkdirAll(e.cfg.AdminDir, 0o700); err != nil {
			return err
		}
		_ = os.Chmod(e.cfg.AdminDir, 0o700)
	}
	if c, err := e.docker.ContainerInspect(ctx, CaddyName, client.ContainerInspectOptions{}); err == nil &&
		(!publishes(c.Container.HostConfig, e.cfg.HTTPPort, e.cfg.HTTPSPort) || !hasHostGateway(c.Container.HostConfig) || !hasMount(c.Container.HostConfig, SitesMount) ||
			hasMount(c.Container.HostConfig, proxy.AdminSocketMount) != socket) {
		// Made by an older Passify, for other ports, or with the admin API
		// on TCP instead of the socket: recreate it. Its data volume stays,
		// so certificates are kept.
		e.log.Info("recreating the proxy (its ports or mounts changed)")
		if _, err := e.docker.ContainerRemove(ctx, CaddyName, client.ContainerRemoveOptions{Force: true}); err != nil {
			return fmt.Errorf("recreate caddy: %w", err)
		}
		if hasMount(c.Container.HostConfig, proxy.AdminSocketMount) != socket {
			// Caddy --resume would bring back the old admin listener from
			// its autosave; that volume holds nothing else. Routes are
			// loaded again right after.
			if _, err := e.docker.VolumeRemove(ctx, "passify_caddy_config", client.VolumeRemoveOptions{Force: true}); err != nil {
				e.log.Warn("could not reset the proxy's saved config", "err", err)
			}
		}
	} else if err == nil {
		if !c.Container.State.Running {
			if _, err := e.docker.ContainerStart(ctx, CaddyName, client.ContainerStartOptions{}); err != nil {
				return fmt.Errorf("start caddy: %w", err)
			}
		}
		return e.waitCaddy(ctx)
	}
	if err := e.pull(ctx, e.cfg.CaddyImage, io.Discard); err != nil && !e.imageExists(ctx, e.cfg.CaddyImage) {
		return err
	}
	bind := func(host, ctr int) (network.Port, []network.PortBinding) {
		p := network.MustParsePort(strconv.Itoa(ctr) + "/tcp")
		return p, []network.PortBinding{{HostPort: strconv.Itoa(host)}}
	}
	ports := network.PortMap{}
	exposed := network.PortSet{}
	for _, pp := range [][2]int{{e.cfg.HTTPPort, e.cfg.HTTPPort}, {e.cfg.HTTPSPort, e.cfg.HTTPSPort}} {
		p, b := bind(pp[0], pp[1])
		ports[p] = b
		exposed[p] = struct{}{}
	}
	mounts := []mountT{
		namedVolume("passify_caddy_data", "/data"),
		namedVolume("passify_caddy_config", "/config"),
		bindMount(sites, SitesMount, true),
	}
	if socket {
		_ = os.Remove(proxy.AdminSocketPath(e.cfg.AdminDir)) // a stale one from a crashed container
		mounts = append(mounts, bindMount(e.cfg.AdminDir, proxy.AdminSocketMount, false))
	} else {
		admin := network.MustParsePort("2019/tcp")
		ports[admin] = []network.PortBinding{{HostIP: mustAddr("127.0.0.1"), HostPort: strconv.Itoa(e.cfg.AdminPort)}}
		exposed[admin] = struct{}{}
	}

	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: CaddyName,
		Config: &container.Config{
			Image:        e.cfg.CaddyImage,
			Cmd:          []string{"caddy", "run", "--config", "/etc/caddy/passify.json", "--resume"},
			Labels:       map[string]string{LabelManaged: "true", LabelKind: "proxy"},
			ExposedPorts: exposed,
		},
		HostConfig: &container.HostConfig{
			PortBindings:  ports,
			ExtraHosts:    []string{hostGateway + ":host-gateway"},
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			Mounts:        mounts,
			LogConfig:     logConfig(),
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{EdgeNetwork: {}}},
	})
	if err != nil {
		return fmt.Errorf("create caddy: %w", err)
	}
	// Seed a config that only opens the admin API; real routes follow.
	seed, _ := jsonMarshal(e.caddy.Render(nil))
	if err := copyFile(ctx, e.docker, res.ID, "/etc/caddy", "passify.json", seed); err != nil {
		return fmt.Errorf("seed caddy config: %w", err)
	}
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start caddy: %w", err)
	}
	return e.waitCaddy(ctx)
}

// proxyUp is false when Docker says that the proxy doesn't run.
func (e *Engine) proxyUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := e.docker.ContainerInspect(ctx, CaddyName, client.ContainerInspectOptions{})
	if err != nil {
		return !cerrdefs.IsNotFound(err)
	}
	return c.Container.State.Running || c.Container.State.Restarting
}

// KeepProxy brings the proxy back when someone removed or stopped it: every
// site is down without it.
func (e *Engine) KeepProxy(ctx context.Context) {
	if e.held.Load() || e.proxyUp(ctx) {
		return
	}
	if err := e.SyncRoutes(ctx); err != nil {
		e.log.Warn("bring the proxy back", "err", err)
	}
}

func (e *Engine) waitCaddy(ctx context.Context) error {
	deadline := time.Now().Add(20 * time.Second)
	for {
		err := e.caddy.Ready(ctx)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("caddy admin API not ready: %w", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// liveKey stores which container serves each service: a deploy that was cut
// off leaves two, and the new one may never have been healthy.
const liveKey = "engine.live"

func (e *Engine) recordedLive(ctx context.Context) map[string]string {
	all := map[string]string{}
	if b, err := e.st.Setting(ctx, liveKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	return all
}

func (e *Engine) recordLive(edit func(map[string]string)) {
	e.main.liveMu.Lock()
	defer e.main.liveMu.Unlock()
	ctx := context.Background()
	all := e.recordedLive(ctx)
	was := maps.Clone(all)
	if edit(all); maps.Equal(was, all) {
		return
	}
	b, _ := json.Marshal(all)
	if err := e.st.SetSetting(ctx, liveKey, b); err != nil {
		e.log.Warn("could not note which containers are live", "err", err)
	}
}

// discoverLive rebuilds the live map from Docker: the container noted as a
// service's live one, if it is still there. Otherwise (an older Passify
// noted none) the newest running one wins. A stopped service has none, so the
// newest one up to its deployed revision counts too: without it the service
// couldn't be started again after Passify itself restarts.
func (e *Engine) discoverLive(ctx context.Context) error {
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", LabelService),
	})
	if err != nil {
		return err
	}
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	deployed := map[string]int{}
	for _, s := range svcs {
		deployed[s.ID] = s.DeployedRevision
	}
	type cand struct {
		name    string
		noted   bool
		up      bool
		ahead   bool // newer than what is deployed
		rev     int
		created int64
	}
	best := map[string]cand{}
	stacks := map[string]map[string]string{}
	noted := e.recordedLive(ctx)
	for _, c := range res.Items {
		if e.Placement(c.Labels[LabelService]) != e.server {
			continue // the service runs on another server now
		}
		up := c.State == container.StateRunning || c.State == container.StateRestarting || c.State == container.StatePaused
		if c.Labels[LabelKind] == string(spec.KindCompose) {
			if up && c.Labels[composeServiceLabel] != "" {
				id := c.Labels[LabelService]
				if stacks[id] == nil {
					stacks[id] = map[string]string{}
				}
				stacks[id][c.Labels[composeServiceLabel]] = strings.TrimPrefix(c.Names[0], "/")
			}
			continue
		}
		id := c.Labels[LabelService]
		rev, _ := strconv.Atoi(c.Labels[LabelRevision])
		// A container that never ran is what an interrupted deploy leaves.
		// Settings that need no new container leave it at an older revision.
		if !up && (c.State != container.StateExited || rev > deployed[id]) {
			continue
		}
		name := strings.TrimPrefix(c.Names[0], "/")
		cur := cand{name, noted[id] == name, up, rev > deployed[id], rev, c.Created}
		if b, ok := best[id]; !ok || cur.noted {
			best[id] = cur
		} else if b.noted {
			continue
		} else if cur.ahead != b.ahead {
			if b.ahead {
				best[id] = cur
			}
		} else if cur.up != b.up {
			if cur.up {
				best[id] = cur
			}
		} else if cur.rev > b.rev || (cur.rev == b.rev && cur.created > b.created) {
			best[id] = cur
		}
	}
	e.recordLive(func(all map[string]string) {
		for id, c := range best {
			if deployed[id] > 0 {
				all[id] = c.name
			}
		}
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, c := range best {
		if deployed[id] > 0 {
			e.live[id] = c.name
		}
	}
	for id, m := range stacks {
		e.stacks[id] = m
	}
	return nil
}

// setLive records the container serving a service, on this view's
// server.
func (e *Engine) setLive(serviceID, name string) {
	defer dockerChanged()
	e.recordLive(func(all map[string]string) {
		if name == "" {
			delete(all, serviceID)
		} else {
			all[serviceID] = name
		}
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	if name == "" {
		delete(e.live, serviceID)
		return
	}
	e.live[serviceID] = name
	if e.server == "" {
		delete(e.placed, serviceID)
	} else {
		e.placed[serviceID] = e.server
	}
}

func (e *Engine) Live(serviceID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.live[serviceID]
}

var routesMu sync.Mutex

// SyncRoutes renders routes for every deployed service and loads them.
func (e *Engine) SyncRoutes(ctx context.Context) error {
	e = e.main
	_, err := e.syncRoutes(ctx, false)
	return err
}

// SyncRoutesLogged syncs routes and DNS and logs what DNS did for one
// service into its operation.
func (e *Engine) SyncRoutesLogged(ctx context.Context, rep *ops.Reporter, serviceID string) error {
	e = e.main
	changes, err := e.syncRoutes(ctx, false)
	for _, c := range changes {
		if c.ServiceID != serviceID && c.ServiceID != "" {
			continue
		}
		if c.Warning {
			rep.Logf("DNS: %s: %s", c.Host, c.Message)
		} else {
			rep.Logf("DNS: %s", c.Message)
		}
	}
	return err
}

// SyncDNS reconciles DNS now, skipping nothing.
func (e *Engine) SyncDNS(ctx context.Context) ([]dns.Change, error) {
	e = e.main
	if e.cfg.DNS == nil {
		return nil, nil
	}
	routesMu.Lock()
	defer routesMu.Unlock()
	wants, err := e.dnsWants(ctx)
	if err != nil {
		return nil, err
	}
	return e.cfg.DNS.Sync(ctx, wants, true)
}

func (e *Engine) syncRoutes(ctx context.Context, forceDNS bool) ([]dns.Change, error) {
	if e.held.Load() {
		return nil, nil // ReleaseRoutes syncs them
	}
	routesMu.Lock()
	defer routesMu.Unlock()
	if e.cfg.CaddyImage != "" && !e.proxyUp(ctx) {
		e.log.Warn("the proxy is gone or stopped: starting it again")
		if err := e.ensureCaddy(ctx); err != nil {
			return nil, err
		}
	}
	routes, err := e.Routes(ctx)
	if err != nil {
		return nil, err
	}
	var unused []string
	moved := false
	if svcs, err := e.st.AllDeployed(ctx); err == nil {
		unused, moved = e.syncEdge(ctx, svcs)
		e.syncPorts(svcs)
		e.syncMesh(ctx, svcs)
		go e.syncBucketWebsites(context.WithoutCancel(ctx), svcs)
	}
	e.caddy.SetTrustedProxies(e.tunnelAgentAddrs(ctx))
	e.caddy.SetCertificates(e.loadedCerts(ctx, e.PlatformDomain(ctx)))
	load := e.caddy.Load
	if moved {
		load = e.caddy.Reload
	}
	if err := load(ctx, routes); err != nil {
		return nil, err
	}
	e.leaveNetworks(ctx, unused)
	if e.cfg.DNS == nil {
		return nil, nil
	}
	wants, err := e.dnsWants(ctx)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	changes, err := e.cfg.DNS.Sync(dctx, wants, forceDNS)
	if err != nil {
		// DNS trouble never fails a deploy: traffic already moved.
		e.log.Warn("dns sync failed", "err", err)
	}
	return changes, nil
}

// dnsWants is every domain of every deployed service, running or stopped.
// It follows saved specs, not container state, so a crashed container never
// makes Passify delete a record.
func (e *Engine) dnsWants(ctx context.Context) ([]dns.Want, error) {
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil {
		return nil, err
	}
	platform := e.PlatformDomain(ctx)
	var out []dns.Want
	for _, s := range svcs {
		for _, d := range s.Spec.Domains {
			// The wildcard covers generated hosts only. A custom host keeps
			// its own record even under the platform domain: an explicit
			// record is what Cloudflare resolves first, and it may need the
			// tunnel or proxying the wildcard doesn't have.
			if d.Platform() {
				continue
			}
			out = append(out, dns.Want{Host: d.Host, ServiceID: s.ID, Proxied: d.Proxied})
		}
	}
	if platform != "" {
		// Through the tunnel when it serves the zone (a proxied CNAME, so
		// Cloudflare's certificate must cover the wildcard), else DNS-only
		// records at this server, where Caddy serves Passify's own wildcard.
		w := dns.Want{Host: "*." + platform, ServiceID: PlatformServiceID, Wildcard: true}
		if routes, err := e.Routes(ctx); err == nil {
			seen := map[string]bool{}
			for _, r := range routes {
				if r.Generated && !seen[r.Host] {
					seen[r.Host] = true
					w.Generated = append(w.Generated, r.Host)
				}
			}
			sort.Strings(w.Generated)
		}
		out = append(out, w)
	}
	if h := e.PanelHost(ctx); h != "" {
		out = append(out, dns.Want{Host: h, ServiceID: PanelServiceID, Proxied: true})
	}
	return out, nil
}

func (e *Engine) Routes(ctx context.Context) ([]proxy.Route, error) {
	e = e.main
	// One at a time: the hook keeps what protects each host, and a slow call
	// must not put back what a newer one has replaced.
	e.renderMu.Lock()
	defer e.renderMu.Unlock()
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil {
		return nil, err
	}
	platform := e.PlatformDomain(ctx)
	addrs := e.meshAddrs(ctx)
	var routes []proxy.Route
	for _, s := range svcs {
		stopped := s.Desired != "running"
		for _, d := range routedDomains(s) {
			host := domainHost(d, s, platform)
			if host == "" {
				continue
			}
			generated := d.Platform()
			// Behind the tunnel Cloudflare serves HTTPS; Caddy answers plain HTTP.
			edge := e.cfg.DNS != nil && e.cfg.DNS.ThroughTunnel(ctx, host)
			tls := (d.TLS() || generated) && !edge
			if !d.Serves() {
				routes = append(routes, domainOptions(proxy.Route{Host: host, Paths: d.Paths, TLS: tls, Edge: edge, ServiceID: s.ID}, s, d))
				continue
			}
			var up, upHost string
			var site *proxy.StaticSite
			port := d.Port
			remote := e.Placement(s.ID) != ""
			if stopped {
				up = "stopped"
			} else if s.Kind == spec.KindStatic && !remote {
				if site = e.staticRoute(s); site == nil {
					continue
				}
				up = "static"
			} else if s.Kind == spec.KindCompose && !remote {
				up = composeAlias(s.ID, d.Target)
			} else if s.Kind == spec.KindCompose {
				a, ok := e.remoteUpstream(s.ID, addrs)
				if !ok {
					continue
				}
				up = a // the stack's address on its server relays to the target
			} else if s.Spec.IsSharedBucket() {
				a := e.storageAddr(ctx)
				if !a.IsValid() {
					continue
				}
				up = a.String()
				if port == spec.BucketWebPort {
					upHost = bucketWebHost(s.Spec.Bucket)
				}
			} else if live := e.Live(s.ID); live != "" {
				if s.Kind == spec.KindStatic {
					port = SiteServerPort // the site's file server on another server
				}
				up = live
				if a, ok := e.remoteUpstream(s.ID, addrs); ok {
					up = a // on another server: through the mesh
				}
			} else {
				continue
			}
			routes = append(routes, domainOptions(proxy.Route{
				Host: host, Paths: d.Paths, TLS: tls, Edge: edge, ServiceID: s.ID, Stopped: stopped, Generated: generated,
				Upstream: fmt.Sprintf("%s:%d", up, port), UpstreamHost: upHost, Static: site,
			}, s, d))
		}
	}
	routes = dropShadowed(routes)
	routes = e.platformRoutes(ctx, svcs, routes, platform)
	if e.routeHook != nil {
		routes = e.routeHook(ctx, routes)
	} else {
		routes = e.shutPreviews(ctx, svcs, routes)
	}
	if r, ok := e.panelRoute(ctx); ok {
		routes = append(routes, r)
	}
	sort.SliceStable(routes, func(i, j int) bool { return routes[i].Host < routes[j].Host })
	return routes, nil
}

// ---- small helpers ----

var unsafeChars = regexp.MustCompile(`[^a-z0-9-]+`)

func slug(parts ...string) string {
	s := strings.ToLower(strings.Join(parts, "-"))
	return strings.Trim(unsafeChars.ReplaceAllString(s, "-"), "-")
}

func imageRepo(s store.Service) string {
	return "passify/" + slug(s.Project, s.Environment, s.Name)
}

func labels(s store.Service, rev int) map[string]string {
	return map[string]string{
		LabelManaged: "true", LabelService: s.ID, LabelRevision: strconv.Itoa(rev),
		LabelKind: string(s.Kind), LabelProject: s.Project, LabelEnv: s.Environment,
	}
}

// LabelSwarmService is the label log shippers (the Pipeville Logs agent,
// Promtail's Docker discovery…) read for a container's stable app name; a
// standalone container has no other. Docker itself ignores it outside swarm.
const LabelSwarmService = "com.docker.swarm.service.name"

// containerLabels are an app container's labels: Passify's, plus a name
// that stays the same across deploys (the container's own name does not).
// Compose containers keep compose's project and service labels instead.
func containerLabels(s store.Service, rev int) map[string]string {
	l := labels(s, rev)
	l[LabelName] = s.Name
	l[LabelSwarmService] = slug(s.Project, s.Environment, s.Name)
	return l
}

func logConfig() container.LogConfig {
	// Rotated logs: an unbounded json log is how small servers run out of disk.
	return container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "3"}}
}

// run executes a CLI command (git, docker build, docker compose), streaming
// combined output to w. Extra env is appended to the daemon's environment.
func run(ctx context.Context, w io.Writer, dir string, env []string, name string, args ...string) error {
	return runTo(ctx, w, w, dir, env, name, args...)
}

// runTo is run with the program's errors and warnings kept apart.
func runTo(ctx context.Context, stdout, stderr io.Writer, dir string, env []string, name string, args ...string) error {
	ctx, stop := whileReachable(ctx)
	defer stop()
	defer dockerChanged()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if name == "docker" && len(args) > 0 && args[0] == "compose" {
		// A compose file fills ${…} from the environment: passifyd's own
		// (PASSIFY_TOKEN, …) must not be part of it.
		cmd.Env = composeEnv(env)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("%s %s: %w", name, firstArg(args), err)
	}
	return nil
}

func firstArg(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return a[0]
}

func output(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	var buf bytes.Buffer
	err := run(ctx, &buf, dir, env, name, args...)
	return strings.TrimSpace(buf.String()), err
}

func copyFile(ctx context.Context, dc *client.Client, ctr, dir, name string, data []byte) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	_, err := dc.CopyToContainer(ctx, ctr, client.CopyToContainerOptions{DestinationPath: dir, Content: &buf})
	return err
}

func (e *Engine) workDir(parts ...string) (string, error) {
	dir := filepath.Join(append([]string{e.cfg.DataDir}, parts...)...)
	return dir, os.MkdirAll(dir, 0o700)
}

var errNoLive = errors.New("service has no running container")

type ServerInfo struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	OS                string `json:"os"`
	Docker            string `json:"docker"`
	CPUs              int    `json:"cpus"`
	MemoryBytes       int64  `json:"memoryBytes"`
	Containers        int    `json:"containers"`
	ContainersRunning int    `json:"containersRunning"`
	Images            int    `json:"images"`
	Status            string `json:"status"`
	// The proxy's public ports, so links to domains can include them.
	HTTPPort  int `json:"httpPort"`
	HTTPSPort int `json:"httpsPort"`
	// GitHub says whether private repositories can be read.
	GitHub bool `json:"github"`
}

func (e *Engine) ServerInfo(ctx context.Context) (ServerInfo, error) {
	res, err := e.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ServerInfo{ID: "local", Name: "local", Status: "unreachable", HTTPPort: e.cfg.HTTPPort, HTTPSPort: e.cfg.HTTPSPort, GitHub: e.cfg.GitHubToken != "" || e.githubToken(ctx, "") != ""}, nil
	}
	i := res.Info
	return ServerInfo{ID: "local", Name: i.Name, OS: i.OperatingSystem, Docker: i.ServerVersion, CPUs: i.NCPU,
		MemoryBytes: i.MemTotal, Containers: i.Containers, ContainersRunning: i.ContainersRunning, Images: i.Images, Status: "online",
		HTTPPort: e.cfg.HTTPPort, HTTPSPort: e.cfg.HTTPSPort, GitHub: e.cfg.GitHubToken != "" || e.githubToken(ctx, "") != ""}, nil
}

// publishes reports whether the container has these TCP ports of the server.
func publishes(hc *container.HostConfig, ports ...int) bool {
	if hc == nil {
		return false
	}
	for _, p := range ports {
		if len(hc.PortBindings[network.MustParsePort(strconv.Itoa(p)+"/tcp")]) == 0 {
			return false
		}
	}
	return true
}

func hasMount(hc *container.HostConfig, target string) bool {
	if hc == nil {
		return false
	}
	for _, m := range hc.Mounts {
		if m.Target == target {
			return true
		}
	}
	return false
}

func hasHostGateway(hc *container.HostConfig) bool {
	if hc == nil {
		return false
	}
	for _, h := range hc.ExtraHosts {
		if strings.HasPrefix(h, hostGateway+":") {
			return true
		}
	}
	return false
}
