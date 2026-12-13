package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	cfg := func(svc string) []byte { return []byte(`{"services":{"web":` + svc + `}}`) }

	safe := []string{
		`{"image":"nginx"}`,
		`{"image":"nginx","volumes":[` + bind(filepath.Join(dir, "nginx.conf")) + `,{"type":"volume","source":"data","target":"/d"}]}`,
		`{"image":"nginx","network_mode":"service:db","security_opt":["no-new-privileges:true"]}`,
		`{"volumes":[` + bind(filepath.Join(dir, "incheck")) + `,` + bind(filepath.Join(dir, "later")) + `,` + bind(filepath.Join(dir, "sub", "new")) + `]}`,
	}
	for _, svc := range safe {
		got, err := composeHostAccess(cfg(svc), dir, "pfy-test")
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
	for svc, want := range risky {
		got, err := composeHostAccess(cfg(svc), dir, "pfy-test")
		if err != nil || len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: got %v %v, want %q", svc, got, err, want)
		}
	}
}
