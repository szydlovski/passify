package backup

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"passify/internal/s3"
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
// on this server, <kind>/ in each of its storage locations, see storage.go).
// Every file is made and checked on this server first; copies.go then sends
// it to the storage locations.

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

const runIDFormat = "20060102-150405"

// Destination is where a backup system keeps its files.
type Destination struct {
	Local     bool `json:"local"`     // keep copies on this server
	KeepLocal int  `json:"keepLocal"` // copies of each item kept on this server
	// Targets are the storage locations every file is copied to. The first
	// is the primary, which restores prefer.
	Targets []Target `json:"targets"`
	// Storage and KeepDays are how versions before 2.0 named their single
	// target, always a bucket. They are still written, so that going back
	// to such a version keeps working.
	Storage  string `json:"storage,omitempty"`
	KeepDays int    `json:"keepDays"`
}

func (d *Destination) normalize() {
	if d.KeepLocal < 1 {
		d.KeepLocal = 3
	}
	if d.KeepDays < 1 {
		d.KeepDays = 14
	}
	if d.Targets == nil {
		d.Targets = []Target{}
		if d.Storage != "" {
			d.Targets = append(d.Targets, Target{Storage: d.Storage, KeepDays: d.KeepDays})
		}
	}
	normalizeTargets(d.Targets)
}

