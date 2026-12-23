package mesh

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"
)

// Egress firewall. Docker masquerades what its containers send to the
// mesh behind this server's node address, so the server at the other end
// can't tell which project a connection comes from. Each server therefore
// filters on its own side: a container may reach another server's service
// address only when the main server says its service may call it (a
// service of its own environment, or the shared Postgres server its
// environment uses). The proxy (Open) may reach every address.

// ServiceLabel marks a container with the service it belongs to (the
// engine's dev.passify.service).
const ServiceLabel = "dev.passify.service"

// EgressPolicy is what this server's containers may reach in the mesh.
type EgressPolicy struct {
	// Services maps a service id to the mesh addresses its containers
	// may connect to.
	Services map[string][]string `json:"services,omitempty"`
	// Open are containers (by name) that may reach every address: the
	// proxy, which routes domains to services on other servers.
	Open []string `json:"open,omitempty"`
}

// FirewallChain is the iptables chain Passify keeps the rules in; Docker's
// DOCKER-USER chain (or FORWARD, without it) jumps to it.
const FirewallChain = "PASSIFY-MESH"

type firewall struct {
	mu      sync.Mutex
	set     bool // a policy arrived: until then nothing is enforced
	policy  EgressPolicy
	applied string
	warned  time.Time
}

// SetEgress sets what this server's containers may reach in the mesh and
// applies it.
func (r *Relays) SetEgress(p EgressPolicy) {
	r.fw.mu.Lock()
	r.fw.set, r.fw.policy = true, p
	r.fw.mu.Unlock()
	r.syncFirewall()
}

// syncFirewall rewrites the rules when the policy or a container's
// address changed.
func (r *Relays) syncFirewall() {
	r.fw.mu.Lock()
	defer r.fw.mu.Unlock()
	if !r.fw.set || r.docker == nil {
		return
	}
	if _, err := exec.LookPath("iptables-restore"); err != nil {
		r.fw.warn(r.log(), "no iptables on this server: containers can reach every service address in the mesh", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ips, open, err := containerAddrs(ctx, r.docker, r.fw.policy.Open)
	if err != nil {
		r.fw.warn(r.log(), "mesh firewall: list containers", err)
		return
	}
	rules := EgressRules(r.fw.policy, ips, open)
	if rules == r.fw.applied && jumpInPlace() {
		return
	}
	if err := applyRules(rules); err != nil {
		r.fw.warn(r.log(), "mesh firewall: apply", err)
		r.fw.applied = ""
		return
	}
	r.fw.applied = rules
}

func (r *Relays) log() *slog.Logger {
	if r.logger != nil {
		return r.logger
	}
	return slog.Default()
}

func (f *firewall) warn(log *slog.Logger, msg string, err error) {
	if time.Since(f.warned) < 10*time.Minute {
		return
	}
	f.warned = time.Now()
	log.Warn(msg, "err", err)
}

// containerAddrs maps each Passify service to its containers' addresses,
// and lists the addresses of the open containers.
func containerAddrs(ctx context.Context, dc *client.Client, openNames []string) (map[string][]string, []string, error) {
	res, err := dc.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("label", ServiceLabel)})
	if err != nil {
		return nil, nil, err
	}
	ips := map[string][]string{}
	var open []string
	for _, c := range res.Items {
		var addrs []string
		if c.NetworkSettings != nil {
			for _, ep := range c.NetworkSettings.Networks {
				if ep != nil && ep.IPAddress.IsValid() {
					addrs = append(addrs, ep.IPAddress.String())
				}
			}
		}
		id := c.Labels[ServiceLabel]
		ips[id] = append(ips[id], addrs...)
	}
	for _, name := range openNames {
		ci, err := dc.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil || ci.Container.NetworkSettings == nil {
			continue
		}
		for _, ep := range ci.Container.NetworkSettings.Networks {
			if ep != nil && ep.IPAddress.IsValid() {
				open = append(open, ep.IPAddress.String())
			}
		}
	}
	return ips, open, nil
}

// EgressRules is the chain's content in iptables-restore form: traffic
// from Docker's bridges to the mesh is dropped unless a rule lets its
// container's address reach that address.
func EgressRules(p EgressPolicy, ips map[string][]string, open []string) string {
	var b strings.Builder
	line := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	line("*filter")
	line(":%s - [0:0]", FirewallChain)
	line("-A %s ! -d %s -j RETURN", FirewallChain, Prefix)
	line("-A %s -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN", FirewallChain)
	for _, ip := range sortedUnique(open) {
		if validV4(ip) {
			line("-A %s -s %s/32 -j RETURN", FirewallChain, ip)
		}
	}
	for _, svc := range slices.Sorted(maps.Keys(p.Services)) {
		var dsts []string
		for _, a := range p.Services[svc] {
			if ad, err := netip.ParseAddr(a); err == nil && Prefix.Contains(ad) {
				dsts = append(dsts, ad.String())
			}
		}
		for _, src := range sortedUnique(ips[svc]) {
			if !validV4(src) {
				continue
			}
			for _, d := range sortedUnique(dsts) {
				line("-A %s -s %s/32 -d %s/32 -j RETURN", FirewallChain, src, d)
			}
		}
	}
	line("-A %s -i br-+ -j DROP", FirewallChain)
	line("-A %s -i docker0 -j DROP", FirewallChain)
	line("COMMIT")
	return b.String()
}

func validV4(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4()
}

func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// jumpChain is where the jump to FirewallChain goes: DOCKER-USER, which
// Docker keeps ahead of its own rules, or FORWARD's top without it.
func jumpChain() string {
	if exec.Command("iptables", "-L", "DOCKER-USER", "-n").Run() == nil {
		return "DOCKER-USER"
	}
	return "FORWARD"
}

func jumpInPlace() bool {
	return exec.Command("iptables", "-C", jumpChain(), "-j", FirewallChain).Run() == nil
}

func restoreRules(rules string) error {
	cmd := exec.Command("iptables-restore", "--noflush")
	cmd.Stdin = strings.NewReader(rules)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func applyRules(rules string) error {
	if err := restoreRules(rules); err != nil {
		return err
	}
	if jumpInPlace() {
		return nil
	}
	if out, err := exec.Command("iptables", "-I", jumpChain(), "1", "-j", FirewallChain).CombinedOutput(); err != nil {
		return fmt.Errorf("jump to %s: %w: %s", FirewallChain, err, strings.TrimSpace(string(out)))
	}
	return nil
}
