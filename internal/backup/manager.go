package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"passify/internal/spec"
	"passify/internal/store"
)

const (
	keyConfig = "backup.config"
	keyRuns   = "backup.runs"
	maxRuns   = 60
)

// Config is how and when backups run.
type Config struct {
	Enabled   bool      `json:"enabled"`
	Hour      int       `json:"hour"`      // local hour of the nightly run, 0–23
	KeepLocal int       `json:"keepLocal"` // runs kept on this server
	KeepDays  int       `json:"keepDays"`  // days kept in S3
	S3        *S3Config `json:"s3,omitempty"`
}

// DefaultConfig backs up nightly at 03:00, keeps 3 runs here and 14 days
// off the server.
func DefaultConfig() Config { return Config{Enabled: true, Hour: 3, KeepLocal: 3, KeepDays: 14} }

func (c *Config) normalize() {
	if c.Hour < 0 || c.Hour > 23 {
		c.Hour = 3
	}
	if c.KeepLocal < 1 {
		c.KeepLocal = 3
	}
	if c.KeepDays < 1 {
		c.KeepDays = 14
	}
}

// Item is one file of a run: the data archive or one database's dump.
type Item struct {
	Kind      string `json:"kind"` // data, postgres
	Name      string `json:"name"` // file name within the run
	ServiceID string `json:"serviceId,omitempty"`
	Service   string `json:"service,omitempty"` // project.environment.name
	Database  string `json:"database,omitempty"`
	Size      int64  `json:"size"`
	Verified  bool   `json:"verified"`
	Uploaded  bool   `json:"uploaded"`
	Error     string `json:"error,omitempty"`
}

// Run is one backup run.
type Run struct {
	ID         string    `json:"id"` // 20261210-030000, also its folder name
	Trigger    string    `json:"trigger"`
	State      string    `json:"state"` // running, succeeded, failed
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Items      []Item    `json:"items"`
	Error      string    `json:"error,omitempty"`
	Offsite    bool      `json:"offsite"` // an S3 destination was set
	Local      bool      `json:"local"`   // its files are still on this server
}

// Postgres dumps and restores databases (the engine).
type Postgres interface {
	DumpPostgres(ctx context.Context, serviceID, admin, db string, w io.Writer) error
	VerifyDump(ctx context.Context, serviceID string, r io.Reader) error
	RestorePostgres(ctx context.Context, serviceID, admin, db string, create bool, r io.Reader, log io.Writer) error
}

// Manager runs backups and keeps their history.
type Manager struct {
	st      *store.Store
	pg      Postgres
	dataDir string
	log     *slog.Logger
	key     Key
	// OnFinish is called after every run (alerts).
	OnFinish func(Run)

	mu      sync.Mutex
	running string
}

// New loads (or creates) the backup key in dataDir.
func New(st *store.Store, pg Postgres, dataDir string, log *slog.Logger) (*Manager, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "backups"), 0o700); err != nil {
		return nil, err
	}
	k, err := LoadOrCreateKey(filepath.Join(dataDir, KeyFile))
	if err != nil {
		return nil, fmt.Errorf("backup key: %w", err)
	}
	return &Manager{st: st, pg: pg, dataDir: dataDir, log: log, key: k}, nil
}

// Key is the backup encryption key, as people copy it.
func (m *Manager) Key() string { return m.key.String() }

func (m *Manager) Config(ctx context.Context) (Config, error) {
	b, err := m.st.Setting(ctx, keyConfig)
	if errors.Is(err, store.ErrNotFound) {
		return DefaultConfig(), nil
	}
	if err != nil {
		return Config{}, err
	}
	c := DefaultConfig()
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, err
	}
	c.normalize()
	return c, nil
}

