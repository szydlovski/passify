package engine

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"passify/internal/spec"
)

// TestE2EFinishedOneShot: a stack whose migration ran and ended well is
// running, not partial. One that failed, or a server that was stopped,
// still counts as missing.
func TestE2EFinishedOneShot(t *testing.T) {
	e := dockerEngine(t)
	image(t, "nginx:alpine")
	const id = "svc_oneshot"
	run := func(name, restart string, cmd ...string) {
		t.Helper()
		args := append([]string{"run", "-d", "--name", "pfy-oneshot-" + name, "--restart", restart,
			"--label", LabelService + "=" + id, "--label", LabelKind + "=" + string(spec.KindCompose), "nginx:alpine"}, cmd...)
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "pfy-oneshot-"+name).Run() })
	}
	want := func(when, state string, running, total int) {
		t.Helper()
		// Docker lists a container as running for a moment after it exited.
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			all, err := e.Statuses(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			st := all[id]
			if st.State == state && st.Running == running && st.Total == total {
				return
			}
			if time.Now().After(end) {
				t.Errorf("%s: %+v, want %s %d/%d", when, st, state, running, total)
				return
			}
		}
	}
	wait := func(name string) {
		t.Helper()
		if out, err := exec.Command("docker", "wait", "pfy-oneshot-"+name).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, strings.TrimSpace(string(out)))
		}
	}
	run("migrate", "no", "true")
	wait("migrate")
	want("only finished work", "stopped", 0, 1)
	run("web", "unless-stopped")
	want("migrated", "running", 1, 1)
	run("worker", "unless-stopped", "sh", "-c", "trap 'exit 0' TERM; while :; do sleep 0.1; done")
	want("two servers", "running", 2, 2)
	if out, err := exec.Command("docker", "stop", "pfy-oneshot-worker").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	want("one stopped by hand", "partial", 1, 2)
	_ = exec.Command("docker", "start", "pfy-oneshot-worker").Run()
	run("broken", "no", "false")
	wait("broken")
	want("failed migration", "partial", 2, 3)
}
