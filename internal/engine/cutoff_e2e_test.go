package engine

import (
	"context"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// Passify ends in the middle of an operation: at its next start the version
// that worked serves, and nothing else is left.
func TestE2ECutOff(t *testing.T) {
	image(t, "postgres:16-alpine")
	ctx := context.Background()
	dir := t.TempDir()
	b := openBench(t, dir, "cutoff")
	s := b.deploy("db", pgService("app", "16-alpine", ""))
	good := b.e.Live(s.ID)

	// again starts Passify anew after an operation of a kind was cut off.
	again := func(kind string) *upgradeBench {
		t.Helper()
		if _, _, err := b.e.st.InsertOp(ctx, store.Operation{ID: store.NewID("op"), ServiceID: s.ID, Kind: kind, State: "running", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}, ""); err != nil {
			t.Fatal(err)
		}
		n := openBench(t, dir, "cutoff")
		if err := n.e.discoverLive(ctx); err != nil {
			t.Fatal(err)
		}
		if got := n.e.Live(s.ID); got != good {
			t.Errorf("after a %s: %s is live, not %s", kind, got, good)
		}
		if got := n.e.CutOff(ctx); !slices.Equal(got, []string{s.ID}) {
			t.Fatalf("after a %s: cut off %v", kind, got)
		}
		return n
	}
	clean := func(n *upgradeBench, running bool) {
		t.Helper()
		n.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return n.e.CleanUp(ctx, rep, s.ID) })
		if got := docker(t, "ps", "-a", "--filter", "label="+LabelService+"="+s.ID, "--format", "{{.Names}}"); got != good {
			t.Errorf("containers: %q, not only %s", got, good)
		}
		if got := docker(t, "inspect", "-f", "{{.State.Running}}", good); got != strconv.FormatBool(running) {
			t.Errorf("running %s, want %v", got, running)
		}
		if got := n.e.CutOff(ctx); len(got) != 0 {
			t.Errorf("still cut off: %v", got)
		}
	}
	// other is a newer container of the service.
	other := func(rev int) {
		t.Helper()
		docker(t, "run", "-d", "--name", "cutoff-new-"+strconv.Itoa(rev), "--label", LabelService+"="+s.ID, "--label", LabelProject+"=cutoff",
			"--label", LabelRevision+"="+strconv.Itoa(rev), "--entrypoint", "sleep", "postgres:16-alpine", "1000")
	}

	// During the health check of a version that never got healthy, saved as
	// a new revision or not.
	docker(t, "stop", "-t", "5", good)
	other(s.Revision + 1)
	clean(again("deploy"), true)
	docker(t, "stop", "-t", "5", good)
	other(s.Revision)
	clean(again("deploy"), true)

	// Between the old container and the new one.
	docker(t, "stop", "-t", "5", good)
	clean(again("deploy"), true)

	// A stop that only noted what it was about to do.
	if err := b.e.st.SetDesired(ctx, s.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	n := again("stop")
	clean(n, false)

	// And the service can be started after all that.
	s = n.service(s.ID)
	// (There is no proxy here to load the routes into, which it says.)
	_, log := n.op(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return n.e.Start(ctx, rep, s, s.Spec) })
	if s = n.service(s.ID); s.Desired != "running" || !strings.Contains(log, "healthy (container") {
		t.Errorf("desired %s\n%s", s.Desired, log)
	}
}

// A sync of the routes leaves a stack on its network alone, and brings one
// back that lost its network.
func TestE2EStackKeepsItsNetwork(t *testing.T) {
	image(t, "nginx:alpine")
	ctx := context.Background()
	b := openBench(t, t.TempDir(), "stacknet")
	s, err := b.e.st.CreateService(ctx, b.env.ID, "web", "test", &spec.Service{Kind: spec.KindCompose,
		Compose: &spec.Compose{Inline: "services:\n  front:\n    image: nginx:alpine\n  side:\n    image: nginx:alpine\n"},
		Domains: []spec.Domain{{Host: "stacknet.test", Port: 80, Target: "front"}}})
	if err != nil {
		t.Fatal(err)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
	s = b.service(s.ID)
	t.Cleanup(func() {
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return b.e.Remove(ctx, rep, s, s.Spec, true, false)
		})
	})
	net := envNetwork(s.EnvID)
	at := func() string {
		return docker(t, "inspect", "-f", `{{with index .NetworkSettings.Networks "`+net+`"}}{{.EndpointID}} {{.Aliases}}{{end}}`, "stacknet-production-web-front-1")
	}
	was := at()
	b.e.syncEdge(ctx, []store.Service{s})
	if now := at(); was == "" || now != was {
		t.Errorf("a sync moved it from %q to %q", was, now)
	}
	docker(t, "network", "disconnect", net, "stacknet-production-web-front-1")
	b.e.syncEdge(ctx, []store.Service{s})
	now := at()
	for _, a := range []string{composeAlias(s.ID, "front"), "web-front", " front"} {
		if !strings.Contains(strings.ReplaceAll(now, "[", " "), a) {
			t.Errorf("back on its network without %s: %q", a, now)
		}
	}
}

