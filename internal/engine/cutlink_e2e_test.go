package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// cutFleet is one other server with a Docker of its own (docker:29-dind) and
// a link that can be cut in the middle of anything.
type cutFleet struct {
	*testing.T
	box, host string
	dc        *client.Client
	mu        sync.Mutex
	down      bool
	conns     []net.Conn
}

func (f *cutFleet) Active(context.Context) bool { return true }
func (f *cutFleet) Docker(context.Context, string) (*client.Client, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("node2 is out of reach")
	}
	return f.dc, nil
}
func (f *cutFleet) DockerEnv(context.Context, string) ([]string, error) {
	return []string{"DOCKER_HOST=tcp://" + f.host}, nil
}
func (f *cutFleet) Probe(context.Context, string, string) (int, error) { return 0, errors.New("no") }
func (f *cutFleet) SetState(context.Context, string, []string, []mesh.Relay, mesh.EgressPolicy) error {
	return nil
}

func (f *cutFleet) cut(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
	for _, c := range f.conns {
		_ = c.Close()
	}
	f.conns = nil
}

// there runs docker on the other server, past the link.
func (f *cutFleet) there(args ...string) string {
	f.Helper()
	return docker(f.T, append([]string{"exec", f.box, "docker"}, args...)...)
}

// ps lists a service's containers there: name and state, sorted.
func (f *cutFleet) ps(id string, more ...string) []string {
	f.Helper()
	out := strings.Fields(f.there(append([]string{"ps", "--filter", "label=" + LabelService + "=" + id, "--format", "{{.Names}}"}, more...)...))
	slices.Sort(out)
	return out
}

