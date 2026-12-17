package backup

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"passify/internal/sqlitefile"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"passify/internal/engine"
	"passify/internal/spec"
	"passify/internal/store"
)

// Two separate backup systems share the machinery here:
//
//   - System: Passify's own state (the data directory). Automatic and on by
//     default, kept on this server as a best effort and, once one is set,
//     in S3: the real protection against losing the server.
//   - Apps: the client apps' data. Nothing is backed up until a service
//     gets a policy naming which of its databases and volumes to save and
//     when; a service with hundreds of GB of files stays out unless asked.
//
// Each has its own destination, history and files (data/backups/<kind>/
// on this server, <prefix><kind>/ in its storage location, see storage.go).

// Kind is which backup system a run belongs to.
type Kind string

const (
	System Kind = "system"
	Apps   Kind = "apps"
)

func (k Kind) valid() bool { return k == System || k == Apps }

func (k Kind) configKey() string {
	if k == System {
		return "backup.config"
	}
	return "backup.apps.config"
}

func (k Kind) runsKey() string {
	if k == System {
		return "backup.runs"
	}
	return "backup.apps.runs"
}

const maxRuns = 60

// Destination is where a backup system keeps its files.
type Destination struct {
	Local     bool   `json:"local"`             // keep copies on this server
	KeepLocal int    `json:"keepLocal"`         // runs kept on this server
	KeepDays  int    `json:"keepDays"`          // days kept in S3
	Storage   string `json:"storage,omitempty"` // storage location id; "" keeps files here only
	// S3 is the storage location's settings, filled in when a run needs them.
	S3 *S3Config `json:"-"`
}

func (d *Destination) normalize() {
	if d.KeepLocal < 1 {
		d.KeepLocal = 3
	}
	if d.KeepDays < 1 {
		d.KeepDays = 14
	}
}

// SystemConfig: the nightly backup of Passify itself.
type SystemConfig struct {
	Enabled bool `json:"enabled"`
	Hour    int  `json:"hour"` // local hour, 0–23
	Destination
}

// DefaultSystemConfig backs Passify up nightly at 03:00 and keeps 3 runs
// here; S3 is added by the user.
func DefaultSystemConfig() SystemConfig {
	return SystemConfig{Enabled: true, Hour: 3, Destination: Destination{Local: true, KeepLocal: 3, KeepDays: 14}}
}

// Policy says what of one service to back up, and when.
type Policy struct {
	ServiceID string   `json:"serviceId"`
	Enabled   bool     `json:"enabled"`
	Hour      int      `json:"hour"`                // local hour of the daily run
	Databases []string `json:"databases,omitempty"` // Postgres databases (pg_dump)
	Volumes   []string `json:"volumes,omitempty"`   // the spec's named volumes (tar)
	SQLite    []string `json:"sqlite,omitempty"`    // SQLite files in them, as <volume>/<path>
}

// Empty reports whether the policy names nothing to back up.
func (p Policy) Empty() bool { return len(p.Databases)+len(p.Volumes)+len(p.SQLite) == 0 }

// AppConfig: backups of client apps.
type AppConfig struct {
	Destination
	Policies []Policy `json:"policies"`
}

// DefaultAppConfig keeps 2 runs here and 14 days in S3, with no policies.
func DefaultAppConfig() AppConfig {
	return AppConfig{Destination: Destination{Local: true, KeepLocal: 2, KeepDays: 14}, Policies: []Policy{}}
}

// Item is one file of a run.
type Item struct {
	Kind      string `json:"kind"` // data, postgres (or another engine), sqlite, volume
	Name      string `json:"name"` // file name within the run
	ServiceID string `json:"serviceId,omitempty"`
	Service   string `json:"service,omitempty"` // project.environment.name
	Database  string `json:"database,omitempty"`
	Volume    string `json:"volume,omitempty"`
	Size      int64  `json:"size"`
	Verified  bool   `json:"verified"`
	Uploaded  bool   `json:"uploaded"`
	Error     string `json:"error,omitempty"`
}

