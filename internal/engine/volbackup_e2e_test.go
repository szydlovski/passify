package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/secret"
)

// otherDocker is a second server with a Docker of its own.
type otherDocker struct {
	*oneDockerFleet
	host string
}

func (f *otherDocker) DockerEnv(context.Context, string) ([]string, error) {
	return append(os.Environ(), "DOCKER_HOST="+f.host), nil
}

func startOtherDocker(t *testing.T) *otherDocker {
	t.Helper()
	const img = "docker:29-dind"
	image(t, img)
	name := "passify-test-" + strings.ToLower(secret.Token(6))
	if out, err := exec.Command("docker", "run", "-d", "--privileged", "--name", name, "-e", "DOCKER_TLS_CERTDIR=", img).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	ip, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	f := &otherDocker{&oneDockerFleet{}, "tcp://" + strings.TrimSpace(string(ip)) + ":2375"}
	if f.dc, err = client.New(client.WithHost(f.host)); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if exec.Command("docker", "-H", f.host, "info").Run() == nil {
			break
		}
		if i > 60 {
			t.Fatal("the second Docker doesn't start")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if out, err := exec.Command("sh", "-c", "docker save "+volumeHelperImage+" | docker -H "+f.host+" load").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return f
}

// A service's volume is read and written on the service's own server, also
// when its name says nothing and the main server has one of the same name.
func TestDrillVolumeElsewhere(t *testing.T) {
	e := dockerEngine(t)
	image(t, volumeHelperImage)
	other := startOtherDocker(t)
	e.SetFleet(other)
	ctx := context.Background()
	srv, err := e.st.CreateServer(ctx, "node2", "hash-node2")
	if err != nil {
		t.Fatal(err)
	}
	e.setPlaced("svc_there", srv.ID)

	vol := "test-" + strings.ToLower(secret.Token(6)) // an external volume, or one of a stack
	on := func(host, script string) string {
		t.Helper()
		out, err := exec.Command("docker", "-H", host, "run", "--rm", "--network", "none", "-v", vol+":/v", volumeHelperImage, "sh", "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	here := e.docker.DaemonHost()
	t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", vol).Run() })
	on(other.host, "echo precious > /v/a")

	var dump bytes.Buffer
	if err := e.DumpVolume(ctx, "svc_there", vol, &dump); err != nil {
		t.Fatal(err)
	}
	if exec.Command("docker", "volume", "inspect", vol).Run() == nil {
		t.Fatal("the backup made a volume on the main server")
	}
	if err := e.DumpVolume(ctx, "svc_here", vol, &bytes.Buffer{}); !errors.Is(err, errNoVolume) {
		t.Fatalf("a volume that isn't there: %v", err)
	}
	on(here, "echo mine > /v/main")
	on(other.host, "echo changed > /v/a; echo new > /v/b")
	if err := e.RestoreVolume(ctx, "svc_there", vol, bytes.NewReader(dump.Bytes())); err != nil {
		t.Fatal(err)
	}
	if got := on(other.host, "cat /v/*"); got != "precious" {
		t.Errorf("restored: %q", got)
	}
	if got := on(here, "cat /v/*"); got != "mine" {
		t.Errorf("the main server's volume: %q", got)
	}

	// An archive without files empties nothing.
	var empty bytes.Buffer
	gz := gzip.NewWriter(&empty)
	tw := tar.NewWriter(gz)
	if err := errors.Join(tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}), tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	if err := e.RestoreVolume(ctx, "svc_there", vol, &empty); err == nil || !strings.Contains(err.Error(), "no files") {
		t.Errorf("empty archive: %v", err)
	}
	if got := on(other.host, "cat /v/*"); got != "precious" {
		t.Errorf("after an empty archive: %q", got)
	}
}
