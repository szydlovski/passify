// Package changelog reads CHANGELOG.md: one "## 1.2.3 (2026-01-31)" section
// per version, newest first.
package changelog

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Section is what one version changed.
type Section struct {
	Version string `json:"version"` // without the v
	Date    string `json:"date,omitempty"`
	Notes   string `json:"notes"` // Markdown
}

var heading = regexp.MustCompile(`^##\s+v?(\d+\.\d+\.\d+)(?:\s+\((\d{4}-\d{2}-\d{2})\))?\s*$`)

// Parse returns the file's sections in the order they are written. Text
// before the first section is left out, and so is a section that isn't a
// version yet: "## 2.0.0 (draft)".
func Parse(md string) []Section {
	out := []Section{}
	var body []string
	open := false
	end := func() {
		if open {
			out[len(out)-1].Notes = strings.TrimSpace(strings.Join(body, "\n"))
		}
		body = nil
	}
	for line := range strings.Lines(strings.ReplaceAll(md, "\r\n", "\n")) {
		line = strings.TrimSuffix(line, "\n")
		if m := heading.FindStringSubmatch(line); m != nil {
			end()
			open = true
			out = append(out, Section{Version: m[1], Date: m[2]})
			continue
		}
		if strings.HasPrefix(line, "## ") { // not a version yet, such as a draft
			end()
			open = false
			continue
		}
		body = append(body, line)
	}
	end()
	return out
}

// For returns one version's notes, or an error when the file has none: a
// release must say what it changes.
func For(md, version string) (string, error) {
	version = strings.TrimPrefix(version, "v")
	found := ""
	n := 0
	for _, s := range Parse(md) {
		if s.Version == version {
			found = s.Notes
			n++
		}
	}
	switch {
	case n == 0:
		return "", fmt.Errorf("CHANGELOG.md has no section for %s: add \"## %s (date)\" with what changed", version, version)
	case n > 1:
		return "", fmt.Errorf("CHANGELOG.md has %d sections for %s", n, version)
	case !says(found):
		return "", fmt.Errorf("CHANGELOG.md's section for %s is empty: write what changed", version)
	}
	return found, nil
}

// says reports whether notes hold any text besides headings and comments.
func says(notes string) bool {
	notes = comment.ReplaceAllString(notes, "")
	for line := range strings.Lines(notes) {
		line = strings.TrimSpace(line)
		if strings.Trim(line, "-*+ ") != "" && !strings.HasPrefix(line, "#") {
			return true
		}
	}
	return false
}

var comment = regexp.MustCompile(`(?s)<!--.*?-->`)

// Between keeps the sections newer than from, up to and including to. An
// empty to means no upper end.
func Between(all []Section, from, to string) []Section {
	out := []Section{}
	for _, s := range all {
		if Newer(s.Version, from) && (to == "" || !Newer(s.Version, to)) {
			out = append(out, s)
		}
	}
	return out
}

// Newest is the highest version with a section, "" when there is none.
func Newest(all []Section) string {
	v := ""
	for _, s := range all {
		if v == "" || Newer(s.Version, v) {
			v = s.Version
		}
	}
	return v
}

// Number reads x.y.z, with or without a leading v. A build made between
// releases ("1.6.4-try.ab12cd3") counts as the release it was made after.
func Number(v string) ([3]int, bool) {
	var out [3]int
	v, _, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Newer reports whether a is a later release than b. Something that isn't a
// version is neither newer nor older.
func Newer(a, b string) bool {
	x, ok := Number(a)
	y, ok2 := Number(b)
	if !ok || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}