// Run is one backup run.
type Run struct {
	ID         string    `json:"id"` // 20261210-030000, also its folder name
	Kind       Kind      `json:"kind"`
	Trigger    string    `json:"trigger"`
	State      string    `json:"state"` // running, succeeded, failed
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Items      []Item    `json:"items"`
	Error      string    `json:"error,omitempty"`
	Offsite    bool      `json:"offsite"` // an S3 destination was set
	Local      bool      `json:"local"`   // its files are still on this server
}

// Engine dumps and restores app data (the engine).
type Engine interface {
	DumpDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, w io.Writer) error
	VerifyDatabaseDump(ctx context.Context, serviceID string, d *spec.DB, r io.Reader) error
	RestoreDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, create bool, r io.Reader, log io.Writer) error
	// ServiceVolumes maps a service's named volumes to Docker volumes.
	ServiceVolumes(ctx context.Context, s store.Service) (map[string]string, error)
	// ComposeDatabases finds databases in a compose stack; ComposeDatabase
	// returns where to dump one adopted database, and its settings.
	ComposeDatabases(ctx context.Context, s store.Service) ([]engine.ComposeDB, error)
	ComposeDatabase(ctx context.Context, s store.Service, composeService string) (string, *spec.DB, error)
	DumpVolume(ctx context.Context, vol string, w io.Writer) error
	RestoreVolume(ctx context.Context, vol string, r io.Reader) error
	// DumpSQLite writes a gzipped copy of a SQLite file in a volume.
	DumpSQLite(ctx context.Context, vol, path string, w io.Writer) error
}

// Manager runs both backup systems and keeps their history.
type Manager struct {
	st      *store.Store
	eng     Engine
	dataDir string
	log     *slog.Logger
	key     Key
	// OnFinish is called after every run (alerts).
	OnFinish func(Run)
	// OnDrill is called after every restore drill (alerts).
	OnDrill func(Drill)

	mu       sync.Mutex
	running  map[Kind]string
	drilling string

	storeMu   sync.Mutex // storage location changes
	migrateMu sync.Mutex
	migrated  bool
}

// New loads (or creates) the backup key in dataDir.
func New(st *store.Store, eng Engine, dataDir string, log *slog.Logger) (*Manager, error) {
	for _, k := range []Kind{System, Apps} {
		if err := os.MkdirAll(filepath.Join(dataDir, "backups", string(k)), 0o700); err != nil {
			return nil, err
		}
	}
	key, err := LoadOrCreateKey(filepath.Join(dataDir, KeyFile))
	if err != nil {
		return nil, fmt.Errorf("backup key: %w", err)
	}
	return &Manager{st: st, eng: eng, dataDir: dataDir, log: log, key: key, running: map[Kind]string{}}, nil
}

// Key is the backup encryption key, as people copy it.
func (m *Manager) Key() string { return m.key.String() }

func (m *Manager) load(ctx context.Context, key string, into any) (bool, error) {
	b, err := m.st.Setting(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, into)
}

func (m *Manager) SystemConfig(ctx context.Context) (SystemConfig, error) {
	c := DefaultSystemConfig()
	if err := m.migrateStorage(ctx); err != nil {
		return c, err
	}
	_, err := m.load(ctx, System.configKey(), &c)
	if c.Hour < 0 || c.Hour > 23 {
		c.Hour = 3
	}
	c.Local = true // Passify's own backups always stay here too
	c.normalize()
	return c, err
}

func (m *Manager) AppConfig(ctx context.Context) (AppConfig, error) {
	c := DefaultAppConfig()
	if err := m.migrateStorage(ctx); err != nil {
		return c, err
	}
	_, err := m.load(ctx, Apps.configKey(), &c)
	c.normalize()
	if c.Policies == nil {
		c.Policies = []Policy{}
	}
	return c, err
}

// destination is where a system's files go, with the location's S3
// settings filled in.
func (m *Manager) destination(ctx context.Context, k Kind) (Destination, error) {
	var d Destination
	if k == System {
		c, err := m.SystemConfig(ctx)
		if err != nil {
			return d, err
		}
		d = c.Destination
	} else {
		c, err := m.AppConfig(ctx)
		if err != nil {
			return d, err
		}
		d = c.Destination
	}
	return d, m.resolve(ctx, &d)
}

