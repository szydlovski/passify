package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// flakyFleet is oneDockerFleet with a link that can be cut.
type flakyFleet struct {
	oneDockerFleet
	down atomic.Bool
}

func (f *flakyFleet) Docker(ctx context.Context, id string) (*client.Client, error) {
	if f.down.Load() {
		return nil, errors.New("node2 is out of reach")
	}
	return f.oneDockerFleet.Docker(ctx, id)
}

// A stack and an app deleted while their server is out of reach are
// cleaned up there later: exactly what was asked, and never the data of a
// stack that was deployed under the same name since.
func TestE2ELeftovers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	e := dockerEngine(t)
	image(t, "nginx:alpine")
	image(t, volumeHelperImage)
	fleet := &flakyFleet{oneDockerFleet: oneDockerFleet{dc: e.docker, relays: map[string][]mesh.Relay{}}}
	e.SetFleet(fleet)
	st := e.st
	p, err := st.CreateProject(ctx, "leftover")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	srv, err := st.CreateServer(ctx, "node2", "hash-node2")
	if err != nil {
		t.Fatal(err)
	}
	list := func(args ...string) string {
		out, _ := exec.Command("docker", args...).Output()
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		for _, id := range strings.Fields(list("ps", "-aq", "--filter", "label="+LabelProject+"=leftover")) {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
		for _, v := range strings.Fields(list("volume", "ls", "-q", "--filter", "name=leftover-")) {
			_ = exec.Command("docker", "volume", "rm", "-f", v).Run()
		}
		for _, n := range strings.Fields(list("network", "ls", "-q", "--filter", "name=leftover-")) {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
		_ = exec.Command("docker", "network", "rm", envNetwork(envs[0].ID)).Run()
	})
	if err := e.ensureNetwork(ctx, EdgeNetwork); err != nil {
		t.Fatal(err)
	}
	runner := ops.NewRunner(st, ops.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	deployStack := func() store.Service {
		t.Helper()
		sp := &spec.Service{Kind: spec.KindCompose, Server: "node2", Compose: &spec.Compose{
			Inline: "services:\n  web:\n    image: nginx:alpine\n    volumes: [\"data:/data\"]\nvolumes:\n  data:\n"}}
		sp.Upgrade()
		s, err := st.CreateService(ctx, envs[0].ID, "stack", "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error { return e.Deploy(ctx, rep, s, sp, 1) })
		s, _ = st.Service(ctx, s.ID)
		return s
	}
	remove := func(s store.Service, purge bool) {
		t.Helper()
		runOp(t, runner, st, s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			if err := e.Remove(ctx, rep, s, s.Spec, purge, true); err != nil {
				return err
			}
			return st.DeleteService(ctx, s.ID)
		})
	}
	const vol = "leftover-production-stack_data"
	mark := func(text string) {
		t.Helper()
		if out, err := exec.Command("docker", "run", "--rm", "-v", vol+":/d", volumeHelperImage, "sh", "-c", "echo "+text+" > /d/mark").CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	read := func() string {
		return list("run", "--rm", "-v", vol+":/d", volumeHelperImage, "cat", "/d/mark")
	}
	running := func(id string) string { return list("ps", "-aq", "--filter", "label="+LabelService+"="+id) }

	// Deleted with its data while out of reach: all of it goes later.
	first := deployStack()
	mark("first")
	fleet.down.Store(true)
	remove(first, true)
	if running(first.ID) == "" || list("volume", "ls", "-q", "--filter", "name="+vol) == "" {
		t.Fatal("something was removed without a link")
	}
	e.CleanLeftovers(ctx, srv.ID)
	if len(e.Leftovers(ctx, srv.ID)) != 1 {
		t.Fatal("the leftover was forgotten while the server is out of reach")
	}
	fleet.down.Store(false)
	e.CleanLeftovers(ctx, srv.ID)
	if c, v := running(first.ID), list("volume", "ls", "-q", "--filter", "name="+vol); c != "" || v != "" || len(e.Leftovers(ctx, "")) != 0 {
		t.Fatalf("left on the server: containers %q volumes %q", c, v)
	}

	// Again, but a new stack takes the name before the cleanup ran: it
	// starts empty, and its data survives every later cleanup.
	second := deployStack()
	mark("second")
	fleet.down.Store(true)
	remove(second, true)
	fleet.down.Store(false)
	third := deployStack()
	if running(second.ID) != "" {
		t.Error("the deleted stack still runs next to the new one")
	}
	if got := read(); got != "" {
		t.Errorf("the new stack found %q of the deleted one", got)
	}
	mark("third")
	remove(third, false) // its data stays
	e.CleanLeftovers(ctx, srv.ID)
	if got := read(); got != "third" {
		t.Errorf("the kept data is gone (%q)", got)
	}

	// Deleted without its data: the volume stays when the rest is cleaned.
	fourth := deployStack()
	fleet.down.Store(true)
	remove(fourth, false)
	fleet.down.Store(false)
	e.CleanLeftovers(ctx, srv.ID)
	if running(fourth.ID) != "" {
		t.Error("containers left")
	}
	if got := read(); got != "third" {
		t.Errorf("data deleted without being asked (%q)", got)
	}
}
