package mesh

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// The mesh isolation tests need root, Docker, iptables and ip netns: they
// run where PASSIFY_E2E_MESH=1 is set (a throwaway VM or container).
func needMeshHost(t *testing.T) *client.Client {
	t.Helper()
	if os.Getenv("PASSIFY_E2E_MESH") == "" {
		t.Skip("set PASSIFY_E2E_MESH=1 (root, Docker, iptables, ip netns) to run")
	}
	for _, bin := range []string{"docker", "iptables", "iptables-restore", "ip"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}
	dc, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	return dc
}

func sh(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// container runs image on network with labels and returns its name.
func runContainer(t *testing.T, name, network, image string, labels map[string]string, cmd ...string) string {
	t.Helper()
	args := []string{"run", "-d", "--name", name, "--network", network}
	for k, v := range labels {
		args = append(args, "--label", k+"="+v)
	}
	args = append(append(args, image), cmd...)
	sh(t, append([]string{"docker"}, args...)...)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	return name
}

// reach says whether container can fetch url (busybox wget, 3 s).
func reach(name, url string) bool {
	return exec.Command("docker", "exec", name, "wget", "-q", "-O", "-", "-T", "3", url).Run() == nil
}

// TestE2EMeshRelayIsolation (security audit 2026-12-13, H2): a service's
// mesh address answers the other servers, not any container that can
// reach the host; and a container reaches other servers' service
// addresses only when its own service may call them.
func TestE2EMeshRelayIsolation(t *testing.T) {
	dc := needMeshHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// This server's side of the mesh: its node address and one service
	// address (on a veth here; the real ones are on passify0).
	const ifc = "pfytest0"
	node, svc := NodeAddr(249).String(), ServiceAddr(249, 5).String()
	_ = exec.Command("ip", "link", "del", ifc).Run()
	sh(t, "ip", "link", "add", ifc, "type", "veth", "peer", "name", ifc+"p")
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", ifc).Run() })
	sh(t, "ip", "addr", "add", node+"/32", "dev", ifc)
	sh(t, "ip", "addr", "add", svc+"/32", "dev", ifc)
	sh(t, "ip", "link", "set", ifc, "up")
	sh(t, "ip", "link", "set", ifc+"p", "up")

	for _, n := range []string{"pfytest-a", "pfytest-b"} {
		_ = exec.Command("docker", "network", "rm", n).Run()
		sh(t, "docker", "network", "create", n)
		t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", n).Run() })
	}
	victim := runContainer(t, "pfytest-victim", "pfytest-a", "busybox:latest", map[string]string{ServiceLabel: "svc_victim"},
		"sh", "-c", "echo secret > /i && httpd -f -p 8080 -h /")
	attacker := runContainer(t, "pfytest-attacker", "pfytest-b", "busybox:latest", map[string]string{ServiceLabel: "svc_attacker"}, "sleep", "600")
	friend := runContainer(t, "pfytest-friend", "pfytest-b", "busybox:latest", map[string]string{ServiceLabel: "svc_friend"}, "sleep", "600")

	relays := NewRelays(dc, log)
	defer relays.Close()
	t.Cleanup(func() {
		_ = exec.Command("iptables", "-D", jumpChain(), "-j", FirewallChain).Run()
		_ = exec.Command("iptables", "-F", FirewallChain).Run()
		_ = exec.Command("iptables", "-X", FirewallChain).Run()
	})
	// Port 8080 was never declared: the relay finds it in /proc.
	relays.Set([]Relay{{Addr: svc, Container: victim, Label: "svc_victim"}})

	// Another server calls it: its traffic comes from its node address.
	remote := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(node)}}).DialContext}}
	url := "http://" + net.JoinHostPort(svc, "8080") + "/i"
	var last error
	for i := 0; i < 40; i++ {
		res, err := remote.Get(url)
		if err == nil {
			res.Body.Close()
			last = nil
			break
		}
		last = err
		time.Sleep(250 * time.Millisecond)
	}
	if last != nil {
		t.Fatalf("another server can't reach the relay: %v", last)
	}

	// A container of another project on this server: refused.
	if reach(attacker, url) {
		t.Errorf("a container on this server reached another project's service through its mesh address")
	}

	// Another server's service address, behind a network namespace that
	// stands in for the tunnel to it.
	const ns, veth = "pfytest-remote", "pfytest-v"
	far := ServiceAddr(248, 7).String()
	_ = exec.Command("ip", "netns", "del", ns).Run()
	sh(t, "ip", "netns", "add", ns)
	t.Cleanup(func() { _ = exec.Command("ip", "netns", "del", ns).Run() })
	sh(t, "ip", "link", "add", veth, "type", "veth", "peer", "name", veth+"p")
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", veth).Run() })
	sh(t, "ip", "link", "set", veth+"p", "netns", ns)
	sh(t, "ip", "addr", "add", "192.168.249.1/30", "dev", veth)
	sh(t, "ip", "link", "set", veth, "up")
	sh(t, "ip", "netns", "exec", ns, "ip", "addr", "add", "192.168.249.2/30", "dev", veth+"p")
	sh(t, "ip", "netns", "exec", ns, "ip", "addr", "add", far+"/32", "dev", "lo")
	sh(t, "ip", "netns", "exec", ns, "ip", "link", "set", veth+"p", "up")
	sh(t, "ip", "netns", "exec", ns, "ip", "link", "set", "lo", "up")
	sh(t, "ip", "netns", "exec", ns, "ip", "route", "add", "default", "via", "192.168.249.1")
	sh(t, "ip", "route", "add", far+"/32", "via", "192.168.249.2")
	t.Cleanup(func() { _ = exec.Command("ip", "route", "del", far+"/32").Run() })
	// Docker masquerades what leaves its bridges for any other interface,
	// as it does for the WireGuard one.
	sh(t, "sysctl", "-qw", "net.ipv4.ip_forward=1")
	srv := exec.CommandContext(ctx, "ip", "netns", "exec", ns, os.Args[0], "-test.run=^TestMeshHelperServe$")
	srv.Env = append(os.Environ(), "PASSIFY_MESH_HELPER="+far+":80")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	farURL := "http://" + far + "/"

	relays.SetEgress(EgressPolicy{Services: map[string][]string{"svc_friend": {far}}})
	ok := false
	for i := 0; i < 40 && !ok; i++ {
		ok = reach(friend, farURL)
		if !ok {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if !ok {
		t.Fatalf("a container can't reach another server's address its service may call")
	}
	time.Sleep(6 * time.Second) // a firewall sync, at most
	if reach(attacker, farURL) {
		t.Errorf("a container reached another server's service address its service may not call")
	}
}

// TestMeshHelperServe is the far server of TestE2EMeshRelayIsolation, run
// inside its network namespace.
func TestMeshHelperServe(t *testing.T) {
	addr := os.Getenv("PASSIFY_MESH_HELPER")
	if addr == "" {
		t.Skip("helper process only")
	}
	_ = http.ListenAndServe(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "far") }))
}
