package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"passify/internal/spec"
	"passify/internal/store"
)

func TestComposeHostAccess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nginx.conf"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Links in the repository that lead out of the checkout: to a file
	// that exists and to one that doesn't (no Docker on this machine,
	// say): Docker follows either when it mounts.
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"sock":    "/var/run/docker-does-not-exist.sock",
		"out":     outside,
		"relout":  "../../",
		"loop":    "loop",
		"incheck": "nginx.conf",
		"later":   "not-yet-there",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	bind := func(src string) string { return fmt.Sprintf(`{"type":"bind","source":%q,"target":"/x"}`, src) }
	cfg := func(svc string) []byte {
		return []byte(`{"volumes":{"data":{"name":"pfy-test_data"}},"services":{"web":` + svc + `}}`)
	}

	safe := []string{
		`{"image":"nginx"}`,
		`{"image":"nginx","volumes":[` + bind(filepath.Join(dir, "nginx.conf")) + `,{"type":"volume","source":"data","target":"/d"}]}`,
		`{"image":"nginx","network_mode":"service:db","security_opt":["no-new-privileges:true"]}`,
		`{"image":"nginx","pre_start":[{"command":["id"],"volumes":[{"type":"volume","source":"data","target":"/d"}]}]}`,
		`{"image":"nginx","pre_start":[{"networks":{"default":null},"volumes":[{"type":"volume","target":"/anon"},{"type":"tmpfs","target":"/t"},{"type":"image","source":"busybox","target":"/i"}]}]}`,
		`{"volumes":[` + bind(filepath.Join(dir, "incheck")) + `,` + bind(filepath.Join(dir, "later")) + `,` + bind(filepath.Join(dir, "sub", "new")) + `]}`,
	}
	for _, svc := range safe {
		got, err := composeHostAccess(cfg(svc), "pfy-test", stackPlace{dir: dir})
		if err != nil || len(got) != 0 {
			t.Errorf("%s: got %v %v, want nothing", svc, got, err)
		}
	}
	risky := map[string]string{
		`{"privileged":true}`:                                             "privileged",
		`{"cap_add":["SYS_ADMIN"]}`:                                       "cap_add SYS_ADMIN",
		`{"devices":["/dev/kvm"]}`:                                        "devices",
		`{"network_mode":"host"}`:                                         "network_mode host",
		`{"network_mode":"container:passify-caddy"}`:                      "network_mode container:passify-caddy",
		`{"pid":"host"}`:                                                  "pid host",
		`{"ipc":"host"}`:                                                  "ipc host",
		`{"userns_mode":"host"}`:                                          "userns_mode host",
		`{"security_opt":["apparmor=unconfined"]}`:                        "security_opt apparmor=unconfined",
		`{"volumes":[` + bind("/") + `]}`:                                 "bind mount /",
		`{"volumes":[` + bind(filepath.Join(dir, "..", "etc")) + `]}`:     "bind mount",
		`{"volumes":[` + bind(filepath.Join(dir, "sock")) + `]}`:          "bind mount " + filepath.Join(dir, "sock"),
		`{"volumes":[` + bind(filepath.Join(dir, "out")) + `]}`:           "bind mount " + filepath.Join(dir, "out"),
		`{"volumes":[` + bind(filepath.Join(dir, "relout", "x")) + `]}`:   "bind mount",
		`{"volumes":[` + bind(filepath.Join(dir, "loop")) + `]}`:          "bind mount",
		`{"volumes":[{"type":"bind","source":"rel/path","target":"/x"}]}`: "bind mount rel/path",
	}
	// Containers that run before a service, and jobs, are checked like
	// services. Written out here: older Docker Compose doesn't know them.
	risky[`{"pre_start":[{"command":["id"]},{"volumes":[`+bind("/")+`]}]}`] = "web pre_start: bind mount /"
	risky[`{"image":"nginx"}},"jobs":{"j":{"runtime":"nvidia"}`] = "job j: runtime nvidia"
	// What only they use is missing from the lists Docker Compose prints.
	for use, want := range map[string]string{
		`"volumes":[{"type":"volume","source":"other","target":"/d"}]`: "volume other",
		`"networks":{"default":null,"other":null}`:                     "network other",
		`"secrets":[{"source":"other","target":"/s"}]`:                 "secret other",
		`"configs":[{"source":"other","target":"/c"}]`:                 "config other",
	} {
		risky[`{"pre_start":[{`+use+`}]}`] = "web pre_start: " + want
		risky[`{}},"jobs":{"j":{`+use+`}`] = "job j: " + want
	}
	risky[`{}},"jobs":{"j":{"build":{"context":"`+dir+`","secrets":[{"source":"other"}]}}`] = "job j: build secret other"
	for svc, want := range risky {
		got, err := composeHostAccess(cfg(svc), "pfy-test", stackPlace{dir: dir})
		if err != nil || len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: got %v %v, want %q", svc, got, err, want)
		}
	}
}

// The deploy path enforces the host-access check: a stack whose file
// reaches the server (privileged, host network, binds outside the
// checkout) is refused before anything starts, unless the service allows
// host access.
func TestComposeDeployRefusesHostAccess(t *testing.T) {
	e, _ := testEngine(t, Config{})
	// Where a deploy keeps the stack's files (made before this step).
	dir := filepath.Join(e.cfg.DataDir, "compose", "svc_stack", "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(t.TempDir(), "config.json")
	// docker compose runs without passifyd's environment: the path is
	// spelled out.
	calls, _ := fakeDockerCLI(t, `cat '`+cfgFile+`'`)
	file := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(file, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := func(host bool) store.Service {
		return store.Service{ID: "svc_stack", Name: "stack", EnvID: "env_1",
			Spec: &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Path: "compose.yml", Host: host}}}
	}
	for cfg, risk := range map[string]string{
		`{"services":{"a":{"image":"nginx","privileged":true}}}`:                                                "privileged",
		`{"services":{"a":{"image":"nginx","network_mode":"host"}}}`:                                            "network_mode host",
		`{"services":{"a":{"image":"nginx","volumes":[{"type":"bind","source":"/","target":"/host"}]}}}`:        "bind mount /",
		`{"services":{"a":{"image":"nginx","volumes":[{"type":"bind","source":"/etc","target":"/e"}]},"b":{}}}`: "bind mount /etc",
	} {
		if err := os.WriteFile(cfgFile, []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err := e.composeOverride(context.Background(), e, svc(false), dir, file, 1, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "reaches the server itself") || !strings.Contains(err.Error(), risk) {
			t.Errorf("%s deployed without host access: %v", cfg, err)
		}
		// With host access allowed on the service, the same file goes.
		if _, _, err := e.composeOverride(context.Background(), e, svc(true), dir, file, 1, nil, nil, nil); err != nil {
			t.Errorf("%s with host access: %v", cfg, err)
		}
	}
	// A plain file goes without it.
	if err := os.WriteFile(cfgFile, []byte(`{"services":{"a":{"image":"nginx"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.composeOverride(context.Background(), e, svc(false), dir, file, 1, nil, nil, nil); err != nil {
		t.Errorf("a plain file: %v", err)
	}
	if got := calls(); len(got) == 0 || !slices.Contains(got[0], "config") {
		t.Errorf("docker compose config was not asked: %v", got)
	}
}
