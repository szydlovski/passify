package mesh

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"passify/internal/tcpfwd"
)

// LoadKey reads this server's WireGuard private key, creating it on first
// use (0600).
func LoadKey(path string) (wgtypes.Key, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return wgtypes.ParseKey(strings.TrimSpace(string(b)))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return wgtypes.Key{}, err
	}
	k, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return k, err
	}
	return k, os.WriteFile(path, []byte(k.String()+"\n"), 0o600)
}

// NewControlKey makes a key for an agent's control API.
func NewControlKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "pfc_" + base64.RawURLEncoding.EncodeToString(b)
}

// ---- relays ----

// EdgeNetwork is the Docker network the proxy reaches routed containers
// on; relays prefer a container's address there and fall back to any
// other network it is on.
const EdgeNetwork = "passify"

// Relays listen on service addresses and pass connections to the live
// container of each service.
//
// Besides the ports the main server names, a relay also carries every
// TCP port its container listens on (read from the container's /proc
// every few seconds), so a port nobody declared works across servers as
// it does on one server.
type Relays struct {
	fwd    *tcpfwd.Forwarder
	docker *client.Client

	mu     sync.Mutex
	cur    []Relay
	cache  map[string]cachedIP
	listen map[string][]int // container → ports it listens on
	fw     firewall
	nat    redirects
	logger *slog.Logger
	stop   chan struct{}
	once   sync.Once
}

type cachedIP struct {
	ip string
	at time.Time
}

func NewRelays(docker *client.Client, log *slog.Logger) *Relays {
	r := &Relays{fwd: tcpfwd.New(log), docker: docker, logger: log, cache: map[string]cachedIP{}, listen: map[string][]int{}, stop: make(chan struct{})}
	go r.watch()
	return r
}

// Set replaces every relay. Listeners on ports that stay keep running.
func (r *Relays) Set(list []Relay) {
	r.mu.Lock()
	r.cur = list
	r.mu.Unlock()
	r.sync()
}

// sync turns the relays, and the ports their containers listen on, into
// listeners.
func (r *Relays) sync() {
	r.mu.Lock()
	list := r.cur
	perAddr := map[string]int{}
	for _, x := range list {
		perAddr[x.Addr]++
	}
	var rules []tcpfwd.Rule
	for _, x := range list {
		ports := x.Ports
		// An address shared by several containers (a compose stack) keeps
		// to the ports it names: which container a new port belongs to is
		// not ours to guess.
		if x.Container != "" && perAddr[x.Addr] == 1 {
			ports = mergePorts(ports, r.listen[x.Container])
		}
		for _, p := range ports {
			ctr, port := x.Container, p
			rules = append(rules, tcpfwd.Rule{Network: "tcp4", Host: x.Addr, Port: p, Label: x.Label, Allow: FromServer, Elsewhere: true,
				Upstream: func(ctx context.Context) (string, error) {
					ip, err := r.containerIP(ctx, ctr)
					if err != nil {
						return "", err
					}
					return net.JoinHostPort(ip, fmt.Sprint(port)), nil
				}})
		}
	}
	r.mu.Unlock()
	r.fwd.Sync(rules)
	r.syncRedirects()
	r.syncFirewall()
}

// FromServer says whether a connection to a relay comes from a server of
// the mesh: another server's node address (its containers and proxy are
// masqueraded behind it) or this host itself. A container on this server
// comes from its bridge address and is refused: it reaches services of
// its own environment by name, never through a relay.
func FromServer(from net.Addr) bool {
	ta, ok := from.(*net.TCPAddr)
	if !ok {
		return false
	}
	ip, ok := netip.AddrFromSlice(ta.IP)
	if !ok {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	return Prefix.Contains(ip) && ip.Is4() && ip.As4()[3] == 1
}

// watch re-reads the ports the relayed containers listen on.
func (r *Relays) watch() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		if r.refreshListening(context.Background()) {
			r.sync()
		} else {
			r.syncRedirects()
			r.syncFirewall() // containers come and go, with new addresses
		}
	}
}

