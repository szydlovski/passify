package engine

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/spec"
	"passify/internal/store"
)

// The proxy reaches a routed service on that service's own environment
// network: the proxy joins the network of every environment that has a
// routed service here, and nothing joins a network shared across
// environments. (The edge network is the proxy's and cloudflared's alone;
// containers an older Passify put on it are taken off.) So an app can
// reach the proxy and its own environment, never another project's app.

const composeServiceLabel = "com.docker.compose.service"

// wantsEdge reports whether a service's container is one the proxy routes
// to: it has a domain.
func wantsEdge(sp *spec.Service) bool {
	return sp != nil && sp.Kind != spec.KindStatic && sp.Kind != spec.KindCompose && len(sp.Served()) > 0
}

// routed reports whether the proxy dials into the service's environment
// network for it: an app with a domain, or a compose stack with one.
func routed(s store.Service) bool {
	if s.Spec == nil {
		return false
	}
	return wantsEdge(s.Spec) || (s.Spec.Kind == spec.KindCompose && len(s.Spec.Served()) > 0)
}

// edgeTargets names the services of a compose stack that domains route to.
func edgeTargets(sp *spec.Service) map[string]bool {
	out := map[string]bool{}
	if sp == nil {
		return out
	}
	for _, d := range sp.Served() {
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
	ID        string
	LeaveEdge bool   // on the shared edge network: take it off
	Alias     string // a compose target: the alias the proxy uses, on its environment network
	// Off: it lost that network altogether (a change like this was cut
	// short); Of is how many services its stack has.
	Off bool
	Of  int
}

// edgeChanges compares a service's containers with what they should have:
// none on the shared edge network, and a compose stack's routed services
// known to the proxy by their alias. Docker's list leaves aliases out, so a
// change of alias still has to be checked against the container itself.
func edgeChanges(s store.Service, cs []container.Summary) []edgeChange {
	var out []edgeChange
	targets := edgeTargets(s.Spec)
	names := map[string]bool{}
	for _, c := range cs {
		names[c.Labels[composeServiceLabel]] = true
	}
	for _, c := range cs {
		if c.State != container.StateRunning || strings.HasPrefix(c.HostConfig.NetworkMode, "container:") || c.HostConfig.NetworkMode == "none" || c.HostConfig.NetworkMode == "host" || c.NetworkSettings == nil {
			continue
		}
		ch := edgeChange{ID: c.ID, LeaveEdge: c.NetworkSettings.Networks[EdgeNetwork] != nil}
		if s.Kind == spec.KindCompose {
			if name := c.Labels[composeServiceLabel]; name != "" && targets[name] {
				ep := c.NetworkSettings.Networks[envNetwork(s.EnvID)]
				if alias := composeAlias(s.ID, name); ep == nil {
					ch.Alias, ch.Off, ch.Of = alias, true, len(names)
				} else if !slices.Contains(ep.Aliases, alias) {
					ch.Alias = alias
				}
			}
		}
		if ch.LeaveEdge || ch.Alias != "" {
			out = append(out, ch)
		}
	}
	return out
}

// syncEdge keeps the proxy on the networks of the environments it routes
// to here, and off the others, and takes containers off the shared edge
// network (an older Passify put routed services there). It returns the
// networks the proxy has no more use for; leave them (leaveNetworks) once it
// has the new routes. Left earlier, requests to a route on its way out would
// wait for an answer that can't come. moved says that a container here left a
// network: the proxy may still hold connections to it there, which hang.
func (e *Engine) syncEdge(ctx context.Context, svcs []store.Service) (unused []string, moved bool) {
	envs := map[string]bool{}
	slow := map[string]bool{}                // servers that didn't answer: asked again next time
	here := map[string][]container.Summary{} // this server's, by service
	list, _, hereErr := e.localContainers(ctx)
	for _, c := range list {
		here[c.Labels[LabelService]] = append(here[c.Labels[LabelService]], c)
	}
	// The proxy joins their networks before containers here leave another one.
	var local []func()
	for _, s := range svcs {
		if s.Kind == spec.KindStatic {
			continue
		}
		x := e
		if srv := e.Placement(s.ID); srv != "" {
			if slow[srv] || e.edgeDone(s.ID, srv) {
				continue
			}
			v, err := e.on(ctx, srv)
			if err != nil {
				continue
			}
			x = v
		} else if routed(s) && s.Spec.IsSharedBucket() {
			// The proxy reaches it on a network of their own.
			if e.storageAddr(ctx).IsValid() {
				envs[sharedStorageNetwork] = true
			}
			continue
		} else if routed(s) {
			envs[envNetwork(s.EnvID)] = true
		}
		cs, err := here[s.ID], hereErr
		if x != e {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			cs, err = x.containers(cctx, s.ID)
			cancel()
		}
		if err != nil {
			slow[x.server] = x != e
			e.log.Warn("edge network: list containers", "service", s.ID, "err", err)
			continue
		}
		if x == e {
			for _, ch := range edgeChanges(s, cs) {
				local = append(local, func() {
					left, err := e.applyEdgeChange(ctx, s, ch)
					moved = moved || left
					if err != nil {
						e.log.Warn("edge network", "service", s.ID, "container", ch.ID, "err", err)
					}
				})
			}
			continue
		}
		ok := true
		for _, ch := range edgeChanges(s, cs) {
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, err := x.applyEdgeChange(cctx, s, ch)
			cancel()
			if err != nil {
				ok = false
				e.log.Warn("edge network", "service", s.ID, "container", ch.ID, "err", err)
			}
		}
		if ok {
			e.setEdgeDone(s.ID, x.server)
		}
	}
	unused = e.syncProxyNetworks(ctx, envs)
	for _, change := range local {
		change()
	}
	return unused, moved
}

// applyEdgeChange reports whether the container left a network on the way.
func (x *Engine) applyEdgeChange(ctx context.Context, s store.Service, ch edgeChange) (left bool, err error) {
	if ch.Alias != "" {
		if _, ok := x.aliased.Load(ch.ID + " " + ch.Alias); ok && !ch.Off {
			return x.leaveEdge(ctx, ch)
		}
		net := envNetwork(s.EnvID)
		in, err := x.docker.ContainerInspect(ctx, ch.ID, client.ContainerInspectOptions{})
		if err != nil {
			return left, err
		}
		var aliases []string
		if in.Container.NetworkSettings != nil {
			if ep := in.Container.NetworkSettings.Networks[net]; ep != nil {
				for _, a := range ep.Aliases {
					if !strings.HasPrefix(ch.ID, a) {
						aliases = append(aliases, a)
					}
				}
				if slices.Contains(aliases, ch.Alias) {
					x.aliased.Store(ch.ID+" "+ch.Alias, true)
					return x.leaveEdge(ctx, ch)
				}
				// Docker can't add an alias to a live endpoint: rejoin with it.
				if _, err := x.docker.NetworkDisconnect(ctx, net, client.NetworkDisconnectOptions{Container: ch.ID}); err != nil {
					return left, err
				}
				left = true
			} else if c := in.Container.Config; c != nil {
				name := c.Labels[composeServiceLabel]
				aliases = append(StackAliases(s.Name, name, ch.Of), name)
			}
		}
		if _, err := x.docker.NetworkConnect(ctx, net, client.NetworkConnectOptions{Container: ch.ID,
			EndpointConfig: &network.EndpointSettings{Aliases: append(aliases, ch.Alias)}}); err != nil {
			return left, err
		}
	}
	off, err := x.leaveEdge(ctx, ch)
	return left || off, err
}

func (x *Engine) leaveEdge(ctx context.Context, ch edgeChange) (bool, error) {
	if ch.LeaveEdge {
		if _, err := x.docker.NetworkDisconnect(ctx, EdgeNetwork, client.NetworkDisconnectOptions{Container: ch.ID}); err != nil {
			return false, err
		}
	}
	return ch.LeaveEdge, nil
}

// syncProxyNetworks connects the proxy to the environment networks in want
// and returns the other environment networks it is on.
func (e *Engine) syncProxyNetworks(ctx context.Context, want map[string]bool) (unused []string) {
	c, err := e.docker.ContainerInspect(ctx, CaddyName, client.ContainerInspectOptions{})
	if err != nil || c.Container.NetworkSettings == nil {
		return nil
	}
	on := c.Container.NetworkSettings.Networks
	for net := range want {
		if on[net] != nil {
			continue
		}
		if err := e.ensureNetwork(ctx, net); err != nil {
			e.log.Warn("proxy network", "network", net, "err", err)
			continue
		}
		if _, err := e.docker.NetworkConnect(ctx, net, client.NetworkConnectOptions{Container: CaddyName}); err != nil &&
			!strings.Contains(err.Error(), "already exists") {
			e.log.Warn("proxy network: connect", "network", net, "err", err)
		}
	}
	for net := range on {
		if strings.HasPrefix(net, envNetwork("")) && !want[net] {
			unused = append(unused, net)
		}
	}
	return unused
}

func (e *Engine) leaveNetworks(ctx context.Context, nets []string) {
	for _, net := range nets {
		if _, err := e.docker.NetworkDisconnect(ctx, net, client.NetworkDisconnectOptions{Container: CaddyName, Force: true}); err != nil {
			e.log.Warn("proxy network: disconnect", "network", net, "err", err)
		}
	}
}

// edgeDone remembers services on other servers already taken off that
// server's edge network, so routes don't ask their server every time.
func (e *Engine) edgeDone(serviceID, server string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.edgeLeft[serviceID] == server
}

func (e *Engine) setEdgeDone(serviceID, server string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.edgeLeft == nil {
		e.edgeLeft = map[string]string{}
	}
	e.edgeLeft[serviceID] = server
}
