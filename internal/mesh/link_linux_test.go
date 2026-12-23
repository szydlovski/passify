//go:build linux

package mesh

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// TestLinkLifecycle brings the real interface up, configures it twice and
// removes it. It changes the machine's network, so it runs only when asked
// (PASSIFY_E2E_NET=1), as root, with no passify0 already there: in a
// throwaway network namespace, e.g.
//
//	go test -c -o /tmp/mesh.test ./internal/mesh/ &&
//	sudo PASSIFY_E2E_NET=1 unshare -n /tmp/mesh.test -test.run TestLink -test.v
func TestLinkLifecycle(t *testing.T) {
	if os.Getenv("PASSIFY_E2E_NET") == "" {
		t.Skip("set PASSIFY_E2E_NET=1 (as root, in a scratch network namespace) to run")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if _, err := exec.LookPath("ip"); err != nil {
		t.Skip("needs iproute2")
	}
	if _, err := net.InterfaceByName(Interface); err == nil {
		t.Skip(Interface + " exists: not touching a live mesh")
	}
	key, _ := wgtypes.GeneratePrivateKey()
	l, err := Up(key, quiet())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Remove()
	t.Logf("mode %s", l.Mode())
	if l.Mode() != "kernel" && l.Mode() != "userspace" {
		t.Fatalf("mode %q", l.Mode())
	}
	if l.PublicKey() != key.PublicKey().String() {
		t.Fatal("public key")
	}

	peer, _ := wgtypes.GeneratePrivateKey()
	gone, _ := wgtypes.GeneratePrivateKey()
	n := Node{Index: 1, ListenPort: 51999,
		Peers: []Peer{
			{Name: "node2", PublicKey: peer.PublicKey().String(), Endpoint: "127.0.0.1:51998", AllowedIPs: []string{"10.209.2.0/24", "junk"}},
			{Name: "old", PublicKey: gone.PublicKey().String(), AllowedIPs: []string{"10.209.3.0/24"}},
			{Name: "bad", PublicKey: "not-a-key"},
			{Name: "unresolvable", PublicKey: peer.PublicKey().String(), Endpoint: "no-such-host.invalid:1"},
		},
		ServiceAddrs: []string{"10.209.1.7", "8.8.8.8", "nonsense"},
	}
	if err := l.Apply(n); err != nil {
		t.Fatal(err)
	}
	have, err := addrs()
	if err != nil || !slices.Equal(have, []string{"10.209.1.1/16", "10.209.1.7/32"}) {
		t.Fatalf("addresses %v %v", have, err)
	}
	hs := l.Handshakes()
	if hs[peer.PublicKey().String()] != -1 || hs[gone.PublicKey().String()] != -1 || len(hs) != 2 {
		t.Fatalf("handshakes %v", hs)
	}

	// The same again leaves the open port alone, also without IPv6.
	socket := func() string {
		b, _ := os.ReadFile("/proc/net/udp")
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) > 9 && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", 51999)) {
				return f[9] // its inode
			}
		}
		return ""
	}
	was := socket()
	if err := l.Apply(n); err != nil {
		t.Fatal(err)
	}
	if now := socket(); now != was || l.Mode() == "userspace" && was == "" {
		t.Errorf("the port was opened again (socket %q, then %q)", was, now)
	}

	// A new index starts the addresses over; a peer that left is removed;
	// a service address that went away is dropped.
	n.Index, n.ListenPort = 2, 0
	n.Peers = n.Peers[:1]
	n.ServiceAddrs = []string{"10.209.2.9"}
	if err := l.Apply(n); err != nil {
		t.Fatal(err)
	}
	have, _ = addrs()
	if !slices.Equal(have, []string{"10.209.2.1/16", "10.209.2.9/32"}) {
		t.Fatalf("addresses after the move %v", have)
	}
	n.ServiceAddrs = nil
	if err := l.Apply(n); err != nil {
		t.Fatal(err)
	}
	if have, _ = addrs(); !slices.Equal(have, []string{"10.209.2.1/16"}) {
		t.Fatalf("addresses after dropping the service %v", have)
	}
	if hs := l.Handshakes(); len(hs) != 1 {
		t.Fatalf("peers after one left: %v", hs)
	}

	// Up again adopts what is there.
	l2, err := Up(key, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if l.Mode() == "kernel" && l2.Mode() != "kernel" {
		t.Errorf("adopted as %s", l2.Mode())
	}
	l.Remove()
	if _, err := net.InterfaceByName(Interface); err == nil {
		t.Error("the interface outlived Remove")
	}
	if err := ip("link", "del", "no-such-interface"); err == nil {
		t.Error("ip reported no error")
	}
}
