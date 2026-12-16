package cli

import (
	"strings"
	"testing"
)

func TestAccessUsage(t *testing.T) {
	for _, w := range []string{"registries add <host> --username", "tokens create <name> <service>", "--image <ref>"} {
		if !strings.Contains(usage, w) {
			t.Errorf("passify help doesn't mention %q", w)
		}
	}
}
