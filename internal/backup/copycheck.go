package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"
)

// checkCopies compares every storage location with the history. A copy that
// is gone is sent again when this server still has the file.
func (m *Manager) checkCopies(ctx context.Context) []CopyCheck {
	var out []CopyCheck
	ls, err := m.Locations(ctx)
	if err != nil {
		m.log.Error("backup storage", "err", err)
		return nil
	}
	for _, l := range ls {
		if c, any := m.checkLocation(ctx, l); any {
			out = append(out, c)
		}
	}
	return out
}

// Why a copy that was there doesn't count any more.
const (
	notThere = "is no longer there"
	notSeen  = "not seen since the storage location was changed"
)

func (j job) key() string { return string(j.kind) + "/" + j.run + "/" + j.item.Name }

func (m *Manager) checkLocation(ctx context.Context, l Location) (c CopyCheck, any bool) {
	c = CopyCheck{Storage: l.ID, Name: l.Name, State: "passed"}
	// Not while copies are being sent there or removed by retention.
	wctx, cancel := context.WithTimeout(ctx, m.checkWait)
	unlock, err := m.lockTarget(wctx, l.ID)
	cancel()
	if err != nil {
		c.State, c.Error = "skipped", "copies are being sent there right now"
		return c, true
	}
	defer unlock()
	var want, doubted []job
	for _, k := range []Kind{System, Apps} {
		runs, err := m.loadRuns(ctx, k, "", 0)
		if err != nil {
			c.State, c.Error = "skipped", err.Error()
			return c, true
		}
		for _, r := range runs {
			for _, it := range r.Items {
				cp := it.copyIn(l.ID)
				switch {
				case cp == nil:
				case cp.OK:
					want = append(want, job{k, r.ID, it})
				case it.good() && r.State != "running" && r.State != "copying":
					doubted = append(doubted, job{k, r.ID, it})
				}
			}
		}
	}
	if len(want)+len(doubted) == 0 {
		return c, false
	}
	c.Files = len(want)
	t, err := m.open(l)
	if err != nil {
		c.State, c.Error = "failed", err.Error()
		return c, true
	}
	defer t.Close()
	objs, err := t.List(ctx)
	if err != nil {
		c.State, c.Error = "unreachable", err.Error()
		m.targetFailed(ctx, l.ID, l.Name, err)
		return c, true
	}
	there := map[string]int64{}
	for _, o := range objs {
		there[o.Key] = o.Size
	}
	lost := func(j job, why string) {
		cp := j.item.copyIn(l.ID)
		if cp.Assumed && why == notThere {
			m.setCopy(ctx, j, l.ID, nil) // it may never have been here
			return
		}
		if len(c.Missing) < 10 {
			c.Missing = append(c.Missing, j.run+"/"+j.item.Name)
		}
		c.State = "failed"
		if c.Error == "" {
			c.Error = fmt.Sprintf("%s/%s %s", j.run, j.item.Name, why)
		}
		m.setCopy(ctx, j, l.ID, &Copy{Storage: l.ID, Name: l.Name, Error: why})
		m.settleRun(ctx, runRef{j.kind, j.run})
		m.wantRetry(ctx, l.ID)
	}
	// A copy that was once missing may be back: a NAS disk that was away.
	// One is read again each time, so that a restore can use it.
	// Once one that had only been out of sight is good, the others are back
	// too; a copy is always checked again before a restore uses it.
	back := func(j job) {
		m.setCopy(ctx, j, l.ID, &Copy{Storage: l.ID, Name: l.Name, OK: true, Size: j.item.Size, At: time.Now().UTC()})
		m.settleRun(ctx, runRef{j.kind, j.run})
		c.Files++
	}
	var unseen, others []job
	for _, j := range doubted {
		if size, ok := there[j.key()]; !ok || size != j.item.Size {
			continue
		}
		if e := j.item.copyIn(l.ID).Error; e == notThere || e == notSeen {
			unseen = append(unseen, j)
		} else {
			others = append(others, j)
		}
	}
	for i, j := range unseen[:min(3, len(unseen))] { // the first may be damaged
		if m.sample(ctx, t, j.key(), j.item.SHA256) == nil {
			for _, j := range unseen[i:] {
				back(j)
			}
			break
		}
	}
	for _, j := range others {
		if m.sample(ctx, t, j.key(), j.item.SHA256) == nil {
			back(j)
			break
		}
	}
	var present []job
	n := 0
	for _, j := range want {
		size, ok := there[j.key()]
		switch {
		case !ok:
			lost(j, notThere)
			n++
		case j.item.Size > 0 && size != j.item.Size:
			lost(j, fmt.Sprintf("has the wrong size: %d bytes instead of %d", size, j.item.Size))
			n++
		default:
			present = append(present, j)
		}
	}
	if j, ok := m.nextSample(ctx, l.ID, present); ok {
		c.Sample = j.run + "/" + j.item.Name
		switch err := m.sample(ctx, t, j.key(), j.item.SHA256); {
		case err == nil:
			m.updateTarget(ctx, l.ID, func(s *targetState) {
				if s.Sampled == nil {
					s.Sampled = map[string]time.Time{}
				}
				s.Sampled[j.item.Name] = time.Now().UTC()
			})
		case errors.Is(err, errNotThere) || errors.Is(err, errDamaged):
			lost(j, "can't be read: "+err.Error())
			n++
		default: // the way there, not the copy
			if c.State == "passed" {
				c.State, c.Error = "unreachable", err.Error()
			}
			if ctx.Err() == nil {
				m.targetFailed(ctx, l.ID, l.Name, err)
			}
		}
	}
	if n > 1 && c.State == "failed" {
		c.Error += fmt.Sprintf(", and %d more like it", n-1)
	}
	return c, true
}