// cutBench is an upgradeBench with a second server, node2.
func cutBench(t *testing.T, project string, images ...string) (*upgradeBench, *cutFleet, string) {
	t.Helper()
	b := openBench(t, t.TempDir(), project)
	image(t, "docker:29-dind")
	f := &cutFleet{T: t, box: project + "-node2"}
	docker(t, "run", "-d", "--privileged", "--name", f.box, "-e", "DOCKER_TLS_CERTDIR=", "docker:29-dind")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", f.box).Run() })
	f.host = docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", f.box) + ":2375"
	dc, err := client.New(client.WithHost("tcp://"+f.host), client.WithDialContext(func(ctx context.Context, _, _ string) (net.Conn, error) {
		f.mu.Lock()
		down := f.down
		f.mu.Unlock()
		if down {
			return nil, errors.New("node2 is out of reach")
		}
		c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", f.host)
		if err == nil {
			f.mu.Lock()
			f.conns = append(f.conns, c)
			f.mu.Unlock()
		}
		return c, err
	}))
	if err != nil {
		t.Fatal(err)
	}
	f.dc = dc
	for i := 0; ; i++ {
		if _, err := dc.Ping(t.Context(), client.PingOptions{}); err == nil {
			break
		} else if i > 150 {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, img := range append(images, volumeHelperImage) {
		image(t, img)
		save, load := exec.Command("docker", "save", img), exec.Command("docker", "exec", "-i", f.box, "docker", "load", "-q")
		r, w := io.Pipe()
		save.Stdout, load.Stdin = w, r
		if err := load.Start(); err != nil {
			t.Fatal(err)
		}
		err := save.Run()
		w.Close()
		if err = errors.Join(err, load.Wait()); err != nil {
			t.Fatal(err)
		}
	}
	b.e.SetFleet(f)
	srv, err := b.e.st.CreateServer(t.Context(), "node2", "hash-node2")
	if err != nil {
		t.Fatal(err)
	}
	return b, f, srv.ID
}

// save stores sp as a service's next settings.
func (b *upgradeBench) save(s store.Service, sp *spec.Service) store.Service {
	b.Helper()
	s = b.service(s.ID)
	sp.Normalize(s.Name)
	s, err := b.e.st.UpdateSpec(context.Background(), s.ID, s.Revision, "test", sp)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func (b *upgradeBench) create(name string, sp *spec.Service) store.Service {
	b.Helper()
	sp.Normalize(name)
	s, err := b.e.st.CreateService(context.Background(), b.env.ID, name, "test", sp)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func (b *upgradeBench) deploying(s store.Service) ops.Job {
	return func(ctx context.Context, rep *ops.Reporter) error {
		return b.e.Deploy(ctx, rep, s, cloneSpec(s.Spec), s.Revision)
	}
}

// cutDuring deploys s and cuts the link once the log has a line that starts
// with at.
func (b *upgradeBench) cutDuring(f *cutFleet, s store.Service, at string) {
	b.Helper()
	op, err := b.runner.Start(context.Background(), ops.Request{ServiceID: s.ID, Kind: "deploy"}, b.deploying(s))
	if err != nil {
		b.Fatal(err)
	}
	for seen := false; !seen; time.Sleep(20 * time.Millisecond) {
		lines, _ := b.e.st.Logs(context.Background(), op.ID, 0)
		for _, l := range lines {
			seen = seen || strings.HasPrefix(l.Line, at)
		}
		if b.runner.Busy(s.ID) == "" {
			b.Fatal("the deploy ended before the link was cut")
		}
	}
	f.cut(true)
	b.runner.Wait()
	if op, _ = b.e.st.Op(context.Background(), op.ID); op.State != "failed" {
		b.Fatalf("deploy without a link: %s", op.State)
	}
}

// The link drops while a new container of a service with data starts on
// another server, so that two are left there. Whatever is done next, one of
// them runs at a time.
func TestE2ECutLinkLeavesOneOnTheData(t *testing.T) {
	b, f, _ := cutBench(t, "cutdata", "alpine:3")
	ctx := context.Background()
	sp := func(v string) *spec.Service {
		return &spec.Service{Kind: spec.KindApp, Image: "alpine:3", Server: "node2", Init: true, StopGrace: 2,
			// Says so when another one is at work on the volume.
			Command: []string{"sh", "-c", `trap 'rmdir /d/lock; exit 0' TERM; mkdir /d/lock || echo two >> /d/two; while :; do sleep 0.1; done`},
			Env:     map[string]string{"V": v}, Volumes: []spec.Volume{{Name: "d", Target: "/d"}},
			Health: &spec.Health{StableFor: 4}}
	}
	s := b.create("worker", sp("1"))
	b.must(s.ID, b.deploying(s))
	start := func() ops.Job {
		return func(ctx context.Context, rep *ops.Reporter) error {
			err := b.e.Start(ctx, rep, b.service(s.ID), b.service(s.ID).Spec)
			if err != nil && strings.HasPrefix(err.Error(), "caddy admin") {
				return nil // no proxy here
			}
			return err
		}
	}
	for i, next := range []struct {
		name string
		job  func() ops.Job
	}{
		{"start", start},
		{"restart", func() ops.Job {
			return func(ctx context.Context, rep *ops.Reporter) error {
				return b.e.Restart(ctx, rep, b.service(s.ID), b.service(s.ID).Spec)
			}
		}},
		{"deploy", func() ops.Job { return b.deploying(b.service(s.ID)) }},
		{"clean up", func() ops.Job {
			if got := b.e.CutOff(ctx); !slices.Equal(got, []string{s.ID}) {
				t.Errorf("to be put right: %v", got)
			}
			return func(ctx context.Context, rep *ops.Reporter) error { return b.e.CleanUp(ctx, rep, s.ID) }
		}},
	} {
		s = b.save(s, sp(strings.Repeat("x", i+2)))
		b.cutDuring(f, s, "running; waiting")
		if up := f.ps(s.ID, "-a"); len(up) < 2 {
			t.Fatalf("%s: the cut link left %v", next.name, up)
		}
		if got := b.e.CutOff(ctx); len(got) != 0 {
			t.Errorf("%s: to be put right without a link: %v", next.name, got)
		}
		f.cut(false)
		b.must(s.ID, next.job())
		if up := f.ps(s.ID); len(up) != 1 || up[0] != b.e.Live(s.ID) {
			t.Errorf("after %s: %v run, live is %s", next.name, up, b.e.Live(s.ID))
		}
		if out := f.there("exec", b.e.Live(s.ID), "sh", "-c", "cat /d/two 2>/dev/null; rm -f /d/two"); out != "" {
			t.Errorf("%s: two ran on the volume", next.name)
		}
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.CleanUp(ctx, rep, s.ID) })
	if got := b.e.CutOff(ctx); len(got) != 0 {
		t.Errorf("still to be put right: %v", got)
	}
}

// A service that fails to start on another server leaves nothing running
// there, also when the link drops before it can be removed, and other
// services keep finding it where it runs.
func TestE2EFailedMoveLeavesNothing(t *testing.T) {
	b, f, node2 := cutBench(t, "cutmove", "alpine:3")
	image(t, "alpine:3")
	ctx := context.Background()
	live := func(s store.Service, server string) {
		t.Helper()
		if got := b.e.Placement(s.ID); got != server {
			t.Errorf("%s runs on %q", s.Name, got)
		}
		if up := docker(t, "ps", "-q", "--filter", "label="+LabelService+"="+s.ID); up == "" {
			t.Errorf("%s doesn't run on main any more", s.Name)
		}
	}
	stack := func(server, check string) *spec.Service {
		return &spec.Service{Kind: spec.KindCompose, Server: server, Compose: &spec.Compose{Inline: `services:
  worker:
    image: alpine:3
    init: true
    command: [sleep, "1000"]
  db:
    image: alpine:3
    init: true
    command: [sleep, "1000"]
    healthcheck: {test: [CMD, "` + check + `"], interval: 1s, retries: 2}
  web:
    image: alpine:3
    init: true
    command: [sleep, "1000"]
    depends_on: {db: {condition: service_healthy}}
`}}
	}
	k := b.create("stack", stack("", "true"))
	b.must(k.ID, b.deploying(k))
	k = b.save(k, stack("node2", "false"))
	if op, log := b.op(k.ID, b.deploying(k)); op.State != "failed" {
		t.Fatalf("a stack that is never healthy: %s\n%s", op.State, log)
	}
	if left := f.ps(k.ID, "-a"); len(left) != 0 {
		t.Errorf("the stack left %v on node2", left)
	}
	live(k, "")

	// Never deployed before: the next try is on main.
	n := b.create("new", stack("node2", "false"))
	if op, _ := b.op(n.ID, b.deploying(n)); op.State != "failed" {
		t.Fatal(op.State)
	}
	n = b.save(n, stack("", "true"))
	b.must(n.ID, b.deploying(n))
	if left := f.ps(n.ID, "-a"); len(left) != 0 {
		t.Errorf("the new stack left %v on node2", left)
	}

	app := func(server string) *spec.Service {
		return &spec.Service{Kind: spec.KindApp, Image: "alpine:3", Server: server, Init: true, Command: []string{"sleep", "1000"}, Health: &spec.Health{StableFor: 3}}
	}
	// Deployed before there was another server: it has no address.
	a := b.create("app", app(""))
	b.e.SetFleet(nil)
	b.must(a.ID, b.deploying(a))
	b.e.SetFleet(f)
	a = b.save(a, app("node2"))
	b.cutDuring(f, a, "running; waiting")
	live(a, "")
	if left := f.ps(a.ID); len(left) != 1 {
		t.Fatalf("the cut link left %v", left)
	}
	if h := b.e.extraHosts(ctx, k); slices.ContainsFunc(h, func(h string) bool { return strings.HasPrefix(h, "app:") }) {
		t.Errorf("main is told to look for app elsewhere: %v", h)
	}
	f.cut(false)
	b.e.ServerBack(ctx, node2)
	if left := f.ps(a.ID, "-a"); len(left) != 0 {
		t.Errorf("the app left %v on node2", left)
	}
	live(a, "")

	// The same when Passify itself ended while node2 was away.
	f.there("run", "-d", "--name", "stray", "--label", LabelService+"="+a.ID, "alpine:3", "sleep", "1000")
	f.cut(true)
	b.must(a.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.CleanUp(ctx, rep, a.ID) })
	f.cut(false)
	b.e.ServerBack(ctx, node2)
	if left := f.ps(a.ID, "-a"); len(left) != 0 {
		t.Errorf("a cut-off move left %v on node2", left)
	}

	// What waits to be removed is never what serves.
	b.must(a.ID, b.deploying(a))
	if err := b.e.leaveBehind(ctx, leftover(a, a.Spec, node2, false)); err != nil {
		t.Fatal(err)
	}
	b.e.CleanLeftovers(ctx, node2)
	if up := f.ps(a.ID); len(up) != 1 || len(b.e.Leftovers(ctx, node2)) != 0 {
		t.Errorf("after the cleanup %v run, %v wait", up, b.e.Leftovers(ctx, node2))
	}
}