// checkStorage reports a storage id that names no location.
func (m *Manager) checkStorage(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	_, err := m.Location(ctx, id)
	return err
}

// prepareS3 cleans up an S3 config; a blank secret keeps old's.
func prepareS3(c *S3Config, old *S3Config) error {
	if c == nil {
		return nil
	}
	c.Endpoint = strings.TrimSuffix(strings.TrimSpace(c.Endpoint), "/")
	c.Bucket = strings.TrimSpace(c.Bucket)
	c.Region = strings.TrimSpace(c.Region)
	c.AccessKeyID = strings.TrimSpace(c.AccessKeyID)
	c.Prefix = strings.TrimLeft(strings.TrimSpace(c.Prefix), "/")
	if c.Prefix != "" && !strings.HasSuffix(c.Prefix, "/") {
		c.Prefix += "/"
	}
	if c.SecretAccessKey == "" && old != nil && old.AccessKeyID == c.AccessKeyID {
		c.SecretAccessKey = old.SecretAccessKey
	}
	return c.Validate()
}

// SetSystemConfig saves c.
func (m *Manager) SetSystemConfig(ctx context.Context, c SystemConfig) (SystemConfig, error) {
	if c.Hour < 0 || c.Hour > 23 {
		return c, errors.New("hour must be 0–23")
	}
	if err := m.checkStorage(ctx, c.Storage); err != nil {
		return c, err
	}
	c.Local = true
	c.normalize()
	b, _ := json.Marshal(c)
	return c, m.st.SetSetting(ctx, System.configKey(), b)
}

// SetAppDestination saves where app backups go, keeping the policies.
func (m *Manager) SetAppDestination(ctx context.Context, d Destination) (AppConfig, error) {
	c, err := m.AppConfig(ctx)
	if err != nil {
		return c, err
	}
	if err := m.checkStorage(ctx, d.Storage); err != nil {
		return c, err
	}
	d.normalize()
	if !d.Local && d.Storage == "" {
		return c, errors.New("keep app backups on this server, in a storage location, or both")
	}
	c.Destination = d
	return c, m.saveApps(ctx, c)
}

func (m *Manager) saveApps(ctx context.Context, c AppConfig) error {
	b, _ := json.Marshal(c)
	return m.st.SetSetting(ctx, Apps.configKey(), b)
}

