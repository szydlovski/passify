package engine

import (
	"context"

	"passify/internal/spec"
	"passify/internal/store"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// The edge network is shared by every project: the proxy reaches services
// on it. So only containers the proxy routes to join it; databases,
// buckets without a public domain, workers and the rest of a compose stack
// stay on their environment's private network, out of other projects'
// reach.

const composeServiceLabel = "com.docker.compose.service"

// wantsEdge reports whether a service's container must be on the edge
// network: it has a domain the proxy routes to it.
func wantsEdge(sp *spec.Service) bool {
	return sp != nil && sp.Kind != spec.KindStatic && sp.Kind != spec.KindCompose && len(sp.Domains) > 0
}

// edgeTargets names the services of a compose stack that domains route to.
func edgeTargets(sp *spec.Service) map[string]bool {
	out := map[string]bool{}
	if sp == nil {
		return out
	}
	for _, d := range sp.Domains {
		out[d.Target] = true
	}
	return out
}

// containerIP is a container's address as the host sees it: on the edge
// network when it is there, else on any network it is on.
func containerIP(nets map[string]*network.EndpointSettings) string {
	if ep := nets[EdgeNetwork]; ep != nil && ep.IPAddress.IsValid() {
		return ep.IPAddress.String()
	}
	for _, ep := range nets {
		if ep != nil && ep.IPAddress.IsValid() {
			return ep.IPAddress.String()
		}
	}
	return ""
}

// edgeChange is what syncEdge does to one container.
type edgeChange struct {
	ID      string
	Connect bool
	Alias   string // compose: the alias routes use
}

// edgeChanges compares a service's containers with what it should have on
// the edge network.
func edgeChanges(s store.Service, cs []container.Summary) []edgeChange {
	var out []edgeChange
	targets := edgeTargets(s.Spec)
	for _, c := range cs {
		if c.State != container.StateRunning || c.HostConfig.NetworkMode == "host" {
			continue
		}
		var on bool
		if c.NetworkSettings != nil {
			on = c.NetworkSettings.Networks[EdgeNetwork] != nil
		}
		want, alias := wantsEdge(s.Spec), ""
		if s.Kind == spec.KindCompose {
			name := c.Labels[composeServiceLabel]
			want, alias = name != "" && targets[name], composeAlias(s.ID, name)
		}
		switch {
		case want && !on:
			out = append(out, edgeChange{ID: c.ID, Connect: true, Alias: alias})
		case !want && on:
			out = append(out, edgeChange{ID: c.ID})
		}
	}
	return out
}

// syncEdge puts the containers of services on this server on the edge
// network or takes them off it, so a domain added without a redeploy
// works and a database deployed by an older Passify leaves it.
func (e *Engine) syncEdge(ctx context.Context, svcs []store.Service) {
	for _, s := range svcs {
		if s.Kind == spec.KindStatic || e.Placement(s.ID) != "" {
			continue
		}
		cs, err := e.containers(ctx, s.ID)
		if err != nil {
			e.log.Warn("edge network: list containers", "service", s.ID, "err", err)
			continue
		}
		for _, ch := range edgeChanges(s, cs) {
			if ch.Connect {
				var ep *network.EndpointSettings
				if ch.Alias != "" {
					ep = &network.EndpointSettings{Aliases: []string{ch.Alias}}
				}
				_, err = e.docker.NetworkConnect(ctx, EdgeNetwork, client.NetworkConnectOptions{Container: ch.ID, EndpointConfig: ep})
			} else {
				_, err = e.docker.NetworkDisconnect(ctx, EdgeNetwork, client.NetworkDisconnectOptions{Container: ch.ID})
			}
			if err != nil {
				e.log.Warn("edge network", "service", s.ID, "container", ch.ID, "connect", ch.Connect, "err", err)
			}
		}
	}
}
