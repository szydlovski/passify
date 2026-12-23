package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Fleet is what the engine needs from the mesh to run services on other
// servers (package fleet).
type Fleet interface {
	// Active: there is at least one remote server.
	Active(ctx context.Context) bool
	// Docker is a client for a remote server's Docker.
	Docker(ctx context.Context, serverID string) (*client.Client, error)
	// DockerEnv is the docker command line's environment for it.
	DockerEnv(ctx context.Context, serverID string) ([]string, error)
	// Probe GETs a URL from a server ("" = main).
	Probe(ctx context.Context, serverID, url string) (int, error)
	// SetState gives a server its service addresses and relays.
	SetState(ctx context.Context, serverID string, addrs []string, relays []mesh.Relay, egress mesh.EgressPolicy) error
}

// SetFleet turns on services on other servers.
func (e *Engine) SetFleet(f Fleet) { e.fleet = f }

// Remote: this view drives another server.
func (e *Engine) Remote() bool { return e.server != "" }

// ServerID turns a spec's server name into a server id ("" = main).
func (e *Engine) ServerID(ctx context.Context, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	srv, err := e.st.ServerByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("there is no server called %s (see Servers)", name)
	}
	if err != nil {
		return "", err
	}
	if e.fleet == nil {
		return "", errors.New("services on other servers need the mesh, which is off here")
	}
	return srv.ID, nil
}

// on is the engine for a server id: the main engine for "", otherwise a
// view that drives the server's Docker through its agent.
func (e *Engine) on(ctx context.Context, serverID string) (*Engine, error) {
	if serverID == "" {
		return e.main, nil
	}
	if e.fleet == nil {
		return nil, errors.New("services on other servers need the mesh, which is off here")
	}
	dc, err := e.fleet.Docker(ctx, serverID)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if v := e.views[serverID]; v != nil && v.docker == dc {
		return v, nil
	}
	v := &Engine{cfg: e.cfg, docker: dc, st: e.st, caddy: e.caddy, log: e.log.With("server", serverID), server: serverID, shared: e.shared}
	v.cfg.ProbeDirect = false // the main server can't reach its containers' addresses
	e.views[serverID] = v
	return v, nil
}

// at is the engine for the server a service's container runs on.
func (e *Engine) at(ctx context.Context, serviceID string) (*Engine, error) {
	return e.on(ctx, e.Placement(serviceID))
}

// Placement is the id of the server a service runs on ("" = main).
func (e *Engine) Placement(serviceID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.placed[serviceID]
}

func (e *Engine) setPlaced(serviceID, serverID string) {
	defer dockerChanged()
	e.mu.Lock()
	defer e.mu.Unlock()
	if serverID == "" {
		delete(e.placed, serviceID)
	} else {
		e.placed[serviceID] = serverID
	}
}

// loadPlacement learns from deployed specs where each service runs.
func (e *Engine) loadPlacement(ctx context.Context) {
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil {
		return
	}
	for _, s := range svcs {
		if s.Spec == nil || s.Spec.Server == "" {
			continue
		}
		if srv, err := e.st.ServerByName(ctx, s.Spec.Server); err == nil {
			e.setPlaced(s.ID, srv.ID)
		}
	}
}

// ServerBack catches up with a server that answers again: cleans up what
// was deleted or moved away meanwhile, finds its containers and gives it
// the current addresses and relays.
func (e *Engine) ServerBack(ctx context.Context, serverID string) {
	e.CleanLeftovers(ctx, serverID)
	e.DiscoverServer(ctx, serverID)
	e.SyncMesh(ctx)
}

// DiscoverServer learns which containers serve on a remote server, when
// its agent reports (after a restart of either side).
func (e *Engine) DiscoverServer(ctx context.Context, serverID string) {
	e.mu.Lock()
	missing := false
	for id, srv := range e.placed {
		if srv == serverID && e.live[id] == "" && e.stacks[id] == nil {
			missing = true
		}
	}
	e.mu.Unlock()
	if !missing {
		return
	}
	v, err := e.on(ctx, serverID)
	if err != nil {
		return
	}
	if err := v.discoverLive(ctx); err != nil {
		e.log.Warn("discover containers", "server", serverID, "err", err)
		return
	}
	_ = e.SyncRoutes(ctx)
}

