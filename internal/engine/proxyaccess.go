package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/moby/moby/client"
)

// passifyd listens on loopback by default, so nothing on the internet
// reaches it directly. The proxy runs in a container and can't reach the
// host's loopback, so for the panel's domain passifyd also listens on the
// Docker bridge gateway (the address host.docker.internal resolves to),
// which only containers on this server can reach.

// HostGatewayIP is the host's address on Docker's default bridge: where
// host.docker.internal (host-gateway) points from inside a container.
func (e *Engine) HostGatewayIP(ctx context.Context) (netip.Addr, error) {
	res, err := e.docker.NetworkInspect(ctx, "bridge", client.NetworkInspectOptions{})
	if err != nil {
		return netip.Addr{}, err
	}
	for _, c := range res.Network.IPAM.Config {
		if c.Gateway.IsValid() && c.Gateway.Is4() {
			return c.Gateway, nil
		}
	}
	return netip.Addr{}, errors.New("docker's bridge network has no IPv4 gateway")
}

// isLoopback reports whether addr ("host:port") listens on loopback only.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// proxyUpstreamPort is the port the proxy dials on the host for the panel:
// the proxy listener's when there is one, else the main listener's.
func (e *Engine) proxyUpstreamPort() string {
	addr := e.cfg.Listen
	if e.cfg.ProxyListen != "" {
		addr = e.cfg.ProxyListen
	}
	_, port, _ := net.SplitHostPort(addr)
	return port
}

// proxyIPs caches the addresses of Passify's own proxy containers (Caddy
// and cloudflared): requests from them may carry X-Forwarded-* headers.
type proxyIPs struct {
	mu      sync.Mutex
	addrs   map[netip.Addr]bool
	fetched time.Time
}

// IsProxy reports whether ip belongs to the Caddy or cloudflared container
// Passify runs. Container addresses change when they are recreated, so the
// answer is refreshed every 30 s, and at most every 5 s on a miss.
func (e *Engine) IsProxy(ip netip.Addr) bool {
	ip = ip.Unmap()
	e.proxies.mu.Lock()
	defer e.proxies.mu.Unlock()
	age := time.Since(e.proxies.fetched)
	if e.proxies.addrs[ip] && age < 30*time.Second {
		return true
	}
	if age < 5*time.Second {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	e.proxies.addrs = e.proxyAddrs(ctx)
	e.proxies.fetched = time.Now()
	return e.proxies.addrs[ip]
}

func (e *Engine) proxyAddrs(ctx context.Context) map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	for _, name := range []string{CaddyName, TunnelName} {
		c, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil || c.Container.NetworkSettings == nil {
			continue
		}
		for _, ep := range c.Container.NetworkSettings.Networks {
			if ep == nil {
				continue
			}
			if ep.IPAddress.IsValid() {
				out[ep.IPAddress.Unmap()] = true
			}
			if ep.GlobalIPv6Address.IsValid() {
				out[ep.GlobalIPv6Address] = true
			}
		}
	}
	return out
}

// tunnelAgentAddrs is where cloudflared talks to Caddy from, so Caddy can
// trust the client address cloudflared forwards.
func (e *Engine) tunnelAgentAddrs(ctx context.Context) []string {
	c, err := e.docker.ContainerInspect(ctx, TunnelName, client.ContainerInspectOptions{})
	if err != nil || c.Container.NetworkSettings == nil {
		return nil
	}
	var out []string
	if ep := c.Container.NetworkSettings.Networks[EdgeNetwork]; ep != nil && ep.IPAddress.IsValid() {
		out = append(out, ep.IPAddress.String()+"/32")
	}
	return out
}

// SetProxyListen records the address passifyd listens on for the proxy
// container, once that listener is open.
func (e *Engine) SetProxyListen(addr string) { e.cfg.ProxyListen = addr }
