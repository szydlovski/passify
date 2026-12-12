package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Summary is traffic added up over a range.
type Summary struct {
	Requests  int64   `json:"requests"`
	S2xx      int64   `json:"s2xx"`
	S3xx      int64   `json:"s3xx"`
	S4xx      int64   `json:"s4xx"`
	S5xx      int64   `json:"s5xx"`
	Bytes     int64   `json:"bytes"`
	Bots      int64   `json:"bots"`
	ErrorRate float64 `json:"errorRate"` // 5xx share, 0–1
	AvgMS     float64 `json:"avgMs"`
	P50       float64 `json:"p50Ms"`
	P95       float64 `json:"p95Ms"`
	P99       float64 `json:"p99Ms"`
	Visitors  int64   `json:"visitors"`
}

func summarize(c Counts) Summary {
	s := Summary{Requests: c.Requests, S2xx: c.S2xx, S3xx: c.S3xx, S4xx: c.S4xx, S5xx: c.S5xx, Bytes: c.Bytes, Bots: c.Bots,
		P50: c.Percentile(50), P95: c.Percentile(95), P99: c.Percentile(99)}
	if c.Requests > 0 {
		s.ErrorRate = float64(c.S5xx) / float64(c.Requests)
		s.AvgMS = c.DurMS / float64(c.Requests)
	}
	return s
}

// Point is one step of a series.
type Point struct {
	T        int64   `json:"t"` // unix seconds, start of the step
	Requests int64   `json:"requests"`
	S2xx     int64   `json:"s2xx"`
	S3xx     int64   `json:"s3xx"`
	S4xx     int64   `json:"s4xx"`
	S5xx     int64   `json:"s5xx"`
	Bytes    int64   `json:"bytes"`
	P95      float64 `json:"p95Ms"`
}

// PathRow is one path's traffic over the range.
type PathRow struct {
	Path     string  `json:"path"`
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"`
	AvgMS    float64 `json:"avgMs"`
}

// RefRow is one referring site.
type RefRow struct {
	Host     string `json:"host"`
	Requests int64  `json:"requests"`
}

// Report is a service's (or several services') traffic over a range.
type Report struct {
	Range     string    `json:"range"`
	Step      int       `json:"step"` // seconds per point
	From      int64     `json:"from"`
	To        int64     `json:"to"`
	Totals    Summary   `json:"totals"`
	Series    []Point   `json:"series"`
	Paths     []PathRow `json:"paths"`
	Referrers []RefRow  `json:"referrers"`
	// PathsSince: paths, referrers and visitors are kept per hour and
	// day, so for short ranges they cover a little more.
	PathsSince int64 `json:"pathsSince"`
	Enabled    bool  `json:"enabled"`
}

