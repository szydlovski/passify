package fleet

import (
	"testing"
	"time"

	"passify/internal/mesh"
	"passify/internal/store"
)

func TestEndpoints(t *testing.T) {
	cases := []struct {
		name    string
		ms      store.MeshSettings
		mi      *mesh.Info
		sameNAT bool
		v4, v6  string
	}{
		{"nothing known", store.MeshSettings{}, nil, false, "", ""},
		{"public addresses", store.MeshSettings{}, &mesh.Info{IPv4: []string{"203.0.113.7"}, IPv6: []string{"2001:db8::7"}},
			false, "203.0.113.7:51820", "[2001:db8::7]:51820"},
		{"own port", store.MeshSettings{ListenPort: 40123}, &mesh.Info{IPv6: []string{"2001:db8::7"}}, false, "", "[2001:db8::7]:40123"},
		{"seen address", store.MeshSettings{}, &mesh.Info{Seen: "10.0.0.5"}, false, "10.0.0.5:51820", ""},
		{"NAT: forwarded port wins", store.MeshSettings{Endpoint4: "198.51.100.1:30001"}, &mesh.Info{Seen: "198.51.100.1", LAN4: []string{"172.27.1.10"}},
			true, "198.51.100.1:30001", ""},
		{"IPv6 off", store.MeshSettings{NoIPv6: true}, &mesh.Info{IPv6: []string{"2001:db8::7"}}, false, "", ""},
		{"same NAT: the LAN address, not the shared public one", store.MeshSettings{},
			&mesh.Info{Seen: "198.51.100.1", LAN4: []string{"10.8.0.4", "172.27.1.10"}}, true, "172.27.1.10:51820", ""},
		{"other NAT: where reports come from", store.MeshSettings{},
			&mesh.Info{Seen: "198.51.100.1", LAN4: []string{"172.27.1.10"}}, false, "198.51.100.1:51820", ""},
	}
	for _, c := range cases {
		v4, v6 := endpoints(c.ms, c.mi, c.sameNAT, []string{"172.27.12.203", "192.168.1.20"})
		if v4 != c.v4 || v6 != c.v6 {
			t.Errorf("%s: got %q %q, want %q %q", c.name, v4, v6, c.v4, c.v6)
		}
	}
}

func TestPick(t *testing.T) {
	if got := pick("1.2.3.4:1", "[::1]:1", true); got != "[::1]:1" {
		t.Errorf("v6 side: %s", got)
	}
	if got := pick("1.2.3.4:1", "[::1]:1", false); got != "1.2.3.4:1" {
		t.Errorf("v4 side: %s", got)
	}
	if got := pick("", "[::1]:1", false); got != "[::1]:1" {
		t.Errorf("only v6 known: %s", got)
	}
}

func TestBehindMainNAT(t *testing.T) {
	egress.Lock()
	egress.addr, egress.checked = "198.51.100.7", time.Now()
	egress.Unlock()
	if !behindMainNAT(&mesh.Info{Seen: "198.51.100.1", ServerAddr: "198.51.100.1"}) {
		t.Error("same public address: same NAT")
	}
	if !behindMainNAT(&mesh.Info{Seen: "198.51.100.7", ServerAddr: "104.16.0.1"}) {
		t.Error("through a tunnel, from the main server's own public address: same NAT")
	}
	if behindMainNAT(&mesh.Info{Seen: "198.51.100.1", ServerAddr: "203.0.113.9"}) || behindMainNAT(&mesh.Info{}) || behindMainNAT(nil) {
		t.Error("different or unknown addresses: not the same NAT")
	}
}
