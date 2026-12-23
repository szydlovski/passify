package metrics

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SharedHost names the container technology this server runs in (lxc,
// openvz), or "" on a machine or virtual machine of its own. Many cheap
// VPSes are such containers: they share one kernel with other customers,
// and the load, CPU and disk counters it reports can be the whole host's.
func SharedHost() string { return sharedHost("/") }

func sharedHost(root string) string {
	known := func(v string) string {
		v = strings.TrimSpace(v)
		if i := slices.Index([]string{"lxc", "lxc-libvirt", "openvz"}, v); i == 1 {
			return "lxc"
		} else if i >= 0 {
			return v
		}
		return ""
	}
	// systemd writes down what it found at boot.
	if b, err := os.ReadFile(filepath.Join(root, "run/systemd/container")); err == nil {
		if k := known(string(b)); k != "" {
			return k
		}
	}
	// The container manager tells the first process.
	if b, err := os.ReadFile(filepath.Join(root, "proc/1/environ")); err == nil {
		for _, kv := range strings.Split(string(b), "\x00") {
			if v, ok := strings.CutPrefix(kv, "container="); ok {
				return known(v)
			}
		}
	}
	// An OpenVZ guest has /proc/vz; its host also has /proc/bc.
	if _, err := os.Stat(filepath.Join(root, "proc/vz")); err == nil {
		if _, err := os.Stat(filepath.Join(root, "proc/bc")); err != nil {
			return "openvz"
		}
	}
	return ""
}