func normalizeTargets(ts []Target) {
	for i := range ts {
		ts[i].normalize()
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
	Bucket    bool     `json:"bucket,omitempty"`    // a bucket's files, read over S3
	// Targets is where this service's copies go instead of the usual
	// storage locations: nil the usual ones, empty this server only.
	Targets []Target `json:"targets"`
}

// Empty reports whether the policy names nothing to back up.
func (p Policy) Empty() bool {
	return len(p.Databases)+len(p.Volumes)+len(p.SQLite) == 0 && !p.Bucket
}

// AppConfig: backups of client apps.
type AppConfig struct {
	Destination
	Policies []Policy `json:"policies"`
	// Retired keeps the storage locations and rules of services that had
	// their own and are no longer backed up: their copies stay as long as
	// was asked for, not as long as the usual ones.
	Retired map[string][]Target `json:"retired,omitempty"`
	// RetiredUntil is when such a service went over to the usual storage
	// locations: only its copies from before keep the old rules.
	RetiredUntil map[string]time.Time `json:"retiredUntil,omitempty"`
}

// DefaultAppConfig keeps 2 runs here and 14 days in S3, with no policies.
func DefaultAppConfig() AppConfig {
	return AppConfig{Destination: Destination{Local: true, KeepLocal: 2, KeepDays: 14}, Policies: []Policy{}}
}

// Item is one file of a run.
type Item struct {
	Kind      string `json:"kind"` // data, postgres (or another engine), sqlite, volume, bucket
	Name      string `json:"name"` // file name within the run
	ServiceID string `json:"serviceId,omitempty"`
	Service   string `json:"service,omitempty"` // project.environment.name
	Database  string `json:"database,omitempty"`
	Volume    string `json:"volume,omitempty"`
	Size      int64  `json:"size"`
	// SHA256 is of the encrypted file, as it lies here and in every copy.
	SHA256   string `json:"sha256,omitempty"`
	Verified bool   `json:"verified"`
	// Uploaded: at least one storage location has it (Copies says which).
	Uploaded bool   `json:"uploaded"`
	Copies   []Copy `json:"copies,omitempty"`
	Local    bool   `json:"local"` // still on this server
	Error    string `json:"error,omitempty"`
}

// Run is one backup run.
type Run struct {
	ID      string `json:"id"` // 20261210-030000, also its folder name
	Kind    Kind   `json:"kind"`
	Trigger string `json:"trigger"`
	// State: running (making files), copying (sending them), succeeded,
	// partial (made, but a copy is missing), failed.
	State      string    `json:"state"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Items      []Item    `json:"items"`
	Error      string    `json:"error,omitempty"`
	// Problem is what went wrong with the run as a whole.
	Problem string `json:"problem,omitempty"`
	Offsite bool   `json:"offsite"` // it had storage locations to go to
	Local   bool   `json:"local"`   // some of its files are still on this server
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
	DumpVolume(ctx context.Context, serviceID, vol string, w io.Writer) error
	RestoreVolume(ctx context.Context, serviceID, vol string, r io.Reader) error
	// DumpSQLite writes a gzipped copy of a SQLite file in a volume.
	DumpSQLite(ctx context.Context, serviceID, vol, path string, w io.Writer) error
	// DumpBucket writes the files of a bucket service.
	DumpBucket(ctx context.Context, serviceID string, b *spec.Bucket, w io.Writer) error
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
	cutShort []Run // by the last restart; Loop tells OnFinish
	// OnTarget is called after every attempt to reach a storage location.
	OnTarget func(TargetEvent)
	// OnDrill is called after every restore drill (alerts).
	OnDrill func(Drill)
	// Explain says more about why a file or a run failed.
	Explain func(string) string

	mu       sync.Mutex // also the run history
	running  map[Kind]string
	unread   map[Kind]bool // the history of an older version couldn't be read
	copying  int
	drilling string
	retrying map[string]bool
	// late are scheduled backups that met a running one at their hour.
	late     map[string]time.Time
	lateSelf bool

	lockMu  sync.Mutex
	locks   map[string]chan struct{} // storage location → in use
	stateMu sync.Mutex               // targetStates

	// Swapped in tests.
	openTarget func(Location) (target, error)
	pause      time.Duration // between tries of a broken download
	checkWait  time.Duration // how long a drill waits for a busy location

	storeMu   sync.Mutex // storage location changes
	fetchRoom uint64     // what must stay free when a copy is downloaded first
	appsMu    sync.Mutex // changes of the app backup settings; after storeMu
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
	m := &Manager{st: st, eng: eng, dataDir: dataDir, log: log, key: key, running: map[Kind]string{}, unread: map[Kind]bool{},
		retrying: map[string]bool{}, late: map[string]time.Time{}, locks: map[string]chan struct{}{},
		pause: 5 * time.Second, fetchRoom: 1 << 30, checkWait: 10 * time.Minute}
	m.clearTmp()
	if err := m.loadHistory(context.Background()); err != nil {
		// Backups must go on even when the old history can't be read.
		log.Error("read backup history", "err", err)
	}
	return m, nil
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

// destination is where a system's files go.
func (m *Manager) destination(ctx context.Context, k Kind) (Destination, error) {
	if k == System {
		c, err := m.SystemConfig(ctx)
		return c.Destination, err
	}
	c, err := m.AppConfig(ctx)
	return c.Destination, err
}

// checkTargets reports a target that names no location, or one twice.
func (m *Manager) checkTargets(ctx context.Context, ts []Target) error {
	normalizeTargets(ts)
	for i, t := range ts {
		if _, err := m.Location(ctx, t.Storage); err != nil {
			return fmt.Errorf("storage location %q: %w", t.Storage, err)
		}
		if findTarget(ts[:i], t.Storage) != nil {
			return errors.New("the same storage location is listed twice")
		}
	}
	return nil
}

// settleTargets checks a destination about to be saved, and writes its
// first bucket where older versions look for it.
func (m *Manager) settleTargets(ctx context.Context, d *Destination) error {
	d.normalize()
	if err := m.checkTargets(ctx, d.Targets); err != nil {
		return err
	}
	d.Storage = ""
	for _, t := range d.Targets {
		if l, err := m.Location(ctx, t.Storage); err == nil && l.Kind() == TypeS3 {
			d.Storage, d.KeepDays = t.Storage, t.longest()
			break
		}
	}
	return nil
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
	if err := m.settleTargets(ctx, &c.Destination); err != nil {
		return c, err
	}
	c.Local = true
	b, _ := json.Marshal(c)
	return c, m.st.SetSetting(ctx, System.configKey(), b)
}

var errNowhere = errors.New("keep app backups on this server, in a storage location, or both")

// SetAppDestination saves where app backups go, keeping the policies.
func (m *Manager) SetAppDestination(ctx context.Context, d Destination) (AppConfig, error) {
	m.appsMu.Lock()
	defer m.appsMu.Unlock()
	c, err := m.AppConfig(ctx)
	if err != nil {
		return c, err
	}
	if err := m.settleTargets(ctx, &d); err != nil {
		return c, err
	}
	if !d.Local {
		if len(d.Targets) == 0 {
			return c, errNowhere
		}
		for _, p := range c.Policies {
			if p.Targets != nil && len(p.Targets) == 0 {
				return c, errors.New("some services are backed up to this server only; keep copies here, or give them a storage location first")
			}
		}
	}
	c.Destination = d
	return c, m.saveApps(ctx, c)
}

func (m *Manager) saveApps(ctx context.Context, c AppConfig) error {
	if c.Storage != "" {
		// Older versions know one rule for the whole bucket.
		if t := (rules{apps: c, id: c.Storage}).widest(Apps); t != nil {
			c.KeepDays = t.longest()
		}
	}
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
	if p.Bucket && !have.Bucket {
		return c, fmt.Errorf("%s is not a bucket", s.Name)
	}
	for _, f := range p.SQLite {
		if _, _, err := have.SQLite(f); err != nil {
			return c, fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	if err := m.checkTargets(ctx, p.Targets); err != nil {
		return c, err
	}
	// Only now: asking a service's server what it has can take a while.
	m.appsMu.Lock()
	defer m.appsMu.Unlock()
	if c, err = m.AppConfig(ctx); err != nil {
		return c, err
	}
	if !c.Local && p.Targets != nil && len(p.Targets) == 0 {
		return c, errNowhere
	}
	out := c.Policies[:0:0]
	for _, o := range c.Policies {
		if o.ServiceID != p.ServiceID {
			out = append(out, o)
		} else {
			c.retire(o)
		}
	}
	if !p.Empty() {
		out = append(out, p)
		switch {
		case p.Targets != nil || len(c.Retired[p.ServiceID]) == 0:
			delete(c.Retired, p.ServiceID)
			delete(c.RetiredUntil, p.ServiceID)
		case c.RetiredUntil[p.ServiceID].IsZero():
			if c.RetiredUntil == nil {
				c.RetiredUntil = map[string]time.Time{}
			}
			c.RetiredUntil[p.ServiceID] = time.Now().UTC()
		}
	}
	c.Policies = out
	return c, m.saveApps(ctx, c)
}

// retire remembers the rules of a policy that goes.
func (c *AppConfig) retire(p Policy) {
	if p.Targets == nil {
		return
	}
	if c.Retired == nil {
		c.Retired = map[string][]Target{}
	}
	c.Retired[p.ServiceID] = p.Targets
	delete(c.RetiredUntil, p.ServiceID)
}

// DropGone removes the policies of services that were deleted: their backups
// would fail every night, and their storage locations count as used.
func (m *Manager) DropGone(ctx context.Context) (AppConfig, error) {
	m.appsMu.Lock()
	defer m.appsMu.Unlock()
	c, err := m.AppConfig(ctx)
	if err != nil {
		return c, err
	}
	left := []Policy{}
	for _, p := range c.Policies {
		if _, err := m.st.Service(ctx, p.ServiceID); errors.Is(err, store.ErrNotFound) {
			c.retire(p)
			continue
		}
		left = append(left, p)
	}
	if len(left) == len(c.Policies) {
		return c, nil
	}
	c.Policies = left
	return c, m.saveApps(ctx, c)
}

// Backupable is what of a service can be backed up.
type Backupable struct {
	Databases []string
	// Volumes maps the service's volume names to Docker volumes.
	Volumes map[string]string
	// Bucket: it is a bucket, whose files can be read while it runs.
	Bucket bool
}

// Nothing reports whether there is nothing to back up.
func (b Backupable) Nothing() bool { return len(b.Databases)+len(b.Volumes) == 0 && !b.Bucket }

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
	return "sq-" + spec.BackupPart(target, spec.BackupPart(vol, safe)) + ".gz.pfyb"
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
	b.Bucket = s.Spec.Kind == spec.KindBucket && s.Spec.Bucket != nil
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
	// Ids are seconds; two runs in one second would share a folder.
	at := time.Now().UTC()
	for {
		_, err := m.st.BackupRun(context.Background(), string(k), at.Format(runIDFormat))
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			return Run{}, fmt.Errorf("read the backup history: %w", err)
		}
		at = at.Add(time.Second)
	}
	id := at.Format(runIDFormat)
	m.running[k] = id
	return Run{ID: id, Kind: k, Trigger: trigger, State: "running", StartedAt: time.Now().UTC(), Items: []Item{}}, nil
}

// end lets the next run start.
func (m *Manager) end(r Run) {
	m.mu.Lock()
	if m.running[r.Kind] == r.ID {
		m.running[r.Kind] = ""
	}
	m.mu.Unlock()
}

// Busy reports whether a backup is being made, sent or test-restored.
func (m *Manager) Busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running[System] != "" || m.running[Apps] != "" || m.copying > 0 || m.drilling != ""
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
		if m.OnFinish != nil {
			m.OnFinish(r)
		}
	}()
	return r, nil
}

// RunNow runs a backup and waits for it, copies included. It fails when an
// item wasn't made, or reached none of its storage locations.
func (m *Manager) RunNow(ctx context.Context, k Kind, trigger string, only []string) (Run, error) {
	r, err := m.begin(k, trigger)
	if err != nil {
		return r, err
	}
	r = m.run(ctx, r, only)
	if !r.Stored() {
		return r, errors.New(r.Error)
	}
	return r, nil
}

// run makes a run's files, frees the way for the next run, and sends the
// copies.
func (m *Manager) run(ctx context.Context, r Run, only []string) Run {
	keep := context.WithoutCancel(ctx)
	defer m.end(r)
	r = m.make(ctx, r, only)
	r.FinishedAt = time.Now().UTC()
	pending := false
	for _, it := range r.Items {
		pending = pending || len(it.Copies) > 0
	}
	if pending {
		r.State = "copying"
		m.mu.Lock()
		m.copying++
		m.mu.Unlock()
		m.saveRun(keep, r)
		m.end(r)
		cctx, cancel := context.WithTimeout(ctx, 48*time.Hour)
		r = m.sendCopies(cctx, r)
		cancel()
		m.mu.Lock()
		m.copying--
		m.mu.Unlock()
		m.dropStaged(keep, r.Kind, r.ID)
	} else {
		r.settle()
		m.saveRun(keep, r)
		m.end(r)
	}
	if d, err := m.destination(keep, r.Kind); err == nil {
		m.pruneLocal(keep, r.Kind, r.ID, d.KeepLocal, time.Now())
	}
	m.pruneHistory(keep, r.Kind)
	m.markLocal(&r)
	switch r.State {
	case "failed":
		m.log.Error("backup failed", "kind", r.Kind, "run", r.ID, "err", r.Error)
	case "partial":
		m.log.Warn("backup made, copies missing", "kind", r.Kind, "run", r.ID, "err", r.Error)
	default:
		m.log.Info("backup done", "kind", r.Kind, "run", r.ID, "items", len(r.Items), "offsite", r.Offsite)
	}
	return r
}

func (m *Manager) explain(why string) string {
	if m.Explain == nil {
		return why
	}
	return m.Explain(why)
}

// make writes and checks every file of a run on this server.
func (m *Manager) make(ctx context.Context, r Run, only []string) Run {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Hour)
	defer cancel()
	broken := func(err error) Run {
		r.Problem = m.explain(err.Error())
		return r
	}
	names := m.locationNames(ctx)
	dir := m.runDir(r.Kind, r.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return broken(err)
	}
	m.log.Info("backup started", "kind", r.Kind, "run", r.ID, "trigger", r.Trigger)
	var targets []Target // of the service at hand
	up := func(it *Item, write func(io.Writer) error, verify func(io.Reader) error) {
		if r.item(it.Name) != nil {
			it.Error = "another backup in this run already has the file name " + it.Name
			r.Items = append(r.Items, *it)
			m.saveRun(ctx, r)
			return
		}
		m.makeItem(it, filepath.Join(dir, it.Name), write, verify)
		if it.Error != "" {
			it.Error = m.explain(it.Error)
		}
		if it.good() {
			for _, t := range targets {
				it.Copies = append(it.Copies, Copy{Storage: t.Storage, Name: names[t.Storage]})
				r.Offsite = true
			}
		}
		r.Items = append(r.Items, *it)
		m.saveRun(ctx, r)
	}

	if r.Kind == System {
		cfg, err := m.SystemConfig(ctx)
		if err != nil {
			return broken(err)
		}
		targets = cfg.Targets
		up(&Item{Kind: "data", Name: "data.tar.gz.pfyb"}, func(w io.Writer) error {
			return WriteDataArchive(ctx, w, m.dataDir, m.tmpDir(), m.st.Snapshot)
		}, m.verifyDataArchive)
	} else {
		cfg, err := m.AppConfig(ctx)
		if err != nil {
			return broken(err)
		}
		if n, err := m.DropGone(ctx); err == nil {
			cfg = n
		}
		for _, p := range cfg.Policies {
			if (len(only) == 0 && !p.Enabled) || (len(only) > 0 && !slices.Contains(only, p.ServiceID)) {
				continue
			}
			targets = cfg.TargetsOf(p.ServiceID)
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
				it := Item{Kind: "postgres", ServiceID: s.ID, Service: target, Database: name, Name: "pg-" + spec.BackupPart(target, name) + ".dump.pfyb"}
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
					it.Error = problem.Error() + "; nothing was saved" // unlike a stopped service, nobody meant this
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
			if p.Bucket {
				it := Item{Kind: "bucket", ServiceID: s.ID, Service: target, Name: "bk-" + target + ".tar.gz.pfyb"}
				switch {
				case s.Spec == nil || s.Spec.Bucket == nil || s.DeployedRevision == 0:
					it.Error = "service is not deployed; not backed up"
				case s.Desired == "stopped" && !s.Spec.IsSharedBucket():
					it.Error = "service is stopped; not backed up"
				}
				if it.Error != "" {
					r.Items = append(r.Items, it)
				} else {
					up(&it, func(w io.Writer) error { return m.eng.DumpBucket(ctx, s.ID, s.Spec.Bucket, w) }, func(rd io.Reader) error {
						_, err := s3.Check(rd)
						return err
					})
				}
			}
			var vols map[string]string
			if len(p.Volumes)+len(p.SQLite) > 0 {
				vols, err = m.eng.ServiceVolumes(ctx, s)
			}
			for _, v := range p.Volumes {
				it := Item{Kind: "volume", ServiceID: s.ID, Service: target, Volume: v, Name: "vol-" + spec.BackupPart(target, v) + ".tar.gz.pfyb"}
				dv, ok := vols[v]
				if err != nil || !ok {
					it.Error = "volume not found; not backed up (is the service deployed?)"
					r.Items = append(r.Items, it)
					continue
				}
				up(&it, func(w io.Writer) error { return m.eng.DumpVolume(ctx, s.ID, dv, w) }, verifyTarGz)
			}
			for _, name := range p.SQLite {
				it := Item{Kind: "sqlite", ServiceID: s.ID, Service: target, Database: name, Name: sqliteName(target, name)}
				dv, file, problem := Backupable{Volumes: vols}.SQLite(name)
				if problem = cmp.Or(err, problem); problem != nil {
					it.Error = "volume not found; not backed up (is the service deployed?)"
					r.Items = append(r.Items, it)
					continue
				}
				up(&it, func(w io.Writer) error { return m.eng.DumpSQLite(ctx, s.ID, dv, file, w) }, func(rd io.Reader) error {
					_, err := sqlitefile.Check(ctx, rd, m.tmpDir())
					return err
				})
			}
		}
		if len(r.Items) == 0 {
			_ = os.RemoveAll(dir)
			return broken(errors.New("nothing to back up: no service has a backup policy"))
		}
	}
	return r
}

// makeItem writes one encrypted file and reads it back through verify. The
// file gets its name only once it is known to be good.
func (m *Manager) makeItem(it *Item, path string, write func(io.Writer) error, verify func(io.Reader) error) {
	tmp := path + partialSuffix
	defer os.Remove(tmp)
	sum, err := writeEncrypted(tmp, m.key, write)
	if err != nil {
		it.Error = err.Error()
		return
	}
	if st, err := os.Stat(tmp); err == nil {
		it.Size = st.Size()
	}
	if err := m.verifyFile(tmp, verify); err != nil {
		it.Error = "verify: " + err.Error()
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		it.Error = err.Error()
		return
	}
	it.SHA256, it.Verified, it.Local = sum, true, true
}

// writeEncrypted returns the SHA-256 of the file it wrote.
func writeEncrypted(path string, k Key, write func(io.Writer) error) (string, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	enc, err := Encrypt(io.MultiWriter(f, h), k)
	if err != nil {
		return "", err
	}
	if err := write(enc); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), f.Sync()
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
func (m *Manager) verifyDataArchive(r io.Reader) error {
	dir, err := os.MkdirTemp(m.tmpDir(), snapPrefix)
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

// Loop starts scheduled runs until ctx ends: Passify's own at its hour,
// and each app policy at its hour.
func (m *Manager) Loop(ctx context.Context) {
	for _, r := range m.cutShort {
		if m.OnFinish != nil {
			m.OnFinish(r)
		}
	}
	m.cutShort = nil
	var unused time.Time // when pruneUnused last ran
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			m.startDue(ctx, now)
			m.retryDue(ctx, now)
			if now.Sub(unused) >= 24*time.Hour {
				unused = now
				go m.pruneUnused(ctx)
			}
			if m.drillDue(ctx, now) {
				if _, err := m.StartDrill("schedule"); err != nil && !errors.Is(err, ErrDrillBusy) {
					m.log.Error("scheduled restore drill", "err", err)
				}
			}
		}
	}
}

// startDue starts the backups whose hour it is. One that meets a running
// backup waits for it instead of being missed that day.
func (m *Manager) startDue(ctx context.Context, now time.Time) {
	if m.lateSelf || m.systemDue(ctx, now) {
		_, err := m.Start(System, "schedule", nil)
		m.lateSelf = errors.Is(err, ErrBusy)
		if err != nil && !m.lateSelf {
			m.log.Error("scheduled backup", "err", err)
		}
	}
	for _, id := range m.appsDue(ctx, now) {
		m.late[id] = now
	}
	if len(m.late) == 0 {
		return
	}
	// The running backup may be the very one that covers them.
	runs, err := m.loadRuns(ctx, Apps, "", maxRuns)
	if err != nil {
		return
	}
	maps.DeleteFunc(m.late, func(id string, at time.Time) bool { return backedUpOn(runs, id, at) })
	if len(m.late) == 0 {
		return
	}
	due := slices.Sorted(maps.Keys(m.late))
	_, err = m.Start(Apps, "schedule", due)
	if errors.Is(err, ErrBusy) {
		return
	}
	clear(m.late)
	if err != nil {
		m.log.Error("scheduled app backup", "err", err)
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
	runs, err := m.loadRuns(ctx, System, "", maxRuns)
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
	runs, err := m.loadRuns(ctx, Apps, "", maxRuns)
	if err != nil {
		return nil
	}
	var due []string
	for _, p := range cfg.Policies {
		if !p.Enabled || p.Hour != now.Hour() {
			continue
		}
		if !backedUpOn(runs, p.ServiceID, now) {
			due = append(due, p.ServiceID)
		}
	}
	return due
}

// backedUpOn reports whether a scheduled run of that day covered a service.
func backedUpOn(runs []Run, serviceID string, day time.Time) bool {
	for _, r := range runs {
		if r.Trigger != "schedule" || !sameDay(day, r.StartedAt) {
			continue
		}
		for _, it := range r.Items {
			if it.ServiceID == serviceID {
				return true
			}
		}
	}
	return false
}
