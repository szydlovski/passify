package fleet

import (
	"testing"

	"passify/internal/mesh"
	"passify/internal/store"
)

func TestEndpoints(t *testing.T) {
	cases := []struct {
		name   string
		ms     store.MeshSettings
		mi     *mesh.Info
		v4, v6 string
	}{
		{"nothing known", store.MeshSettings{}, nil, "", ""},
		{"public addresses", store.MeshSettings{}, &mesh.Info{IPv4: []string{"203.0.113.7"}, IPv6: []string{"2001:db8::7"}},
			"203.0.113.7:51820", "[2001:db8::7]:51820"},
		{"own port", store.MeshSettings{ListenPort: 40123}, &mesh.Info{IPv6: []string{"2001:db8::7"}}, "", "[2001:db8::7]:40123"},
		{"seen address", store.MeshSettings{}, &mesh.Info{Seen: "10.0.0.5"}, "10.0.0.5:51820", ""},
		{"NAT: forwarded port wins", store.MeshSettings{Endpoint4: "198.51.100.1:30001"}, &mesh.Info{Seen: "198.51.100.1"},
			"198.51.100.1:30001", ""},
		{"IPv6 off", store.MeshSettings{NoIPv6: true}, &mesh.Info{IPv6: []string{"2001:db8::7"}}, "", ""},
	}
	for _, c := range cases {
		v4, v6 := endpoints(c.ms, c.mi)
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
