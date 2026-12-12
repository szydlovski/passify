package agent

import "testing"

func TestShouldUpdate(t *testing.T) {
	for _, c := range []struct {
		ours, main string
		want       bool
	}{
		{"1.0.0", "1.0.0", false},
		{"0.9.0", "1.0.0", true},
		{"1.0.1", "1.0.0", true}, // follow the main server, even down
		{"dev", "1.0.0", true},
		{"1.0.0", "dev", false},
		{"1.0.0", "", false},
		{"1.0.0", "1.0.0-rc1", false},
	} {
		if got := ShouldUpdate(c.ours, c.main); got != c.want {
			t.Errorf("%s → %s: %v, want %v", c.ours, c.main, got, c.want)
		}
	}
}
