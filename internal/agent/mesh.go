package agent

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"passify/internal/mesh"
)

// meshState is this server's side of the mesh.
type meshState struct {
	mu         sync.Mutex
	key        wgtypes.Key
	keyErr     error
	link       meshLink
	linkErr    error
	node       *mesh.Node
	ctlKey     string
	registry   string
	relays     *mesh.Relays
	ctl        *http.Server // control API on the mesh address
	ctlAddr    string
	reg        *http.Server // 127.0.0.1 registry
	addrs      []string
	lastPush   time.Time
	serverAddr string
}

// meshLink is the WireGuard interface (mesh.Link); tests use a fake.
type meshLink interface {
	Mode() string
	Handshakes() map[string]int64
	Apply(mesh.Node) error
	Close()
}

// upLink brings the interface up, and listenControl opens the control
// API's port on the server's mesh address: variables so tests can run
// the agent's mesh side without root.
var (
	upLink = func(key wgtypes.Key, log *slog.Logger) (meshLink, error) {
		l, err := mesh.Up(key, log)
		if err != nil {
			return nil, err
		}
		return l, nil
	}
	listenControl = func(addr string) (net.Listener, error) {
		return net.Listen("tcp4", net.JoinHostPort(addr, strconv.Itoa(mesh.ControlPort)))
	}
)

func (a *Agent) statePath() string { return filepath.Join(a.DataDir, "mesh.json") }

// meshBoot loads the key and, when there is one, the last configuration,
// so the mesh is back after a reboot even before the main server answers.
func (a *Agent) meshBoot() {
	if a.NoMesh || a.DataDir == "" {
		return
	}
	if err := os.MkdirAll(a.DataDir, 0o700); err != nil {
		a.m.keyErr = err
		return
	}
	a.m.key, a.m.keyErr = mesh.LoadKey(filepath.Join(a.DataDir, "wireguard.key"))
	if a.m.keyErr != nil {
		a.Log.Warn("mesh: key", "err", a.m.keyErr)
		return
	}
	b, err := os.ReadFile(a.statePath())
	if err != nil {
		return
	}
	var cfg mesh.AgentConfig
	if json.Unmarshal(b, &cfg) == nil && cfg.Mesh != nil {
		a.meshApply(cfg, false)
	}
}

func (a *Agent) meshClose() {
	a.m.mu.Lock()
	defer a.m.mu.Unlock()
	if a.m.ctl != nil {
		_ = a.m.ctl.Close()
	}
	if a.m.reg != nil {
		_ = a.m.reg.Close()
	}
	if a.m.relays != nil {
		a.m.relays.Close()
	}
	if a.m.link != nil {
		a.m.link.Close()
	}
}

// meshInfo goes into every report.
func (a *Agent) meshInfo() *mesh.Info {
	if a.NoMesh || a.DataDir == "" {
		return nil
	}
	a.m.mu.Lock()
	defer a.m.mu.Unlock()
	in := &mesh.Info{}
	if a.m.keyErr != nil {
		in.Error = a.m.keyErr.Error()
		return in
	}
	in.PublicKey = a.m.key.PublicKey().String()
	in.IPv4, in.IPv6 = mesh.PublicAddrs()
	in.LAN4 = mesh.LANAddrs()
	in.ServerAddr = a.m.serverAddr
	if a.m.node != nil {
		in.ListenPort = a.m.node.ListenPort
	}
	if a.m.link != nil {
		in.Mode = a.m.link.Mode()
		in.Handshakes = a.m.link.Handshakes()
	}
	if a.m.linkErr != nil {
		in.Error = a.m.linkErr.Error()
	}
	return in
}

