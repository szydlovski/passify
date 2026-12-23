package changelog

import (
	"regexp"
	"testing"

	"passify"
)

const sample = `# What's new

Intro.

## 1.2.0 (2026-02-01)

- Two.

### More

- Three.

## v1.1.0

- One.

## 1.0.0 (2026-01-01)
`

func TestSections(t *testing.T) {
	all := Parse(sample)
	if len(all) != 3 || all[0].Version != "1.2.0" || all[0].Date != "2026-02-01" || all[0].Notes != "- Two.\n\n### More\n\n- Three." || all[1].Notes != "- One." || all[2].Notes != "" {
		t.Fatalf("%+v", all)
	}
	for _, c := range []struct {
		from, to string
		want     int
	}{
		{"1.0.0", "", 2}, {"1.0.0", "1.1.0", 1}, {"1.2.0", "", 0}, {"0.9.0", "9.0.0", 3},
		{"1.1.0-try.ab12", "", 1}, {"dev", "", 0}, {"2.0.0", "", 0},
	} {
		if got := Between(all, c.from, c.to); len(got) != c.want {
			t.Errorf("%s..%s: %d sections, want %d", c.from, c.to, len(got), c.want)
		}
	}
	if Newest(all) != "1.2.0" || Newest(nil) != "" {
		t.Error("newest")
	}
	if !Newer("1.10.0", "1.9.9") || Newer("1.9.9", "1.10.0") || Newer("1.0.0", "1.0.0") {
		t.Error("versions compare as numbers")
	}
}

// The file in the repository: every section dated, not empty, newest first.
func TestChangelogFile(t *testing.T) {
	all := Parse(passify.Changelog)
	if len(all) == 0 || all[len(all)-1].Version != "1.0.0" {
		t.Fatalf("%d sections; they go back to 1.0.0", len(all))
	}
	// "## 2.0.0 (draft)" is no section yet: nobody sees it, and it can't be
	// released before it has its date.
	released := regexp.MustCompile(`(?m)^## [\d.]+ \(draft\)$`).ReplaceAllString(passify.Changelog, "")
	if n := len(regexp.MustCompile(`(?m)^## `).FindAllString(released, -1)); n != len(all) {
		t.Errorf("%d headings but %d sections: a heading isn't \"## 1.2.3 (2026-01-31)\"", n, len(all))
	}
	for i, s := range all {
		if s.Date == "" {
			t.Errorf("%s has no date", s.Version)
		}
		if _, err := For(passify.Changelog, s.Version); err != nil {
			t.Error(err)
		}
		if i > 0 && !Newer(all[i-1].Version, s.Version) {
			t.Errorf("%s is listed above %s", all[i-1].Version, s.Version)
		}
	}
}

func TestParseLeavesOutDrafts(t *testing.T) {
	got := Parse("## 1.6.5 (2026-12-24)\n\n- fix\n\n## 2.0.0 (draft)\n\n- secret\n\n## 1.6.4 (2026-12-18)\n\n- old\n")
	if len(got) != 2 || got[0].Notes != "- fix" || got[1].Notes != "- old" {
		t.Errorf("%+v", got)
	}
}
