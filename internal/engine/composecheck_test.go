package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// needComposeCLI skips a test when the docker compose command line isn't
// installed (config needs no daemon).
func needComposeCLI(t *testing.T) {
	t.Helper()
	if exec.Command("docker", "compose", "version").Run() != nil {
		t.Skip("docker compose is not installed")
	}
}

// TestComposeCheckBypasses: every way a compose file can reach the server
// that the deploy-time check once let through (security audit 2026-12-13,
// H1). Each file is checked the way a deploy reads it.
func TestComposeCheckBypasses(t *testing.T) {
	needComposeCLI(t)
	t.Setenv("PASSIFY_TOKEN", "daemon-secret") // passifyd's own environment
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ file, want string }{
		"variable default to host network": {`services:
  a:
    image: alpine
    network_mode: ${NM:-host}
`, "network_mode host"},
		"variable default to host pid": {`services:
  a:
    image: alpine
    pid: ${P:-host}
`, "pid host"},
		"variable default to privileged": {`services:
  a:
    image: alpine
    privileged: ${PRIV:-true}
`, "privileged"},
		"variable source for a short volume": {`services:
  a:
    image: alpine
    volumes:
      - ${SRC:-/}:/host
`, "bind mount /"},
		"named volume that binds a host path": {`services:
  a:
    image: alpine
    volumes:
      - root:/r
volumes:
  root:
    driver: local
    driver_opts: {type: none, o: bind, device: /}
`, "volume root"},
		"another stack's volume by name": {`services:
  a:
    image: alpine
    volumes:
      - other:/v
volumes:
  other:
    external: true
    name: pfy-other_data
`, "volume other"},
		"volumes_from another container": {`services:
  a:
    image: alpine
    volumes_from: [container:passify-caddy]
`, "volumes_from container:passify-caddy"},
		"secret read from a host file": {`services:
  a:
    image: alpine
    secrets: [s]
secrets:
  s:
    file: ` + filepath.Join(outside, "secret") + `
`, "secret s"},
		"config read from a host file": {`services:
  a:
    image: alpine
    configs: [c]
configs:
  c:
    file: ` + filepath.Join(outside, "secret") + `
`, "config c"},
		"env_file outside the checkout": {`services:
  a:
    image: alpine
    env_file: [` + filepath.Join(outside, "secret") + `]
`, "env_file"},
		"another environment's network": {`services:
  a:
    image: alpine
    networks: [n]
networks:
  n:
    external: true
    name: pfy-env_victim
`, "network n"},
		"a network named like another": {`services:
  a:
    image: alpine
    networks: [n]
networks:
  n:
    name: passify-postgres
`, "network n"},
		"a network on the server's own card": {`services:
  a:
    image: alpine
    networks: [n]
networks:
  n:
    driver: macvlan
    driver_opts: {parent: eth0}
`, "network n: driver macvlan"},
		"the default network on the server's own card": {`services:
  a:
    image: alpine
networks:
  default:
    driver: ipvlan
    driver_opts: {parent: eth0}
`, "network default: driver ipvlan"},
		"a network on a bridge of the server": {`services:
  a:
    image: alpine
networks:
  default:
    driver_opts: {com.docker.network.bridge.name: br0}
`, "network default: a bridge by name"},
		"another project's network by mode": {`services:
  a:
    image: alpine
    network_mode: pfy-other_default
`, "network_mode pfy-other_default"},
		"a provider program": {`services:
  a:
    provider: {type: ./tool.sh}
`, "provider"},
		"a privileged start hook": {`services:
  a:
    image: alpine
    post_start: [{command: [id], privileged: true}]
`, "privileged hook"},
		"a privileged stop hook": {`services:
  a:
    image: alpine
    pre_stop: [{command: [id], privileged: true}]
`, "privileged hook"},
		"a public subnet": {`services:
  a:
    image: alpine
networks:
  default:
    ipam: {config: [{subnet: 203.0.113.0/24}]}
`, "subnet 203.0.113.0/24"},
		"the server network's subnet": {`services:
  a:
    image: alpine
networks:
  default:
    ipam: {config: [{subnet: 10.209.4.0/24}]}
`, "subnet 10.209.4.0/24"},
		"a build on the host network": {`services:
  a:
    build:
      context: .
      network: host
`, "build network host"},
		"a privileged build": {`services:
  a:
    build:
      context: .
      privileged: true
`, "build privileged"},
		"a build file elsewhere": {`services:
  a:
    build:
      context: .
      dockerfile: ../Dockerfile
`, "build dockerfile"},
		"a key for the build": {`services:
  a:
    build:
      context: .
      ssh: [default=/root/.ssh/id_ed25519]
`, "build ssh"},
		"a build cache folder": {`services:
  a:
    build:
      context: .
      cache_to: ['type=local,dest=/srv/x']
`, "build cache"},
		"a build cache folder, written oddly": {`services:
  a:
    build:
      context: .
      cache_to: ["dest=/srv/x, Type=local"]
`, "build cache"},
		"an image folder as a build context": {`services:
  a:
    build:
      context: .
      additional_contexts: {z: "oci-layout:///srv/x"}
`, "additional_contexts z"},
		"build context outside the checkout": {`services:
  a:
    build: {context: ` + outside + `}
`, "build context"},
		"docker socket through use_api_socket": {`services:
  a:
    image: alpine
    use_api_socket: true
`, "use_api_socket"},
		"device cgroup rules": {`services:
  a:
    image: alpine
    device_cgroup_rules: ["c 1:3 mr"]
`, "device_cgroup_rules"},
		"selinux labels off": {`services:
  a:
    image: alpine
    security_opt: ["label=disable"]
`, "security_opt label=disable"},
		"a seccomp profile of its own": {`services:
  a:
    image: alpine
    security_opt: ["seccomp:./open.json"]
`, "security_opt seccomp"},
		"an apparmor profile of its own": {`services:
  a:
    image: alpine
    security_opt: ["apparmor=mine"]
`, "security_opt apparmor=mine"},
		"a container runtime": {`services:
  a:
    image: alpine
    runtime: nvidia
`, "runtime nvidia"},
		"a gpu": {`services:
  a:
    image: alpine
    gpus: all
`, "a: gpus"},
		"a reserved device": {`services:
  a:
    image: alpine
    deploy:
      resources:
        reservations:
          devices: [{driver: cdi, device_ids: ["example.com/device=all"], capabilities: [gpu]}]
`, "deploy.resources.reservations.devices"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "docker-compose.yml")
			if err := os.WriteFile(file, []byte(c.file), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			got, err := checkComposeFile(ctx, dir, file, "pfy-test", nil)
			if err != nil && strings.Contains(err.Error(), "types.SSHKey") {
				return // an older Docker Compose can't print such a file: refused too
			}
			if err != nil {
				t.Fatalf("check: %v", err)
			}
			if !strings.Contains(strings.Join(got, "; "), c.want) {
				t.Fatalf("got %q, want a risk naming %q", got, c.want)
			}
		})
	}
}