// meshApply brings the mesh to cfg: interface, peers, addresses, the
// control API, the registry forwarder and the relays.
func (a *Agent) meshApply(cfg mesh.AgentConfig, save bool) {
	if a.NoMesh || a.DataDir == "" || a.m.keyErr != nil || cfg.Mesh == nil {
		return
	}
	a.m.mu.Lock()
	defer a.m.mu.Unlock()
	node := *cfg.Mesh
	if a.m.node != nil && a.m.node.Index == node.Index {
		// Addresses pushed over the control API are newer than a report's
		// reply made before that, and a main server that has just started
		// doesn't know them yet (it sends no policy either).
		if a.pushedRecently() || cfg.Egress == nil && len(a.m.addrs) > 0 {
			node.ServiceAddrs = a.m.addrs
			if a.m.relays != nil && a.pushedRecently() {
				cfg.Relays = a.m.relays.Current()
			}
		}
	}
	cfg.Mesh = &node
	if save {
		a.save(cfg)
	}
	a.m.ctlKey, a.m.registry = cfg.ControlKey, cfg.Registry
	if a.m.link == nil {
		a.m.link, a.m.linkErr = upLink(a.m.key, a.Log)
		if a.m.linkErr != nil {
			a.Log.Warn("mesh: can't bring up WireGuard", "err", a.m.linkErr)
			a.m.link = nil
			return
		}
		a.Log.Info("mesh: WireGuard up", "mode", a.m.link.Mode())
	}
	if err := a.m.link.Apply(node); err != nil {
		a.m.linkErr = err
		a.Log.Warn("mesh: configure", "err", err)
		return
	}
	a.m.linkErr = nil
	a.m.node = &node
	a.m.addrs = node.ServiceAddrs
	if a.m.relays == nil {
		if a.docker == nil {
			a.m.linkErr = errors.New("Docker is not reachable on this server")
			return
		}
		a.m.relays = mesh.NewRelays(a.docker, a.Log)
	}
	if cfg.Relays != nil && !a.pushedRecently() {
		a.m.relays.Set(cfg.Relays)
		if cfg.Egress != nil {
			a.m.relays.SetEgress(*cfg.Egress)
		}
	}
	a.serveControl(mesh.NodeAddr(node.Index).String())
	a.serveRegistry()
}

// save keeps the configuration for the next start.
func (a *Agent) save(cfg mesh.AgentConfig) {
	if reflect.DeepEqual(cfg, a.lastSaved()) {
		return
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return
	}
	tmp := a.statePath() + ".new" // never half a file
	if err = os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, a.statePath())
	}
	if err != nil {
		a.Log.Warn("mesh: save the configuration", "err", err)
	}
}

func (a *Agent) lastSaved() mesh.AgentConfig {
	var cfg mesh.AgentConfig
	if b, err := os.ReadFile(a.statePath()); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	return cfg
}

// pushedRecently: the main server just sent relays directly; a report
// reply computed before that must not undo them.
func (a *Agent) pushedRecently() bool { return time.Since(a.m.lastPush) < 20*time.Second }

func (a *Agent) serveControl(addr string) {
	if a.m.ctl != nil && a.m.ctlAddr == addr {
		return
	}
	if a.m.ctl != nil {
		_ = a.m.ctl.Close()
	}
	ctl := &mesh.Control{
		Key: func() string { a.m.mu.Lock(); defer a.m.mu.Unlock(); return a.m.ctlKey },
		Log: a.Log,
		Apply: func(addrs []string, relays []mesh.Relay) error {
			a.m.mu.Lock()
			defer a.m.mu.Unlock()
			if a.m.link == nil || a.m.node == nil {
				return errors.New("mesh is not up")
			}
			n := *a.m.node
			n.ServiceAddrs = addrs
			if err := a.m.link.Apply(n); err != nil {
				return err
			}
			a.m.node, a.m.addrs = &n, addrs
			a.m.lastPush = time.Now()
			a.m.relays.Set(relays)
			// The main server sends this once: a restart must know it too.
			if cfg := a.lastSaved(); cfg.Mesh != nil {
				cfg.Mesh.ServiceAddrs, cfg.Relays = addrs, relays
				a.save(cfg)
			}
			return nil
		},
		ApplyEgress: func(p mesh.EgressPolicy) {
			a.m.mu.Lock()
			r := a.m.relays
			a.m.mu.Unlock()
			if r != nil {
				r.SetEgress(p)
			}
		},
	}
	srv := &http.Server{Handler: ctl, ReadHeaderTimeout: 10 * time.Second}
	ln, err := listenControl(addr)
	if err != nil {
		a.Log.Warn("mesh: control API", "err", err)
		return
	}
	a.m.ctl, a.m.ctlAddr = srv, addr
	go func() { _ = srv.Serve(ln) }()
	a.Log.Info("mesh: control API listening", "addr", ln.Addr().String())
}

func (a *Agent) serveRegistry() {
	if a.m.reg != nil || a.m.registry == "" {
		return
	}
	h := mesh.RegistryForward(a.m.registry, func() string { a.m.mu.Lock(); defer a.m.mu.Unlock(); return a.m.ctlKey })
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp4", mesh.Registry)
	if err != nil {
		a.Log.Warn("mesh: registry forwarder", "err", err)
		return
	}
	a.m.reg = srv
	go func() { _ = srv.Serve(ln) }()
}
