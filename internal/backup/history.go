package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"passify/internal/store"
)

// Copy is one item in one storage location. A copy that is neither OK nor
// failed is still waiting to be sent.
type Copy struct {
	Storage string    `json:"storage"`
	Name    string    `json:"name,omitempty"` // the location's name
	OK      bool      `json:"ok"`
	Size    int64     `json:"size,omitempty"`
	At      time.Time `json:"at,omitzero"`
	Error   string    `json:"error,omitempty"`
	// Assumed copies come from a history written before 2.0, which only
	// said "uploaded", not where.
	Assumed bool `json:"assumed,omitempty"`
}

// stored reports whether a storage location has the item.
func (it Item) stored() bool {
	for _, c := range it.Copies {
		if c.OK {
			return true
		}
	}
	return false
}

func (it *Item) copyIn(storage string) *Copy {
	for i := range it.Copies {
		if it.Copies[i].Storage == storage {
			return &it.Copies[i]
		}
	}
	return nil
}

func (it *Item) dropCopy(storage string) {
	out := it.Copies[:0:0]
	for _, c := range it.Copies {
		if c.Storage != storage {
			out = append(out, c)
		}
	}
	it.Copies = out
}

// good reports whether the item was made and checked.
func (it Item) good() bool { return it.Error == "" && it.Verified && it.Name != "" }

// series is what the item is a backup of, whatever its files were called
// over time: copies are counted per series.
func (it Item) series() string {
	if it.ServiceID == "" {
		return it.Name
	}
	return strings.Join([]string{it.ServiceID, it.Kind, it.Database, it.Volume}, "/")
}

// left out on purpose: a stopped service's backup is no failure.
func (it Item) skipped() bool { return strings.HasSuffix(it.Error, "not backed up") }

func (r *Run) item(name string) *Item {
	for i := range r.Items {
		if r.Items[i].Name == name {
			return &r.Items[i]
		}
	}
	return nil
}

// Stored reports whether every item was saved and, when it should also be
// elsewhere, reached at least one storage location.
func (r Run) Stored() bool {
	if r.Problem != "" {
		return false
	}
	for _, it := range r.Items {
		if it.skipped() {
			continue
		}
		if !it.good() || len(it.Copies) > 0 && !it.stored() {
			return false
		}
	}
	return true
}

// settle works out a run's state from its items.
func (r *Run) settle() {
	var failed []string
	missing := map[string]string{} // location → why
	var order []string
	for i := range r.Items {
		it := &r.Items[i]
		it.Uploaded = it.stored()
		if it.Error != "" && !it.skipped() {
			name := it.Name
			if name == "" {
				name = it.ServiceID
			}
			failed = append(failed, name+": "+it.Error)
		}
		for _, c := range it.Copies {
			if c.OK {
				continue
			}
			if _, ok := missing[c.Storage]; ok {
				continue // the first error is the cause; the rest just wait
			}
			order = append(order, c.Storage)
			why := c.Error
			if why == "" {
				why = "not sent yet"
			}
			missing[c.Storage] = c.Name + ": " + why
		}
	}
	if r.Problem != "" {
		failed = append([]string{r.Problem}, failed...)
	}
	switch {
	case len(failed) > 0:
		r.State, r.Error = "failed", strings.Join(failed, "; ")
	case len(order) > 0:
		var why []string
		for _, s := range order {
			why = append(why, missing[s])
		}
		r.State, r.Error = "partial", strings.Join(why, "; ")
	default:
		r.State, r.Error = "succeeded", ""
	}
}

// Runs is a system's newest runs, newest first, marked with what is still
// on this server.
func (m *Manager) Runs(ctx context.Context, k Kind) ([]Run, error) {
	return m.RunsBefore(ctx, k, "", maxRuns)
}

// RunsBefore lists runs older than the one named ("": the newest); limit 0
// lists them all.
func (m *Manager) RunsBefore(ctx context.Context, k Kind, before string, limit int) ([]Run, error) {
	runs, err := m.loadRuns(ctx, k, before, limit)
	if err != nil {
		return nil, err
	}
	names := m.locationNames(ctx)
	for i := range runs {
		m.markLocal(&runs[i])
		for j := range runs[i].Items {
			for c := range runs[i].Items[j].Copies {
				cp := &runs[i].Items[j].Copies[c]
				if n := names[cp.Storage]; n != "" {
					cp.Name = n
				}
			}
		}
	}
	return runs, nil
}

