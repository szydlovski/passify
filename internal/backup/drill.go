package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"passify/internal/sqlitefile"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"passify/internal/engine"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// Restore drills: a backup is only as good as its last restore. A drill
// takes the newest copy of every backed-up file (Passify's own data and
// each service's databases and volumes), reads it from S3 when the run went
// offsite (the copy that matters when this server is gone), decrypts it
// and restores it somewhere harmless:
//
//   - Passify's data: unpacked to a temporary folder; the database must
//     pass SQLite's integrity check and every stored secret must open with
//     the restored master key.
//   - Database dumps: loaded into a throwaway server of the same engine and
//     version, with no network; tables and rows are counted.
//   - Volume archives: unpacked in a throwaway container; files counted.
//
// Drills run weekly (DrillConfig) and on demand. A failed drill alerts,
// and automatic updates wait until the last drill passed.

// DrillConfig says when drills run.
type DrillConfig struct {
	Enabled bool `json:"enabled"`
	Weekday int  `json:"weekday"` // 0 = Sunday
	Hour    int  `json:"hour"`    // local hour
}

// DefaultDrillConfig drills every Sunday at 05:00, after the night's
// backups.
func DefaultDrillConfig() DrillConfig { return DrillConfig{Enabled: true, Weekday: 0, Hour: 5} }

const (
	drillConfigKey = "backup.drill.config"
	drillRunsKey   = "backup.drill.runs"
	maxDrills      = 30
	// DrillValidFor is how long a passed drill counts (the update gate).
	DrillValidFor = 8 * 24 * time.Hour
)

// Check is one file a drill restored.
type Check struct {
	Kind    string  `json:"kind"`   // data, postgres, mysql, mariadb, mongo, volume
	Backup  string  `json:"backup"` // system/<run> or apps/<run>
	File    string  `json:"file"`
	Service string  `json:"service,omitempty"`
	Source  string  `json:"source,omitempty"` // "s3" or "local"
	State   string  `json:"state"`            // passed, failed, skipped
	Result  string  `json:"result,omitempty"` // "12 tables, about 3,400 rows"
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error,omitempty"`
	// BackedUpAt is when the restored copy was made.
	BackedUpAt time.Time `json:"backedUpAt"`
}

// Drill is one restore drill.
type Drill struct {
	ID         string    `json:"id"`
	Trigger    string    `json:"trigger"`
	State      string    `json:"state"` // running, passed, failed
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Checks     []Check   `json:"checks"`
	Error      string    `json:"error,omitempty"`
}

// DrillEngine restores into throwaway containers (the engine).
type DrillEngine interface {
	DrillDatabase(ctx context.Context, d *spec.DB, r io.Reader, log io.Writer) (engine.DrillResult, error)
	DrillVolume(ctx context.Context, r io.Reader) (engine.DrillResult, error)
}

func (m *Manager) DrillConfig(ctx context.Context) (DrillConfig, error) {
	c := DefaultDrillConfig()
	_, err := m.load(ctx, drillConfigKey, &c)
	if c.Weekday < 0 || c.Weekday > 6 {
		c.Weekday = 0
	}
	if c.Hour < 0 || c.Hour > 23 {
		c.Hour = 5
	}
	return c, err
}

func (m *Manager) SetDrillConfig(ctx context.Context, c DrillConfig) (DrillConfig, error) {
	if c.Weekday < 0 || c.Weekday > 6 || c.Hour < 0 || c.Hour > 23 {
		return c, errors.New("weekday must be 0–6 (Sunday first) and hour 0–23")
	}
	return c, m.save(ctx, drillConfigKey, c)
}

// Drills is the drill history, newest first.
func (m *Manager) Drills(ctx context.Context) ([]Drill, error) {
	out := []Drill{}
	_, err := m.load(ctx, drillRunsKey, &out)
	return out, err
}