// SetConfig saves c. An S3 secret left blank keeps the stored one.
func (m *Manager) SetConfig(ctx context.Context, c Config) (Config, error) {
	c.normalize()
	if c.S3 != nil {
		c.S3.Endpoint = strings.TrimSuffix(strings.TrimSpace(c.S3.Endpoint), "/")
		c.S3.Bucket = strings.TrimSpace(c.S3.Bucket)
		c.S3.Region = strings.TrimSpace(c.S3.Region)
		c.S3.AccessKeyID = strings.TrimSpace(c.S3.AccessKeyID)
		c.S3.Prefix = strings.TrimLeft(strings.TrimSpace(c.S3.Prefix), "/")
		if c.S3.Prefix != "" && !strings.HasSuffix(c.S3.Prefix, "/") {
			c.S3.Prefix += "/"
		}
		if c.S3.SecretAccessKey == "" {
			if old, err := m.Config(ctx); err == nil && old.S3 != nil && old.S3.AccessKeyID == c.S3.AccessKeyID {
				c.S3.SecretAccessKey = old.S3.SecretAccessKey
			}
		}
		if err := c.S3.Validate(); err != nil {
			return c, err
		}
	}
	b, _ := json.Marshal(c)
	return c, m.st.SetSetting(ctx, keyConfig, b)
}

// TestS3 checks that the destination accepts, lists and deletes a file.
func (m *Manager) TestS3(ctx context.Context, c S3Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Join(m.dataDir, "backups"), ".probe-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, _ = f.WriteString("passify write test\n")
	f.Close()
	s3 := newS3(c)
	name := ".passify-write-test"
	if err := s3.Put(ctx, name, f.Name()); err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	if _, err := s3.List(ctx); err != nil {
		return fmt.Errorf("list: %w", err)
	}
	if err := s3.Delete(ctx, name); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	return nil
}

// Runs is the history, newest first, marked with what is still local.
func (m *Manager) Runs(ctx context.Context) ([]Run, error) {
	runs, err := m.loadRuns(ctx)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		_, err := os.Stat(m.runDir(runs[i].ID))
		runs[i].Local = err == nil
	}
	return runs, nil
}