// Docker Compose warns about these files, but runs them.
func TestComposeCheckReadsPastWarnings(t *testing.T) {
	needComposeCLI(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "docker-compose.yml")
	for yml, want := range map[string]string{
		"version: \"3\"\nservices: {a: {image: \"nginx:${UNSET}\"}}\n":                   "",
		"version: \"3\"\nservices: {a: {image: \"nginx:${UNSET}\", privileged: true}}\n": "a: privileged",
	} {
		if err := os.WriteFile(file, []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := checkComposeFile(t.Context(), dir, file, "pfy-test", nil)
		if err != nil || strings.Join(got, "; ") != want {
			t.Errorf("%s: %q %v, want %q", yml, got, err, want)
		}
	}
}

// TestComposeCheckSafeFiles: ordinary stacks still pass.
func TestComposeCheckSafeFiles(t *testing.T) {
	needComposeCLI(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TAG=1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(file, []byte(`services:
  web:
    build: .
    image: nginx:${TAG}
    env_file: [app.env]
    volumes: [data:/data, ./conf:/conf:ro]
    networks: [back]
    depends_on: [db]
    secrets: [s]
  db:
    image: postgres
    network_mode: service:cache
  cache:
    image: redis
    security_opt: ["no-new-privileges:true"]
    group_add: ["1000"]
    sysctls: {net.core.somaxconn: 1024}
    logging: {driver: json-file, options: {max-size: 10m}}
    deploy: {resources: {limits: {memory: 256M}, reservations: {memory: 64M}}}
volumes:
  data: {}
networks:
  default: {driver: bridge}
  back:
    ipam: {config: [{subnet: 172.31.250.0/24}]}
secrets:
  s:
    environment: TAG
`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := checkComposeFile(ctx, dir, file, "pfy-test", nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %q %v, want nothing", got, err)
	}
}

// TestComposeEnvLeavesDaemonOut: compose fills ${…} from the stack's .env
// only, never from passifyd's own environment (PASSIFY_TOKEN and the
// like).
func TestComposeEnvLeavesDaemonOut(t *testing.T) {
	needComposeCLI(t)
	t.Setenv("PASSIFY_TOKEN", "daemon-secret")
	dir := t.TempDir()
	file := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(file, []byte("services:\n  a:\n    image: alpine\n    environment:\n      LEAK: ${PASSIFY_TOKEN:-none}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := output(ctx, dir, composeEnv(nil), "docker", "compose", "-f", file, "config")
	if err != nil {
		t.Fatal(err, out)
	}
	if strings.Contains(out, "daemon-secret") {
		t.Fatalf("passifyd's environment reached the stack:\n%s", out)
	}
}

// Docker Compose 2.35 to 2.40 leaves env_file and label_file out of what it
// prints, unless the variables stay unfilled.
func TestComposeConfigOlderCompose(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	fake := `#!/bin/sh
case "$*" in
*--no-interpolate*) echo '{"services":{"a":{"image":"${I}","env_file":[{"path":"/etc/other"},{"path":"'$PWD'/${F}"},{"path":"'$PWD'/mine"}],"label_file":["/etc/labels"]},"b":{}}}' ;;
*) echo '{"name":"x","services":{"a":{"image":"alpine","privileged":true},"b":{}}}' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	got, err := checkComposeFile(t.Context(), dir, filepath.Join(dir, "c.yml"), "pfy-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(got, "; ")
	for _, want := range []string{"env_file /etc/other", "label_file /etc/labels", "/${F}", "privileged"} {
		if !strings.Contains(all, want) {
			t.Errorf("%q doesn't name %q", all, want)
		}
	}
	if strings.Contains(all, "/mine") {
		t.Errorf("a file of the checkout is a risk: %q", all)
	}
}

// A compose file in a folder of its repository may build from the rest of
// it, but not from anything around the checkout.
func TestComposeBuildsFromItsRepo(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	at := stackPlace{dir: filepath.Join(repo, "deploy"), repo: repo}
	if err := os.MkdirAll(at.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, ok := range map[string]bool{"../Dockerfile": true, "../../Dockerfile": false} {
		got, err := composeHostAccess([]byte(`{"services":{"a":{"build":{"context":"`+at.dir+`","dockerfile":"`+file+`"}}}}`), "pfy-test", at)
		if err != nil || (len(got) == 0) != ok {
			t.Errorf("%s: %v %v", file, got, err)
		}
	}
	got, err := composeHostAccess([]byte(`{"services":{"a":{"volumes":[{"type":"bind","source":"`+repo+`/data"}]}}}`), "pfy-test", at)
	if err != nil || len(got) != 1 {
		t.Errorf("a mount from outside the compose file's folder: %v %v", got, err)
	}
}
