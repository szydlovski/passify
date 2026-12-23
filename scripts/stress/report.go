package main

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"
)

// result is one run of a scenario with one build.
type result struct {
	Build    string             `json:"build"`
	Round    int                `json:"round"`
	Values   map[string]float64 `json:"values"` // name with its unit → value; less is better
	Problems []string           `json:"problems,omitempty"`

	order []string
}

func (r *result) set(name string, v float64) {
	if r.Values == nil {
		r.Values = map[string]float64{}
	}
	if _, ok := r.Values[name]; !ok {
		r.order = append(r.order, name)
	}
	r.Values[name] = v
}

func (r *result) ms(name string, d time.Duration) { r.set(name+", ms", float64(d)/1e6) }

func (r *result) problem(format string, a ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, a...))
}

// check records err as a problem of the server's, not of the test.
func (r *result) check(errs ...error) {
	for _, err := range errs {
		if err != nil {
			r.Problems = append(r.Problems, err.Error())
		}
	}
}

// times puts the middle and the 95th percentile of some latencies in r.
func (r *result) times(name string, ds []time.Duration) {
	if len(ds) == 0 {
		return
	}
	slices.Sort(ds)
	r.ms(name+", middle", ds[len(ds)/2])
	r.ms(name+", 95%", ds[min(len(ds)*95/100, len(ds)-1)])
}

const (
	slowerBy = 1.20 // more than 20% over the older build counts
	// Differences under these can't be felt and are mostly noise.
	floorMS, floorOther = 5, 1
)

type row struct {
	name                string
	old, new            float64
	spreadOld, spreadNw float64
	slower              bool
}

// compare sets the middle values of two builds against each other. Slower
// means by more than 20%, and by more than either build's own runs differ.
func compare(rs []result, old, new string) []row {
	vals := map[string]map[string][]float64{}
	var order []string
	for _, r := range rs {
		for _, n := range r.order {
			if vals[n] == nil {
				vals[n] = map[string][]float64{}
				order = append(order, n)
			}
			vals[n][r.Build] = append(vals[n][r.Build], r.Values[n])
		}
	}
	var out []row
	for _, n := range order {
		a, b := vals[n][old], vals[n][new]
		if len(a) == 0 || len(b) == 0 {
			continue
		}
		w := row{name: n, old: middle(a), new: middle(b), spreadOld: spread(a), spreadNw: spread(b)}
		floor := float64(floorOther)
		if strings.HasSuffix(n, ", ms") {
			floor = floorMS
		}
		diff := w.new - w.old
		w.slower = w.new > w.old*slowerBy && diff > max(w.spreadOld, w.spreadNw, floor)
		out = append(out, w)
	}
	return out
}

func middle(v []float64) float64 {
	v = slices.Clone(v)
	sort.Float64s(v)
	if n := len(v); n%2 == 0 {
		return (v[n/2-1] + v[n/2]) / 2
	}
	return v[len(v)/2]
}

func spread(v []float64) float64 { return slices.Max(v) - slices.Min(v) }

// printTable writes one line per value and returns how many got slower.
func printTable(w io.Writer, rs []result, old, new string) int {
	slower := 0
	if old == "" {
		for _, n := range rs[0].order {
			var v []float64
			for _, r := range rs {
				if x, ok := r.Values[n]; ok {
					v = append(v, x)
				}
			}
			fmt.Fprintf(w, "  %-62s %10.1f\n", n, middle(v))
		}
		return 0
	}
	fmt.Fprintf(w, "  %-62s %10s %10s\n", "", old, new)
	for _, r := range compare(rs, old, new) {
		note := ""
		if r.slower {
			slower++
			note = "  SLOWER"
		} else if r.new < r.old/slowerBy && r.old-r.new > max(r.spreadOld, r.spreadNw) {
			note = "  faster"
		}
		fmt.Fprintf(w, "  %-62s %10.1f %10.1f%s\n", r.name, r.old, r.new, note)
	}
	return slower
}
