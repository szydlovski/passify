package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The installer's own lines that put the new binary in place, run on
// stand-ins: whatever fails to start, passifyd.prev is the last version
// that worked.
func TestInstallKeepsTheVersionThatWorked(t *testing.T) {
	raw, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\nNEW_VERSION=")
	swap, _, ok2 := strings.Cut(rest, "\nmv \"$TMP\" \"$DIR/passifyd\"\n")
	if !ok || !ok2 {
		t.Fatal("install.sh no longer has the lines this test runs")
	}
	swap = "set -euo pipefail\nAGENT= OLDER=\nNEW_VERSION=" + swap + "\nmv \"$TMP\" \"$DIR/passifyd\"\n"

	binary := func(version string) string { return "#!/bin/sh\necho " + version + "\n" }
	broken := "#!/bin/sh\nexit 1\n"
	for name, c := range map[string]struct {
		installed, prev, pending, want string
	}{
		"an ordinary update":                     {binary("2.0.0"), binary("1.6.4"), "", "2.0.0"},
		"the first update":                       {binary("2.0.0"), "", "", "2.0.0"},
		"again while the new one fails":          {binary("2.1.0"), binary("2.0.0"), "2.1.0\nstart\n", "2.0.0"},
		"again while the new one can't even run": {broken, binary("2.0.0"), "2.1.0\n", "2.0.0"},
		"a leftover about another version":       {binary("2.0.0"), binary("1.6.4"), "1.9.0\n", "2.0.0"},
		"no earlier copy":                        {binary("2.1.0"), "", "2.1.0\n", "2.1.0"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, content := range map[string]string{"passifyd": c.installed, "passifyd.prev": c.prev, "passifyd.pending": c.pending, "new": binary("2.1.1")} {
				if content == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", "-c", swap)
			cmd.Env = append(os.Environ(), "DIR="+dir, "TMP="+filepath.Join(dir, "new"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for file, want := range map[string]string{"passifyd": binary("2.1.1"), "passifyd.prev": binary(c.want), "passifyd.pending": "2.1.1\n"} {
				if got, _ := os.ReadFile(filepath.Join(dir, file)); string(got) != want {
					t.Errorf("%s is %q, want %q", file, got, want)
				}
			}
		})
	}
}
