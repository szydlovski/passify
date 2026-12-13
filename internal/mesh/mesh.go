// Package mesh joins Passify's servers with WireGuard. Every server gets a
// /24 out of 10.209.0.0/16 (the main server 10.209.0.0/24, the first
// remote one 10.209.1.0/24, …); the server itself is .1 and every service
// that may be reached from another server gets an address of its own, so
// "db:5432" works the same on every server.
//
// The main server is the only one with a control plane: agents send it
// reports over HTTPS and get their mesh configuration back in the reply,
// which works from behind NAT. Over the mesh the main server reaches each
// agent's control API (Docker, health probes, relays) and the agents pull
// images from the main server's registry.
package mesh

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

const (
	// Interface is the WireGuard interface on every server.
	Interface = "passify0"
	// DefaultPort is WireGuard's UDP port unless a server sets another.
	DefaultPort = 51820
	// ControlPort is where an agent answers the main server, on its mesh
	// address only.
	ControlPort = 7172
	// RegistryPort is the image registry: on 127.0.0.1 of every server
	// (Docker trusts plain HTTP there) and on the main server's mesh
	// address, for agents.
	RegistryPort = 7175
	// MTU leaves room for WireGuard over IPv6.
	MTU = 1420
	// Keepalive keeps NAT mappings open, so a server behind NAT stays
	// reachable after it dialled out once.
	Keepalive = 25
)

// Prefix is the whole mesh.
var Prefix = netip.MustParsePrefix("10.209.0.0/16")

// Registry is the image registry address on every server.
var Registry = "127.0.0.1:" + strconv.Itoa(RegistryPort)

// NodePrefix is the /24 of server index i (0 = main).
func NodePrefix(i int) netip.Prefix {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 209, byte(i), 0}), 24)
}

// NodeAddr is server i's own mesh address.
func NodeAddr(i int) netip.Addr { return netip.AddrFrom4([4]byte{10, 209, byte(i), 1}) }

// ServiceAddr is the nth service address (2–254) of server i.
func ServiceAddr(i, n int) netip.Addr { return netip.AddrFrom4([4]byte{10, 209, byte(i), byte(n)}) }

// MaxServers counts the main server.
const MaxServers = 250

// Peer is another server as WireGuard sees it.
type Peer struct {
	Name      string `json:"name"`
	PublicKey string `json:"publicKey"`
	// Endpoint is host:port to send to; empty when this side can't reach
	// the peer and waits for it to call in.
	Endpoint   string   `json:"endpoint,omitempty"`
	AllowedIPs []string `json:"allowedIPs"`
}

// Node is everything a server needs to bring up its side of the mesh.
type Node struct {
	Index        int      `json:"index"`
	ListenPort   int      `json:"listenPort"`
	Peers        []Peer   `json:"peers"`
	ServiceAddrs []string `json:"serviceAddrs,omitempty"`
}

// Relay sends connections to a service address on to the live container.
type Relay struct {
	Addr      string `json:"addr"`
	Ports     []int  `json:"ports"`
	Container string `json:"container"`
	Label     string `json:"label,omitempty"`
}

// AgentConfig is the main server's answer to a report.
type AgentConfig struct {
	Mesh *Node `json:"mesh,omitempty"`
	// ControlKey must come with every call to the agent's control API,
	// and the agent sends it along when it pulls images.
	ControlKey string `json:"controlKey,omitempty"`
	// Registry is the main server's registry on the mesh.
	Registry string  `json:"registry,omitempty"`
	Relays   []Relay `json:"relays"`
	// Egress is what this server's containers may reach in the mesh.
	Egress *EgressPolicy `json:"egress,omitempty"`
}

// Info is what a server says about its side of the mesh.
type Info struct {
	PublicKey  string   `json:"publicKey,omitempty"`
	ListenPort int      `json:"listenPort,omitempty"`
	IPv4       []string `json:"ipv4,omitempty"` // public addresses on its interfaces
	IPv6       []string `json:"ipv6,omitempty"`
	// LAN4 are its private IPv4 addresses: what a server behind the same
	// NAT sends to, since its public address doesn't loop back inside.
	LAN4  []string `json:"lan4,omitempty"`
	Mode  string   `json:"mode,omitempty"` // kernel or userspace
	Error string   `json:"error,omitempty"`
	// Seen is the address the main server saw the report come from.
	Seen string `json:"seen,omitempty"`
	// ServerAddr is the address the agent reached the main server at.
	ServerAddr string `json:"serverAddr,omitempty"`
	// Handshakes: seconds since the last handshake per peer public key.
	Handshakes map[string]int64 `json:"handshakes,omitempty"`
}

// PublicAddrs lists the global unicast addresses on this machine's
// interfaces, skipping private, mesh and container ranges.
func PublicAddrs() (v4, v6 []string) {
	for _, ip := range hostAddrs() {
		if ip.IsPrivate() {
			continue
		}
		if ip.Is4() {
			// 100.64.0.0/10 (carrier-grade NAT) is not reachable from outside.
			if netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
				continue
			}
			v4 = append(v4, ip.String())
		} else {
			v6 = append(v6, ip.String())
		}
	}
	return v4, v6
}

// LANAddrs lists the private IPv4 addresses on this machine's interfaces
// (not Docker's or the mesh's).
func LANAddrs() []string {
	var out []string
	for _, ip := range hostAddrs() {
		if ip.Is4() && ip.IsPrivate() {
			out = append(out, ip.String())
		}
	}
	return out
}

// hostAddrs are the unicast addresses on interfaces that are up, leaving
// out loopback, the mesh and Docker's bridges.
func hostAddrs() []netip.Addr {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Name == Interface ||
			strings.HasPrefix(ifc.Name, "docker") || strings.HasPrefix(ifc.Name, "br-") || strings.HasPrefix(ifc.Name, "veth") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			pfx, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := pfx.Addr().Unmap()
			if !ip.IsGlobalUnicast() || Prefix.Contains(ip) {
				continue
			}
			out = append(out, ip)
		}
	}
	return out
}

// NearestLAN picks the address of cands that shares the longest prefix
// with any of near (the sender's own LAN addresses): on a host with
// several networks, the one the two servers have in common.
func NearestLAN(cands, near []string) string {
	best, bestBits := "", -1
	for _, c := range cands {
		a, err := netip.ParseAddr(c)
		if err != nil || !a.Is4() {
			continue
		}
		bits := 0
		for _, n := range near {
			if b, err := netip.ParseAddr(n); err == nil && b.Is4() {
				bits = max(bits, commonBits(a.As4(), b.As4()))
			}
		}
		if bits > bestBits {
			best, bestBits = c, bits
		}
	}
	return best
}

func commonBits(a, b [4]byte) int {
	for i := range 4 {
		if x := a[i] ^ b[i]; x != 0 {
			n := i * 8
			for x&0x80 == 0 {
				n++
				x <<= 1
			}
			return n
		}
	}
	return 32
}

// JoinHostPort is net.JoinHostPort that leaves an empty host empty.
func JoinHostPort(host string, port int) string {
	if host == "" || port == 0 {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// CheckEndpoint validates "host:port" (IPv6 in brackets).
func CheckEndpoint(s string) error {
	if s == "" {
		return nil
	}
	h, p, err := net.SplitHostPort(s)
	if err != nil || h == "" {
		return fmt.Errorf("write it as host:port, with IPv6 in brackets ([2001:db8::1]:51820)")
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port %q is not a port", p)
	}
	return nil
}

// Authorized checks the control key on a request.
func Authorized(r *http.Request, key string) bool {
	if key == "" {
		return false
	}
	got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}
