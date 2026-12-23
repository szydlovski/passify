package uptime

import (
	"context"
	"fmt"
	"time"
)

// Report is one target's results over a span.
type Report struct {
	Target    string     `json:"target"` // host and path
	State     string     `json:"state"`  // up, down, or unknown (no check in the last minutes)
	Checks    int        `json:"checks"`
	Percent   *float64   `json:"percent"` // of checks that were fine; null without any
	AverageMS int        `json:"averageMs"`
	LastAt    *time.Time `json:"lastAt,omitempty"`
	LastError string     `json:"lastError,omitempty"` // of the last check, when it failed
	Buckets   []Bucket   `json:"buckets"`
	Incidents []Incident `json:"incidents"` // newest first
}

// Bucket is one bar of the chart; no checks means nothing was asked.
type Bucket struct {
	At     time.Time `json:"at"`
	Checks int       `json:"checks"`
	Failed int       `json:"failed"`
	MS     int       `json:"ms"`
}

// Incident is a time the target was down: three failures in a row or more.
type Incident struct {
	From  time.Time  `json:"from"`
	To    *time.Time `json:"to,omitempty"` // null while it lasts
	Error string     `json:"error"`
}

// Ranges are the spans a report covers, and the width of a bar.
var Ranges = map[string]struct{ Span, Step time.Duration }{
	"24h": {24 * time.Hour, 30 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 4 * time.Hour},
	"30d": {30 * 24 * time.Hour, 12 * time.Hour},
}

const maxIncidents = 20

// Report sums up one target of a service.
func (c *Checker) Report(ctx context.Context, serviceID, target, span string, now time.Time) (Report, error) {
	rg, ok := Ranges[span]
	if !ok {
		return Report{}, fmt.Errorf("range must be 24h, 7d or 30d")
	}
	step := int64(rg.Step.Seconds())
	end := (now.Unix()/step + 1) * step
	start := end - int64(rg.Span.Seconds())
	out := Report{Target: target, State: "unknown", Buckets: make([]Bucket, (end-start)/step), Incidents: []Incident{}}
	for i := range out.Buckets {
		out.Buckets[i].At = time.Unix(start+int64(i)*step, 0).UTC()
	}
	rows, err := c.db.QueryContext(ctx, `SELECT ts, ok, ms, error FROM uptime_results WHERE service_id=? AND target=? AND ts>=? ORDER BY ts`, serviceID, target, start)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var good, total int64
	ms := make([]int64, len(out.Buckets))
	var run []int64 // the failures of the current streak: when it began, and how many
	var last int64
	lastErr := ""
	finish := func(to *time.Time) {
		if len(run) >= failures {
			out.Incidents = append(out.Incidents, Incident{From: time.Unix(run[0], 0).UTC(), To: to, Error: lastErr})
		}
		run = nil
	}
	for rows.Next() {
		var ts, took int64
		var fine bool
		var msg string
		if err := rows.Scan(&ts, &fine, &took, &msg); err != nil {
			return out, err
		}
		if ts >= end {
			continue
		}
		b := &out.Buckets[(ts-start)/step]
		b.Checks++
		out.Checks++
		// A gap (stopped, a deploy, Passify off) ends a streak.
		if len(run) > 0 && ts-last > 5*60 {
			t := time.Unix(last, 0).UTC()
			finish(&t)
		}
		last = ts
		at := time.Unix(ts, 0).UTC()
		out.LastAt = &at
		if fine {
			good++
			total += took
			ms[(ts-start)/step] += took
			finish(&at)
			out.LastError = ""
			continue
		}
		b.Failed++
		out.LastError = msg
		lastErr = msg
		run = append(run, ts)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	recent := out.LastAt != nil && now.Unix()-last <= 5*60
	if recent {
		out.State = "up"
		if len(run) >= failures {
			out.State = "down"
		} else if good == 0 {
			out.State = "unknown" // failed so far, but not often enough to say
		}
		finish(nil)
	} else if len(run) > 0 {
		t := time.Unix(last, 0).UTC()
		finish(&t)
	}
	for i := range out.Buckets {
		if n := out.Buckets[i].Checks - out.Buckets[i].Failed; n > 0 {
			out.Buckets[i].MS = int(ms[i] / int64(n))
		}
	}
	if out.Checks > 0 {
		p := float64(good) * 100 / float64(out.Checks)
		out.Percent = &p
	}
	if good > 0 {
		out.AverageMS = int(total / good)
	}
	for i, j := 0, len(out.Incidents)-1; i < j; i, j = i+1, j-1 {
		out.Incidents[i], out.Incidents[j] = out.Incidents[j], out.Incidents[i]
	}
	if len(out.Incidents) > maxIncidents {
		out.Incidents = out.Incidents[:maxIncidents]
	}
	return out, nil
}
