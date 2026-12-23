package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"passify/internal/ops"
	"passify/internal/spec"
)

// TestE2EStackWritesToItsFolder: a stack may write to a folder next to its
// compose file, but not to that file, also not one an older version of
// Passify started like that.
func TestE2EStackWritesToItsFolder(t *testing.T) {
	image(t, "nginx:alpine")
	b := openBench(t, t.TempDir(), "ownfiles")
	ctx := context.Background()
	file := func(mount string) string {
		return `services:
  web:
    image: ${IMAGE:-nginx:alpine}
    env_file: [.env]
    environment: {PRICE: "5$$", HERE: "${NAME}"}
    command: ["sh", "-c", "echo $$NAME > /work/${NAME}; exec nginx -g 'daemon off;'"]
    healthcheck: {test: ["CMD-SHELL", "test -n \"$$NAME\""], interval: 1s}
    volumes: ["` + mount + `:/work", "logs:/logs"]
    ports: ["127.0.0.1::80"]
  side:
    image: nginx:alpine
    depends_on: {web: {condition: service_healthy}}
volumes:
  logs: {}
`
	}
	sp := &spec.Service{Kind: spec.KindCompose, Env: map[string]string{"NAME": "a$b c"}, Compose: &spec.Compose{Inline: file("./"), Host: true}}
	s, err := b.e.st.CreateService(ctx, b.env.ID, "web", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	deploy := func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) }
	change := func(sp spec.Service, c spec.Compose) {
		t.Helper()
		sp.Compose = &c
		if s, err = b.e.st.UpdateSpec(ctx, s.ID, s.Revision, "test", &sp); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(want string) {
		t.Helper()
		if op, _ := b.op(s.ID, deploy); !strings.Contains(op.Error, want) {
			t.Fatalf("deploy: %q, want %q", op.Error, want)
		}
	}
	b.must(s.ID, deploy)
	t.Cleanup(func() {
		// The containers' files are root's, and the tests may not be.
		docker(t, "run", "--rm", "-v", b.e.composeRoot(s)+":/own", "nginx:alpine", "sh", "-c", "chmod -R a+rwX /own")
		b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error {
			return b.e.Remove(ctx, rep, s, s.Spec, true, false)
		})
	})
	web := composeProject(s) + "-web-1"
	started := func() string { return docker(t, "inspect", "-f", "{{.State.StartedAt}} {{.State.Running}}", web) }
	root := b.e.composeRoot(s)

	// Host access goes: what runs can still write everywhere.
	change(*sp, spec.Compose{Inline: file("./data")})
	refused("the running stack can write to the folder of the compose file")
	before := started()
	if err := os.WriteFile(filepath.Join(root, "docker-compose.yml"), []byte("not a compose file"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.composeRun(ctx, rep, s, "restart") })
	if now := started(); now == before || !strings.HasSuffix(now, "true") {
		t.Errorf("restart: %s, was %s", now, before)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.composeRun(ctx, rep, s, "stop") })
	change(*sp, spec.Compose{Inline: file("./")})
	refused("writable bind mount")
	change(*sp, spec.Compose{Inline: file("./data")})
	b.must(s.ID, deploy)

	if got := docker(t, "exec", web, "sh", "-c", `echo "$PRICE|$HERE|$NAME"; ls /work`); !strings.HasPrefix(got, "5$|a$b c|a$b c\n") {
		t.Errorf("in the container: %q", got)
	}
	if docker(t, "inspect", "-f", "{{.State.Running}}", composeProject(s)+"-side-1") != "true" {
		t.Error("side doesn't run")
	}
	// What was checked is what later commands read.
	if err := os.WriteFile(filepath.Join(root, "docker-compose.yml"), []byte("not a compose file"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.composeRun(ctx, rep, s, "restart") })
	b.must(s.ID, deploy) // and again over itself
}

// TestE2EStackLinkOnAnotherServer: a link the stack left in its folder on
// another server isn't followed by a later mount. The main server has no copy
// of it.
func TestE2EStackLinkOnAnotherServer(t *testing.T) {
	b, f, _ := cutBench(t, "farlink", "nginx:alpine")
	file := func(mount string) *spec.Compose {
		return &spec.Compose{Inline: "services:\n  web:\n    image: nginx:alpine\n    volumes: [\"" + mount + "\"]\n"}
	}
	s := b.create("web", &spec.Service{Kind: spec.KindCompose, Server: "node2", Compose: file("./data:/data")})
	deploy := func(ctx context.Context, rep *ops.Reporter) error { return b.e.Deploy(ctx, rep, s, s.Spec, s.Revision) }
	b.must(s.ID, deploy)
	web := composeProject(s) + "-web-1"
	f.there("exec", web, "sh", "-c", "ln -s /etc /data/x; ln -s /etc '/data/d$l'; ln -s /etc/hostname /data/h; mkdir -p /data/real/sub; echo mine > /data/real/sub/f")
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.composeRun(ctx, rep, s, "stop") })

	const more = "services:\n  web:\n    image: nginx:alpine\n    %[1]s: [c]\n%[1]s:\n  c: {file: ./data/h}\n"
	for _, c := range []*spec.Compose{file("./data/x:/host:ro"), file("./data/x/ssl:/host"), file("./data/d$$l:/host"),
		{Inline: fmt.Sprintf(more, "secrets")}, {Inline: fmt.Sprintf(more, "configs")}} {
		mount := c.Inline
		s = b.save(s, &spec.Service{Kind: spec.KindCompose, Server: "node2", Compose: c})
		if op, _ := b.op(s.ID, deploy); !strings.Contains(op.Error, "leads through a link in its folder on node2") {
			t.Fatalf("%s: %q", mount, op.Error)
		}
	}
	// What wrote there is behind a profile now, and must not come back.
	s = b.save(s, &spec.Service{Kind: spec.KindCompose, Server: "node2", Compose: &spec.Compose{Inline: `services:
  web:
    image: nginx:alpine
    profiles: [off]
    volumes: ["./data:/data"]
  site:
    image: nginx:alpine
    volumes: ["./data/real/sub:/host:ro"]
`}})
	b.must(s.ID, deploy)
	b.must(s.ID, func(ctx context.Context, rep *ops.Reporter) error { return b.e.composeRun(ctx, rep, s, "restart") })
	if got := f.ps(s.ID, "-a"); len(got) != 1 {
		t.Errorf("containers %v", got)
	}
	web = composeProject(s) + "-site-1"
	if got := f.there("exec", web, "cat", "/host/f"); got != "mine" {
		t.Errorf("an ordinary folder: %q", got)
	}
}
