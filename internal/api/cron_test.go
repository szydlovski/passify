package api

import (
	"testing"
	"time"
)

func TestDue(t *testing.T) {
	at := func(s string) time.Time { tm, _ := time.Parse(time.RFC3339, s); return tm }
	cases := []struct {
		expr, when string
		want       bool
	}{
		{"* * * * *", "2026-12-12T03:04:00Z", true},
		{"0 3 * * *", "2026-12-12T03:00:00Z", true},
		{"0 3 * * *", "2026-12-12T03:01:00Z", false},
		{"*/15 * * * *", "2026-12-12T03:30:00Z", true},
		{"*/15 * * * *", "2026-12-12T03:31:00Z", false},
		{"@every 10m", "2026-12-12T03:20:00Z", true},
		{"@every 10m", "2026-12-12T03:25:00Z", false},
		{"@hourly", "2026-12-12T04:00:00Z", true},
		{"nonsense", "2026-12-12T04:00:00Z", false},
	}
	for _, c := range cases {
		if got := due(c.expr, at(c.when).In(time.UTC)); got != c.want {
			t.Errorf("due(%q, %s) = %v, want %v", c.expr, c.when, got, c.want)
		}
	}
}
