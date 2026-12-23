package backup

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sending copies. A run first makes and checks every file on this server;
// only then are copies sent, to all targets at the same time, so a slow or
// dead one holds up neither the backup nor the other targets. What didn't
// arrive waits on this server and is sent later, without a new backup.

// targetState is what is remembered about a storage location between runs.
type targetState struct {
	LastOK       time.Time `json:"lastOk,omitzero"`
	FailingSince time.Time `json:"failingSince,omitzero"`
	Error        string    `json:"error,omitempty"`
	// NextTry is when waiting copies are sent again; zero: nothing waits.
	NextTry time.Time `json:"nextTry,omitzero"`
	Tries   int       `json:"tries,omitempty"`
	// Sampled is when each item was last downloaded to check it.
	Sampled map[string]time.Time `json:"sampled,omitempty"`
}

const targetsKey = "backup.targets"

// TargetEvent says how a storage location is doing, after every attempt.
type TargetEvent struct {
	ID    string
	Name  string
	State string // failing, working, or gone: nothing goes there any more
	Error string
	Since time.Time // failing: since when
}

func (m *Manager) targetEvent(e TargetEvent) {
	if m.OnTarget != nil {
		m.OnTarget(e)
	}
}

// forgetTarget drops what was remembered about a location nothing goes to.
func (m *Manager) forgetTarget(ctx context.Context, id string) {
	m.stateMu.Lock()
	all := m.targetStates(ctx)
	_, had := all[id]
	delete(all, id)
	if had {
		if err := m.save(ctx, targetsKey, all); err != nil {
			m.log.Error("save backup target state", "err", err)
		}
	}
	m.stateMu.Unlock()
	if had {
		m.targetEvent(TargetEvent{ID: id, State: "gone"})
	}
}

// TargetStatus is a storage location as backups see it.
type TargetStatus struct {
	LastOK       time.Time `json:"lastOk,omitzero"`
	FailingSince time.Time `json:"failingSince,omitzero"`
	Error        string    `json:"error,omitempty"`
	NextTry      time.Time `json:"nextTry,omitzero"`
}

func (m *Manager) targetStates(ctx context.Context) map[string]targetState {
	out := map[string]targetState{}
	if _, err := m.load(ctx, targetsKey, &out); err != nil {
		m.log.Error("read backup target state", "err", err)
	}
	return out
}

// TargetStatuses says how each storage location is doing.
func (m *Manager) TargetStatuses(ctx context.Context) map[string]TargetStatus {
	out := map[string]TargetStatus{}
	for id, s := range m.targetStates(ctx) {
		out[id] = TargetStatus{LastOK: s.LastOK, FailingSince: s.FailingSince, Error: s.Error, NextTry: s.NextTry}
	}
	return out
}

func (m *Manager) updateTarget(ctx context.Context, id string, change func(*targetState)) {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	all := m.targetStates(ctx)
	s := all[id]
	change(&s)
	all[id] = s
	if err := m.save(ctx, targetsKey, all); err != nil {
		m.log.Error("save backup target state", "err", err)
	}
}

func (m *Manager) wantRetry(ctx context.Context, id string) {
	m.updateTarget(ctx, id, func(s *targetState) {
		if s.NextTry.IsZero() {
			s.NextTry = time.Now().UTC()
		}
	})
}

// retryDelay: soon at first, since most failures are short, then hourly.
func retryDelay(tries int) time.Duration {
	switch tries {
	case 0, 1:
		return 5 * time.Minute
	case 2:
		return 15 * time.Minute
	}
	return time.Hour
}

func (m *Manager) targetFailed(ctx context.Context, id, name string, cause error) {
	now := time.Now().UTC()
	since := now
	m.updateTarget(ctx, id, func(s *targetState) {
		if s.FailingSince.IsZero() {
			s.FailingSince = now
		}
		s.Error = cause.Error()
		s.Tries++
		s.NextTry = now.Add(retryDelay(s.Tries))
		since = s.FailingSince
	})
	m.log.Error("backup copies failed", "storage", name, "err", cause)
	m.targetEvent(TargetEvent{ID: id, Name: name, State: "failing", Error: cause.Error(), Since: since})
}