// Ranges a report can cover: the span, the table and the step.
var Ranges = map[string]struct {
	Span  time.Duration
	Hours bool
	Step  time.Duration
}{
	"1h":  {time.Hour, false, time.Minute},
	"24h": {24 * time.Hour, false, 15 * time.Minute},
	"7d":  {7 * 24 * time.Hour, true, time.Hour},
	"30d": {30 * 24 * time.Hour, true, 6 * time.Hour},
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// Report adds up the traffic of services over rng ending at now.
func (c *Collector) Report(ctx context.Context, services []string, rng string, now time.Time) (Report, error) {
	rd, ok := Ranges[rng]
	if !ok {
		return Report{}, fmt.Errorf("range is one of 1h, 24h, 7d, 30d")
	}
	_ = c.Flush(ctx) // include the last few seconds
	now = now.UTC()
	end := now.Truncate(rd.Step).Add(rd.Step)
	from := end.Add(-rd.Span)
	rep := Report{Range: rng, Step: int(rd.Step / time.Second), From: from.Unix(), To: end.Unix(), Series: []Point{}, Paths: []PathRow{}, Referrers: []RefRow{}, Enabled: c.Enabled()}
	if len(services) == 0 {
		return rep, nil
	}
	n := int(rd.Span / rd.Step)
	steps := make([]Counts, n)
	var total Counts
	table := "traffic_minutes"
	if rd.Hours {
		table = "traffic_hours"
	}
	args := []any{from.Unix(), end.Unix()}
	for _, s := range services {
		args = append(args, s)
	}
	rows, err := c.db.QueryContext(ctx, `SELECT ts, data FROM `+table+` WHERE ts >= ? AND ts < ? AND service_id IN (`+placeholders(len(services))+`)`, args...)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var ts int64
		var raw string
		if err := rows.Scan(&ts, &raw); err != nil {
			rows.Close()
			return rep, err
		}
		var cnt Counts
		if json.Unmarshal([]byte(raw), &cnt) != nil {
			continue
		}
		i := int((ts - from.Unix()) / int64(rd.Step/time.Second))
		if i >= 0 && i < n {
			steps[i].Merge(cnt)
		}
		total.Merge(cnt)
	}
	rows.Close()
	for i, s := range steps {
		rep.Series = append(rep.Series, Point{T: from.Add(time.Duration(i) * rd.Step).Unix(), Requests: s.Requests,
			S2xx: s.S2xx, S3xx: s.S3xx, S4xx: s.S4xx, S5xx: s.S5xx, Bytes: s.Bytes, P95: s.Percentile(95)})
	}
	rep.Totals = summarize(total)

	// Paths and referrers from the hours the range touches.
	hourFrom := from.Truncate(time.Hour)
	rep.PathsSince = hourFrom.Unix()
	args[0] = hourFrom.Unix()
	rows, err = c.db.QueryContext(ctx, `SELECT data FROM traffic_hours WHERE ts >= ? AND ts < ? AND service_id IN (`+placeholders(len(services))+`)`, args...)
	if err != nil {
		return rep, err
	}
	var hours Hour
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return rep, err
		}
		var h Hour
		if json.Unmarshal([]byte(raw), &h) == nil {
			hours.Merge(h)
		}
	}
	rows.Close()
	for p, pc := range hours.Paths {
		row := PathRow{Path: p, Requests: pc.Requests, Errors: pc.Errors}
		if pc.Requests > 0 {
			row.AvgMS = pc.DurMS / float64(pc.Requests)
		}
		rep.Paths = append(rep.Paths, row)
	}
	sort.Slice(rep.Paths, func(i, j int) bool {
		if rep.Paths[i].Requests != rep.Paths[j].Requests {
			return rep.Paths[i].Requests > rep.Paths[j].Requests
		}
		return rep.Paths[i].Path < rep.Paths[j].Path
	})
	if len(rep.Paths) > 50 {
		rep.Paths = rep.Paths[:50]
	}
	for h, n := range hours.Referrers {
		rep.Referrers = append(rep.Referrers, RefRow{h, n})
	}
	sort.Slice(rep.Referrers, func(i, j int) bool {
		if rep.Referrers[i].Requests != rep.Referrers[j].Requests {
			return rep.Referrers[i].Requests > rep.Referrers[j].Requests
		}
		return rep.Referrers[i].Host < rep.Referrers[j].Host
	})
	if len(rep.Referrers) > 20 {
		rep.Referrers = rep.Referrers[:20]
	}

	// Visitors: the union of the days' sketches.
	dayFrom := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	args[0] = dayFrom.Unix()
	rows, err = c.db.QueryContext(ctx, `SELECT visitors FROM traffic_days WHERE ts >= ? AND ts < ? AND service_id IN (`+placeholders(len(services))+`)`, args...)
	if err != nil {
		return rep, err
	}
	all := NewHLL()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return rep, err
		}
		if h, err := ParseHLL(raw); err == nil {
			all.Merge(h)
		}
	}
	rows.Close()
	rep.Totals.Visitors = all.Count()
	return rep, nil
}

// Overview is each service's totals over rng, with a short series for a
// sparkline (requests per step).
type Overview struct {
	Totals Summary `json:"totals"`
	Spark  []int64 `json:"spark"`
}

// Overviews reports several services side by side.
func (c *Collector) Overviews(ctx context.Context, services []string, rng string, now time.Time) (map[string]Overview, error) {
	out := map[string]Overview{}
	for _, s := range services {
		r, err := c.Report(ctx, []string{s}, rng, now)
		if err != nil {
			return nil, err
		}
		spark := make([]int64, 0, len(r.Series))
		for _, p := range r.Series {
			spark = append(spark, p.Requests)
		}
		out[s] = Overview{Totals: r.Totals, Spark: spark}
	}
	return out, nil
}