// maxListening caps the ports read from one container.
const maxListening = 64

// refreshListening reads each relayed container's listening ports and
// reports whether any changed.
func (r *Relays) refreshListening(ctx context.Context) bool {
	r.mu.Lock()
	var ctrs []string
	for _, x := range r.cur {
		if x.Container != "" {
			ctrs = append(ctrs, x.Container)
		}
	}
	r.mu.Unlock()
	found := map[string][]int{}
	for _, c := range ctrs {
		if _, ok := found[c]; ok {
			continue
		}
		ports, err := r.containerListening(ctx, c)
		if err != nil {
			r.mu.Lock()
			ports = r.listen[c] // keep what we knew
			r.mu.Unlock()
		}
		found[c] = ports
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := len(found) != len(r.listen)
	for c, p := range found {
		if !slices.Equal(p, r.listen[c]) {
			changed = true
		}
	}
	r.listen = found
	return changed
}

func (r *Relays) containerListening(ctx context.Context, name string) ([]int, error) {
	if r.docker == nil {
		return nil, errors.New("no docker")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := r.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return nil, err
	}
	if res.Container.State == nil || !res.Container.State.Running || res.Container.State.Pid <= 0 {
		return nil, nil
	}
	if res.Container.HostConfig != nil && res.Container.HostConfig.NetworkMode == "host" {
		return nil, nil // the host's own ports: not the container's to share
	}
	var out []int
	for _, f := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", res.Container.State.Pid, f))
		if err != nil {
			if f == "tcp" {
				return nil, err
			}
			continue
		}
		out = mergePorts(out, ListeningPorts(b))
	}
	if len(out) > maxListening {
		out = out[:maxListening]
	}
	return out, nil
}

// ListeningPorts reads /proc/<pid>/net/tcp or tcp6: the ports in LISTEN
// state on an address other containers can reach (not loopback).
func ListeningPorts(table []byte) []int {
	var out []int
	for i, line := range strings.Split(string(table), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 4 || f[3] != "0A" {
			continue
		}
		host, port, ok := strings.Cut(f[1], ":")
		if !ok || loopbackHex(host) {
			continue
		}
		n, err := strconv.ParseUint(port, 16, 16)
		if err != nil || n == 0 {
			continue
		}
		out = mergePorts(out, []int{int(n)})
	}
	return out
}

// loopbackHex: 127.x.x.x (written little-endian) or ::1 and ::ffff:127.x.
func loopbackHex(h string) bool {
	switch len(h) {
	case 8:
		return strings.HasSuffix(h, "7F")
	case 32:
		return h == "00000000000000000000000001000000" ||
			(strings.HasPrefix(h, "0000000000000000FFFF0000") && strings.HasSuffix(h, "7F"))
	}
	return false
}

