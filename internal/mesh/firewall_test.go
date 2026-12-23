package mesh

import (
	"net"
	"strings"
	"testing"

	"passify/internal/tcpfwd"
)

func TestFromServer(t *testing.T) {
	cases := map[string]bool{
		"10.209.0.1": true, "10.209.7.1": true, "127.0.0.1": true, "::1": true,
		"10.209.0.5": false, "172.18.0.4": false, "192.168.1.10": false, "10.210.0.1": false,
	}
	for ip, want := range cases {
		if got := FromServer(&net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}); got != want {
			t.Errorf("%s: got %v, want %v", ip, got, want)
		}
	}
	if FromServer(&net.UnixAddr{Name: "x"}) {
		t.Error("a non-TCP caller was allowed")
	}
}

func TestEgressRules(t *testing.T) {
	p := EgressPolicy{Services: map[string][]string{
		"svc_a": {"10.209.1.5", "10.209.0.9", "8.8.8.8"}, // outside the mesh: ignored
		"svc_b": nil,
	}}
	got := EgressRules(p, map[string][]string{"svc_a": {"172.18.0.4", "fd00::4"}, "svc_b": {"172.19.0.2"}}, []string{"172.20.0.2"})
	for _, want := range []string{
		":PASSIFY-MESH - [0:0]",
		"-A PASSIFY-MESH ! -d 10.209.0.0/16 -j RETURN",
		"-A PASSIFY-MESH -s 172.20.0.2/32 -j RETURN",
		"-A PASSIFY-MESH -s 172.18.0.4/32 -d 10.209.0.9/32 -j RETURN",
		"-A PASSIFY-MESH -s 172.18.0.4/32 -d 10.209.1.5/32 -j RETURN",
		"-A PASSIFY-MESH -i br-+ -j DROP",
		"COMMIT",
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	for _, bad := range []string{"8.8.8.8", "fd00::4", "172.19.0.2"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s should not appear:\n%s", bad, got)
		}
	}
	// The drop comes last, after every allow.
	if strings.Index(got, "-j DROP") < strings.LastIndex(got, "-j RETURN") {
		t.Errorf("drop before an allow:\n%s", got)
	}
}

func TestRedirectRules(t *testing.T) {
	if got := RedirectRules(nil); got != "" {
		t.Errorf("no relays: %q", got)
	}
	got := RedirectRules([]tcpfwd.Status{
		{Host: "10.209.0.3", Port: 80, Listening: true, Actual: 40001},
		{Host: "10.209.0.3", Port: 3000, Listening: true},
		{Host: "10.209.0.4", Port: 443},
	})
	want := "*nat\n:PASSIFY-RELAY - [0:0]\n" +
		"-A PASSIFY-RELAY -d 10.209.0.3/32 -p tcp --dport 80 -j DNAT --to-destination 10.209.0.3:40001\n" +
		"-A PASSIFY-RELAY -d 10.209.0.3/32 -j ACCEPT\nCOMMIT\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
