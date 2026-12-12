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
	"net/url"
	"os"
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
type Relays struct {
	fwd    *tcpfwd.Forwarder
	docker *client.Client

	mu    sync.Mutex
	cur   []Relay
	cache map[string]cachedIP
}

type cachedIP struct {
	ip string
	at time.Time
}

func NewRelays(docker *client.Client, log *slog.Logger) *Relays {
	return &Relays{fwd: tcpfwd.New(log), docker: docker, cache: map[string]cachedIP{}}
}

// Set replaces every relay. Listeners on ports that stay keep running.
func (r *Relays) Set(list []Relay) {
	r.mu.Lock()
	r.cur = list
	r.mu.Unlock()
	var rules []tcpfwd.Rule
	for _, x := range list {
		for _, p := range x.Ports {
			ctr, port := x.Container, p
			rules = append(rules, tcpfwd.Rule{Network: "tcp4", Host: x.Addr, Port: p, Label: x.Label,
				Upstream: func(ctx context.Context) (string, error) {
					ip, err := r.containerIP(ctx, ctr)
					if err != nil {
						return "", err
					}
					return net.JoinHostPort(ip, fmt.Sprint(port)), nil
				}})
		}
	}
	r.fwd.Sync(rules)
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
func (r *Relays) Close() { r.fwd.Close() }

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
	Log   *slog.Logger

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
			Addrs  []string `json:"addrs"`
			Relays []Relay  `json:"relays"`
		}
		if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "PUT {addrs, relays}", 400)
			return
		}
		if err := c.Apply(body.Addrs, body.Relays); err != nil {
			http.Error(w, err.Error(), 500)
			return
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