// mergePorts is the sorted union of two port lists.
func mergePorts(a, b []int) []int {
	if len(b) == 0 {
		return a
	}
	out := append(append([]int{}, a...), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// Current is the relay list last set.
func (r *Relays) Current() []Relay {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

// Statuses of the listeners.
func (r *Relays) Statuses() []tcpfwd.Status { return r.fwd.Statuses() }

// Close stops every relay.
func (r *Relays) Close() {
	r.once.Do(func() { close(r.stop) })
	r.fwd.Close()
}

func (r *Relays) containerIP(ctx context.Context, name string) (string, error) {
	if name == "" {
		return "", errors.New("not running")
	}
	r.mu.Lock()
	c, ok := r.cache[name]
	r.mu.Unlock()
	if ok && time.Since(c.at) < 10*time.Second {
		return c.ip, nil
	}
	res, err := r.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	ip := ""
	if n := res.Container.NetworkSettings; n != nil {
		if ep := n.Networks[EdgeNetwork]; ep != nil && ep.IPAddress.IsValid() {
			ip = ep.IPAddress.String()
		}
		for _, ep := range n.Networks {
			if ip == "" && ep != nil && ep.IPAddress.IsValid() {
				ip = ep.IPAddress.String()
			}
		}
	}
	if ip == "" {
		return "", fmt.Errorf("%s has no address (not running?)", name)
	}
	r.mu.Lock()
	r.cache[name] = cachedIP{ip, time.Now()}
	r.mu.Unlock()
	return ip, nil
}

// ---- the agent's control API ----

// Control is the API an agent serves on its mesh address, for the main
// server only (every call carries the control key): Docker, health
// probes and the relay list.
type Control struct {
	Key    func() string
	Relays *Relays
	// Apply sets service addresses and relays (PUT /passify/state).
	Apply func(addrs []string, relays []Relay) error
	// ApplyEgress sets what containers here may reach in the mesh, when
	// the state carries it.
	ApplyEgress func(EgressPolicy)
	Log         *slog.Logger

	dockerOnce sync.Once
	docker     http.Handler
}

// DockerSocket is the Docker socket the control API passes calls to.
func DockerSocket() string {
	if h := os.Getenv("DOCKER_HOST"); strings.HasPrefix(h, "unix://") {
		return strings.TrimPrefix(h, "unix://")
	}
	return "/var/run/docker.sock"
}

func (c *Control) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !Authorized(r, c.Key()) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/passify/ping":
		w.WriteHeader(204)
	case "/passify/probe":
		code, err := Probe(r.Context(), r.URL.Query().Get("url"))
		res := map[string]any{"code": code}
		if err != nil {
			res["error"] = err.Error()
		}
		_ = json.NewEncoder(w).Encode(res)
	case "/passify/state":
		var body struct {
			Addrs  []string      `json:"addrs"`
			Relays []Relay       `json:"relays"`
			Egress *EgressPolicy `json:"egress"`
		}
		if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "PUT {addrs, relays}", 400)
			return
		}
		if err := c.Apply(body.Addrs, body.Relays); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if body.Egress != nil && c.ApplyEgress != nil {
			c.ApplyEgress(*body.Egress)
		}
		w.WriteHeader(204)
	default:
		c.dockerOnce.Do(func() { c.docker = DockerProxy(DockerSocket()) })
		c.docker.ServeHTTP(w, r)
	}
}

// DockerProxy passes HTTP calls, streams and hijacked connections (exec,
// attach) to the Docker socket.
func DockerProxy(socket string) http.Handler {
	target, _ := url.Parse("http://docker")
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
			MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second,
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("Authorization")
			pr.Out.Host = "docker"
		},
	}
}

// Probe GETs url with a 3 s timeout.
func Probe(ctx context.Context, u string) (int, error) {
	pu, err := url.Parse(u)
	if err != nil || pu.Scheme != "http" {
		return 0, errors.New("probe: http URL required")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

// ---- the registry ----

// RegistryFront is the main server's registry as agents see it: pulls
// only, with a control key.
func RegistryFront(valid func(key string) bool) http.Handler {
	target, _ := url.Parse("http://" + Registry)
	p := httputil.NewSingleHostReverseProxy(target)
	p.FlushInterval = -1
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !valid(key) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "pull only", http.StatusMethodNotAllowed)
			return
		}
		r.Header.Del("Authorization")
		p.ServeHTTP(w, r)
	})
}

// RegistryForward is an agent's 127.0.0.1 registry: every call goes to
// the main server's registry over the mesh, with the control key.
func RegistryForward(upstream string, key func() string) http.Handler {
	target, _ := url.Parse("http://" + upstream)
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host // keep 127.0.0.1:7175, so the registry's links point back here
			pr.Out.Header.Set("Authorization", "Bearer "+key())
		},
	}
}