func (m *Manager) saveDrill(ctx context.Context, d Drill) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, _ := m.Drills(ctx)
	out := []Drill{d}
	for _, o := range old {
		if o.ID != d.ID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > maxDrills {
		out = out[:maxDrills]
	}
	if err := m.save(ctx, drillRunsKey, out); err != nil {
		m.log.Error("save drill history", "err", err)
	}
}

// Drilling is the id of the drill in progress, if any.
func (m *Manager) Drilling() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drilling
}

// ErrDrillBusy means a drill is already running.
var ErrDrillBusy = errors.New("a restore drill is already running")

func (m *Manager) beginDrill(trigger string) (Drill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drilling != "" {
		return Drill{}, ErrDrillBusy
	}
	id := time.Now().UTC().Format("20060102-150405.000")
	m.drilling = id
	return Drill{ID: id, Trigger: trigger, State: "running", StartedAt: time.Now().UTC(), Checks: []Check{}}, nil
}

func (m *Manager) endDrill() {
	m.mu.Lock()
	m.drilling = ""
	m.mu.Unlock()
}

// StartDrill begins a drill in the background.
func (m *Manager) StartDrill(trigger string) (Drill, error) {
	d, err := m.beginDrill(trigger)
	if err != nil {
		return d, err
	}
	m.saveDrill(context.Background(), d)
	go func() {
		d := m.drill(context.Background(), d)
		m.endDrill()
		if m.OnDrill != nil {
			m.OnDrill(d)
		}
	}()
	return d, nil
}

// RunDrill runs a drill and waits for it (the CLI, tests).
func (m *Manager) RunDrill(ctx context.Context, trigger string) (Drill, error) {
	d, err := m.beginDrill(trigger)
	if err != nil {
		return d, err
	}
	defer m.endDrill()
	d = m.drill(ctx, d)
	if d.State != "passed" {
		return d, errors.New(d.Error)
	}
	return d, nil
}

// DrillGate answers "may Passify update itself now?": the last finished
// drill passed less than DrillValidFor ago. ok is also true while drills
// have nothing to check (no backups yet), so a new server still updates.
func (m *Manager) DrillGate(ctx context.Context) (ok bool, why string) {
	drills, err := m.Drills(ctx)
	if err != nil {
		return false, "drill history unreadable: " + err.Error()
	}
	for _, d := range drills {
		switch d.State {
		case "running":
			continue
		case "passed":
			if age := time.Since(d.FinishedAt); age > DrillValidFor {
				return false, fmt.Sprintf("the last restore drill passed %d days ago; run one first", int(age.Hours()/24))
			}
			return true, ""
		case "empty":
			return true, ""
		default:
			return false, "the last restore drill failed: " + d.Error
		}
	}
	return false, "no restore drill has run yet"
}

// drillTarget is one file to restore.
type drillTarget struct {
	kind Kind
	run  Run
	item Item
}

// targets picks the newest good copy of every file: Passify's data from
// the newest successful system run, and each app item (by file name) from
// the newest run that verified it. Runs whose files are gone everywhere
// are passed over.
func (m *Manager) targets(ctx context.Context) ([]drillTarget, error) {
	var out []drillTarget
	sys, err := m.Runs(ctx, System)
	if err != nil {
		return nil, err
	}
	for _, r := range sys {
		if r.State == "succeeded" && (r.Local || r.Offsite) {
			for _, it := range r.Items {
				if it.Kind == "data" && it.Verified {
					out = append(out, drillTarget{System, r, it})
				}
			}
			break
		}
	}
	apps, err := m.Runs(ctx, Apps)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, r := range apps {
		if r.State == "running" || !(r.Local || r.Offsite) {
			continue
		}
		for _, it := range r.Items {
			if it.Error != "" || !it.Verified || it.Name == "" || seen[it.Name] {
				continue
			}
			seen[it.Name] = true
			out = append(out, drillTarget{Apps, r, it})
		}
	}
	return out, nil
}

