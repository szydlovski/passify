package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/moby/moby/client"

	"passify/internal/spec"
	"passify/internal/store"
	"passify/internal/tcpfwd"
)

// PortSettings say which server ports published TCP ports come from.
type PortSettings struct {
	// IPv4 are the port ranges Passify picks IPv4 ports from. Empty: any
	// free port, the container's own port first. On a NAT server, list
	// the ports the provider forwards.
	IPv4 []PortRange `json:"ipv4,omitempty"`
}

// PortRange is a run of server ports. External is the first port as seen
// from outside when the provider's NAT maps ports to different numbers
// (external 40000-40019 → this server's 20000-20019); 0 means the same.
type PortRange struct {
	From     int `json:"from"`
	To       int `json:"to"`
	External int `json:"external,omitempty"`
}

const portsKey = "ports"

func (e *Engine) PortSettings(ctx context.Context) PortSettings {
	var ps PortSettings
	if b, err := e.st.Setting(ctx, portsKey); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &ps)
	}
	return ps
}

func (e *Engine) SetPortSettings(ctx context.Context, ps PortSettings) error {
	for i, r := range ps.IPv4 {
		if r.From < 1 || r.To > 65535 || r.From > r.To {
			return fmt.Errorf("range %d: from and to must be 1-65535, from ≤ to", i+1)
		}
		if r.External < 0 || r.External+(r.To-r.From) > 65535 {
			return fmt.Errorf("range %d: external ports must be 1-65535", i+1)
		}
	}
	b, _ := json.Marshal(ps)
	return e.st.SetSetting(ctx, portsKey, b)
}

// External is how a server port looks from outside on IPv4.
func (ps PortSettings) External(port int) int {
	for _, r := range ps.IPv4 {
		if port >= r.From && port <= r.To && r.External > 0 {
			return r.External + port - r.From
		}
	}
	return port
}

func (ps PortSettings) inPool(port int) bool {
	for _, r := range ps.IPv4 {
		if port >= r.From && port <= r.To {
			return true
		}
	}
	return false
}

// reserved are ports Passify itself listens on.
func (e *Engine) reserved() map[int]string {
	out := map[int]string{
		e.cfg.HTTPPort: "the proxy (HTTP)", e.cfg.HTTPSPort: "the proxy (HTTPS)", e.cfg.AdminPort: "the proxy's admin API",
		22: "SSH",
	}
	for _, a := range []string{e.cfg.Listen, e.cfg.ProxyListen} {
		if _, p, err := net.SplitHostPort(a); err == nil {
			if n, err := strconv.Atoi(p); err == nil {
				out[n] = "the Passify panel"
			}
		}
	}
	return out
}

// AssignPorts fills in public ports a spec leaves at 0 and refuses ports
// that another service or Passify already uses. A port the service had
// before keeps its number. selfID is "" for a new service.
func (e *Engine) AssignPorts(ctx context.Context, selfID string, sp *spec.Service) error {
	if len(sp.Ports) == 0 {
		return nil
	}
	used4, used6 := map[int]string{}, map[int]string{}
	for p, who := range e.reserved() {
		used4[p], used6[p] = who, who
	}
	all, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	var prev *spec.Service
	for _, o := range all {
		full, err := e.st.Service(ctx, o.ID)
		if err != nil || full.Spec == nil {
			continue
		}
		if o.ID == selfID {
			prev = full.Spec
			continue
		}
		who := o.Project + "." + o.Environment + "." + o.Name
		for _, p := range full.Spec.Ports {
			if p.Public > 0 {
				used4[p.Public] = who
			}
			if v := p.V6(); v > 0 {
				used6[v] = who
			}
		}
	}
	ps := e.PortSettings(ctx)
	var errs []error
	mine4 := map[int]bool{}
	for _, p := range sp.Ports {
		if p.Public > 0 {
			mine4[p.Public] = true
		}
	}
	free := func(n int) bool { _, u := used4[n]; return !u && !mine4[n] }
	for i := range sp.Ports {
		p := &sp.Ports[i]
		if p.Public == 0 && prev != nil {
			for _, o := range prev.Ports {
				if o.Port == p.Port && o.Target == p.Target && o.Public > 0 && free(o.Public) {
					p.Public = o.Public
					if p.Public6 == 0 {
						p.Public6 = o.Public6
					}
					break
				}
			}
		}
		if p.Public == 0 {
			switch {
			case len(ps.IPv4) > 0:
				for _, r := range ps.IPv4 {
					for n := r.From; n <= r.To && p.Public == 0; n++ {
						if free(n) {
							p.Public = n
						}
					}
				}
				if p.Public == 0 {
					errs = append(errs, fmt.Errorf("ports[%d]: every port in the IPv4 range is taken; widen it in Settings → Server", i))
					continue
				}
			case free(p.Port):
				p.Public = p.Port
			default:
				for n := 20000; n < 65536 && p.Public == 0; n++ {
					if free(n) {
						p.Public = n
					}
				}
			}
			mine4[p.Public] = true
		}
		if who, ok := used4[p.Public]; ok {
			errs = append(errs, fmt.Errorf("ports[%d]: port %d is used by %s", i, p.Public, who))
		}
		if p.Public6 == p.Public {
			p.Public6 = 0
		}
		if who, ok := used6[p.V6()]; ok {
			errs = append(errs, fmt.Errorf("ports[%d]: IPv6 port %d is used by %s", i, p.V6(), who))
		}
	}
	return errors.Join(errs...)
}

