//go:build linux

package mesh

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/ipc"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// Link is this server's WireGuard interface. It uses the kernel's
// WireGuard when there is one, and WireGuard in this process otherwise.
type Link struct {
	key  wgtypes.Key
	log  *slog.Logger
	mode string

	mu         sync.Mutex
	dev        *device.Device // userspace only
	uapi       net.Listener
	endpoints  map[wgtypes.Key]string // endpoint last configured per peer
	listenPort int
}

// Up creates (or adopts) the interface. It needs root (CAP_NET_ADMIN).
func Up(key wgtypes.Key, log *slog.Logger) (*Link, error) {
	l := &Link{key: key, log: log, endpoints: map[wgtypes.Key]string{}}
	if _, err := net.InterfaceByName(Interface); err == nil {
		// Left by an earlier run: the kernel kind outlives passifyd.
		l.mode = "kernel"
	} else if err := ip("link", "add", Interface, "type", "wireguard"); err == nil {
		l.mode = "kernel"
	} else {
		log.Info("kernel WireGuard not available, using WireGuard in passifyd", "err", err)
		if err := l.userspace(); err != nil {
			return nil, fmt.Errorf("start WireGuard: %w", err)
		}
		l.mode = "userspace"
	}
	if err := ip("link", "set", Interface, "mtu", fmt.Sprint(MTU), "up"); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Link) userspace() error {
	t, err := tun.CreateTUN(Interface, MTU)
	if err != nil {
		return err
	}
	dev := device.NewDevice(t, conn.NewDefaultBind(), &device.Logger{
		Verbosef: func(string, ...any) {},
		Errorf:   func(f string, a ...any) { l.log.Debug("wireguard: " + fmt.Sprintf(f, a...)) },
	})
	f, err := ipc.UAPIOpen(Interface)
	if err != nil {
		dev.Close()
		return err
	}
	ln, err := ipc.UAPIListen(Interface, f)
	if err != nil {
		dev.Close()
		return err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go dev.IpcHandle(c)
		}
	}()
	l.dev, l.uapi = dev, ln
	return dev.Up()
}

// Mode is "kernel" or "userspace".
func (l *Link) Mode() string { return l.mode }

// PublicKey is this server's WireGuard key.
func (l *Link) PublicKey() string { return l.key.PublicKey().String() }

// Close takes a userspace interface down; a kernel one stays, so a
// restart of passifyd doesn't cut the mesh.
func (l *Link) Close() {
	if l.dev != nil {
		_ = l.uapi.Close()
		l.dev.Close()
	}
}

// Remove deletes the interface (the last remote server is gone).
func (l *Link) Remove() {
	l.Close()
	_ = ip("link", "del", Interface)
}

// Apply makes the interface match n: keys, peers, addresses. Peers that
// stay keep their sessions, and an endpoint WireGuard learned by itself
// (a peer behind NAT that called in) is only replaced when the configured
// one changes.
func (l *Link) Apply(n Node) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	wc, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer wc.Close()
	cur, err := wc.Device(Interface)
	if err != nil {
		return fmt.Errorf("read %s: %w", Interface, err)
	}
	port := n.ListenPort
	if port == 0 {
		port = DefaultPort
	}
	ka := time.Duration(Keepalive) * time.Second
	cfg := wgtypes.Config{PrivateKey: &l.key}
	// WireGuard in this process reports port 0 on a machine without IPv6.
	// Setting the port again would close and reopen its socket.
	if cur.ListenPort != port && (cur.ListenPort != 0 || l.listenPort != port) {
		cfg.ListenPort = &port
	}
	want := map[wgtypes.Key]bool{}
	for _, p := range n.Peers {
		pk, err := wgtypes.ParseKey(p.PublicKey)
		if err != nil {
			l.log.Warn("mesh: bad peer key", "peer", p.Name, "err", err)
			continue
		}
		want[pk] = true
		pc := wgtypes.PeerConfig{PublicKey: pk, PersistentKeepaliveInterval: &ka, ReplaceAllowedIPs: true}
		for _, a := range p.AllowedIPs {
			_, ipn, err := net.ParseCIDR(a)
			if err == nil {
				pc.AllowedIPs = append(pc.AllowedIPs, *ipn)
			}
		}
		if p.Endpoint != "" && l.endpoints[pk] != p.Endpoint {
			if ua, err := net.ResolveUDPAddr("udp", p.Endpoint); err == nil {
				pc.Endpoint = ua
				l.endpoints[pk] = p.Endpoint
			} else {
				l.log.Warn("mesh: can't resolve peer endpoint", "peer", p.Name, "endpoint", p.Endpoint, "err", err)
			}
		}
		cfg.Peers = append(cfg.Peers, pc)
	}
	for _, p := range cur.Peers {
		if !want[p.PublicKey] {
			cfg.Peers = append(cfg.Peers, wgtypes.PeerConfig{PublicKey: p.PublicKey, Remove: true})
			delete(l.endpoints, p.PublicKey)
		}
	}
	if err := wc.ConfigureDevice(Interface, cfg); err != nil {
		l.listenPort = 0 // not known to be set
		return fmt.Errorf("configure %s: %w", Interface, err)
	}
	if l.listenPort != port {
		l.firewall(port)
	}
	l.listenPort = port
	return l.setAddrs(n)
}

