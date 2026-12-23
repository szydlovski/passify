package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseStopsWithoutNotes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "CHANGELOG.md")
	md := "# New\n\n## 2.0.0 (2026-01-03)\n\n- Something.\n\n## 1.9.0 (2026-01-02)\n\n## 1.8.0 (2026-01-01)\n\n### Changed\n<!-- write\nthis -->\n-\n"
	if err := os.WriteFile(file, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"v2.0.0"}, file); err != nil {
		t.Errorf("a written section must pass: %v", err)
	}
	for version, want := range map[string]string{"v2.0.1": "no section", "v1.9.0": "empty", "1.8.0": "empty"} {
		if err := run([]string{version}, file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", version, err, want)
		}
	}
	if err := run([]string{"2.0.0"}, file+".missing"); err == nil {
		t.Error("a missing file must stop the release")
	}
}