func (m *Manager) targetWorked(ctx context.Context, id, name string) {
	m.updateTarget(ctx, id, func(s *targetState) {
		*s = targetState{LastOK: time.Now().UTC(), Sampled: s.Sampled}
	})
	m.targetEvent(TargetEvent{ID: id, Name: name, State: "working"})
}

// lockTarget makes one job at a time use a location.
func (m *Manager) lockTarget(ctx context.Context, id string) (func(), error) {
	m.lockMu.Lock()
	l := m.locks[id]
	if l == nil {
		l = make(chan struct{}, 1)
		m.locks[id] = l
	}
	m.lockMu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// open connects to a storage location.
func (m *Manager) open(l Location) (target, error) {
	if m.openTarget != nil {
		return m.openTarget(l)
	}
	switch l.Kind() {
	case TypeFolder:
		return newFolder(*l.Folder, m.dataDir), nil
	case TypeSFTP:
		return newSFTP(*l.SFTP), nil
	}
	return newS3(l.S3Config), nil
}

// TargetsOf is where a service's items go ("" for Passify's own data).
func (c AppConfig) TargetsOf(serviceID string) []Target {
	for _, p := range c.Policies {
		if p.ServiceID == serviceID && p.Targets != nil {
			return p.Targets
		}
	}
	return c.Targets
}

// rules says how long copies stay in one location.
type rules struct {
	system *Target
	apps   AppConfig
	id     string
}

func (m *Manager) rulesFor(ctx context.Context, id string) (rules, error) {
	r := rules{id: id}
	sys, err := m.SystemConfig(ctx)
	if err != nil {
		return r, err
	}
	r.system = findTarget(sys.Targets, id)
	r.apps, err = m.AppConfig(ctx)
	return r, err
}

func findTarget(ts []Target, id string) *Target {
	for i := range ts {
		if ts[i].Storage == id {
			return &ts[i]
		}
	}
	return nil
}

// of returns the rule for an item, nil when it doesn't go to this location
// (any more).
func (r rules) of(k Kind, serviceID string) *Target {
	if k == System {
		return r.system
	}
	old, until := r.before(serviceID)
	if old != nil && until.IsZero() {
		return old
	}
	return cmp.Or(findTarget(r.apps.TargetsOf(serviceID), r.id), old)
}

// before is the rule a service had of its own, for its copies made before
// until (zero: for all).
func (r rules) before(serviceID string) (t *Target, until time.Time) {
	return findTarget(r.apps.Retired[serviceID], r.id), r.apps.RetiredUntil[serviceID]
}

// widest is the longest rule of all that name this location, nil when
// nothing goes there.
func (r rules) widest(k Kind) *Target {
	if k == System {
		return r.system
	}
	all := [][]Target{r.apps.Targets}
	for _, p := range r.apps.Policies {
		all = append(all, p.Targets)
	}
	return r.longestOf(all)
}

// unknown is the rule for files whose service nobody remembers: the longest
// that anything has or had here.
func (r rules) unknown(k Kind) *Target {
	t := r.widest(k)
	if k == System || t == nil {
		return t
	}
	all := [][]Target{{*t}}
	for _, ts := range r.apps.Retired {
		all = append(all, ts)
	}
	return r.longestOf(all)
}

func (r rules) longestOf(all [][]Target) *Target {
	var out *Target
	for _, ts := range all {
		if t := findTarget(ts, r.id); t != nil {
			if out == nil {
				c := *t
				out = &c
				continue
			}
			out.KeepDays, out.KeepWeeks, out.KeepMonths = max(out.KeepDays, t.KeepDays), max(out.KeepWeeks, t.KeepWeeks), max(out.KeepMonths, t.KeepMonths)
		}
	}
	return out
}

// sendCopies sends a run's copies to all its targets and waits for the
// first attempt at each.
func (m *Manager) sendCopies(ctx context.Context, r Run) Run {
	ids := map[string]bool{}
	for _, it := range r.Items {
		for _, c := range it.Copies {
			ids[c.Storage] = true
		}
	}
	var wg sync.WaitGroup
	for id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.sendTo(ctx, id, &r)
		}()
	}
	wg.Wait()
	ctx = context.WithoutCancel(ctx)
	out, err := m.updateRun(ctx, r.Kind, r.ID, func(r *Run) {
		r.settle()
		r.FinishedAt = time.Now().UTC()
	})
	if err != nil {
		m.log.Error("save backup history", "err", err)
		return r
	}
	return out
}