// SetForwarder installs the TCP forwarder that publishes ports.
func (e *Engine) SetForwarder(f *tcpfwd.Forwarder) { e.fwd = f }

// PortStatuses lists the published ports' listeners.
func (e *Engine) PortStatuses() []tcpfwd.Status {
	if e.fwd == nil {
		return []tcpfwd.Status{}
	}
	return e.fwd.Statuses()
}

// syncPorts opens a listener for every published port of every deployed
// service and closes the rest.
func (e *Engine) syncPorts(svcs []store.Service) {
	if e.fwd == nil {
		return
	}
	var rules []tcpfwd.Rule
	for _, s := range svcs {
		for _, p := range s.Spec.Ports {
			label := fmt.Sprintf("%s.%s.%s:%d", s.Project, s.Environment, s.Name, p.Port)
			up := e.upstream(s, p)
			if p.Public > 0 {
				rules = append(rules, tcpfwd.Rule{Network: "tcp4", Port: p.Public, ServiceID: s.ID, Label: label, Upstream: up})
			}
			if v := p.V6(); v > 0 {
				rules = append(rules, tcpfwd.Rule{Network: "tcp6", Port: v, ServiceID: s.ID, Label: label, Upstream: up})
			}
		}
	}
	e.fwd.Sync(rules)
}

var errStopped = errors.New("the service is stopped")

// upstream finds the container that takes a new connection: the live
// container, or the compose service's, by its address on a bridge
// network (passifyd runs on the host, which reaches them).
func (e *Engine) upstream(s store.Service, p spec.Port) func(context.Context) (string, error) {
	id, kind, desired, target, port := s.ID, s.Kind, s.Desired, p.Target, p.Port
	project := composeProject(s)
	return func(ctx context.Context) (string, error) {
		if desired != "running" {
			return "", errStopped
		}
		name := ""
		if kind == spec.KindCompose {
			res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).
				Add("label", "com.docker.compose.project="+project).
				Add("label", "com.docker.compose.service="+target)})
			if err != nil {
				return "", err
			}
			if len(res.Items) == 0 {
				return "", fmt.Errorf("no running %s container", target)
			}
			name = res.Items[0].ID
		} else if name = e.Live(id); name == "" {
			return "", errNoLive
		} else if a, ok := e.remoteUpstream(id, e.meshAddrs(ctx)); ok {
			return net.JoinHostPort(a, strconv.Itoa(port)), nil
		}
		in, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil {
			return "", err
		}
		c := in.Container
		if c.State == nil || !c.State.Running {
			return "", errStopped
		}
		if ep := c.NetworkSettings.Networks[EdgeNetwork]; ep != nil && ep.IPAddress.IsValid() {
			return net.JoinHostPort(ep.IPAddress.String(), strconv.Itoa(port)), nil
		}
		for _, ep := range c.NetworkSettings.Networks {
			if ep != nil && ep.IPAddress.IsValid() {
				return net.JoinHostPort(ep.IPAddress.String(), strconv.Itoa(port)), nil
			}
		}
		return "", fmt.Errorf("%s has no address", strings.TrimPrefix(c.Name, "/"))
	}
}