// SetPolicy saves the backup policy of one service; one with nothing to
// back up removes it.
func (m *Manager) SetPolicy(ctx context.Context, p Policy) (AppConfig, error) {
	c, err := m.AppConfig(ctx)
	if err != nil {
		return c, err
	}
	if p.Hour < 0 || p.Hour > 23 {
		return c, errors.New("hour must be 0–23")
	}
	s, err := m.st.Service(ctx, p.ServiceID)
	if err != nil {
		return c, err
	}
	have, err := m.BackupableOf(ctx, s)
	if err != nil {
		return c, err
	}
	for _, db := range p.Databases {
		if !slices.Contains(have.Databases, db) {
			return c, fmt.Errorf("%s has no database %q", s.Name, db)
		}
	}
	for _, v := range p.Volumes {
		if _, ok := have.Volumes[v]; !ok {
			return c, fmt.Errorf("%s has no named volume %q", s.Name, v)
		}
	}
	for _, f := range p.SQLite {
		if _, _, err := have.SQLite(f); err != nil {
			return c, fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	out := c.Policies[:0:0]
	for _, o := range c.Policies {
		if o.ServiceID != p.ServiceID {
			out = append(out, o)
		}
	}
	if !p.Empty() {
		out = append(out, p)
	}
	c.Policies = out
	return c, m.saveApps(ctx, c)
}

// Backupable is what of a service can be backed up.
type Backupable struct {
	Databases []string
	// Volumes maps the service's volume names to Docker volumes.
	Volumes map[string]string
}

// VolumeNames lists the volumes, sorted.
func (b Backupable) VolumeNames() []string {
	out := make([]string, 0, len(b.Volumes))
	for n := range b.Volumes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// SQLite splits "<volume>/<path>" into the Docker volume and the path of a
// SQLite file in it. Whether the file exists shows when it is copied.
func (b Backupable) SQLite(name string) (vol, file string, err error) {
	v, file, _ := strings.Cut(name, "/")
	vol, ok := b.Volumes[v]
	if !ok {
		return "", "", fmt.Errorf("no named volume %q; name a SQLite file as <volume>/<path in it>", v)
	}
	if file == "" || file != path.Clean(file) || path.IsAbs(file) || file == "." || file == ".." || strings.HasPrefix(file, "../") || strings.ContainsFunc(file, unicode.IsControl) {
		return "", "", fmt.Errorf("%q is not a file in the volume %s; name a SQLite file as <volume>/<path in it>", file, v)
	}
	return vol, file, nil
}

// sqliteName is the backup file of a SQLite database. Names that had to be
// changed get a hash, so two of them never share a file.
func sqliteName(target, name string) string {
	vol, file, _ := strings.Cut(name, "/")
	safe := strings.Map(func(r rune) rune {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r)) {
			return r
		}
		return '.'
	}, file)
	if len(safe) > 80 {
		safe = safe[len(safe)-80:]
	}
	if safe != file {
		safe += fmt.Sprintf("-%x", sha256.Sum256([]byte(file)))[:9]
	}
	return "sq-" + target + "-" + vol + "-" + safe + ".gz.pfyb"
}

// BackupableOf lists a service's Postgres databases and its volumes (for
// a compose stack, the ones Docker has for it). s.Spec must be set.
func (m *Manager) BackupableOf(ctx context.Context, s store.Service) (Backupable, error) {
	b := Backupable{Volumes: map[string]string{}}
	if s.Spec == nil {
		return b, nil
	}
	if s.Spec.Kind == spec.KindDatabase && s.Spec.Database != nil && s.Spec.Database.HasDatabases() {
		b.Databases = append(b.Databases, s.Spec.Database.Database)
		for _, d := range s.Spec.Database.Databases {
			b.Databases = append(b.Databases, d.Name)
		}
	}
	vols, err := m.eng.ServiceVolumes(ctx, s)
	if err != nil {
		return b, err
	}
	if vols != nil {
		b.Volumes = vols
	}
	// Adopted databases of a compose stack are dumped as "<service>/<db>";
	// their data volumes are left out, since a copy of a running server's
	// files may not start.
	if s.Spec.Kind == spec.KindCompose {
		found, err := m.eng.ComposeDatabases(ctx, s)
		if err != nil {
			return b, err
		}
		for _, d := range found {
			if !d.Adopted {
				continue
			}
			for _, db := range d.Databases {
				b.Databases = append(b.Databases, d.Service+"/"+db)
			}
			for name, dv := range b.Volumes {
				if slices.Contains(d.Volumes, dv) {
					delete(b.Volumes, name)
				}
			}
		}
	}
	return b, nil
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

// Runs is a system's history, newest first, marked with what is still local.
func (m *Manager) Runs(ctx context.Context, k Kind) ([]Run, error) {
	runs, err := m.loadRuns(ctx, k)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		_, err := os.Stat(m.runDir(k, runs[i].ID))
		runs[i].Local = err == nil
		runs[i].Kind = k
	}
	return runs, nil
}

func (m *Manager) loadRuns(ctx context.Context, k Kind) ([]Run, error) {
	runs := []Run{}
	_, err := m.load(ctx, k.runsKey(), &runs)
	return runs, err
}

func (m *Manager) saveRun(ctx context.Context, r Run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	runs, err := m.loadRuns(ctx, r.Kind)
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
	if err := m.st.SetSetting(ctx, r.Kind.runsKey(), b); err != nil {
		m.log.Error("save backup history", "err", err)
	}
}

// Running is the id of a system's run in progress, if any.
func (m *Manager) Running(k Kind) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running[k]
}

// ErrBusy means a run is already in progress.
var ErrBusy = errors.New("a backup is already running")

var runIDRe = regexp.MustCompile(`^\d{8}-\d{6}$`)

func (m *Manager) runDir(k Kind, id string) string {
	return filepath.Join(m.dataDir, "backups", string(k), id)
}

// Dir is where a system keeps runs on this server.
func (m *Manager) Dir(k Kind) string { return filepath.Join(m.dataDir, "backups", string(k)) }