func (m *Manager) markLocal(r *Run) {
	here := map[string]bool{}
	ents, _ := os.ReadDir(m.runDir(r.Kind, r.ID))
	for _, e := range ents {
		here[e.Name()] = true
	}
	r.Local = false
	for i := range r.Items {
		it := &r.Items[i]
		it.Local = it.Name != "" && here[it.Name]
		r.Local = r.Local || it.Local
	}
}

func (m *Manager) loadRuns(ctx context.Context, k Kind, before string, limit int) ([]Run, error) {
	rows, err := m.st.BackupRuns(ctx, string(k), before, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Run, 0, len(rows))
	for _, b := range rows {
		var r Run
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		r.Kind = k
		out = append(out, r)
	}
	return out, nil
}

func (m *Manager) run1(ctx context.Context, k Kind, id string) (Run, error) {
	var r Run
	b, err := m.st.BackupRun(ctx, string(k), id)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(b, &r)
	r.Kind = k
	return r, err
}

// saveRun writes a run to the history.
func (m *Manager) saveRun(ctx context.Context, r Run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveRunLocked(ctx, r)
}

func (m *Manager) saveRunLocked(ctx context.Context, r Run) {
	b, _ := json.Marshal(r)
	if err := m.st.SaveBackupRun(ctx, string(r.Kind), r.ID, b); err != nil {
		m.log.Error("save backup history", "err", err)
		return
	}
	m.mirrorRuns(ctx, r.Kind)
}

// mirrorRuns keeps the newest runs in the setting that versions before 2.0
// read, so going back to one doesn't lose the history.
func (m *Manager) mirrorRuns(ctx context.Context, k Kind) {
	rows, err := m.st.BackupRuns(ctx, string(k), "", maxRuns)
	if err != nil {
		return
	}
	raw := make([]json.RawMessage, len(rows))
	for i, b := range rows {
		raw[i] = b
	}
	if m.unread[k] {
		return // the old history is still only there
	}
	b, _ := json.Marshal(raw)
	if err := m.st.SetSetting(ctx, k.runsKey(), b); err != nil {
		m.log.Error("save backup history", "err", err)
	}
}

// updateRun changes one run in the history. Several copies may finish at
// once, so nobody saves a whole run it read earlier.
func (m *Manager) updateRun(ctx context.Context, k Kind, id string, change func(*Run)) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.run1(ctx, k, id)
	if err != nil {
		return r, err
	}
	change(&r)
	m.saveRunLocked(ctx, r)
	return r, nil
}

// loadHistory runs once at start: it takes over runs an older version
// wrote, and closes runs that a restart cut short.
func (m *Manager) loadHistory(ctx context.Context) error {
	var errs []error
	for _, k := range []Kind{System, Apps} {
		if err := m.loadKind(ctx, k); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", k, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) loadKind(ctx context.Context, k Kind) error {
	var old []Run
	if _, err := m.load(ctx, k.runsKey(), &old); err != nil {
		m.unread[k] = true
		return err
	}
	storage := ""
	if d, err := m.destination(ctx, k); err == nil && len(d.Targets) > 0 {
		storage = d.Targets[0].Storage
	}
	for _, r := range old {
		if _, err := m.st.BackupRun(ctx, string(k), r.ID); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		r.Kind = k
		failed := false
		for _, it := range r.Items {
			failed = failed || it.Error != ""
		}
		if r.State == "failed" && !failed {
			r.Problem = r.Error
		}
		for i := range r.Items {
			it := &r.Items[i]
			why, failed := strings.CutPrefix(it.Error, "upload: ")
			switch {
			case len(it.Copies) > 0 || storage == "":
			case it.Uploaded:
				it.Copies = []Copy{{Storage: storage, OK: true, Size: it.Size, At: r.FinishedAt, Assumed: true}}
			case it.Verified && failed:
				it.Copies, it.Error = []Copy{{Storage: storage, Error: why}}, ""
			}
		}
		b, _ := json.Marshal(r)
		if err := m.st.SaveBackupRun(ctx, string(k), r.ID, b); err != nil {
			return err
		}
	}
	runs, err := m.loadRuns(ctx, k, "", 0)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if r.State != "running" && r.State != "copying" {
			continue
		}
		if r.State == "running" {
			r.Problem = "Passify was restarted while this backup ran"
		}
		r.settle()
		r.FinishedAt = time.Now().UTC()
		m.saveRun(ctx, r)
		m.cutShort = append(m.cutShort, r)
		for _, it := range r.Items {
			for _, c := range it.Copies {
				if !c.OK {
					m.wantRetry(ctx, c.Storage)
				}
			}
		}
	}
	return nil
}

// snapPrefix starts the names of folders with unpacked databases, made while
// those are copied or checked. They are in Passify's own folder, not the
// system's, so that what a kill left can be removed at the next start.
const snapPrefix = ".snap-"