// Compose ends in the middle of replacing a container: the old one runs
// again, never both on the same data.
func TestE2EStackCutOff(t *testing.T) {
	image(t, "nginx:alpine")
	b := openBench(t, t.TempDir(), "stackcut")
	s, err := b.e.st.CreateService(context.Background(), b.env.ID, "web", "test", &spec.Service{Kind: spec.KindCompose,
		Compose: &spec.Compose{Inline: "services:\n  db:\n    image: nginx:alpine\n    volumes: [\"data:/data\"]\n  side:\n    image: nginx:alpine\n  once:\n    image: nginx:alpine\n    command: [\"true\"]\nvolumes:\n  data: {}\n"}})
	if err != nil {
		t.Fatal(err)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
	s = b.service(s.ID)
	t.Cleanup(func() {
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return b.e.Remove(ctx, rep, s, s.Spec, true, false)
		})
	})
	db, side, once := "stackcut-production-web-db-1", "stackcut-production-web-side-1", "stackcut-production-web-once-1"
	docker(t, "wait", once)
	ran := docker(t, "inspect", "-f", "{{.State.StartedAt}}", once)
	cleanUp := func() {
		t.Helper()
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.CleanUp(ctx, rep, s.ID) })
	}
	up := func(name string) string { return docker(t, "inspect", "-f", "{{.State.Running}}", name) }

	docker(t, "create", "--name", "stackcut-new_db", "--label", LabelService+"="+s.ID, "--label", LabelKind+"=compose", "--label", LabelProject+"=stackcut",
		"--label", "com.docker.compose.project="+composeProject(s), "--label", composeServiceLabel+"=db", "nginx:alpine")
	docker(t, "stop", db)
	cleanUp()
	if left := docker(t, "ps", "-aq", "--filter", "name=stackcut-new_db"); left != "" {
		t.Error("the replacement is still there")
	}
	if up(db) != "true" || up(side) != "true" {
		t.Errorf("db runs %s, side runs %s", up(db), up(side))
	}
	if now := docker(t, "inspect", "-f", "{{.State.StartedAt}}", once); now != ran {
		t.Error("a container that had done its work ran again")
	}

	// A stop that got half way.
	docker(t, "stop", side)
	if err := b.e.st.SetDesired(context.Background(), s.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	cleanUp()
	if up(db) != "false" || up(side) != "false" {
		t.Errorf("db runs %s, side runs %s after a stop", up(db), up(side))
	}
}

// A clean up that doesn't know which container serves touches none.
func TestE2ECleanUpKnowsNothing(t *testing.T) {
	image(t, "nginx:alpine")
	b := openBench(t, t.TempDir(), "cutblind")
	ctx := context.Background()
	s, err := b.e.st.CreateService(ctx, b.env.ID, "web", "test", &spec.Service{Kind: spec.KindApp, Image: "nginx:alpine"})
	if err != nil {
		t.Fatal(err)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) })
	good := b.e.Live(s.ID)
	// As right after a start, for a service on another server.
	b.e.mu.Lock()
	delete(b.e.live, s.ID)
	b.e.mu.Unlock()
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.CleanUp(ctx, rep, s.ID) })
	if got := docker(t, "inspect", "-f", "{{.State.Running}}", good); got != "true" || b.e.Live(s.ID) != good {
		t.Errorf("running %s, live %q", got, b.e.Live(s.ID))
	}
}