// moved runs after a location was pointed somewhere else: no copy counts as
// there until it was seen in the new place.
func (m *Manager) moved(ctx context.Context, l Location) {
	for _, k := range []Kind{System, Apps} {
		runs, err := m.loadRuns(ctx, k, "", 0)
		if err != nil {
			m.log.Error("backup history", "err", err)
			return
		}
		for _, r := range runs {
			for _, it := range r.Items {
				if c := it.copyIn(l.ID); c != nil && c.OK {
					m.setCopy(ctx, job{k, r.ID, it}, l.ID, &Copy{Storage: l.ID, Name: l.Name, Error: notSeen})
				}
			}
			if r.State != "running" && r.State != "copying" {
				m.settleRun(ctx, runRef{k, r.ID})
			}
		}
	}
	m.wantRetry(ctx, l.ID)
	go m.checkLocation(ctx, l)
}

// nextSample picks the item whose newest copy was checked longest ago.
func (m *Manager) nextSample(ctx context.Context, id string, have []job) (job, bool) {
	newest := map[string]job{}
	for _, j := range have {
		if o, ok := newest[j.item.Name]; !ok || j.run > o.run {
			newest[j.item.Name] = j
		}
	}
	names := make([]string, 0, len(newest))
	for n := range newest {
		names = append(names, n)
	}
	sort.Strings(names)
	when := m.targetStates(ctx)[id].Sampled
	sort.SliceStable(names, func(i, j int) bool { return when[names[i]].Before(when[names[j]]) })
	// Names nobody backs up any more are not worth remembering.
	m.updateTarget(ctx, id, func(s *targetState) {
		for n := range s.Sampled {
			if _, ok := newest[n]; !ok {
				delete(s.Sampled, n)
			}
		}
	})
	if len(names) == 0 {
		return job{}, false
	}
	return newest[names[0]], true
}

// errReader remembers why reading failed, whatever its reader makes of it.
type errReader struct {
	r   io.Reader
	err error
}

func (e *errReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		e.err = err
	}
	return n, err
}

// sample downloads a copy, keeps nothing of it, and compares its checksum.
func (m *Manager) sample(ctx context.Context, t target, name, sum string) error {
	src, err := t.Open(ctx, name)
	if err != nil {
		return err
	}
	defer src.Close()
	h := sha256.New()
	if sum == "" {
		// Made before 2.0: reading it to the end proves it whole.
		in := &errReader{r: src}
		rd, err := Decrypt(in, m.key)
		if err == nil {
			_, err = io.Copy(io.Discard, rd)
		}
		switch {
		case in.err != nil:
			return in.err
		case err != nil:
			return fmt.Errorf("%w (%w)", errDamaged, err)
		}
		return nil
	}
	if _, err := io.Copy(h, src); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errDamaged
	}
	return nil
}