func (m *Manager) drill(ctx context.Context, d Drill) Drill {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	targets, err := m.targets(ctx)
	if err != nil {
		return m.finishDrill(ctx, d, err)
	}
	if len(targets) == 0 {
		d.State, d.FinishedAt = "empty", time.Now().UTC()
		d.Error = "nothing to restore yet: no backup has finished"
		m.saveDrill(context.WithoutCancel(ctx), d)
		return d
	}
	m.log.Info("restore drill started", "drill", d.ID, "files", len(targets))
	var failed []string
	for _, t := range targets {
		c := m.drillOne(ctx, t)
		d.Checks = append(d.Checks, c)
		m.saveDrill(ctx, d)
		if c.State == "failed" {
			failed = append(failed, c.File+": "+c.Error)
		}
	}
	if len(failed) > 0 {
		return m.finishDrill(ctx, d, errors.New(strings.Join(failed, "; ")))
	}
	return m.finishDrill(ctx, d, nil)
}

func (m *Manager) finishDrill(ctx context.Context, d Drill, err error) Drill {
	d.FinishedAt = time.Now().UTC()
	if err != nil {
		d.State, d.Error = "failed", err.Error()
		m.log.Error("restore drill failed", "drill", d.ID, "err", err)
	} else {
		d.State = "passed"
		m.log.Info("restore drill passed", "drill", d.ID, "files", len(d.Checks))
	}
	m.saveDrill(context.WithoutCancel(ctx), d)
	return d
}

func (m *Manager) drillOne(ctx context.Context, t drillTarget) (c Check) {
	c = Check{Kind: t.item.Kind, Backup: string(t.kind) + "/" + t.run.ID, File: t.item.Name, Service: t.item.Service,
		BackedUpAt: t.run.StartedAt}
	start := time.Now()
	defer func() {
		c.Seconds = time.Since(start).Round(100 * time.Millisecond).Seconds()
		if c.Error != "" && c.State == "" {
			c.State = "failed"
		}
		if c.State == "" {
			c.State = "passed"
		}
	}()
	var rc io.ReadCloser
	if t.item.Kind == "data" || t.item.Kind == "sqlite" || t.item.Kind == "volume" {
		r, src, err := m.openFor(ctx, t.kind, t.run, t.item.Name)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		rc, c.Source = r, src
	} else {
		// A database's drill server can take a minute to start, and an S3
		// download left that long unread may be cut off: open it once the
		// server reads.
		lz := &lazyFile{open: func() (io.ReadCloser, string, error) { return m.openFor(ctx, t.kind, t.run, t.item.Name) }}
		defer func() { c.Source = lz.src }()
		rc = lz
	}
	defer rc.Close()
	de, ok := m.eng.(DrillEngine)
	switch {
	case t.item.Kind == "data":
		in, err := drillData(ctx, rc)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = fmt.Sprintf("%d projects, %d services, %d secrets opened", in.Projects, in.Services, in.Secrets)
	case t.item.Kind == "sqlite":
		in, err := sqlitefile.Check(ctx, rc)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = engine.DrillResult{Tables: in.Tables, Rows: in.Rows}.Summary("sqlite")
	case !ok:
		c.State, c.Error = "skipped", "this engine can't run drills"
	case t.item.Kind == "volume":
		res, err := de.DrillVolume(ctx, rc)
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = res.Summary("volume")
	default:
		db, err := m.drillDB(ctx, t.item)
		if err != nil {
			c.State, c.Error = "skipped", err.Error()
			return c
		}
		var log strings.Builder
		res, err := de.DrillDatabase(ctx, db, rc, &limitedWriter{w: &log, n: 8 << 10})
		if err != nil {
			c.Error = err.Error()
			return c
		}
		c.Result = res.Summary(db.Engine)
	}
	return c
}