// firewall lets mesh traffic in when a host firewall (ufw, a default-drop
// INPUT chain) would stop it: the WireGuard port, and everything that
// arrives through the tunnel, which only mesh members can send. Best
// effort: without iptables there is nothing to open.
func (l *Link) firewall(port int) {
	p := fmt.Sprint(port)
	rules := [][]string{
		{"iptables", "INPUT", "-i", Interface, "-j", "ACCEPT", "-m", "comment", "--comment", "passify mesh"},
		{"iptables", "INPUT", "-p", "udp", "--dport", p, "-j", "ACCEPT", "-m", "comment", "--comment", "passify mesh"},
		{"ip6tables", "INPUT", "-p", "udp", "--dport", p, "-j", "ACCEPT", "-m", "comment", "--comment", "passify mesh"},
	}
	for _, r := range rules {
		bin, chain, spec := r[0], r[1], r[2:]
		if _, err := exec.LookPath(bin); err != nil {
			continue
		}
		if exec.Command(bin, append([]string{"-C", chain}, spec...)...).Run() == nil {
			continue
		}
		if out, err := exec.Command(bin, append([]string{"-I", chain}, spec...)...).CombinedOutput(); err != nil {
			l.log.Debug("mesh: firewall rule", "cmd", bin, "err", strings.TrimSpace(string(out)))
		}
	}
}

// setAddrs: the server's own address first (as /16, which also routes
// the whole mesh here), then one /32 per service.
func (l *Link) setAddrs(n Node) error {
	self := netip.PrefixFrom(NodeAddr(n.Index), 16).String()
	want := []string{self}
	for _, a := range n.ServiceAddrs {
		if p, err := netip.ParseAddr(a); err == nil && Prefix.Contains(p) {
			want = append(want, p.String()+"/32")
		}
	}
	have, err := addrs()
	if err != nil {
		return err
	}
	if len(have) > 0 && have[0] != self {
		// Primary address changed (a new index): start over, so the
		// server's own address stays the source of its traffic.
		_ = ip("addr", "flush", "dev", Interface)
		have = nil
	}
	for _, a := range have {
		if !slices.Contains(want, a) {
			_ = ip("addr", "del", a, "dev", Interface)
		}
	}
	for _, a := range want {
		if !slices.Contains(have, a) {
			if err := ip("addr", "add", a, "dev", Interface); err != nil && !strings.Contains(err.Error(), "exists") {
				return err
			}
		}
	}
	return nil
}

func addrs() ([]string, error) {
	ifc, err := net.InterfaceByName(Interface)
	if err != nil {
		return nil, err
	}
	list, err := ifc.Addrs()
	if err != nil {
		return nil, err
	}
	var r []string
	for _, a := range list {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
			r = append(r, p.String())
		}
	}
	return r, nil
}

// Handshakes: seconds since the last handshake, by peer public key (-1:
// never).
func (l *Link) Handshakes() map[string]int64 {
	wc, err := wgctrl.New()
	if err != nil {
		return nil
	}
	defer wc.Close()
	d, err := wc.Device(Interface)
	if err != nil {
		return nil
	}
	out := map[string]int64{}
	for _, p := range d.Peers {
		if p.LastHandshakeTime.IsZero() {
			out[p.PublicKey.String()] = -1
		} else {
			out[p.PublicKey.String()] = int64(time.Since(p.LastHandshakeTime).Seconds())
		}
	}
	return out
}

func ip(args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.Command("ip", args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("the ip command is missing: install iproute2")
		}
		return fmt.Errorf("ip %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}
	return nil
}