func (m *Manager) loadRuns(ctx context.Context) ([]Run, error) {
	b, err := m.st.Setting(ctx, keyRuns)
	if errors.Is(err, store.ErrNotFound) {
		return []Run{}, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []Run
	if err := json.Unmarshal(b, &runs); err != nil {
		return nil, err
	}
	return runs, nil
}

func (m *Manager) saveRun(ctx context.Context, r Run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	runs, err := m.loadRuns(ctx)
	if err != nil {
		runs = nil
	}
	out := []Run{r}
	for _, o := range runs {
		if o.ID != r.ID {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > maxRuns {
		out = out[:maxRuns]
	}
	b, _ := json.Marshal(out)
	if err := m.st.SetSetting(ctx, keyRuns, b); err != nil {
		m.log.Error("save backup history", "err", err)
	}
}

// Running is the id of the run in progress, if any.
func (m *Manager) Running() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

// ErrBusy means a run is already in progress.
var ErrBusy = errors.New("a backup is already running")

var runIDRe = regexp.MustCompile(`^\d{8}-\d{6}$`)

func (m *Manager) runDir(id string) string { return filepath.Join(m.dataDir, "backups", id) }

// Start begins a run in the background and returns it.
func (m *Manager) Start(trigger string) (Run, error) {
	m.mu.Lock()
	if m.running != "" {
		m.mu.Unlock()
		return Run{}, ErrBusy
	}
	id := time.Now().UTC().Format("20060102-150405")
	m.running = id
	m.mu.Unlock()
	r := Run{ID: id, Trigger: trigger, State: "running", StartedAt: time.Now().UTC(), Items: []Item{}}
	m.saveRun(context.Background(), r)
	go func() {
		r := m.run(context.Background(), r)
		m.mu.Lock()
		m.running = ""
		m.mu.Unlock()
		if m.OnFinish != nil {
			m.OnFinish(r)
		}
	}()
	return r, nil
}

// RunNow runs a backup and waits for it (the CLI, tests).
func (m *Manager) RunNow(ctx context.Context, trigger string) (Run, error) {
	m.mu.Lock()
	if m.running != "" {
		m.mu.Unlock()
		return Run{}, ErrBusy
	}
	id := time.Now().UTC().Format("20060102-150405")
	m.running = id
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.running = ""
		m.mu.Unlock()
	}()
	r := m.run(ctx, Run{ID: id, Trigger: trigger, State: "running", StartedAt: time.Now().UTC(), Items: []Item{}})
	if r.State != "succeeded" {
		return r, errors.New(r.Error)
	}
	return r, nil
}

func (m *Manager) run(ctx context.Context, r Run) Run {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	cfg, err := m.Config(ctx)
	if err != nil {
		return m.finish(ctx, r, err)
	}
	dir := m.runDir(r.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return m.finish(ctx, r, err)
	}
	var s3 *s3Client
	if cfg.S3 != nil {
		s3 = newS3(*cfg.S3)
		r.Offsite = true
	}
	m.log.Info("backup started", "run", r.ID, "trigger", r.Trigger, "offsite", r.Offsite)

	// 1. Passify's own state.
	data := Item{Kind: "data", Name: "data.tar.gz.pfyb"}
	m.backupItem(ctx, &data, filepath.Join(dir, data.Name), s3, r.ID, func(w io.Writer) error {
		return WriteDataArchive(ctx, w, m.dataDir, m.st.Snapshot)
	}, func(rd io.Reader) error {
		return verifyDataArchive(rd)
	})
	r.Items = append(r.Items, data)
	m.saveRun(ctx, r)

	// 2. Every database of every deployed Postgres service.
	svcs, err := m.st.AllDeployed(ctx)
	if err != nil {
		return m.finish(ctx, r, err)
	}
	for _, s := range svcs {
		if s.Kind != spec.KindPostgres || s.Spec == nil || s.Spec.Postgres == nil {
			continue
		}
		p := s.Spec.Postgres
		target := s.Project + "." + s.Environment + "." + s.Name
		dbs := []string{p.Database}
		for _, d := range p.Databases {
			dbs = append(dbs, d.Name)
		}
		for _, db := range dbs {
			it := Item{Kind: "postgres", ServiceID: s.ID, Service: target, Database: db,
				Name: "pg-" + target + "-" + db + ".dump.pfyb"}
			if s.Desired == "stopped" {
				it.Error = "service is stopped; not backed up"
			} else {
				m.backupItem(ctx, &it, filepath.Join(dir, it.Name), s3, r.ID, func(w io.Writer) error {
					return m.pg.DumpPostgres(ctx, s.ID, p.User, db, w)
				}, func(rd io.Reader) error {
					return m.pg.VerifyDump(ctx, s.ID, rd)
				})
			}
			r.Items = append(r.Items, it)
			m.saveRun(ctx, r)
		}
	}

	// 3. Retention.
	m.pruneLocal(cfg.KeepLocal, r.ID)
	if s3 != nil {
		if err := m.pruneRemote(ctx, s3, cfg.KeepDays); err != nil {
			m.log.Warn("backup retention in S3", "err", err)
		}
	}

	var failed []string
	for _, it := range r.Items {
		if it.Error != "" && !strings.HasSuffix(it.Error, "not backed up") {
			failed = append(failed, it.Name+": "+it.Error)
		}
	}
	if len(failed) > 0 {
		return m.finish(ctx, r, errors.New(strings.Join(failed, "; ")))
	}
	return m.finish(ctx, r, nil)
}

func (m *Manager) finish(ctx context.Context, r Run, err error) Run {
	r.FinishedAt = time.Now().UTC()
	if err != nil {
		r.State, r.Error = "failed", err.Error()
		m.log.Error("backup failed", "run", r.ID, "err", err)
	} else {
		r.State = "succeeded"
		m.log.Info("backup done", "run", r.ID, "items", len(r.Items), "offsite", r.Offsite)
	}
	m.saveRun(context.WithoutCancel(ctx), r)
	return r
}

// backupItem writes one encrypted file, reads it back through verify, and
// uploads it.
func (m *Manager) backupItem(ctx context.Context, it *Item, path string, s3 *s3Client, runID string,
	write func(io.Writer) error, verify func(io.Reader) error) {
	if err := writeEncrypted(path, m.key, write); err != nil {
		it.Error = err.Error()
		_ = os.Remove(path)
		return
	}
	if st, err := os.Stat(path); err == nil {
		it.Size = st.Size()
	}
	if err := m.verifyFile(path, verify); err != nil {
		it.Error = "verify: " + err.Error()
		return
	}
	it.Verified = true
	if s3 != nil {
		if err := s3.Put(ctx, runID+"/"+it.Name, path); err != nil {
			it.Error = "upload: " + err.Error()
			return
		}
		it.Uploaded = true
	}
}

func writeEncrypted(path string, k Key, write func(io.Writer) error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	enc, err := Encrypt(f, k)
	if err != nil {
		return err
	}
	if err := write(enc); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return f.Sync()
}

func (m *Manager) verifyFile(path string, verify func(io.Reader) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	rd, err := Decrypt(f, m.key)
	if err != nil {
		return err
	}
	if err := verify(rd); err != nil {
		return err
	}
	// Whatever verify left unread must still decrypt.
	_, err = io.Copy(io.Discard, rd)
	return err
}

// verifyDataArchive reads a data archive to the end and checks it holds
// the database and the master key.
func verifyDataArchive(r io.Reader) error {
	dir, err := os.MkdirTemp("", "passify-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	return RestoreDataArchive(r, dir, false, func(path string) error { return store.CheckFile(context.Background(), path) })
}

func (m *Manager) pruneLocal(keep int, current string) {
	ents, _ := os.ReadDir(filepath.Join(m.dataDir, "backups"))
	var ids []string
	for _, e := range ents {
		if e.IsDir() && runIDRe.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	for i, id := range ids {
		if i >= keep && id != current {
			_ = os.RemoveAll(m.runDir(id))
		}
	}
}

// pruneRemote deletes runs older than keepDays from S3, but always keeps
// the three newest runs, so a long outage never empties the bucket.
func (m *Manager) pruneRemote(ctx context.Context, s3 *s3Client, keepDays int) error {
	objs, err := s3.List(ctx)
	if err != nil {
		return err
	}
	byRun := map[string][]string{}
	for _, o := range objs {
		id, _, ok := strings.Cut(o.Key, "/")
		if ok && runIDRe.MatchString(id) {
			byRun[id] = append(byRun[id], o.Key)
		}
	}
	var ids []string
	for id := range byRun {
		ids = append(ids, id)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	cutoff := time.Now().UTC().AddDate(0, 0, -keepDays)
	for i, id := range ids {
		t, err := time.Parse("20060102-150405", id)
		if err != nil || i < 3 || t.After(cutoff) {
			continue
		}
		for _, k := range byRun[id] {
			if err := s3.Delete(ctx, k); err != nil {
				return err
			}
		}
		m.log.Info("old backup removed from S3", "run", id)
	}
	return nil
}

// Open returns a run's file, decrypted, from this server or else from S3.
func (m *Manager) Open(ctx context.Context, runID, name string) (io.ReadCloser, error) {
	if !runIDRe.MatchString(runID) || name != filepath.Base(name) || !strings.HasSuffix(name, ".pfyb") {
		return nil, errors.New("no such backup file")
	}
	var src io.ReadCloser
	if f, err := os.Open(filepath.Join(m.runDir(runID), name)); err == nil {
		src = f
	} else {
		cfg, err := m.Config(ctx)
		if err != nil {
			return nil, err
		}
		if cfg.S3 == nil {
			return nil, fmt.Errorf("%s/%s is no longer on this server and no S3 destination is set", runID, name)
		}
		if src, err = newS3(*cfg.S3).Get(ctx, runID+"/"+name); err != nil {
			return nil, err
		}
	}
	rd, err := Decrypt(src, m.key)
	if err != nil {
		src.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{rd, src}, nil
}

// Loop runs the nightly backup at the configured hour until ctx ends.
func (m *Manager) Loop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if m.due(ctx, now) {
				if _, err := m.Start("schedule"); err != nil && !errors.Is(err, ErrBusy) {
					m.log.Error("scheduled backup", "err", err)
				}
			}
		}
	}
}

// due says whether the nightly run should start: it is the configured hour
// (server time) and no scheduled run started today.
func (m *Manager) due(ctx context.Context, now time.Time) bool {
	cfg, err := m.Config(ctx)
	if err != nil || !cfg.Enabled || now.Hour() != cfg.Hour {
		return false
	}
	runs, err := m.loadRuns(ctx)
	if err != nil {
		return false
	}
	y, mo, d := now.Date()
	for _, r := range runs {
		if r.Trigger != "schedule" {
			continue
		}
		ly, lmo, ld := r.StartedAt.In(now.Location()).Date()
		if ly == y && lmo == mo && ld == d {
			return false
		}
	}
	return true
}

// Dir is where runs are kept on this server.
func (m *Manager) Dir() string { return filepath.Join(m.dataDir, "backups") }