func (m *Manager) tmpDir() string { return filepath.Join(m.dataDir, "backups") }

// clearTmp removes what a kill left behind: whole copies of databases, and
// downloads.
func (m *Manager) clearTmp() {
	old, _ := filepath.Glob(filepath.Join(m.tmpDir(), snapPrefix+"*"))
	for _, p := range append(old, m.fetchDir()) {
		if err := os.RemoveAll(p); err != nil {
			m.log.Warn("remove what a cut-short backup left behind", "path", p, "err", err)
		}
	}
}

func (m *Manager) fetchDir() string { return filepath.Join(m.dataDir, "backups", ".fetch") }

// settleRun works out a run's state again after one of its copies changed.
func (m *Manager) settleRun(ctx context.Context, r runRef) {
	if _, err := m.updateRun(ctx, r.kind, r.run, (*Run).settle); err != nil {
		m.log.Error("save backup history", "err", err)
	}
}

// Files that a storage location still misses stay here beyond the usual
// number, for so long and while the disk has so much room.
const (
	waitFor  = 14 * 24 * time.Hour
	waitRoom = 10 << 30
)

// waits reports whether a storage location still misses a run's file.
func waits(r Run, name string) bool {
	if it := r.item(name); it != nil && it.good() {
		for _, c := range it.Copies {
			if !c.OK {
				return true
			}
		}
	}
	return false
}

// pruneLocal keeps the newest keep copies of every item on this server. It
// runs after a backup, upTo, and leaves alone what newer ones are making.
func (m *Manager) pruneLocal(ctx context.Context, k Kind, upTo string, keep int, now time.Time) {
	m.mu.Lock()
	drilling := m.drilling != ""
	m.mu.Unlock()
	if drilling {
		return // it may be reading them; the next backup cleans up
	}
	runs, err := m.loadRuns(ctx, k, "", 0)
	if err != nil {
		m.log.Error("backup retention on this server", "err", err)
		return
	}
	known := map[string]Run{}
	for _, r := range runs {
		known[r.ID] = r
	}
	type file struct {
		id, name string
		at       time.Time
	}
	series := map[string][]file{}
	ents, _ := os.ReadDir(m.Dir(k))
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() > ents[j].Name() })
	for _, e := range ents {
		id := e.Name()
		at, err := time.Parse(runIDFormat, id)
		if err != nil || !e.IsDir() || id > upTo {
			continue
		}
		files, _ := os.ReadDir(m.runDir(k, id))
		run, inHistory := known[id]
		for _, f := range files {
			it := run.item(f.Name())
			if !strings.HasSuffix(f.Name(), ".pfyb") || inHistory && (it == nil || !it.Verified) {
				_ = os.Remove(filepath.Join(m.runDir(k, id), f.Name())) // half written, or never verified
				continue
			}
			s := f.Name()
			if it != nil {
				s = it.series()
			}
			series[s] = append(series[s], file{id, f.Name(), at})
		}
	}
	free, ok := freeSpace(m.Dir(k))
	room := !ok || free > waitRoom
	for _, files := range series {
		times := make([]time.Time, len(files))
		for i, f := range files {
			times[i] = f.at
		}
		// Whether a storage location surely has the newest one too.
		newest := known[files[0].id]
		elsewhere := false
		if it := newest.item(files[0].name); it != nil {
			for _, c := range it.Copies {
				elsewhere = elsewhere || c.OK && !c.Assumed
			}
		}
		for i, gone := range localExpired(times, keep, elsewhere, now) {
			if gone && !(room && now.Sub(files[i].at) < waitFor && waits(known[files[i].id], files[i].name)) {
				_ = os.Remove(filepath.Join(m.runDir(k, files[i].id), files[i].name))
			}
		}
	}
	for _, e := range ents {
		if runIDRe.MatchString(e.Name()) && e.Name() <= upTo {
			_ = os.Remove(m.runDir(k, e.Name())) // only when empty
		}
	}
}

// pruneHistory forgets runs that are beyond the newest maxRuns and have no
// copy left anywhere.
func (m *Manager) pruneHistory(ctx context.Context, k Kind) {
	runs, err := m.RunsBefore(ctx, k, "", 0)
	if err != nil || len(runs) <= maxRuns {
		return
	}
	for _, r := range runs[maxRuns:] {
		left := r.Local
		for _, it := range r.Items {
			left = left || it.stored()
		}
		if !left {
			if err := m.st.DeleteBackupRun(ctx, string(k), r.ID); err != nil {
				m.log.Error("backup history", "err", err)
			}
		}
	}
}
