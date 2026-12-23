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
		if cp.Assumed {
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
	for _, j := range doubted {
		if size, ok := there[string(j.kind)+"/"+j.run+"/"+j.item.Name]; !ok || size != j.item.Size {
			continue
		}
		if m.sample(ctx, t, j) == nil {
			m.setCopy(ctx, j, l.ID, &Copy{Storage: l.ID, Name: l.Name, OK: true, Size: j.item.Size, At: time.Now().UTC()})
			m.settleRun(ctx, runRef{j.kind, j.run})
			c.Files++
			break
		}
	}
	var present []job
	n := 0
	for _, j := range want {
		size, ok := there[string(j.kind)+"/"+j.run+"/"+j.item.Name]
		switch {
		case !ok:
			lost(j, "is no longer there")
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
		switch err := m.sample(ctx, t, j); {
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
func (m *Manager) sample(ctx context.Context, t target, j job) error {
	src, err := t.Open(ctx, string(j.kind)+"/"+j.run+"/"+j.item.Name)
	if err != nil {
		return err
	}
	defer src.Close()
	h := sha256.New()
	if j.item.SHA256 == "" {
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
	if hex.EncodeToString(h.Sum(nil)) != j.item.SHA256 {
		return errDamaged
	}
	return nil
}