func (m *Manager) begin(k Kind, trigger string) (Run, error) {
	if !k.valid() {
		return Run{}, errors.New("unknown backup kind")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running[k] != "" {
		return Run{}, ErrBusy
	}
	id := time.Now().UTC().Format("20060102-150405")
	m.running[k] = id
	return Run{ID: id, Kind: k, Trigger: trigger, State: "running", StartedAt: time.Now().UTC(), Items: []Item{}}, nil
}

func (m *Manager) end(k Kind) {
	m.mu.Lock()
	m.running[k] = ""
	m.mu.Unlock()
}

// Start begins a run in the background. For apps, only names the services
// to back up (empty: every enabled policy).
func (m *Manager) Start(k Kind, trigger string, only []string) (Run, error) {
	r, err := m.begin(k, trigger)
	if err != nil {
		return r, err
	}
	m.saveRun(context.Background(), r)
	go func() {
		r := m.run(context.Background(), r, only)
		m.end(k)
		if m.OnFinish != nil {
			m.OnFinish(r)
		}
	}()
	return r, nil
}

// RunNow runs a backup and waits for it (the CLI, tests).
func (m *Manager) RunNow(ctx context.Context, k Kind, trigger string, only []string) (Run, error) {
	r, err := m.begin(k, trigger)
	if err != nil {
		return r, err
	}
	defer m.end(k)
	r = m.run(ctx, r, only)
	if r.State != "succeeded" {
		return r, errors.New(r.Error)
	}
	return r, nil
}

func (m *Manager) run(ctx context.Context, r Run, only []string) Run {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Hour)
	defer cancel()
	dest, err := m.destination(ctx, r.Kind)
	if err != nil {
		return m.finish(ctx, r, err)
	}
	dir := m.runDir(r.Kind, r.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return m.finish(ctx, r, err)
	}
	var s3 *s3Client
	if dest.S3 != nil {
		s3 = newS3(*dest.S3)
		r.Offsite = true
	}
	m.log.Info("backup started", "kind", r.Kind, "run", r.ID, "trigger", r.Trigger, "offsite", r.Offsite)
	up := func(it *Item, write func(io.Writer) error, verify func(io.Reader) error) {
		m.backupItem(ctx, it, filepath.Join(dir, it.Name), s3, string(r.Kind)+"/"+r.ID, write, verify)
		r.Items = append(r.Items, *it)
		m.saveRun(ctx, r)
	}

	if r.Kind == System {
		up(&Item{Kind: "data", Name: "data.tar.gz.pfyb"}, func(w io.Writer) error {
			return WriteDataArchive(ctx, w, m.dataDir, m.st.Snapshot)
		}, verifyDataArchive)
	} else {
		cfg, err := m.AppConfig(ctx)
		if err != nil {
			return m.finish(ctx, r, err)
		}
		for _, p := range cfg.Policies {
			if (len(only) == 0 && !p.Enabled) || (len(only) > 0 && !slices.Contains(only, p.ServiceID)) {
				continue
			}
			s, err := m.st.Service(ctx, p.ServiceID)
			if err != nil {
				r.Items = append(r.Items, Item{Kind: "service", ServiceID: p.ServiceID, Error: "service not found: " + err.Error()})
				continue
			}
			if s.DeployedRevision > 0 {
				if sp, err := m.st.Spec(ctx, s.ID, s.DeployedRevision); err == nil {
					s.Spec = sp
				}
			}
			target := s.Project + "." + s.Environment + "." + s.Name
			for _, name := range p.Databases {
				it := Item{Kind: "postgres", ServiceID: s.ID, Service: target, Database: name, Name: "pg-" + target + "-" + name + ".dump.pfyb"}
				where, d, db := s.ID, (*spec.DB)(nil), name
				if s.Spec != nil {
					d = s.Spec.Database
				}
				var problem error
				if part, inner, ok := strings.Cut(name, "/"); ok && s.Spec != nil && s.Spec.Kind == spec.KindCompose {
					db = inner
					where, d, problem = m.eng.ComposeDatabase(ctx, s, part)
				}
				if d != nil {
					it.Kind, it.Name = d.Dump(target, strings.ReplaceAll(name, "/", "."))
				}
				switch {
				case s.Desired == "stopped" || s.Spec == nil:
					it.Error = "service is stopped or not deployed; not backed up"
				case problem != nil:
					it.Error = problem.Error() + "; not backed up"
				case d == nil:
					it.Error = "service is not deployed; not backed up"
				}
				if it.Error != "" {
					r.Items = append(r.Items, it)
					continue
				}
				up(&it, func(w io.Writer) error { return m.eng.DumpDatabase(ctx, where, d, db, w) },
					func(rd io.Reader) error { return m.eng.VerifyDatabaseDump(ctx, where, d, rd) })
			}
			var vols map[string]string
			if len(p.Volumes)+len(p.SQLite) > 0 {
				vols, err = m.eng.ServiceVolumes(ctx, s)
			}
			for _, v := range p.Volumes {
				it := Item{Kind: "volume", ServiceID: s.ID, Service: target, Volume: v, Name: "vol-" + target + "-" + v + ".tar.gz.pfyb"}
				dv, ok := vols[v]
				if err != nil || !ok {
					it.Error = "volume not found; not backed up (is the service deployed?)"
					r.Items = append(r.Items, it)
					continue
				}
				up(&it, func(w io.Writer) error { return m.eng.DumpVolume(ctx, dv, w) }, verifyTarGz)
			}
			for _, name := range p.SQLite {
				it := Item{Kind: "sqlite", ServiceID: s.ID, Service: target, Database: name, Name: sqliteName(target, name)}
				dv, file, problem := Backupable{Volumes: vols}.SQLite(name)
				if problem = cmp.Or(err, problem); problem != nil {
					it.Error = "volume not found; not backed up (is the service deployed?)"
					r.Items = append(r.Items, it)
					continue
				}
				up(&it, func(w io.Writer) error { return m.eng.DumpSQLite(ctx, dv, file, w) }, func(rd io.Reader) error {
					_, err := sqlitefile.Check(ctx, rd)
					return err
				})
			}
		}
		if len(r.Items) == 0 {
			_ = os.RemoveAll(dir)
			return m.finish(ctx, r, errors.New("nothing to back up: no service has a backup policy"))
		}
	}

	// Retention.
	if dest.Local {
		m.pruneLocal(r.Kind, dest.KeepLocal, r.ID)
	} else {
		_ = os.RemoveAll(dir) // only staged here for the upload
	}
	if s3 != nil {
		if err := m.pruneRemote(ctx, s3, r.Kind, dest.KeepDays); err != nil {
			m.log.Warn("backup retention in S3", "kind", r.Kind, "err", err)
		}
	}

	var failed []string
	for _, it := range r.Items {
		if it.Error != "" && !strings.HasSuffix(it.Error, "not backed up") {
			failed = append(failed, cmp.Or(it.Name, it.ServiceID)+": "+it.Error)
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
		m.log.Error("backup failed", "kind", r.Kind, "run", r.ID, "err", err)
	} else {
		r.State = "succeeded"
		m.log.Info("backup done", "kind", r.Kind, "run", r.ID, "items", len(r.Items), "offsite", r.Offsite)
	}
	_, statErr := os.Stat(m.runDir(r.Kind, r.ID))
	r.Local = statErr == nil
	m.saveRun(context.WithoutCancel(ctx), r)
	return r
}

// backupItem writes one encrypted file, reads it back through verify, and
// uploads it.
func (m *Manager) backupItem(ctx context.Context, it *Item, path string, s3 *s3Client, remoteDir string,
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
		if err := s3.Put(ctx, remoteDir+"/"+it.Name, path); err != nil {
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

// verifyTarGz reads a gzipped tar to the end.
func verifyTarGz(r io.Reader) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		_, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return err
		}
	}
	_, err = io.Copy(io.Discard, gz)
	return err
}

