package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strings"
	"time"

	"passify/internal/mcp"
)

// cmdTraffic: passify traffic <service> [--range 24h]
func (a *app) cmdTraffic(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("traffic", flag.ContinueOnError)
	rng := fs.String("range", "24h", "1h, 24h, 7d or 30d")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	svc, err := needService(pos, "traffic")
	if err != nil {
		return err
	}
	var out struct {
		Totals struct {
			Requests, S2xx, S3xx, S4xx, S5xx, Bytes, Bots, Visitors int64
			ErrorRate                                               float64
			P50Ms, P95Ms, P99Ms, AvgMs                              float64
		} `json:"totals"`
		Paths []struct {
			Path     string  `json:"path"`
			Requests int64   `json:"requests"`
			Errors   int64   `json:"errors"`
			AvgMs    float64 `json:"avgMs"`
		} `json:"paths"`
		Referrers []struct {
			Host     string `json:"host"`
			Requests int64  `json:"requests"`
		} `json:"referrers"`
		Enabled bool `json:"enabled"`
	}
	if err := c.JSON(ctx, "GET", "/services/"+svc+"/traffic", url.Values{"range": {*rng}}, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	t := out.Totals
	if !out.Enabled {
		fmt.Fprintln(a.out, "Traffic analytics are off (Settings → Server); nothing new is counted.")
	}
	if t.Requests == 0 {
		fmt.Fprintf(a.out, "No requests in the last %s.\n", *rng)
		return nil
	}
	fmt.Fprintf(a.out, "Last %s: %d requests (%d from bots), %d visitors, %s sent\n", *rng, t.Requests, t.Bots, t.Visitors, size(t.Bytes))
	fmt.Fprintf(a.out, "Status: 2xx %d · 3xx %d · 4xx %d · 5xx %d (%.2f%% server errors)\n", t.S2xx, t.S3xx, t.S4xx, t.S5xx, t.ErrorRate*100)
	fmt.Fprintf(a.out, "Latency: p50 %.0f ms · p95 %.0f ms · p99 %.0f ms · avg %.1f ms\n\n", t.P50Ms, t.P95Ms, t.P99Ms, t.AvgMs)
	w := a.table()
	fmt.Fprintln(w, "PATH\tREQUESTS\t5XX\tAVG")
	for i, p := range out.Paths {
		if i == 10 {
			break
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%.1f ms\n", trim(p.Path, 60), p.Requests, p.Errors, p.AvgMs)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(out.Referrers) > 0 {
		var refs []string
		for i, r := range out.Referrers {
			if i == 5 {
				break
			}
			refs = append(refs, fmt.Sprintf("%s (%d)", r.Host, r.Requests))
		}
		fmt.Fprintf(a.out, "\nReferrers: %s\n", strings.Join(refs, ", "))
	}
	return nil
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

type drill struct {
	ID         string `json:"id"`
	Trigger    string `json:"trigger"`
	State      string `json:"state"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt"`
	Error      string `json:"error"`
	Checks     []struct {
		Kind    string  `json:"kind"`
		File    string  `json:"file"`
		Service string  `json:"service"`
		Source  string  `json:"source"`
		State   string  `json:"state"`
		Result  string  `json:"result"`
		Error   string  `json:"error"`
		Seconds float64 `json:"seconds"`
	} `json:"checks"`
}

// cmdDrill: passify drill [run] — restore drills: the last one, or run
// one now and follow it. Exits 1 when the drill failed (CI-friendly).
func (a *app) cmdDrill(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("drill", flag.ContinueOnError)
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var st struct {
		Drills  []drill `json:"drills"`
		Running string  `json:"running"`
		Gate    struct {
			OK  bool   `json:"ok"`
			Why string `json:"why"`
		} `json:"gate"`
	}
	load := func() error {
		st.Drills, st.Running = nil, "" // omitted when idle
		return c.JSON(ctx, "GET", "/backups/drills", nil, nil, &st)
	}
	var id string
	switch {
	case len(pos) > 0 && pos[0] == "run":
		var d drill
		if err := c.JSON(ctx, "POST", "/backups/drills/run", nil, nil, &d); err != nil {
			return err
		}
		id = d.ID
		if *noWait {
			fmt.Fprintf(a.out, "Restore drill %s started.\n", id)
			return nil
		}
		fmt.Fprintln(a.err, "Restoring every backup into throwaway containers…")
		for {
			if err := load(); err != nil {
				return err
			}
			if st.Running != id {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(a.poll * 2):
			}
		}
	case len(pos) > 0:
		return errors.New("usage: passify drill [run]")
	default:
		if err := load(); err != nil {
			return err
		}
	}
	var d *drill
	for i := range st.Drills {
		if id == "" || st.Drills[i].ID == id {
			d = &st.Drills[i]
			break
		}
	}
	if a.json {
		return a.printJSON(d)
	}
	if d == nil {
		fmt.Fprintln(a.out, "No restore drill has run yet: passify drill run")
		return nil
	}
	fmt.Fprintf(a.out, "Restore drill %s (%s): %s\n", d.ID, ago(d.StartedAt), d.State)
	w := a.table()
	for _, ch := range d.Checks {
		res := ch.Result
		if ch.Error != "" {
			res = ch.Error
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", ch.State, trim(ch.File, 56), ch.Source, trim(res, 70))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if !st.Gate.OK {
		fmt.Fprintf(a.out, "Automatic updates wait: %s\n", st.Gate.Why)
	}
	if d.State == "failed" {
		return &exitError{code: 1}
	}
	return nil
}
