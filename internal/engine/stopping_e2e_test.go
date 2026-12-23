package engine

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// deaf is a service with data whose program ignores being asked to exit, so
// that every stop takes its whole grace.
func (b *upgradeBench) deaf(name string) store.Service {
	b.Helper()
	image(b.T, "alpine:3")
	ctx := context.Background()
	sp := &spec.Service{Kind: spec.KindApp, Image: "alpine:3", Command: []string{"sleep", "1000"}, StopGrace: 4,
		Volumes: []spec.Volume{{Name: "d", Target: "/d"}}}
	sp.Normalize(name)
	s, err := b.e.st.CreateService(ctx, b.env.ID, name, "test", sp)
	if err != nil {
		b.Fatal(err)
	}
	// (There is no proxy here to load the routes into.)
	b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, sp, 1) })
	return b.service(s.ID)
}

// staysUp fails when a container isn't up now or goes down in a while.
func staysUp(t *testing.T, name string) {
	t.Helper()
	for range 12 {
		if up := docker(t, "inspect", "-f", "{{.State.Running}}", name); up != "true" {
			t.Errorf("%s is down", name)
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// Passify ends while Docker stops a container for it. Docker goes on, and
// the clean up at the next start must not take it for one that serves.
func TestE2ECutOffWhileStopping(t *testing.T) {
	dir := t.TempDir()
	b := openBench(t, dir, "stopping")
	s := b.deaf("app")
	live := b.e.Live(s.ID)
	if live == "" {
		t.Fatal("it wasn't deployed")
	}
	stop := exec.Command("docker", "stop", "-t", "4", live)
	if err := stop.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	n := openBench(t, dir, "stopping") // Passify starts again
	if err := n.e.discoverLive(t.Context()); err != nil {
		t.Fatal(err)
	}
	log := n.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return n.e.CleanUp(ctx, rep, s.ID) })
	_ = stop.Wait()
	staysUp(t, live)
	if !strings.Contains(log, "started "+live+" again") {
		t.Error(log)
	}
}

// The same for a stack.
func TestE2EStackCutOffWhileStopping(t *testing.T) {
	image(t, "alpine:3")
	dir := t.TempDir()
	b := openBench(t, dir, "stackstop")
	s := b.stack("web", "services:\n  db:\n    image: alpine:3\n    command: [\"sleep\", \"1000\"]\n    stop_grace_period: 12s\n    volumes: [\"data:/data\"]\nvolumes:\n  data: {}\n")
	db := composeProject(s) + "-db-1"
	stop := exec.Command("docker", "stop", "-t", "12", db)
	if err := stop.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	n := openBench(t, dir, "stackstop")
	n.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return n.e.CleanUp(ctx, rep, s.ID) })
	_ = stop.Wait()
	staysUp(t, db)
}

// A deploy that is cancelled while the old version stops leaves that one
// running.
func TestE2ECancelWhileStopping(t *testing.T) {
	b := openBench(t, t.TempDir(), "stopcancel")
	s := b.deaf("app")
	live := b.e.Live(s.ID)
	time.AfterFunc(2*time.Second, func() {
		if id := b.runner.Busy(s.ID); id != "" {
			b.runner.Cancel(id)
		}
	})
	op, log := b.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, 1) })
	if op.Error != "cancelled" || !strings.Contains(log, "stopping "+live) {
		t.Fatalf("%s %s\n%s", op.State, op.Error, log)
	}
	staysUp(t, live)
}
