package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"passify/internal/dns"
	"passify/internal/proxy"
	"passify/internal/store"
)

// The panel can have a domain of its own: Caddy routes it to passifyd on
// the host, and DNS (or the tunnel) treats it like any service's domain.

const (
	keyPanelHost = "system.panelHost"
	// PanelServiceID marks the panel's route and DNS record.
	PanelServiceID = "passify"
	// hostGateway is how the proxy container reaches passifyd on the host.
	hostGateway = "host.docker.internal"
)

// PanelHost is the panel's domain, or "" when it has none.
func (e *Engine) PanelHost(ctx context.Context) string {
	b, err := e.st.Setting(ctx, keyPanelHost)
	if err != nil {
		return ""
	}
	return string(b)
}

// PanelReachable says whether the proxy can reach passifyd: it must listen
// on more than loopback, since the proxy runs in a container.
func (e *Engine) PanelReachable() error {
	host, _, err := net.SplitHostPort(e.cfg.Listen)
	if err != nil {
		return fmt.Errorf("can't tell where passifyd listens (%q)", e.cfg.Listen)
	}
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return errors.New("passifyd listens on " + e.cfg.Listen + " only; set PASSIFY_LISTEN=0.0.0.0:<port> so the proxy can reach it")
	}
	return nil
}

// SetPanelDomain saves the panel's domain ("" removes it) and applies routes
// and DNS right away.
func (e *Engine) SetPanelDomain(ctx context.Context, host string) ([]dns.Change, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		if err := e.st.SetSetting(ctx, keyPanelHost, nil); err != nil {
			return nil, err
		}
	} else {
		if err := e.PanelReachable(); err != nil {
			return nil, err
		}
		if err := e.st.SetSetting(ctx, keyPanelHost, []byte(host)); err != nil {
			return nil, err
		}
	}
	return e.syncRoutes(ctx, true)
}

func (e *Engine) panelRoute(ctx context.Context) (proxy.Route, bool) {
	h := e.PanelHost(ctx)
	if h == "" || e.PanelReachable() != nil {
		return proxy.Route{}, false
	}
	_, port, _ := net.SplitHostPort(e.cfg.Listen)
	edge := e.cfg.DNS != nil && e.cfg.DNS.ThroughTunnel(ctx, h)
	return proxy.Route{Host: h, TLS: !edge, Edge: edge, ServiceID: PanelServiceID, Upstream: hostGateway + ":" + port}, true
}

// PanelClash reports a service already using the host.
func (e *Engine) PanelClash(ctx context.Context, host string) (store.Service, bool) {
	svcs, err := e.st.AllDeployed(ctx)
	if err != nil {
		return store.Service{}, false
	}
	for _, s := range svcs {
		for _, d := range s.Spec.Domains {
			if strings.EqualFold(d.Host, host) {
				return s, true
			}
		}
	}
	return store.Service{}, false
}
