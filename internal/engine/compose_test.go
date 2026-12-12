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
	// A link in the repository that leads out of the checkout.
	if err := os.Symlink("/var/run/docker.sock", filepath.Join(dir, "sock")); err != nil {
		t.Fatal(err)
	}
	bind := func(src string) string { return fmt.Sprintf(`{"type":"bind","source":%q,"target":"/x"}`, src) }
	cfg := func(svc string) []byte { return []byte(`{"services":{"web":` + svc + `}}`) }

	safe := []string{
		`{"image":"nginx"}`,
		`{"image":"nginx","volumes":[` + bind(filepath.Join(dir, "nginx.conf")) + `,{"type":"volume","source":"data","target":"/d"}]}`,
		`{"image":"nginx","network_mode":"service:db","security_opt":["no-new-privileges:true"]}`,
	}
	for _, svc := range safe {
		got, err := composeHostAccess(cfg(svc), dir)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: got %v %v, want nothing", svc, got, err)
		}
	}
	risky := map[string]string{
		`{"privileged":true}`:                                         "privileged",
		`{"cap_add":["SYS_ADMIN"]}`:                                   "cap_add SYS_ADMIN",
		`{"devices":["/dev/kvm"]}`:                                    "devices",
		`{"network_mode":"host"}`:                                     "network_mode host",
		`{"network_mode":"container:passify-caddy"}`:                  "network_mode container:passify-caddy",
		`{"pid":"host"}`:                                              "pid host",
		`{"ipc":"host"}`:                                              "ipc host",
		`{"userns_mode":"host"}`:                                      "userns_mode host",
		`{"security_opt":["apparmor=unconfined"]}`:                    "security_opt apparmor=unconfined",
		`{"volumes":[` + bind("/") + `]}`:                             "bind mount /",
		`{"volumes":[` + bind(filepath.Join(dir, "..", "etc")) + `]}`: "bind mount",
		`{"volumes":[` + bind(filepath.Join(dir, "sock")) + `]}`:      "bind mount " + filepath.Join(dir, "sock"),
	}
	for svc, want := range risky {
		got, err := composeHostAccess(cfg(svc), dir)
		if err != nil || len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: got %v %v, want %q", svc, got, err, want)
		}
	}
}
