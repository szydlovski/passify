package main

import (
	"io"
	"testing"
)

func runs(name string, old, new []float64) []result {
	var rs []result
	for i := range old {
		for _, b := range []struct {
			build string
			v     float64
		}{{"old", old[i]}, {"new", new[i]}} {
			r := result{Build: b.build, Round: i}
			r.set(name, b.v)
			rs = append(rs, r)
		}
	}
	return rs
}

func TestSlowerNeedsMoreThanNoise(t *testing.T) {
	for _, c := range []struct {
		what     string
		name     string
		old, new []float64
		slower   int
	}{
		{"twice as slow", "page, ms", []float64{50, 52, 51}, []float64{100, 104, 101}, 1},
		{"10% slower", "page, ms", []float64{100, 101, 100}, []float64{110, 111, 110}, 0},
		{"30% slower, but runs differ by more", "page, ms", []float64{100, 160, 90}, []float64{130, 131, 129}, 0},
		{"one slow run", "page, ms", []float64{50, 51, 52}, []float64{50, 400, 51}, 0},
		{"a few ms", "page, ms", []float64{2, 2, 2}, []float64{5, 5, 5}, 0},
		{"faster", "page, ms", []float64{100, 100, 100}, []float64{10, 10, 10}, 0},
		{"more CPU", "idle, % CPU", []float64{3, 3, 3}, []float64{9, 9, 9}, 1},
	} {
		if got := printTable(io.Discard, runs(c.name, c.old, c.new), "old", "new"); got != c.slower {
			t.Errorf("%s: %d slower, want %d", c.what, got, c.slower)
		}
	}
}