// views lists the main engine and every remote server that answers.
func (e *Engine) allViews(ctx context.Context) []*Engine {
	out := []*Engine{e.main}
	if e.fleet == nil {
		return out
	}
	servers, err := e.st.RemoteServers(ctx)
	if err != nil {
		return out
	}
	for _, s := range servers {
		if v, err := e.on(ctx, s.ID); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// ---- service addresses ----

// meshActive: services get addresses in the mesh.
func (e *Engine) meshActive(ctx context.Context) bool {
	return e.fleet != nil && e.fleet.Active(ctx)
}

// servicePorts are the ports a service's address relays: its domains,
// TCP ports, database or bucket ports, and what the image exposes.
func (e *Engine) servicePorts(ctx context.Context, sp *spec.Service, image string) []int {
	set := map[int]bool{}
	for _, d := range sp.Served() {
		set[d.Port] = true
	}
	for _, p := range sp.Ports {
		set[p.Port] = true
	}
	if sp.Health != nil && sp.Health.Port > 0 {
		set[sp.Health.Port] = true
	}
	if sp.Kind == spec.KindDatabase && sp.Database != nil {
		set[sp.Database.Port()] = true
	}
	if sp.Kind == spec.KindBucket {
		set[spec.BucketAPIPort], set[spec.BucketWebPort] = true, true
	}
	if res, err := e.docker.ImageInspect(ctx, image); err == nil && res.Config != nil {
		for p := range res.Config.ExposedPorts {
			num, proto, _ := strings.Cut(p, "/")
			if n, err := strconv.Atoi(num); err == nil && (proto == "" || proto == "tcp") {
				set[n] = true
			}
		}
	}
	out := make([]int, 0, len(set))
	for p := range set {
		if p > 0 {
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

func (e *Engine) meshIndex(ctx context.Context, serverID string) (int, error) {
	if serverID == "" {
		return 0, nil
	}
	s, err := e.st.RemoteServer(ctx, serverID)
	if err != nil {
		return 0, err
	}
	return s.MeshIndex, nil
}

// ensureMeshAddr gives a service an address on the server it is being
// deployed to (keeping the one it has there) and records its ports.
func (e *Engine) ensureMeshAddr(ctx context.Context, serviceID string, ports []int) (string, error) {
	e.addrMu.Lock() // two may not pick the same free one
	defer e.addrMu.Unlock()
	list, err := e.st.MeshAddrs(ctx)
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	for _, m := range list {
		if m.ServiceID == serviceID && m.Server == e.server {
			if ports == nil || slices.Equal(m.Ports, ports) {
				return m.Addr, nil
			}
			m.Ports = ports
			return m.Addr, e.st.SetMeshAddr(ctx, m)
		}
		used[m.Addr] = true
	}
	idx, err := e.meshIndex(ctx, e.server)
	if err != nil {
		return "", err
	}
	for n := 2; n < 255; n++ {
		a := mesh.ServiceAddr(idx, n).String()
		if used[a] {
			continue
		}
		return a, e.st.SetMeshAddr(ctx, store.MeshAddr{ServiceID: serviceID, Server: e.server, Addr: a, Ports: ports})
	}
	return "", errors.New("no free service addresses on this server (253 used)")
}

// addrBack undoes the address a failed deploy gave a service on this view's
// server: the one it had before, or none when it doesn't run here.
func (x *Engine) addrBack(ctx context.Context, serviceID string, had store.MeshAddr) {
	if x.meshAddrs(ctx)[serviceID].Addr == had.Addr {
		return
	}
	var err error
	switch {
	case had.Addr != "":
		err = x.st.SetMeshAddr(ctx, had)
	case x.Placement(serviceID) != x.server:
		err = x.st.DeleteMeshAddr(ctx, serviceID)
	default:
		return
	}
	if err != nil {
		x.log.Warn("put a service's address back", "service", serviceID, "err", err)
	}
	x.main.SyncMesh(ctx)
}

// meshAddrs maps service id → address.
func (e *Engine) meshAddrs(ctx context.Context) map[string]store.MeshAddr {
	out := map[string]store.MeshAddr{}
	if e.fleet == nil {
		return out
	}
	list, _ := e.st.MeshAddrs(ctx)
	for _, m := range list {
		out[m.ServiceID] = m
	}
	return out
}

// extraHosts point the names of the environment's services on other
// servers at their mesh addresses; services on the same server are found
// on the environment's network as before. A service that has no address
// yet gets one on the server its spec names, so a caller deployed first
// still finds it once it runs.
func (e *Engine) extraHosts(ctx context.Context, s store.Service) []string {
	if !e.meshActive(ctx) {
		return nil
	}
	addrs := e.meshAddrs(ctx)
	list, err := e.st.Services(ctx, store.ServiceFilter{EnvID: s.EnvID})
	if err != nil {
		return nil
	}
	var out []string
	shared, storage := false, false
	for _, o := range list {
		if o.ID == s.ID || o.Kind == spec.KindStatic {
			continue
		}
		switch id := e.sharedMeshID(ctx, o); id {
		case SharedPGMeshID:
			shared = true // reached at the shared server's host name, below
			continue
		case SharedStorageMeshID:
			storage = true
			continue
		}
		m, ok := addrs[o.ID]
		if o.Kind == spec.KindCompose {
			// A stack answers on one address, under its services' names.
			if !ok {
				m, ok = e.reserveStackAddr(ctx, o.ID)
			}
			if ok && m.Server != e.server {
				for _, h := range e.stackHosts(ctx, o) {
					out = append(out, h+":"+m.Addr)
				}
			}
			continue
		}
		if !ok {
			// Reserve its address where it runs, or will run.
			full, err := e.st.Service(ctx, o.ID)
			if err != nil || full.Spec == nil {
				continue
			}
			srv, err := e.runsOn(ctx, full)
			if err != nil || srv == e.server {
				continue
			}
			v := &Engine{st: e.st, server: srv, shared: e.shared}
			a, err := v.ensureMeshAddr(ctx, o.ID, nil)
			if err != nil {
				continue
			}
			m = store.MeshAddr{ServiceID: o.ID, Server: srv, Addr: a}
		}
		if m.Server != e.server {
			out = append(out, o.Name+":"+m.Addr)
		}
	}
	if shared && e.Remote() {
		// The shared Postgres server runs on the main server: other
		// servers reach it at its own address in the mesh.
		v := &Engine{st: e.st, server: "", shared: e.shared}
		if a, err := v.ensureMeshAddr(ctx, SharedPGMeshID, []int{5432}); err == nil {
			out = append(out, spec.SharedPostgresHost+":"+a)
		}
	}
	if storage && e.Remote() {
		v := &Engine{st: e.st, server: "", shared: e.shared}
		if a, err := v.ensureMeshAddr(ctx, SharedStorageMeshID, []int{spec.BucketAPIPort}); err == nil {
			out = append(out, spec.SharedBucketHost+":"+a)
		}
	}
	sort.Strings(out)
	return out
}

// reserveStackAddr gives a stack deployed before the mesh (or by an older
// Passify) its address on the server it runs on, with the ports its
// domains and TCP ports use.
func (e *Engine) reserveStackAddr(ctx context.Context, id string) (store.MeshAddr, bool) {
	full, err := e.st.Service(ctx, id)
	if err != nil || full.Spec == nil || full.DeployedRevision == 0 {
		return store.MeshAddr{}, false
	}
	srv, err := e.runsOn(ctx, full)
	if err != nil {
		return store.MeshAddr{}, false
	}
	ports := make([]int, 0)
	for p := range StackPorts(full.Spec) {
		if p > 0 {
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)
	v := &Engine{st: e.st, server: srv, shared: e.shared}
	a, err := v.ensureMeshAddr(ctx, id, ports)
	if err != nil {
		return store.MeshAddr{}, false
	}
	return store.MeshAddr{ServiceID: id, Server: srv, Addr: a, Ports: ports}, true
}

// runsOn is the server a service runs on, or will when it was never
// deployed. Its settings may name one that it hasn't reached.
func (e *Engine) runsOn(ctx context.Context, s store.Service) (string, error) {
	if s.DeployedRevision > 0 {
		return e.Placement(s.ID), nil
	}
	return e.ServerID(ctx, s.Spec.Server)
}

// sharedMeshID is the mesh id of the shared server a service lives on, ""
// for one with a container of its own (the list's services come without
// specs).
func (e *Engine) sharedMeshID(ctx context.Context, o store.Service) string {
	if o.Kind != spec.KindDatabase && o.Kind != spec.KindBucket {
		return ""
	}
	sp := o.Spec
	if sp == nil {
		full, err := e.st.Service(ctx, o.ID)
		if err != nil {
			return ""
		}
		sp = full.Spec
	}
	switch {
	case sp.IsShared():
		return SharedPGMeshID
	case sp.IsSharedBucket():
		return SharedStorageMeshID
	}
	return ""
}

// stackHosts are the names a compose stack's services answer to from
// other servers: the services its domains and TCP ports target (the only
// ports its address relays), as StackAliases names them.
func (e *Engine) stackHosts(ctx context.Context, o store.Service) []string {
	sp := o.Spec
	if sp == nil {
		full, err := e.st.Service(ctx, o.ID)
		if err != nil {
			return nil
		}
		sp = full.Spec
	}
	e.mu.Lock()
	count := len(e.stacks[o.ID])
	e.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, target := range StackPorts(sp) {
		if target == "" {
			continue
		}
		for _, h := range StackAliases(o.Name, target, count) {
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	sort.Strings(out)
	return out
}

// staleCallers lists the deployed services of s's environment on other
// servers that were deployed before s had its address there, so they
// don't know it by name yet.
func (e *Engine) staleCallers(ctx context.Context, s store.Service, since time.Time) []string {
	list, err := e.st.Services(ctx, store.ServiceFilter{EnvID: s.EnvID})
	if err != nil {
		return nil
	}
	var out []string
	for _, o := range list {
		if o.ID == s.ID || o.DeployedRevision == 0 || o.Kind != spec.KindApp || e.Placement(o.ID) == e.server {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, o.UpdatedAt); err == nil && t.Before(since) {
			out = append(out, o.Name)
		}
	}
	return out
}

// callersOf lists the services that know s by its address or its server's
// Docker, and so must be deployed again when s changes servers: the apps and
// stacks of its environment, wherever they run. gitStacks run a compose file
// from Git, where another deploy could bring newer code.
func (e *Engine) callersOf(ctx context.Context, s store.Service) (names, gitStacks []string) {
	list, err := e.st.Services(ctx, store.ServiceFilter{EnvID: s.EnvID})
	if err != nil {
		return nil, nil
	}
	for _, o := range list {
		if o.ID == s.ID || o.DeployedRevision == 0 || o.Kind != spec.KindApp && o.Kind != spec.KindCompose {
			continue
		}
		if sp, err := e.st.Spec(ctx, o.ID, o.DeployedRevision); o.Kind == spec.KindCompose && (err != nil || sp.Git != nil) {
			gitStacks = append(gitStacks, o.Name)
			continue
		}
		names = append(names, o.Name)
	}
	return names, gitStacks
}

// remoteUpstream is where the main server reaches a service that runs
// on another server: its address in the mesh.
func (e *Engine) remoteUpstream(serviceID string, addrs map[string]store.MeshAddr) (string, bool) {
	srv := e.Placement(serviceID)
	if srv == "" {
		return "", false
	}
	if m, ok := addrs[serviceID]; ok && m.Server == srv {
		return m.Addr, true
	}
	return "", false
}

// syncMesh gives every server its service addresses and relays to the
// live containers.
func (e *Engine) syncMesh(ctx context.Context, svcs []store.Service) {
	if !e.meshActive(ctx) {
		return
	}
	addrs, err := e.st.MeshAddrs(ctx)
	if err != nil {
		return
	}
	desired := map[string]string{}
	stacks := map[string]*spec.Service{}
	for _, s := range svcs {
		desired[s.ID] = s.Desired
		if s.Kind == spec.KindCompose {
			stacks[s.ID] = s.Spec
		}
	}
	type st struct {
		addrs  []string
		relays []mesh.Relay
	}
	per := map[string]*st{"": {}}
	servers, _ := e.st.RemoteServers(ctx)
	for _, s := range servers {
		per[s.ID] = &st{}
	}
	for _, m := range addrs {
		x := per[m.Server]
		if x == nil {
			continue
		}
		x.addrs = append(x.addrs, m.Addr)
		if sp, ok := stacks[m.ServiceID]; ok {
			// A stack: each port goes to the compose service it targets.
			running := e.Placement(m.ServiceID) == m.Server && desired[m.ServiceID] == "running"
			x.relays = append(x.relays, e.stackRelays(m, sp, running)...)
			continue
		}
		ctr := ""
		if m.ServiceID == SharedStorageMeshID {
			if m.Server == "" && e.storageRunning(ctx) {
				ctr = SharedStorageName
			}
		} else if m.ServiceID == SharedPGMeshID {
			if m.Server == "" && e.sharedRunning(ctx) {
				ctr = SharedPGName
			}
		} else if e.Placement(m.ServiceID) == m.Server && desired[m.ServiceID] == "running" {
			ctr = e.Live(m.ServiceID)
		}
		x.relays = append(x.relays, mesh.Relay{Addr: m.Addr, Ports: m.Ports, Container: ctr, Label: m.ServiceID})
	}
	egress := e.egressPolicy(ctx, addrs)
	// Every server at once, and one that is slow to answer isn't waited
	// for: whoever holds the routes would hold up everyone else.
	var wg sync.WaitGroup
	bg := context.WithoutCancel(ctx)
	for id, x := range per {
		if x.relays == nil {
			x.relays = []mesh.Relay{}
		}
		eg := egress
		if id == "" {
			// The proxy routes every domain, wherever its service runs.
			eg.Open = []string{CaddyName}
		}
		if id == "" {
			if err := e.fleet.SetState(ctx, id, x.addrs, x.relays, eg); err != nil {
				e.log.Debug("mesh state", "server", id, "err", err)
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.fleet.SetState(bg, id, x.addrs, x.relays, eg); err != nil {
				e.log.Debug("mesh state", "server", id, "err", err)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(stateWait):
	}
}

// stateWait is how long syncMesh waits for the servers to take their
// addresses and relays.
const stateWait = 5 * time.Second

// egressPolicy says which mesh addresses each service's containers may
// call: those of the services in its own environment, and a shared server's
// when its environment has a database or bucket there. Every
// other connection from a container into the mesh is dropped on the
// server it starts from (another project's service included).
func (e *Engine) egressPolicy(ctx context.Context, addrs []store.MeshAddr) mesh.EgressPolicy {
	p := mesh.EgressPolicy{Services: map[string][]string{}}
	all, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return p
	}
	envOf := map[string]string{}
	shared := map[string][]string{} // environment → the shared servers it uses
	for _, s := range all {
		envOf[s.ID] = s.EnvID
		if id := e.sharedMeshID(ctx, s); id != "" && !slices.Contains(shared[s.EnvID], id) {
			shared[s.EnvID] = append(shared[s.EnvID], id)
		}
	}
	byEnv := map[string][]string{}
	sharedAddr := map[string]string{}
	for _, m := range addrs {
		if m.ServiceID == SharedPGMeshID || m.ServiceID == SharedStorageMeshID {
			sharedAddr[m.ServiceID] = m.Addr
			continue
		}
		if env, ok := envOf[m.ServiceID]; ok {
			byEnv[env] = append(byEnv[env], m.Addr)
		}
	}
	for _, s := range all {
		list := slices.Clone(byEnv[s.EnvID])
		for _, id := range shared[s.EnvID] {
			if a := sharedAddr[id]; a != "" {
				list = append(list, a)
			}
		}
		slices.Sort(list)
		p.Services[s.ID] = list
	}
	return p
}

// SyncMesh pushes service addresses, relays and the egress policy to
// every server now, e.g. before a new service's first containers start.
func (e *Engine) SyncMesh(ctx context.Context) {
	e = e.main
	if !e.meshActive(ctx) {
		return
	}
	if svcs, err := e.st.AllDeployed(ctx); err == nil {
		e.syncMesh(ctx, svcs)
	}
}

// stackRelays relay a compose stack's address: one relay per container
// its domains and ports target.
func (e *Engine) stackRelays(m store.MeshAddr, sp *spec.Service, running bool) []mesh.Relay {
	targets := StackPorts(sp)
	e.mu.Lock()
	ctrs := e.stacks[m.ServiceID]
	e.mu.Unlock()
	byCtr := map[string][]int{}
	var order []string
	for _, p := range m.Ports {
		ctr := ""
		if running {
			ctr = ctrs[targets[p]]
		}
		if _, ok := byCtr[ctr]; !ok {
			order = append(order, ctr)
		}
		byCtr[ctr] = append(byCtr[ctr], p)
	}
	var out []mesh.Relay
	for _, ctr := range order {
		out = append(out, mesh.Relay{Addr: m.Addr, Ports: byCtr[ctr], Container: ctr, Label: m.ServiceID})
	}
	return out
}

// StackPorts maps the ports a compose stack's domains and TCP ports use
// to the compose service each reaches.
func StackPorts(sp *spec.Service) map[int]string {
	out := map[int]string{}
	if sp == nil {
		return out
	}
	for _, d := range sp.Served() {
		out[d.Port] = d.Target
	}
	for _, p := range sp.Ports {
		out[p.Port] = p.Target
	}
	return out
}

// stackPortClash: on another server a stack has one address, so two of
// its services can't take traffic on the same port.
func stackPortClash(sp *spec.Service) error {
	seen := map[int]string{}
	check := func(port int, target string) error {
		if t, ok := seen[port]; ok && t != target {
			return fmt.Errorf("on another server, %s and %s can't both take traffic on port %d: give one of them another port", t, target, port)
		}
		seen[port] = target
		return nil
	}
	for _, d := range sp.Served() {
		if err := check(d.Port, d.Target); err != nil {
			return err
		}
	}
	for _, p := range sp.Ports {
		if err := check(p.Port, p.Target); err != nil {
			return err
		}
	}
	return nil
}

// ---- images across servers ----

// registryRef is a Passify-built image's name in the mesh registry.
func registryRef(image string) string {
	if strings.HasPrefix(image, mesh.Registry+"/") {
		return image
	}
	return mesh.Registry + "/" + image
}

const registryName = "passify-registry"

// RegistryImage is the registry that carries images between servers.
var RegistryImage = "registry:3"

// ensureRegistry runs the image registry on the main server, on
// 127.0.0.1 only (passifyd lets agents in over the mesh).
func (e *Engine) ensureRegistry(ctx context.Context) error {
	m := e.main
	// A cleanup that Passify didn't live to finish: the registry must not
	// run next to it.
	if _, err := m.docker.ContainerInspect(ctx, registryCleanName, client.ContainerInspectOptions{}); err == nil {
		_, _ = m.docker.ContainerRemove(ctx, registryCleanName, client.ContainerRemoveOptions{Force: true})
	}
	if c, err := m.docker.ContainerInspect(ctx, registryName, client.ContainerInspectOptions{}); err == nil {
		if c.Container.State.Running {
			return nil
		}
		if _, err := m.docker.ContainerStart(ctx, registryName, client.ContainerStartOptions{}); err != nil {
			return err
		}
		return waitRegistry(ctx)
	}
	if err := m.pull(ctx, RegistryImage, io.Discard); err != nil && !m.imageExists(ctx, RegistryImage) {
		return err
	}
	p := network.MustParsePort("5000/tcp")
	_, err := m.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: registryName,
		Config: &container.Config{Image: RegistryImage, ExposedPorts: network.PortSet{p: {}},
			Env:    []string{"REGISTRY_STORAGE_DELETE_ENABLED=true", "OTEL_TRACES_EXPORTER=none"},
			Labels: map[string]string{LabelManaged: "true", LabelKind: "registry"}},
		HostConfig: &container.HostConfig{
			PortBindings:  network.PortMap{p: {{HostIP: mustAddr("127.0.0.1"), HostPort: strconv.Itoa(mesh.RegistryPort)}}},
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			Mounts:        []mountT{namedVolume("passify_registry", "/var/lib/registry")},
			LogConfig:     logConfig(),
		},
	})
	if err != nil && !strings.Contains(err.Error(), "already in use") {
		return fmt.Errorf("create registry: %w", err)
	}
	if _, err := m.docker.ContainerStart(ctx, registryName, client.ContainerStartOptions{}); err != nil {
		return err
	}
	return waitRegistry(ctx)
}

// waitRegistry waits until the registry answers (Docker's port proxy
// accepts connections before the registry does).
func waitRegistry(ctx context.Context) error {
	for i := 0; i < 100; i++ {
		if code, err := httpGet(ctx, "http://"+mesh.Registry+"/v2/"); err == nil && code == 200 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("the image registry did not start")
}

var emptyAuth = base64.URLEncoding.EncodeToString([]byte("{}"))

// ship makes image runnable on this view's server. Images Passify built
// on the main server go through the registry; anything else is pulled
// from where it comes from. Returns the name to run.
func (e *Engine) ship(ctx context.Context, rep *ops.Reporter, image string) (string, error) {
	local := strings.HasPrefix(image, "passify/") || strings.HasPrefix(image, mesh.Registry+"/")
	if !e.Remote() || !local {
		return image, nil
	}
	ref := registryRef(image)
	if !e.main.shipMu.TryRLock() {
		rep.Logf("waiting for the image cleanup")
		e.main.shipMu.RLock()
	}
	defer e.main.shipMu.RUnlock()
	if err := e.ensureRegistry(ctx); err != nil {
		return "", err
	}
	if !registryHas(ctx, ref) {
		src := image
		if !e.main.imageExists(ctx, src) && e.main.imageExists(ctx, ref) {
			src = ref
		}
		if _, err := e.main.docker.ImageTag(ctx, client.ImageTagOptions{Source: src, Target: ref}); err != nil {
			return "", fmt.Errorf("tag for the registry: %w", err)
		}
		rep.Logf("pushing %s to the registry", ref)
		res, err := e.main.docker.ImagePush(ctx, ref, client.ImagePushOptions{RegistryAuth: emptyAuth})
		if err != nil {
			return "", fmt.Errorf("push: %w", err)
		}
		err = res.Wait(ctx)
		res.Close()
		if err != nil {
			return "", fmt.Errorf("push: %w", err)
		}
	}
	rep.Logf("pulling it on the server")
	w := rep.Writer()
	err := e.pull(ctx, ref, w)
	w.Flush()
	if err != nil {
		return "", err
	}
	return ref, nil
}

// copyFiles puts a service's files into a container on a remote server,
// where the main server's files directory can't be mounted.
func (e *Engine) copyFiles(ctx context.Context, ctr string, sp *spec.Service) error {
	for _, f := range sp.Files {
		dir, name := splitPath(f.Target)
		if err := copyFile(ctx, e.docker, ctr, dir, name, []byte(f.Content)); err != nil {
			return fmt.Errorf("file %s: %w", f.Target, err)
		}
	}
	return nil
}

func splitPath(p string) (string, string) {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return "/", strings.TrimPrefix(p, "/")
	}
	return p[:i], p[i+1:]
}

// probe GETs a container's health path from the server it runs on.
func (e *Engine) probe(ctx context.Context, url string) (int, error) {
	if e.Remote() {
		return e.fleet.Probe(ctx, e.server, url)
	}
	return httpGet(ctx, url)
}

type cliEnvKey struct{}

// atCLI is at, plus a context that points the docker command line at
// the service's server.
func (e *Engine) atCLI(ctx context.Context, serviceID string) (*Engine, context.Context, error) {
	x, err := e.at(ctx, serviceID)
	if err != nil {
		return nil, ctx, err
	}
	ctx, err = x.withCLI(ctx)
	return x, ctx, err
}

// withCLI points the docker command line at this view's server.
func (e *Engine) withCLI(ctx context.Context) (context.Context, error) {
	if !e.Remote() || ctx.Value(cliEnvKey{}) != nil {
		return ctx, nil
	}
	env, err := e.cliEnv(ctx)
	if err != nil {
		return ctx, err
	}
	ctx = context.WithValue(ctx, cliServerKey{}, func() error { _, err := e.main.on(ctx, e.server); return err })
	return context.WithValue(ctx, cliEnvKey{}, env), nil
}

type cliServerKey struct{}

// How often a running docker command's server is looked at, and how long it
// may be out of reach before the command is given up.
var cliCheck, cliPatience = 2 * time.Second, 15 * time.Second

// whileReachable ends ctx when the server a docker command talks to stays
// out of reach: the command itself would wait on a dead connection.
func whileReachable(ctx context.Context) (context.Context, func()) {
	check, _ := ctx.Value(cliServerKey{}).(func() error)
	if check == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	every, patience := cliCheck, cliPatience
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		var since time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if err := check(); err == nil {
				since = time.Time{}
			} else if since.IsZero() {
				since = time.Now()
			} else if time.Since(since) >= patience {
				cancel(err)
				return
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// cliEnvOf is the environment for a docker command (nil: passifyd's own).
func cliEnvOf(ctx context.Context) []string {
	env, _ := ctx.Value(cliEnvKey{}).([]string)
	if env == nil {
		return nil
	}
	return append(os.Environ(), env...)
}

// cliEnv is the environment for the docker command line on this view's
// server (nil on the main server).
func (e *Engine) cliEnv(ctx context.Context) ([]string, error) {
	if !e.Remote() {
		return nil, nil
	}
	return e.fleet.DockerEnv(ctx, e.server)
}

// MoveWarning says what stays behind when a deployed service moves to
// another server by its settings alone: it starts there without its data. Empty
// when nothing does. s is the service as deployed (old).
func (e *Engine) MoveWarning(ctx context.Context, s store.Service, old, new *spec.Service) string {
	if old == nil || new == nil || old.Server == new.Server {
		return ""
	}
	from, to := serverLabel(old.Server), serverLabel(new.Server)
	tail := fmt.Sprintf(" stay on %s: changing the server copies nothing, and %s starts without them on %s. To take data in volumes along, move the service with its data instead.", from, s.Name, to)
	switch old.Kind {
	case spec.KindDatabase:
		return fmt.Sprintf("%s is a database: it starts empty on %s. Its data", s.Name, to) + strings.Replace(tail, " starts without them", " starts empty", 1)
	case spec.KindBucket:
		return "The bucket's files" + tail
	case spec.KindCompose:
		s.Spec = old
		var what []string
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if vols, err := e.ServiceVolumes(ctx, s); err == nil && len(vols) > 0 {
			what = append(what, "volumes "+strings.Join(sortedKeys(vols), ", "))
		}
		if dirs := e.composeDataDirs(ctx, s); len(dirs) > 0 {
			what = append(what, "bind-mounted folders "+strings.Join(dirs, ", "))
		}
		if len(what) == 0 {
			return ""
		}
		return "The stack's " + strings.Join(what, " and ") + tail
	}
	var vols []string
	for _, v := range old.Volumes {
		if n := v.Name + v.External; n != "" {
			vols = append(vols, n)
		}
	}
	if len(vols) == 0 {
		return ""
	}
	return "Volumes " + strings.Join(vols, ", ") + tail
}

// serverName is this view's server's name.
func (e *Engine) serverName(ctx context.Context) string {
	if !e.Remote() {
		return ""
	}
	if s, err := e.st.RemoteServer(ctx, e.server); err == nil {
		return s.Name
	}
	return e.server
}

func serverLabel(name string) string {
	if name == "" {
		return "the main server"
	}
	return name
}