type runRef struct {
	kind Kind
	run  string
}

type job struct {
	kind Kind
	run  string
	item Item
}

// waiting lists the copies a location still misses and this server still
// has, newest first.
func (m *Manager) waiting(ctx context.Context, id string, only *Run) ([]job, error) {
	var runs []Run
	if only != nil {
		r, err := m.run1(ctx, only.Kind, only.ID)
		if err != nil {
			return nil, err
		}
		runs = []Run{r}
	} else {
		for _, k := range []Kind{System, Apps} {
			rs, err := m.loadRuns(ctx, k, "", 0)
			if err != nil {
				return nil, err
			}
			for _, r := range rs {
				if r.State != "running" && r.State != "copying" {
					runs = append(runs, r)
				}
			}
		}
		sort.SliceStable(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
	}
	var out []job
	for _, r := range runs {
		m.markLocal(&r)
		for _, it := range r.Items {
			if c := it.copyIn(id); c != nil && !c.OK && it.Local && it.good() {
				out = append(out, job{r.Kind, r.ID, it})
			}
		}
	}
	return out, nil
}

// sendTo sends the waiting copies of one location: those of one run, or
// (only nil) every one.
func (m *Manager) sendTo(ctx context.Context, id string, only *Run) {
	unlock, err := m.lockTarget(ctx, id)
	if err != nil {
		return
	}
	defer unlock()
	bg := context.WithoutCancel(ctx)
	rule, err := m.rulesFor(ctx, id)
	if err != nil {
		m.log.Error("backup settings", "err", err)
		return
	}
	jobs, err := m.waiting(ctx, id, only)
	if err != nil {
		m.log.Error("backup history", "err", err)
		return
	}
	// Copies nobody wants any more: the target was taken off the list.
	l, lerr := m.Location(ctx, id)
	wanted := jobs[:0:0]
	touched := map[runRef]bool{}
	for _, j := range jobs {
		if lerr == nil && rule.of(j.kind, j.item.ServiceID) != nil {
			wanted = append(wanted, j)
			continue
		}
		m.setCopy(bg, j, id, nil)
		touched[runRef{j.kind, j.run}] = true
	}
	if lerr != nil && !errors.Is(lerr, ErrNoLocation) {
		m.log.Error("backup storage", "err", lerr)
		return
	}
	if len(wanted) == 0 {
		if lerr != nil || rule.system == nil && rule.widest(Apps) == nil {
			m.forgetTarget(bg, id)
		} else {
			m.lookAgain(ctx, l)
		}
	} else {
		for _, j := range wanted {
			touched[runRef{j.kind, j.run}] = true
		}
		if err := m.sendAll(ctx, l, rule, wanted); err != nil {
			m.targetFailed(bg, id, l.Name, err)
		} else {
			m.targetWorked(bg, id, l.Name)
			// Older copies may still wait from when it was down.
			if only != nil {
				if rest, err := m.waiting(bg, id, nil); err == nil && len(rest) > 0 {
					m.wantRetry(bg, id)
				}
			}
		}
	}
	for r := range touched {
		if only != nil {
			break // the run settles itself when every target is done
		}
		m.settleRun(bg, r)
		m.dropStaged(bg, r.kind, r.run)
	}
}

// lookAgain finds out whether a location that failed answers again, when no
// copy waits for it.
func (m *Manager) lookAgain(ctx context.Context, l Location) {
	bg := context.WithoutCancel(ctx)
	if m.targetStates(bg)[l.ID].FailingSince.IsZero() {
		m.updateTarget(bg, l.ID, func(s *targetState) { s.NextTry = time.Time{} })
		return
	}
	t, err := m.open(l)
	if err == nil {
		_, err = t.List(ctx)
		t.Close()
	}
	if err != nil {
		m.targetFailed(bg, l.ID, l.Name, err)
		return
	}
	m.targetWorked(bg, l.ID, l.Name)
}

// setCopy records how sending a copy went; nil forgets the copy.
func (m *Manager) setCopy(ctx context.Context, j job, id string, c *Copy) {
	_, err := m.updateRun(ctx, j.kind, j.run, func(r *Run) {
		it := r.item(j.item.Name)
		if it == nil {
			return
		}
		if c == nil {
			it.dropCopy(id)
		} else if old := it.copyIn(id); old != nil {
			*old = *c
		}
		it.Uploaded = it.stored()
	})
	if err != nil {
		m.log.Error("save backup history", "err", err)
	}
}

// sendAll sends jobs to one location and applies its retention. It returns
// why copies are still missing, if any are.
func (m *Manager) sendAll(ctx context.Context, l Location, rule rules, jobs []job) error {
	bg := context.WithoutCancel(ctx)
	t, err := m.open(l)
	if err != nil {
		return err
	}
	defer t.Close()
	var last error
	broken, cleaned := 0, false
	// What it refused before comes last, so that it holds up nothing else.
	refused := func(j job) bool {
		c := j.item.copyIn(l.ID)
		return c != nil && c.Error != "" && !strings.HasPrefix(c.Error, "waiting: ")
	}
	sort.SliceStable(jobs, func(a, b int) bool { return !refused(jobs[a]) && refused(jobs[b]) })
	for i, j := range jobs {
		local := filepath.Join(m.runDir(j.kind, j.run), j.item.Name)
		name := string(j.kind) + "/" + j.run + "/" + j.item.Name
		err := t.Put(ctx, name, local)
		if errCode(err) == codeFull && !cleaned {
			// Old backups may be due to go: make room once and try again.
			cleaned = true
			if perr := m.pruneTarget(ctx, t, l, rule); perr == nil {
				err = t.Put(ctx, name, local)
			}
		}
		if err == nil {
			broken = 0
			m.setCopy(bg, j, l.ID, &Copy{Storage: l.ID, Name: l.Name, OK: true, Size: j.item.Size, At: time.Now().UTC()})
			continue
		}
		if _, serr := os.Stat(local); errors.Is(serr, os.ErrNotExist) {
			// Retention removed it meanwhile; a newer backup exists.
			m.setCopy(bg, j, l.ID, &Copy{Storage: l.ID, Name: l.Name, Error: "never sent: a newer backup replaced it first"})
			continue
		}
		last = err
		if errCode(err) == codeUnreachable {
			broken++
		} else {
			broken = 0 // it answered, and refused this file only
		}
		m.setCopy(bg, j, l.ID, &Copy{Storage: l.ID, Name: l.Name, Error: err.Error()})
		if ctx.Err() != nil || giveUp(err, broken) {
			// The next file would fail the same way: leave the rest waiting.
			for _, rest := range jobs[i+1:] {
				m.setCopy(bg, rest, l.ID, &Copy{Storage: l.ID, Name: l.Name, Error: "waiting: " + err.Error()})
			}
			return last
		}
	}
	if !cleaned {
		if err := m.pruneTarget(ctx, t, l, rule); err != nil {
			m.log.Warn("backup retention", "storage", l.Name, "err", err)
		}
	}
	return last
}

// giveUp reports whether the next file would fail the same way. A broken
// connection may just be a bad moment, so that gets a second chance; a
// target that hangs doesn't, since every try costs minutes.
func giveUp(err error, broken int) bool {
	switch errCode(err) {
	case codeFull, codeNotMounted, codeDenied, codeHostKey:
		return true
	}
	return broken >= 2 || errors.Is(err, errStalled)
}

// dropStaged removes a run's files from this server when copies are not
// kept here and every target has them.
func (m *Manager) dropStaged(ctx context.Context, k Kind, id string) {
	d, err := m.destination(ctx, k)
	if err != nil || d.Local {
		return
	}
	r, err := m.run1(ctx, k, id)
	if err != nil {
		return
	}
	for _, it := range r.Items {
		all := len(it.Copies) > 0
		for _, c := range it.Copies {
			all = all && c.OK
		}
		if all {
			_ = os.Remove(filepath.Join(m.runDir(k, id), it.Name))
		}
	}
	_ = os.Remove(m.runDir(k, id)) // only when empty
}

// retryDue sends what is waiting to each location whose turn it is.
func (m *Manager) retryDue(ctx context.Context, now time.Time) {
	for id, s := range m.targetStates(ctx) {
		if s.NextTry.IsZero() || s.NextTry.After(now) {
			continue
		}
		m.mu.Lock()
		busy := m.retrying[id]
		m.retrying[id] = true
		m.mu.Unlock()
		if busy {
			continue
		}
		go func() {
			defer func() {
				m.mu.Lock()
				delete(m.retrying, id)
				m.mu.Unlock()
			}()
			m.sendTo(ctx, id, nil)
		}()
	}
}

// RetryCopies sends waiting copies now instead of at the next try, to one
// location or ("") to all.
func (m *Manager) RetryCopies(ctx context.Context, id string) error {
	known := false
	for sid := range m.targetStates(ctx) {
		if id == "" || sid == id {
			known = true
			m.updateTarget(ctx, sid, func(s *targetState) {
				if !s.NextTry.IsZero() || !s.FailingSince.IsZero() {
					s.NextTry = time.Now().UTC()
				}
			})
		}
	}
	if !known && id != "" {
		if _, err := m.Location(ctx, id); err != nil {
			return err
		}
	}
	m.retryDue(context.WithoutCancel(ctx), time.Now().Add(time.Second))
	return nil
}

// pruneUnused applies the retention of locations that no backup goes to any
// more: elsewhere that happens after each sending. A location that a paused
// backup names is left alone.
func (m *Manager) pruneUnused(ctx context.Context) {
	_, err := m.DropGone(ctx)
	if err != nil {
		m.log.Error("backup settings", "err", err)
		return
	}
	ls, err := m.Locations(ctx)
	if err != nil {
		m.log.Error("backup storage", "err", err)
		return
	}
	for _, l := range ls {
		if err := m.pruneIfUnused(ctx, l); err != nil {
			m.log.Warn("backup retention", "storage", l.Name, "err", err)
		}
	}
}

func (m *Manager) pruneIfUnused(ctx context.Context, l Location) error {
	wctx, cancel := context.WithTimeout(ctx, m.checkWait)
	unlock, err := m.lockTarget(wctx, l.ID)
	cancel()
	if err != nil {
		return err
	}
	defer unlock()
	rule, err := m.rulesFor(ctx, l.ID)
	if err != nil || !rule.leftOver() {
		return err
	}
	t, err := m.open(l)
	if err != nil {
		return err
	}
	defer t.Close()
	return m.pruneTarget(ctx, t, l, rule)
}

// leftOver reports whether there is a rule for this location, but no backup
// that goes there.
func (r rules) leftOver() bool {
	if r.system != nil {
		return false
	}
	for _, p := range r.apps.Policies {
		if findTarget(r.apps.TargetsOf(p.ServiceID), r.id) != nil {
			return false
		}
	}
	if findTarget(r.apps.Targets, r.id) != nil {
		return true
	}
	for _, ts := range r.apps.Retired {
		if findTarget(ts, r.id) != nil {
			return true
		}
	}
	return false
}

// pruneTarget applies the retention of a location to what is really there.
func (m *Manager) pruneTarget(ctx context.Context, t target, l Location, rule rules) error {
	objs, err := t.List(ctx)
	if err != nil {
		return err
	}
	type file struct {
		key, run, name string
		at             time.Time
		good           bool
	}
	type series struct{ kind, name string }
	all := map[series][]file{}
	service := map[series]string{} // of a series
	newest := map[series]string{}  // the series a file name stands for now
	history := map[string]Run{}
	for _, k := range []Kind{System, Apps} {
		runs, err := m.loadRuns(ctx, k, "", 0)
		if err != nil {
			return err
		}
		for _, r := range runs {
			history[string(k)+"/"+r.ID] = r
			for _, it := range r.Items {
				s := series{string(k), it.series()}
				service[s] = it.ServiceID
				if n := (series{string(k), it.Name}); newest[n] == "" { // newest first
					newest[n] = s.name
				}
			}
		}
	}
	now := time.Now()
	for _, o := range objs {
		parts := strings.Split(o.Key, "/")
		if len(parts) != 3 || !Kind(parts[0]).valid() || !runIDRe.MatchString(parts[1]) {
			continue
		}
		name := parts[2]
		if strings.HasPrefix(name, ".") && strings.HasSuffix(name, partialSuffix) {
			if !o.LastModified.IsZero() && now.Sub(o.LastModified) > 24*time.Hour {
				if err := t.Delete(ctx, o.Key); err != nil {
					return err
				}
			}
			continue
		}
		at, err := time.Parse(runIDFormat, parts[1])
		if err != nil || !strings.HasSuffix(name, ".pfyb") {
			continue
		}
		r := history[path.Join(parts[0], parts[1])]
		good := o.Size > 0
		s := series{parts[0], cmp.Or(newest[series{parts[0], name}], name)}
		if it := r.item(name); it != nil {
			s.name = it.series()
			if it.Size > 0 {
				good = o.Size == it.Size
			}
		}
		all[s] = append(all[s], file{o.Key, parts[1], name, at, good})
	}
	for s, files := range all {
		k := Kind(s.kind)
		rt := rule.of(k, service[s])
		if service[s] == "" && k == Apps {
			rt = rule.unknown(k)
		}
		if rt == nil {
			continue // no longer a target: what is there is left alone
		}
		sort.Slice(files, func(i, j int) bool { return files[i].run > files[j].run })
		var times []time.Time
		var good []file
		for _, f := range files {
			if f.good {
				times, good = append(times, f.at), append(good, f)
			}
		}
		keepDays := rt.KeepDays
		expired := rt.expired(times, now)
		if old, until := rule.before(service[s]); k == Apps && old != nil {
			keepDays = max(keepDays, old.KeepDays)
			for i, x := range old.expired(times, now) {
				if times[i].Before(until) && !x {
					expired[i] = false
				}
			}
		}
		var gone []file
		for i, x := range expired {
			if x {
				gone = append(gone, good[i])
			}
		}
		for _, f := range files {
			// Damaged ones go by age, once something better is there.
			if !f.good && len(good) > 0 && good[0].run > f.run && f.at.Before(now.AddDate(0, 0, -keepDays)) {
				gone = append(gone, f)
			}
		}
		for _, f := range gone {
			if err := t.Delete(ctx, f.key); err != nil {
				return err
			}
			m.log.Info("old backup removed", "storage", l.Name, "file", f.key)
			if r, ok := history[s.kind+"/"+f.run]; ok && r.item(f.name) != nil {
				m.setCopy(context.WithoutCancel(ctx), job{kind: k, run: f.run, item: Item{Name: f.name}}, l.ID, nil)
			}
		}
	}
	return nil
}
