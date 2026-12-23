// Package fleet is the main server's side of running services on more
// than one server: its own end of the WireGuard mesh, the configuration
// each agent gets back from its reports, Docker clients for the agents,
// relays to service containers, and the registry agents pull from.
package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/moby/moby/client"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"passify/internal/agent"
	"passify/internal/dns"
	"passify/internal/mesh"
	"passify/internal/store"
)

// Link is the main server's WireGuard interface (mesh.Link).
type Link interface {
	Mode() string
	Handshakes() map[string]int64
	Apply(mesh.Node) error
	Close()
	Remove()
}

// Up brings the interface up: mesh.Up, or a stand-in in tests of code
// that runs a fleet without root.
var Up = func(key wgtypes.Key, log *slog.Logger) (Link, error) {
	l, err := mesh.Up(key, log)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// OfflineAfter is how long without a report before a server is offline.
const OfflineAfter = time.Minute

// settingKey holds the main server's mesh settings.
const settingKey = "mesh.main"

// Fleet is safe for concurrent use.
type Fleet struct {
	st      *store.Store
	log     *slog.Logger
	dataDir string
	docker  *client.Client // the main server's

	mu       sync.Mutex
	key      wgtypes.Key
	keyErr   error
	link     Link
	linkErr  error
	relays   *mesh.Relays // the main server's
	front    *http.Server // registry for agents
	clients  map[string]remoteClient
	state    map[string]nodeState // desired addresses and relays per server id ("" = main)
	pushed   map[string]nodeState // what each agent last accepted
	keys     map[string]string    // control key → server id
	ensured  time.Time
	reach    map[string]*reachState // which servers answer over the mesh (Watch)
	conns    map[string]*connSet    // open connections to each server's Docker
	pushing  map[string]*sync.Mutex // one state push per server at a time
	onReport func(serverID string)
	// onReachable: see OnReachable.
	onReachable func(serverID string)
	ping        func(context.Context, store.RemoteServer) error
}

type remoteClient struct {
	c   *client.Client
	key string
	idx int
}

type nodeState struct {
	Addrs  []string
	Relays []mesh.Relay
	Egress mesh.EgressPolicy
}

func New(st *store.Store, docker *client.Client, dataDir string, log *slog.Logger) *Fleet {
	f := &Fleet{st: st, log: log, dataDir: dataDir, docker: docker,
		clients: map[string]remoteClient{}, state: map[string]nodeState{}, pushed: map[string]nodeState{}, keys: map[string]string{},
		reach: map[string]*reachState{}, conns: map[string]*connSet{}, pushing: map[string]*sync.Mutex{}, ping: ping}
	f.key, f.keyErr = mesh.LoadKey(filepath.Join(dataDir, "wireguard.key"))
	return f
}

// OnReport is called after each agent report (the engine looks for the
// server's containers when it comes back).
func (f *Fleet) OnReport(fn func(serverID string)) { f.onReport = fn }

// Settings are the main server's mesh settings.
func (f *Fleet) Settings(ctx context.Context) store.MeshSettings {
	var m store.MeshSettings
	if b, err := f.st.Setting(ctx, settingKey); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// SetSettings saves them and reconfigures the mesh.
func (f *Fleet) SetSettings(ctx context.Context, m store.MeshSettings) error {
	b, _ := json.Marshal(m)
	if err := f.st.SetSetting(ctx, settingKey, b); err != nil {
		return err
	}
	return f.Ensure(ctx)
}

// Active: there is at least one remote server.
func (f *Fleet) Active(ctx context.Context) bool {
	list, err := f.st.RemoteServers(ctx)
	return err == nil && len(list) > 0
}

// Ensure brings the main server's side of the mesh in line with the
// servers in the store: up with peers while there are any, down when the
// last one is gone.
func (f *Fleet) Ensure(ctx context.Context) error {
	servers, err := f.st.RemoteServers(ctx)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured = time.Now()
	f.keys = map[string]string{}
	for _, s := range servers {
		if s.ControlKey != "" {
			f.keys[s.ControlKey] = s.ID
		}
	}
	if len(servers) == 0 {
		if f.link != nil {
			f.relays.Close()
			if f.front != nil {
				_ = f.front.Close()
				f.front = nil
			}
			f.link.Remove()
			f.link, f.relays = nil, nil
			f.log.Info("mesh: last remote server removed, WireGuard down")
		}
		return nil
	}
	if f.keyErr != nil {
		f.linkErr = f.keyErr
		return f.keyErr
	}
	if f.link == nil {
		f.link, f.linkErr = Up(f.key, f.log)
		if f.linkErr != nil {
			f.link = nil
			return f.linkErr
		}
		f.log.Info("mesh: WireGuard up", "mode", f.link.Mode())
		f.relays = mesh.NewRelays(f.docker, f.log)
	}
	main := f.mainNode(ctx, servers)
	if err := f.link.Apply(main); err != nil {
		f.linkErr = err
		return err
	}
	f.linkErr = nil
	if st, ok := f.state[""]; ok {
		f.relays.Set(st.Relays)
		f.relays.SetEgress(st.Egress)
	}
	f.serveFront()
	return nil
}

// mainNode is the main server's own configuration: every remote server
// with a key is a peer.
func (f *Fleet) mainNode(ctx context.Context, servers []store.RemoteServer) mesh.Node {
	ms := f.Settings(ctx)
	_, v6 := mesh.PublicAddrs()
	lan := mesh.LANAddrs()
	n := mesh.Node{Index: 0, ListenPort: port(ms.ListenPort), ServiceAddrs: f.state[""].Addrs}
	for _, s := range servers {
		_, mi := info(s)
		if p, ok := peerOf(s, len(v6) > 0 && !ms.NoIPv6, behindMainNAT(mi), lan); ok {
			n.Peers = append(n.Peers, p)
		}
	}
	return n
}

func port(p int) int {
	if p == 0 {
		return mesh.DefaultPort
	}
	return p
}

func info(s store.RemoteServer) (agent.Info, *mesh.Info) {
	var in agent.Info
	_ = json.Unmarshal(s.Info, &in)
	return in, in.Mesh
}

// endpoints says how to reach a server over IPv4 and IPv6. sameNAT: the
// sender is behind the same NAT as the server (their public address is
// the same), so it goes to the server's LAN address nearest to its own
// (near): a router rarely loops its public address back inside.
func endpoints(ms store.MeshSettings, mi *mesh.Info, sameNAT bool, near []string) (v4, v6 string) {
	p := port(ms.ListenPort)
	v4, v6 = ms.Endpoint4, ms.Endpoint6
	if mi != nil {
		if v4 == "" && sameNAT {
			v4 = mesh.JoinHostPort(mesh.NearestLAN(mi.LAN4, near), p)
		}
		if v4 == "" && len(mi.IPv4) > 0 {
			v4 = mesh.JoinHostPort(mi.IPv4[0], p)
		}
		if v4 == "" && mi.Seen != "" {
			// Where its reports come from: right unless they pass a proxy
			// or NAT maps the WireGuard port differently (then set it).
			if a, err := netip.ParseAddr(mi.Seen); err == nil && a.Unmap().Is4() && !a.IsLoopback() {
				v4 = mesh.JoinHostPort(a.Unmap().String(), p)
			}
		}
		if v6 == "" && len(mi.IPv6) > 0 {
			v6 = mesh.JoinHostPort(mi.IPv6[0], p)
		}
	}
	if ms.NoIPv6 {
		v6 = ""
	}
	return v4, v6
}

func pick(v4, v6 string, fromV6 bool) string {
	if v6 != "" && (fromV6 || v4 == "") {
		return v6
	}
	return v4
}

// behindMainNAT: the agent's reports come from the main server's own
// public address, so both sit behind one NAT. Either the agent reaches
// the main server at that very address, or (through a proxy or tunnel
// such as Cloudflare's) it matches where the main server goes out from.
func behindMainNAT(mi *mesh.Info) bool {
	if mi == nil || mi.Seen == "" {
		return false
	}
	return mi.Seen == mi.ServerAddr || mi.Seen == egress4()
}

// The main server's public IPv4 as the internet sees it, looked up in
// the background and kept for half an hour.
var egress struct {
	sync.Mutex
	addr    string
	checked time.Time
	busy    bool
}

// detectEgress4 is dns.DetectIPv4; tests replace it.
var detectEgress4 = dns.DetectIPv4

func egress4() string {
	egress.Lock()
	defer egress.Unlock()
	if !egress.busy && time.Since(egress.checked) > 30*time.Minute {
		egress.busy = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			a, err := detectEgress4(ctx)
			egress.Lock()
			defer egress.Unlock()
			egress.busy = false
			egress.checked = time.Now()
			if err == nil {
				egress.addr = a
			} else {
				egress.checked = time.Now().Add(-25 * time.Minute) // try again in 5 minutes
			}
		}()
	}
	return egress.addr
}

// peerOf is a remote server as a peer, seen from a server that has
// IPv6 (fromV6) or not, is behind the same NAT (sameNAT) or not, and has
// the LAN addresses near.
func peerOf(s store.RemoteServer, fromV6, sameNAT bool, near []string) (mesh.Peer, bool) {
	_, mi := info(s)
	if mi == nil || mi.PublicKey == "" {
		return mesh.Peer{}, false
	}
	v4, v6 := endpoints(s.Mesh, mi, sameNAT, near)
	return mesh.Peer{Name: s.Name, PublicKey: mi.PublicKey, Endpoint: pick(v4, v6, fromV6),
		AllowedIPs: []string{mesh.NodePrefix(s.MeshIndex).String()}}, true
}

// MainEndpoints is how agents reach the main server.
func (f *Fleet) MainEndpoints(ctx context.Context) (v4, v6 string) {
	ms := f.Settings(ctx)
	a4, a6 := mesh.PublicAddrs()
	return endpoints(ms, &mesh.Info{IPv4: a4, IPv6: a6}, false, nil)
}

// Report records an agent's report and returns its configuration, or nil
// for an agent that doesn't join the mesh.
func (f *Fleet) Report(ctx context.Context, s store.RemoteServer, seen string) (*mesh.AgentConfig, error) {
	_, mi := info(s)
	defer func() {
		if f.onReport != nil {
			go f.onReport(s.ID)
		}
	}()
	if mi == nil || mi.PublicKey == "" {
		return nil, nil
	}
	if s.ControlKey == "" {
		s.ControlKey = mesh.NewControlKey()
		if err := f.st.SetServerControlKey(ctx, s.ID, s.ControlKey); err != nil {
			return nil, err
		}
		_ = f.Ensure(ctx)
	} else {
		f.mu.Lock()
		stale := time.Since(f.ensured) > time.Minute || f.keys[s.ControlKey] != s.ID || f.link == nil
		peerKnown := false
		f.mu.Unlock()
		if f.link != nil {
			_, ok := f.link.Handshakes()[mi.PublicKey]
			peerKnown = ok
		}
		if stale || !peerKnown {
			if err := f.Ensure(ctx); err != nil {
				f.log.Warn("mesh", "err", err)
			}
		}
	}
	servers, err := f.st.RemoteServers(ctx)
	if err != nil {
		return nil, err
	}
	fromV6 := len(mi.IPv6) > 0 && !s.Mesh.NoIPv6
	node := mesh.Node{Index: s.MeshIndex, ListenPort: port(s.Mesh.ListenPort)}
	m4, m6 := f.MainEndpoints(ctx)
	if ms := f.Settings(ctx); ms.Endpoint4 == "" && behindMainNAT(mi) {
		// Same NAT: the main server's LAN address, not the shared public one.
		if ep := mesh.JoinHostPort(mesh.NearestLAN(mesh.LANAddrs(), mi.LAN4), port(ms.ListenPort)); ep != "" {
			m4 = ep
		}
	}
	if m4 == "" && m6 == "" && mi.ServerAddr != "" {
		// Nothing configured or public: try where the agent reaches the
		// panel (wrong behind a proxy such as Cloudflare's; set it then).
		if a, err := netip.ParseAddr(mi.ServerAddr); err == nil && !a.IsLoopback() {
			ep := mesh.JoinHostPort(a.String(), port(f.Settings(ctx).ListenPort))
			if a.Is4() {
				m4 = ep
			} else {
				m6 = ep
			}
		}
	}
	if f.key != (wgtypes.Key{}) {
		node.Peers = append(node.Peers, mesh.Peer{Name: "main", PublicKey: f.key.PublicKey().String(),
			Endpoint: pick(m4, m6, fromV6), AllowedIPs: []string{mesh.NodePrefix(0).String()}})
	}
	for _, o := range servers {
		if o.ID == s.ID {
			continue
		}
		_, omi := info(o)
		if p, ok := peerOf(o, fromV6, omi != nil && omi.Seen != "" && omi.Seen == mi.Seen, mi.LAN4); ok {
			node.Peers = append(node.Peers, p)
		}
	}
	f.mu.Lock()
	st, known := f.state[s.ID]
	f.mu.Unlock()
	node.ServiceAddrs = st.Addrs
	relays := st.Relays
	if relays == nil {
		relays = []mesh.Relay{}
	}
	cfg := &mesh.AgentConfig{Mesh: &node, ControlKey: s.ControlKey,
		Registry: net.JoinHostPort(mesh.NodeAddr(0).String(), strconv.Itoa(mesh.RegistryPort)), Relays: relays}
	if known {
		eg := st.Egress
		cfg.Egress = &eg
	}
	return cfg, nil
}

// serveFront opens the registry to agents on the main server's mesh
// address.
func (f *Fleet) serveFront() {
	if f.front != nil {
		return
	}
	h := mesh.RegistryFront(func(key string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.keys[key]
		return ok && key != ""
	})
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp4", net.JoinHostPort(mesh.NodeAddr(0).String(), strconv.Itoa(mesh.RegistryPort)))
	if err != nil {
		f.log.Warn("mesh: registry for agents", "err", err)
		return
	}
	f.front = srv
	go func() { _ = srv.Serve(ln) }()
}

// server reads a remote server and checks it can take calls. It never
// waits: a server known to be out of reach is refused at once.
func (f *Fleet) server(ctx context.Context, id string) (store.RemoteServer, error) {
	s, err := f.st.RemoteServer(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return s, &UnreachableError{ServerID: id, Name: id, Reason: "no longer exists"}
	}
	if err != nil {
		return s, err
	}
	if time.Since(s.LastSeen) > OfflineAfter {
		return s, &UnreachableError{ServerID: id, Name: s.Name, Reason: "is offline (last report " + ago(s.LastSeen) + ")"}
	}
	if s.ControlKey == "" {
		return s, fmt.Errorf("server %s hasn't joined the mesh: update its agent to v0.9 and run it without -no-mesh", s.Name)
	}
	if r := f.Reach(id); r.Known && !r.OK {
		return s, &UnreachableError{ServerID: id, Name: s.Name, Reason: fmt.Sprintf("can't be reached over the mesh (last answer %s: %s)", ago(r.LastOK), r.Err)}
	}
	return s, nil
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return time.Since(t).Round(time.Second).String() + " ago"
}

func controlURL(idx int) string {
	return "http://" + net.JoinHostPort(mesh.NodeAddr(idx).String(), strconv.Itoa(mesh.ControlPort))
}

// Docker is a client for a remote server's Docker, through its agent.
func (f *Fleet) Docker(ctx context.Context, serverID string) (*client.Client, error) {
	s, err := f.server(ctx, serverID)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.clients[serverID]; ok && c.key == s.ControlKey && c.idx == s.MeshIndex {
		return c.c, nil
	}
	conns := f.conns[serverID]
	if conns == nil {
		conns = &connSet{conns: map[*trackedConn]struct{}{}}
		f.conns[serverID] = conns
	}
	c, err := client.New(
		client.WithHost("tcp://"+net.JoinHostPort(mesh.NodeAddr(s.MeshIndex).String(), strconv.Itoa(mesh.ControlPort))),
		client.WithHTTPHeaders(map[string]string{"Authorization": "Bearer " + s.ControlKey}),
		client.WithDialContext(conns.dial),
	)
	if err != nil {
		return nil, err
	}
	f.clients[serverID] = remoteClient{c: c, key: s.ControlKey, idx: s.MeshIndex}
	return c, nil
}

// DockerEnv is the environment for the docker command line against a
// remote server.
func (f *Fleet) DockerEnv(ctx context.Context, serverID string) ([]string, error) {
	s, err := f.server(ctx, serverID)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(f.dataDir, "mesh", "docker-"+s.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cfg, _ := json.Marshal(map[string]any{"HttpHeaders": map[string]string{"Authorization": "Bearer " + s.ControlKey}})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o600); err != nil {
		return nil, err
	}
	return []string{"DOCKER_HOST=tcp://" + net.JoinHostPort(mesh.NodeAddr(s.MeshIndex).String(), strconv.Itoa(mesh.ControlPort)),
		"DOCKER_CONFIG=" + dir}, nil
}

var callClient = &http.Client{Transport: &http.Transport{IdleConnTimeout: time.Minute, DialContext: dialMesh}}

func (f *Fleet) call(ctx context.Context, s store.RemoteServer, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, controlURL(s.MeshIndex)+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.ControlKey)
	res, err := callClient.Do(req)
	if err != nil {
		return fmt.Errorf("server %s: %w", s.Name, err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("server %s: %s: %s", s.Name, res.Status, bytes.TrimSpace(b))
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

// Probe GETs url from the server a container runs on.
func (f *Fleet) Probe(ctx context.Context, serverID, u string) (int, error) {
	if serverID == "" {
		return mesh.Probe(ctx, u)
	}
	s, err := f.server(ctx, serverID)
	if err != nil {
		return 0, err
	}
	var res struct {
		Code  int    `json:"code"`
		Error string `json:"error"`
	}
	if err := f.call(ctx, s, "GET", "/passify/probe?url="+url.QueryEscape(u), nil, &res); err != nil {
		return 0, err
	}
	if res.Error != "" {
		return res.Code, errors.New(res.Error)
	}
	return res.Code, nil
}

// SetState sets the service addresses and relays of a server ("" = the
// main server) and applies them there.
func (f *Fleet) SetState(ctx context.Context, serverID string, addrs []string, relays []mesh.Relay, egress mesh.EgressPolicy) error {
	slices.Sort(addrs)
	want := nodeState{Addrs: addrs, Relays: relays, Egress: egress}
	f.mu.Lock()
	f.state[serverID] = want
	same := reflect.DeepEqual(f.pushed[serverID], want)
	f.mu.Unlock()
	if same {
		return nil
	}
	if serverID == "" {
		if err := f.Ensure(ctx); err != nil {
			return err
		}
		f.mu.Lock()
		f.pushed[""] = want
		f.mu.Unlock()
		return nil
	}
	return f.push(ctx, serverID)
}

// push sends a server its latest state, one push at a time: a slow push
// of an older state never lands after a newer one.
func (f *Fleet) push(ctx context.Context, serverID string) error {
	f.mu.Lock()
	lock := f.pushing[serverID]
	if lock == nil {
		lock = &sync.Mutex{}
		f.pushing[serverID] = lock
	}
	f.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	f.mu.Lock()
	want := f.state[serverID]
	same := reflect.DeepEqual(f.pushed[serverID], want)
	f.mu.Unlock()
	if same {
		return nil
	}
	s, err := f.server(ctx, serverID)
	if err != nil {
		return err
	}
	if err := f.call(ctx, s, "PUT", "/passify/state", map[string]any{"addrs": want.Addrs, "relays": want.Relays, "egress": want.Egress}, nil); err != nil {
		return err
	}
	f.mu.Lock()
	f.pushed[serverID] = want
	f.mu.Unlock()
	return nil
}

// Status is the mesh as the panel shows it.
type Status struct {
	Active    bool               `json:"active"`
	Mode      string             `json:"mode,omitempty"`
	Error     string             `json:"error,omitempty"`
	PublicKey string             `json:"publicKey,omitempty"`
	Address   string             `json:"address"`
	Endpoint4 string             `json:"endpoint4,omitempty"`
	Endpoint6 string             `json:"endpoint6,omitempty"`
	Settings  store.MeshSettings `json:"settings"`
	Peers     map[string]int64   `json:"handshakes,omitempty"` // server id → seconds since handshake, -1 never
}

func (f *Fleet) Status(ctx context.Context) Status {
	st := Status{Active: f.Active(ctx), Address: mesh.NodeAddr(0).String(), Settings: f.Settings(ctx)}
	st.Endpoint4, st.Endpoint6 = f.MainEndpoints(ctx)
	f.mu.Lock()
	link, linkErr := f.link, f.linkErr
	f.mu.Unlock()
	if f.keyErr == nil {
		st.PublicKey = f.key.PublicKey().String()
	}
	if linkErr != nil {
		st.Error = linkErr.Error()
	}
	if link != nil {
		st.Mode = link.Mode()
		hs := link.Handshakes()
		st.Peers = map[string]int64{}
		if servers, err := f.st.RemoteServers(ctx); err == nil {
			for _, s := range servers {
				if _, mi := info(s); mi != nil {
					if v, ok := hs[mi.PublicKey]; ok {
						st.Peers[s.ID] = v
					}
				}
			}
		}
	}
	return st
}

// Endpoints of a remote server, for the panel.
func Endpoints(s store.RemoteServer) (v4, v6 string) {
	_, mi := info(s)
	return endpoints(s.Mesh, mi, behindMainNAT(mi), mesh.LANAddrs())
}

// Close stops the main server's relays and registry front; a kernel
// WireGuard interface stays up.
func (f *Fleet) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.relays != nil {
		f.relays.Close()
	}
	if f.front != nil {
		_ = f.front.Close()
	}
	if f.link != nil {
		f.link.Close()
	}
}
