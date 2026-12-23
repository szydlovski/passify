package engine

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
)

// watchPulls calls pull before Docker is asked for an image.
type watchPulls struct {
	http.Transport
	pull func()
}

func (w *watchPulls) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/images/create") {
		w.pull()
	}
	return w.Transport.RoundTrip(r)
}

// Six versions go to another server; the cleanup keeps the running one and
// two to roll back to in the registry, frees the rest, and leaves a
// registry that still takes and serves images.
func TestE2ERegistryCleanup(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if exec.Command("docker", "container", "inspect", registryName).Run() == nil {
		t.Skip("a passify-registry already runs on this Docker; not touching it")
	}
	image(t, RegistryImage)
	image(t, volumeHelperImage)
	fleet := &flakyFleet{oneDockerFleet: oneDockerFleet{dc: e.docker, relays: map[string][]mesh.Relay{}}}
	e.SetFleet(fleet)
	st := e.st
	p, err := st.CreateProject(ctx, "shipping")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	if _, err := st.CreateServer(ctx, "node2", "hash-node2"); err != nil {
		t.Fatal(err)
	}
	sp := &spec.Service{Kind: spec.KindApp, Server: "node2", Image: "unused", Command: []string{"sleep", "600"}, Init: true}
	sp.Upgrade()
	s, err := st.CreateService(ctx, envs[0].ID, "web", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	repo := imageRepo(s)
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %s", strings.Join(args, " "), out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+LabelProject+"=shipping").Output()
		for _, id := range append(strings.Fields(string(out)), registryName, registryCleanName) {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
		for r := 1; r <= 7; r++ {
			_ = exec.Command("docker", "rmi", "-f", fmt.Sprintf("%s:r%d", repo, r), registryRef(fmt.Sprintf("%s:r%d", repo, r))).Run()
		}
		_ = exec.Command("docker", "volume", "rm", "passify_registry").Run()
		_ = exec.Command("docker", "network", "rm", envNetwork(envs[0].ID)).Run()
	})
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	build := func(r int, base string, content string) {
		t.Helper()
		cmd := exec.Command("docker", "build", "-q", "-t", fmt.Sprintf("%s:r%d", repo, r), "-")
		cmd.Stdin = strings.NewReader("FROM " + base + "\nRUN head -c 3000000 /dev/zero | tr '\\0' '" + content + "' > /big && date > /when\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %s", out)
		}
	}
	deploy := func(r int) {
		t.Helper()
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return e.Deploy(WithReuse(ctx, fmt.Sprintf("%s:r%d", repo, r)), rep, s, sp, 1)
		})
	}
	for r := 1; r <= 6; r++ {
		build(r, volumeHelperImage, fmt.Sprint(r))
		deploy(r)
	}
	// Its layers are swept with r1; a later image with the same ones must
	// arrive whole all the same.
	docker("tag", repo+":r1", "keep-r1")
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", "keep-r1").Run() })

	rep, err := e.PruneImages(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) > 0 || rep.RegistryRemoved < 3 || rep.RegistryReclaimed == 0 {
		t.Errorf("cleanup: %+v", rep)
	}
	have, err := registryTags(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(have[repo], ","); got != "r4,r5,r6" && len(have[repo]) != 3 {
		t.Errorf("the registry holds %s", got)
	}

	// Roll back to an image that only the registry has.
	r5 := fmt.Sprintf("%s:r5", repo)
	docker("rmi", "-f", r5, registryRef(r5))
	deploy(5)
	if img := docker("inspect", "-f", "{{.Config.Image}}", e.Live(s.ID)); img != registryRef(r5) {
		t.Errorf("runs %s", img)
	}

	docker("tag", "keep-r1", repo+":r7")
	deploy(7)
	r7 := registryRef(repo + ":r7")
	docker("rm", "-f", e.Live(s.ID))
	docker("rmi", "-f", repo+":r7", r7, "keep-r1")
	docker("pull", "-q", r7)

	// A cleanup that died on the way: the registry comes back by itself.
	docker("stop", "-t", "1", registryName)
	docker("run", "-d", "--name", registryCleanName, volumeHelperImage, "sleep", "600")
	deploy(6)
	if exec.Command("docker", "container", "inspect", registryCleanName).Run() == nil {
		t.Error("the unfinished cleanup still runs next to the registry")
	}

	// While a cleanup has the registry, a deploy waits before it sends its
	// image there.
	r6 := repo + ":r6"
	docker("rmi", "-f", registryRef(r6))
	e.shipMu.Lock()
	op, err := runner.Start(ctx, ops.Request{ServiceID: s.ID, Kind: "deploy"}, func(ctx context.Context, rep *ops.Reporter) error {
		return e.Deploy(WithReuse(ctx, r6), rep, s, sp, 1)
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if lines, _ := st.Logs(ctx, op.ID, 0); len(lines) == 0 || lines[len(lines)-1].Line != "waiting for the image cleanup" {
		t.Errorf("a deploy during the cleanup: %+v", lines)
	}
	e.shipMu.Unlock()
	runner.Wait()
	if op, _ = st.Op(ctx, op.ID); op.State != "succeeded" {
		t.Fatalf("the deploy after the cleanup: %s", op.Error)
	}

	// And a cleanup waits for an image that is on its way, until the server
	// has it.
	docker("rmi", "-f", registryRef(r6))
	pulls := 0
	fleet.dc, err = client.New(client.FromEnv, client.WithHTTPClient(&http.Client{Transport: &watchPulls{
		Transport: http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
		}},
		pull: func() {
			pulls++
			if e.shipMu.TryLock() {
				e.shipMu.Unlock()
				t.Error("a cleanup could begin while a server pulls its image")
			}
		},
	}}))
	if err != nil {
		t.Fatal(err)
	}
	deploy(6)
	if pulls == 0 {
		t.Error("the server pulled nothing")
	}
	if !e.shipMu.TryLock() {
		t.Fatal("cleanups still wait although the image has arrived")
	}
	e.shipMu.Unlock()
	fleet.dc = e.docker

	// The image a server runs stays in the registry while that server is
	// away, also when nothing here has it any more.
	docker("rmi", "-f", r6, registryRef(r6))
	fleet.down.Store(true)
	if rep, err := e.PruneImages(ctx, 2); err != nil {
		t.Fatal(err)
	} else if len(rep.Errors) > 0 {
		t.Errorf("cleanup: %+v", rep)
	}
	if !registryHas(ctx, registryRef(r6)) {
		t.Error("the image that runs on a server out of reach is gone from the registry")
	}
}