func (m *Manager) pruneLocal(k Kind, keep int, current string) {
	ents, _ := os.ReadDir(m.Dir(k))
	var ids []string
	for _, e := range ents {
		if e.IsDir() && runIDRe.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	for i, id := range ids {
		if i >= keep && id != current {
			_ = os.RemoveAll(m.runDir(k, id))
		}
	}
}

// pruneRemote deletes a system's runs older than keepDays from S3, but
// always keeps its three newest, so a long outage never empties the bucket.
func (m *Manager) pruneRemote(ctx context.Context, s3 *s3Client, k Kind, keepDays int) error {
	objs, err := s3.List(ctx)
	if err != nil {
		return err
	}
	byRun := map[string][]string{}
	for _, o := range objs {
		parts := strings.SplitN(o.Key, "/", 3)
		if len(parts) == 3 && parts[0] == string(k) && runIDRe.MatchString(parts[1]) {
			byRun[parts[1]] = append(byRun[parts[1]], o.Key)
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
		for _, key := range byRun[id] {
			if err := s3.Delete(ctx, key); err != nil {
				return err
			}
		}
		m.log.Info("old backup removed from S3", "kind", k, "run", id)
	}
	return nil
}

// Open returns a run's file, decrypted, from this server or else from S3.
func (m *Manager) Open(ctx context.Context, k Kind, runID, name string) (io.ReadCloser, error) {
	if !k.valid() || !runIDRe.MatchString(runID) || name != filepath.Base(name) || !strings.HasSuffix(name, ".pfyb") {
		return nil, errors.New("no such backup file")
	}
	var src io.ReadCloser
	if f, err := os.Open(filepath.Join(m.runDir(k, runID), name)); err == nil {
		src = f
	} else {
		dest, err := m.destination(ctx, k)
		if err != nil {
			return nil, err
		}
		if dest.S3 == nil {
			return nil, fmt.Errorf("%s/%s is no longer on this server and no S3 destination is set", runID, name)
		}
		if src, err = newS3(*dest.S3).Get(ctx, string(k)+"/"+runID+"/"+name); err != nil {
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

// Loop starts scheduled runs until ctx ends: Passify's own at its hour,
// and each app policy at its hour.
func (m *Manager) Loop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if m.systemDue(ctx, now) {
				if _, err := m.Start(System, "schedule", nil); err != nil && !errors.Is(err, ErrBusy) {
					m.log.Error("scheduled backup", "err", err)
				}
			}
			if due := m.appsDue(ctx, now); len(due) > 0 {
				if _, err := m.Start(Apps, "schedule", due); err != nil && !errors.Is(err, ErrBusy) {
					m.log.Error("scheduled app backup", "err", err)
				}
			}
			if m.drillDue(ctx, now) {
				if _, err := m.StartDrill("schedule"); err != nil && !errors.Is(err, ErrDrillBusy) {
					m.log.Error("scheduled restore drill", "err", err)
				}
			}
		}
	}
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.In(a.Location()).Date()
	return ay == by && am == bm && ad == bd
}

// systemDue: the configured hour, and no scheduled system run yet today.
func (m *Manager) systemDue(ctx context.Context, now time.Time) bool {
	cfg, err := m.SystemConfig(ctx)
	if err != nil || !cfg.Enabled || now.Hour() != cfg.Hour {
		return false
	}
	runs, err := m.loadRuns(ctx, System)
	if err != nil {
		return false
	}
	for _, r := range runs {
		if r.Trigger == "schedule" && sameDay(now, r.StartedAt) {
			return false
		}
	}
	return true
}

// appsDue lists the services whose policy hour it is and that had no
// scheduled backup today.
func (m *Manager) appsDue(ctx context.Context, now time.Time) []string {
	cfg, err := m.AppConfig(ctx)
	if err != nil {
		return nil
	}
	runs, err := m.loadRuns(ctx, Apps)
	if err != nil {
		return nil
	}
	var due []string
	for _, p := range cfg.Policies {
		if !p.Enabled || p.Hour != now.Hour() {
			continue
		}
		done := false
		for _, r := range runs {
			if r.Trigger != "schedule" || !sameDay(now, r.StartedAt) {
				continue
			}
			for _, it := range r.Items {
				if it.ServiceID == p.ServiceID {
					done = true
				}
			}
		}
		if !done {
			due = append(due, p.ServiceID)
		}
	}
	return due
}
