// Package traffic turns the proxy's access log into per-service traffic
// analytics: requests by status class, bandwidth, latency percentiles,
// unique visitors, top paths and referrers. Nothing leaves the server and
// no address is stored: visitors are counted with a HyperLogLog sketch of
// a daily-salted hash.
//
// Requests are added up in memory per service and minute, and written
// every 30 seconds to three tables: per minute (kept 48 hours), per hour
// with the top paths and referrers (kept 90 days), and a visitor sketch per
// day (kept 90 days).
package traffic

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ProbeAgent is the user agent of Passify's uptime check.
const ProbeAgent = "Passify-Uptime/1"

// Event is one request the proxy served.
type Event struct {
	Time     time.Time
	Host     string
	Path     string // without the query
	Method   string
	Status   int
	Bytes    int64
	Duration time.Duration
	ClientIP string
	Agent    string
	Referer  string
}

// LatencyBounds are the upper edges of the latency histogram, in
// milliseconds; one more bucket holds everything slower.
var LatencyBounds = []float64{1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

// Counts is one service's traffic over some span.
type Counts struct {
	Requests int64   `json:"requests"`
	S2xx     int64   `json:"s2xx"`
	S3xx     int64   `json:"s3xx"`
	S4xx     int64   `json:"s4xx"`
	S5xx     int64   `json:"s5xx"`
	Bytes    int64   `json:"bytes"`
	Bots     int64   `json:"bots"`
	DurMS    float64 `json:"durMs"` // sum, for the mean
	Latency  []int64 `json:"latency"`
}

func (c *Counts) add(ev Event, bot bool) {
	c.Requests++
	switch {
	case ev.Status >= 500:
		c.S5xx++
	case ev.Status >= 400:
		c.S4xx++
	case ev.Status >= 300:
		c.S3xx++
	default:
		c.S2xx++
	}
	if bot {
		c.Bots++
	}
	c.Bytes += ev.Bytes
	ms := float64(ev.Duration) / float64(time.Millisecond)
	c.DurMS += ms
	if len(c.Latency) != len(LatencyBounds)+1 {
		c.Latency = make([]int64, len(LatencyBounds)+1)
	}
	i := sort.SearchFloat64s(LatencyBounds, ms)
	c.Latency[i]++
}

// Merge adds o to c.
func (c *Counts) Merge(o Counts) {
	c.Requests += o.Requests
	c.S2xx += o.S2xx
	c.S3xx += o.S3xx
	c.S4xx += o.S4xx
	c.S5xx += o.S5xx
	c.Bytes += o.Bytes
	c.Bots += o.Bots
	c.DurMS += o.DurMS
	if len(o.Latency) > 0 {
		if len(c.Latency) != len(o.Latency) {
			c.Latency = make([]int64, len(o.Latency))
		}
		for i, n := range o.Latency {
			c.Latency[i] += n
		}
	}
}

// Percentile estimates the p-th latency percentile (0–100) in
// milliseconds from the histogram: the upper edge of the bucket it falls in.
func (c Counts) Percentile(p float64) float64 {
	var total int64
	for _, n := range c.Latency {
		total += n
	}
	if total == 0 {
		return 0
	}
	want := int64(float64(total)*p/100 + 0.5)
	if want < 1 {
		want = 1
	}
	var run int64
	for i, n := range c.Latency {
		run += n
		if run >= want {
			if i < len(LatencyBounds) {
				return LatencyBounds[i]
			}
			return LatencyBounds[len(LatencyBounds)-1] * 2
		}
	}
	return 0
}

// PathCount is one path's traffic in an hour.
type PathCount struct {
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"` // 5xx
	DurMS    float64 `json:"durMs"`
}

// Hour is a service's traffic in one hour, with its top paths and
// referrers.
type Hour struct {
	Counts
	Paths     map[string]*PathCount `json:"paths,omitempty"`
	Referrers map[string]int64      `json:"referrers,omitempty"`
}

const (
	maxPaths     = 200 // kept per hour; the rest are added up as "(other)"
	maxReferrers = 100
	otherPath    = "(other)"
)

func (h *Hour) add(ev Event, bot bool, path, ref string) {
	h.Counts.add(ev, bot)
	if h.Paths == nil {
		h.Paths = map[string]*PathCount{}
	}
	pc := h.Paths[path]
	if pc == nil {
		if len(h.Paths) >= maxPaths {
			path = otherPath
		}
		if pc = h.Paths[path]; pc == nil {
			pc = &PathCount{}
			h.Paths[path] = pc
		}
	}
	pc.Requests++
	if ev.Status >= 500 {
		pc.Errors++
	}
	pc.DurMS += float64(ev.Duration) / float64(time.Millisecond)
	if ref != "" {
		if h.Referrers == nil {
			h.Referrers = map[string]int64{}
		}
		if _, ok := h.Referrers[ref]; ok || len(h.Referrers) < maxReferrers {
			h.Referrers[ref]++
		}
	}
}

// Merge adds o to h.
func (h *Hour) Merge(o Hour) {
	h.Counts.Merge(o.Counts)
	for p, c := range o.Paths {
		if h.Paths == nil {
			h.Paths = map[string]*PathCount{}
		}
		x := h.Paths[p]
		if x == nil {
			x = &PathCount{}
			h.Paths[p] = x
		}
		x.Requests += c.Requests
		x.Errors += c.Errors
		x.DurMS += c.DurMS
	}
	for r, n := range o.Referrers {
		if h.Referrers == nil {
			h.Referrers = map[string]int64{}
		}
		h.Referrers[r] += n
	}
}

// Resolver names the service that answered host+path, or "".
type Resolver func(host, path string) string

// Collector adds up events and writes them out.
type Collector struct {
	db      *sql.DB
	log     *slog.Logger
	resolve func() Resolver

	mu      sync.Mutex
	minutes map[key]*Counts
	hours   map[key]*Hour
	days    map[key]*HLL
	salt    map[string][]byte // day → salt for visitor hashes
	enabled bool
}

type key struct {
	service string
	ts      int64 // start of the minute, hour or day (unix seconds, UTC)
}

const schema = `
CREATE TABLE IF NOT EXISTS traffic_minutes (
  service_id TEXT NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(service_id, ts));
CREATE TABLE IF NOT EXISTS traffic_hours (
  service_id TEXT NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(service_id, ts));
CREATE TABLE IF NOT EXISTS traffic_days (
  service_id TEXT NOT NULL, ts INTEGER NOT NULL, visitors BLOB NOT NULL, PRIMARY KEY(service_id, ts));
CREATE TABLE IF NOT EXISTS traffic_salts (day INTEGER PRIMARY KEY, salt TEXT NOT NULL);
`

// New prepares the tables in db. resolve returns the current routing
// (it is called again on every flush, so route changes are picked up).
func New(db *sql.DB, resolve func() Resolver, log *slog.Logger) (*Collector, error) {
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return &Collector{db: db, log: log, resolve: resolve, enabled: true,
		minutes: map[key]*Counts{}, hours: map[key]*Hour{}, days: map[key]*HLL{}, salt: map[string][]byte{}}, nil
}

// SetEnabled turns collection on or off; off drops events as they come.
func (c *Collector) SetEnabled(on bool) {
	c.mu.Lock()
	c.enabled = on
	c.mu.Unlock()
}

// Enabled reports whether events are counted.
func (c *Collector) Enabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

var botRe = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|curl/|wget/|python-requests|go-http-client|headless|uptime|monitor|preview|facebookexternalhit|httpclient|okhttp|scrapy|lighthouse`)

// IsBot guesses from the User-Agent whether a request came from a program.
func IsBot(agent string) bool { return agent == "" || botRe.MatchString(agent) }

var (
	idSeg  = regexp.MustCompile(`^(\d+|[0-9a-fA-F-]{16,}|[0-9A-Za-z_-]{24,})$`)
	assets = regexp.MustCompile(`(?i)\.(js|mjs|css|map|png|jpe?g|gif|svg|webp|avif|ico|woff2?|ttf|otf|eot|mp4|webm|mp3|wasm)$`)
)

// NormalizePath groups paths that differ only by ids (/users/123 →
// /users/:id) and caps their length, so the top-paths table stays useful.
func NormalizePath(p string) string {
	if p == "" {
		return "/"
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if idSeg.MatchString(s) && !assets.MatchString(s) {
			segs[i] = ":id"
		}
	}
	p = strings.Join(segs, "/")
	if len(p) > 120 {
		p = p[:120] + "…"
	}
	return p
}

// refererHost is the referring site, or "" for none or the site itself.
func refererHost(ref, host string) string {
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" {
		return ""
	}
	h := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	if h == strings.TrimPrefix(strings.ToLower(host), "www.") {
		return ""
	}
	return h
}

// Add counts one request.
func (c *Collector) Add(ev Event, resolve Resolver) {
	if ev.Agent == ProbeAgent {
		return // Passify's own uptime check isn't a visitor
	}
	if resolve == nil {
		return
	}
	svc := resolve(ev.Host, ev.Path)
	if svc == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled {
		return
	}
	t := ev.Time.UTC()
	bot := IsBot(ev.Agent)
	mk := key{svc, t.Truncate(time.Minute).Unix()}
	m := c.minutes[mk]
	if m == nil {
		m = &Counts{}
		c.minutes[mk] = m
	}
	m.add(ev, bot)
	hk := key{svc, t.Truncate(time.Hour).Unix()}
	h := c.hours[hk]
	if h == nil {
		h = &Hour{}
		c.hours[hk] = h
	}
	h.add(ev, bot, NormalizePath(ev.Path), refererHost(ev.Referer, ev.Host))
	if !bot && ev.ClientIP != "" {
		day := t.Format("2006-01-02")
		dk := key{svc, time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix()}
		hll := c.days[dk]
		if hll == nil {
			hll = NewHLL()
			c.days[dk] = hll
		}
		hll.Add(c.daySalt(day), ev.ClientIP+"\x00"+ev.Agent)
	}
}

// daySalt is a random value per day, kept only until the day's sketches
// are written; it makes visitor hashes useless for following anyone across
// days. Called with mu held.
func (c *Collector) daySalt(day string) []byte {
	if s, ok := c.salt[day]; ok {
		return s
	}
	var s []byte
	var hexSalt string
	t, _ := time.Parse("2006-01-02", day)
	if err := c.db.QueryRow(`SELECT salt FROM traffic_salts WHERE day=?`, t.Unix()).Scan(&hexSalt); err == nil {
		s, _ = hex.DecodeString(hexSalt)
	}
	if len(s) == 0 {
		s = make([]byte, 16)
		_, _ = rand.Read(s)
		_, _ = c.db.Exec(`INSERT OR IGNORE INTO traffic_salts(day, salt) VALUES(?,?)`, t.Unix(), hex.EncodeToString(s))
	}
	c.salt[day] = s
	return s
}

// Flush writes what was added since the last flush, merged with what the
// tables already hold.
func (c *Collector) Flush(ctx context.Context) error {
	c.mu.Lock()
	minutes, hours, days := c.minutes, c.hours, c.days
	c.minutes, c.hours, c.days = map[key]*Counts{}, map[key]*Hour{}, map[key]*HLL{}
	c.mu.Unlock()
	if len(minutes)+len(hours)+len(days) == 0 {
		return nil
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range minutes {
		var cur Counts
		var raw string
		if tx.QueryRowContext(ctx, `SELECT data FROM traffic_minutes WHERE service_id=? AND ts=?`, k.service, k.ts).Scan(&raw) == nil {
			_ = json.Unmarshal([]byte(raw), &cur)
		}
		cur.Merge(*v)
		b, _ := json.Marshal(cur)
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO traffic_minutes(service_id, ts, data) VALUES(?,?,?)`, k.service, k.ts, string(b)); err != nil {
			return err
		}
	}
	for k, v := range hours {
		var cur Hour
		var raw string
		if tx.QueryRowContext(ctx, `SELECT data FROM traffic_hours WHERE service_id=? AND ts=?`, k.service, k.ts).Scan(&raw) == nil {
			_ = json.Unmarshal([]byte(raw), &cur)
		}
		cur.Merge(*v)
		b, _ := json.Marshal(cur)
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO traffic_hours(service_id, ts, data) VALUES(?,?,?)`, k.service, k.ts, string(b)); err != nil {
			return err
		}
	}
	for k, v := range days {
		cur := NewHLL()
		var raw []byte
		if tx.QueryRowContext(ctx, `SELECT visitors FROM traffic_days WHERE service_id=? AND ts=?`, k.service, k.ts).Scan(&raw) == nil {
			if old, err := ParseHLL(raw); err == nil {
				cur = old
			}
		}
		cur.Merge(v)
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO traffic_days(service_id, ts, visitors) VALUES(?,?,?)`, k.service, k.ts, cur.Bytes()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Prune drops minutes older than 48 hours and hours, days and salts
// older than 90 days.
func (c *Collector) Prune(ctx context.Context, now time.Time) error {
	for _, q := range []struct {
		sql    string
		before time.Time
	}{
		{`DELETE FROM traffic_minutes WHERE ts < ?`, now.Add(-48 * time.Hour)},
		{`DELETE FROM traffic_hours WHERE ts < ?`, now.Add(-90 * 24 * time.Hour)},
		{`DELETE FROM traffic_days WHERE ts < ?`, now.Add(-90 * 24 * time.Hour)},
		// A day's salt is only needed while the day's sketch is still open.
		{`DELETE FROM traffic_salts WHERE day < ?`, now.Add(-48 * time.Hour)},
	} {
		if _, err := c.db.ExecContext(ctx, q.sql, q.before.Unix()); err != nil {
			return err
		}
	}
	c.mu.Lock()
	for d := range c.salt {
		if t, err := time.Parse("2006-01-02", d); err == nil && now.Sub(t) > 48*time.Hour {
			delete(c.salt, d)
		}
	}
	c.mu.Unlock()
	return nil
}

// Forget removes a deleted service's traffic.
func (c *Collector) Forget(ctx context.Context, serviceID string) error {
	for _, t := range []string{"traffic_minutes", "traffic_hours", "traffic_days"} {
		if _, err := c.db.ExecContext(ctx, `DELETE FROM `+t+` WHERE service_id=?`, serviceID); err != nil {
			return err
		}
	}
	return nil
}

// Run follows events until ctx ends, flushing every 30 seconds and pruning
// hourly. events is fed by the proxy's access log.
func (c *Collector) Run(ctx context.Context, events <-chan Event) {
	flush := time.NewTicker(30 * time.Second)
	defer flush.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	resolve := c.resolve()
	refresh := time.NewTicker(15 * time.Second)
	defer refresh.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = c.Flush(fctx)
			cancel()
			return
		case ev := <-events:
			c.Add(ev, resolve)
		case <-refresh.C:
			resolve = c.resolve()
		case <-flush.C:
			if err := c.Flush(ctx); err != nil && !errors.Is(err, context.Canceled) {
				c.log.Warn("traffic flush", "err", err)
			}
		case now := <-prune.C:
			if err := c.Prune(ctx, now); err != nil {
				c.log.Warn("traffic prune", "err", err)
			}
		}
	}
}