// drillDB finds the engine and version a dump came from: the service's
// deployed database, or the compose service it was adopted from.
func (m *Manager) drillDB(ctx context.Context, it Item) (*spec.DB, error) {
	s, err := m.st.Service(ctx, it.ServiceID)
	if err != nil {
		return nil, fmt.Errorf("the service is gone, so its database version is unknown")
	}
	if s.DeployedRevision > 0 {
		if sp, err := m.st.Spec(ctx, s.ID, s.DeployedRevision); err == nil {
			s.Spec = sp
		}
	}
	if s.Spec == nil {
		return nil, fmt.Errorf("the service isn't deployed")
	}
	if part, _, ok := strings.Cut(it.Database, "/"); ok && s.Spec.Kind == spec.KindCompose {
		_, d, err := m.eng.ComposeDatabase(ctx, s, part)
		if err != nil {
			return nil, err
		}
		if d == nil || d.Version == "" {
			return nil, fmt.Errorf("the compose database's version is unknown")
		}
		return d, nil
	}
	if s.Spec.Database == nil {
		return nil, fmt.Errorf("the service has no database settings")
	}
	return s.Spec.Database, nil
}

// openFor opens a run's file for a drill: from S3 when the run went
// offsite, else from this server.
func (m *Manager) openFor(ctx context.Context, k Kind, r Run, name string) (io.ReadCloser, string, error) {
	if r.Offsite {
		dest, err := m.destination(ctx, k)
		if err == nil && dest.S3 != nil {
			src, err := newS3(*dest.S3).Get(ctx, string(k)+"/"+r.ID+"/"+name)
			if err != nil {
				return nil, "", fmt.Errorf("read from S3: %w", err)
			}
			rd, err := Decrypt(src, m.key)
			if err != nil {
				src.Close()
				return nil, "", err
			}
			return readCloser{rd, src}, "s3", nil
		}
	}
	rc, err := m.Open(ctx, k, r.ID, name)
	return rc, "local", err
}

type readCloser struct {
	io.Reader
	io.Closer
}

// drillData unpacks Passify's data archive to a temporary folder and
// inspects the database with the restored master key.
func drillData(ctx context.Context, r io.Reader) (store.Inspection, error) {
	dir, err := os.MkdirTemp("", "passify-drill-")
	if err != nil {
		return store.Inspection{}, err
	}
	defer os.RemoveAll(dir)
	if err := RestoreDataArchive(r, dir, false, nil); err != nil {
		return store.Inspection{}, err
	}
	keyPath := filepath.Join(dir, "master.key")
	if _, err := os.Stat(keyPath); err != nil {
		return store.Inspection{}, errors.New("the archive has no master.key, so no secret could be read")
	}
	box, err := secret.Open(keyPath)
	if err != nil {
		return store.Inspection{}, err
	}
	return store.InspectFile(ctx, filepath.Join(dir, dbName), box)
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(l.n, len(p))
		l.n -= k
		_, _ = l.w.Write(p[:k])
	}
	return len(p), nil
}

// drillDue: the configured weekday and hour, and no scheduled drill yet
// today.
func (m *Manager) drillDue(ctx context.Context, now time.Time) bool {
	cfg, err := m.DrillConfig(ctx)
	if err != nil || !cfg.Enabled || int(now.Weekday()) != cfg.Weekday || now.Hour() != cfg.Hour {
		return false
	}
	drills, err := m.Drills(ctx)
	if err != nil {
		return false
	}
	for _, d := range drills {
		if d.Trigger == "schedule" && sameDay(now, d.StartedAt) {
			return false
		}
	}
	return true
}

func (m *Manager) save(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return m.st.SetSetting(ctx, key, b)
}

// lazyFile opens a backup file on its first read.
type lazyFile struct {
	open func() (io.ReadCloser, string, error)
	rc   io.ReadCloser
	src  string
	err  error
}

func (l *lazyFile) Read(p []byte) (int, error) {
	if l.rc == nil && l.err == nil {
		l.rc, l.src, l.err = l.open()
		if l.err != nil {
			l.err = fmt.Errorf("read the backup: %w", l.err)
		}
	}
	if l.err != nil {
		return 0, l.err
	}
	return l.rc.Read(p)
}

func (l *lazyFile) Close() error {
	if l.rc != nil {
		return l.rc.Close()
	}
	return nil
}
