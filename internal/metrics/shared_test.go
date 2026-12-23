package metrics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSharedHost(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"own machine":        {map[string]string{"proc/1/environ": "HOME=/\x00TERM=linux\x00"}, ""},
		"lxc by systemd":     {map[string]string{"run/systemd/container": "lxc\n"}, "lxc"},
		"lxc by environ":     {map[string]string{"proc/1/environ": "TERM=linux\x00container=lxc\x00"}, "lxc"},
		"libvirt lxc":        {map[string]string{"proc/1/environ": "container=lxc-libvirt\x00"}, "lxc"},
		"openvz guest":       {map[string]string{"proc/vz/version": ""}, "openvz"},
		"openvz host":        {map[string]string{"proc/vz/version": "", "proc/bc/0": ""}, ""},
		"a docker container": {map[string]string{"proc/1/environ": "container=docker\x00"}, ""},
	} {
		root := t.TempDir()
		for p, body := range c.files {
			p = filepath.Join(root, p)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := sharedHost(root); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
