package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Reading backups. A file is on this server, in one or more storage
// locations, or both; the first good copy wins, this server's own first.

// Source says which copy was read.
type Source struct {
	Kind string // "local", or the location's type
	Name string // the location's name
}

const fromLocal = "local"

// String names a source for people.
func (s Source) String() string {
	if s.Kind == fromLocal {
		return "this server"
	}
	return s.Name
}

var errDamaged = errors.New("the file is damaged")

// checkFile compares a file with its recorded checksum; files made before
// 2.0 have none, and only reading them to the end tells.
func (m *Manager) checkFile(path, sum string) error {
	if sum == "" {
		err := m.verifyFile(path, func(io.Reader) error { return nil })
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w (%w)", errDamaged, err)
		}
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errDamaged
	}
	return nil
}

// Open returns a run's file, decrypted, from the first copy that is good.
func (m *Manager) Open(ctx context.Context, k Kind, runID, name string) (io.ReadCloser, error) {
	rc, _, err := m.OpenFrom(ctx, k, runID, name, "")
	return rc, err
}

// OpenFrom is Open from one place only: "local", or a storage location's
// id. "" tries them all.
func (m *Manager) OpenFrom(ctx context.Context, k Kind, runID, name, from string) (io.ReadCloser, Source, error) {
	none := Source{}
	if !k.valid() || !runIDRe.MatchString(runID) || name != filepath.Base(name) || !strings.HasSuffix(name, ".pfyb") {
		return nil, none, errors.New("no such backup file")
	}
	var item Item
	if r, err := m.run1(ctx, k, runID); err == nil {
		if it := r.item(name); it != nil {
			item = *it
		}
	}
	var problems []string
	if from == "" || from == fromLocal {
		path := filepath.Join(m.runDir(k, runID), name)
		err := m.checkFile(path, item.SHA256)
		if err == nil {
			var f *os.File
			if f, err = os.Open(path); err == nil {
				rc, err := m.decrypting(f, f.Close)
				return rc, Source{Kind: fromLocal}, err
			}
		}
		if !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, "this server: "+err.Error())
			m.log.Error("backup file on this server can't be used", "run", runID, "file", name, "err", err)
		} else if from == fromLocal {
			return nil, none, fmt.Errorf("%s/%s is no longer on this server", runID, name)
		}
	}
	for _, id := range m.places(ctx, k, item, from) {
		l, err := m.Location(ctx, id)
		if err != nil {
			problems = append(problems, "a storage location that was removed")
			continue
		}
		rc, err := m.fetch(ctx, l, string(k)+"/"+runID+"/"+name, item)
		if err == nil {
			return rc, Source{Kind: l.Kind(), Name: l.Name}, nil
		}
		if ctx.Err() != nil {
			return nil, none, ctx.Err()
		}
		problems = append(problems, l.Name+": "+err.Error())
	}
	if len(problems) == 0 {
		return nil, none, fmt.Errorf("%s/%s is no longer on this server, and no storage location has it", runID, name)
	}
	return nil, none, fmt.Errorf("no good copy of %s/%s (%s)", runID, name, strings.Join(problems, "; "))
}

// places lists the storage locations to try, in the order of the settings.
func (m *Manager) places(ctx context.Context, k Kind, item Item, from string) []string {
	if from != "" {
		if from == fromLocal {
			return nil
		}
		return []string{from}
	}
	var targets []Target
	if k == System {
		c, _ := m.SystemConfig(ctx)
		targets = c.Targets
	} else {
		c, _ := m.AppConfig(ctx)
		targets = c.TargetsOf(item.ServiceID)
	}
	rank := map[string]int{}
	for i, t := range targets {
		rank[t.Storage] = i - len(targets) // before anything else
	}
	var ids []string
	if item.Name == "" { // a run the history doesn't know
		for _, t := range targets {
			ids = append(ids, t.Storage)
		}
		return ids
	}
	for _, c := range item.Copies {
		if c.OK {
			ids = append(ids, c.Storage)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool { return rank[ids[i]] < rank[ids[j]] })
	return ids
}

// fetch downloads a file whole and checks it before anyone gets to read it:
// a restore that overwrites a database must not find out halfway that the
// connection broke or the copy is damaged. When this server hasn't the room,
// it is downloaded twice: once to check it, once to use it.
func (m *Manager) fetch(ctx context.Context, l Location, name string, item Item) (io.ReadCloser, error) {
	t, err := m.open(l)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.fetchDir(), 0o700); err != nil {
		t.Close()
		return nil, err
	}
	if free, ok := freeSpace(m.fetchDir()); ok && free < uint64(max(item.Size, 0))+m.fetchRoom {
		m.log.Warn("too little room to keep the backup while it is restored; downloading it twice", "file", name, "free", human(free))
		if err := m.sample(ctx, t, name, item.SHA256); err != nil {
			t.Close()
			return nil, err
		}
		src, err := t.Open(ctx, name)
		if err != nil {
			t.Close()
			return nil, err
		}
		return m.decrypting(src, func() error { return errors.Join(src.Close(), t.Close()) })
	}
	defer t.Close()
	for try := 1; ; try++ {
		var path string
		if path, err = m.download(ctx, t, name, item.SHA256); err == nil {
			f, err := os.Open(path)
			if err != nil {
				os.Remove(path)
				return nil, err
			}
			return m.decrypting(f, func() error { return errors.Join(f.Close(), os.Remove(path)) })
		}
		if try == 3 || errCode(err) != codeUnreachable || errors.Is(err, errStalled) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(try) * m.pause):
		}
	}
}

// download saves a file into the fetch folder and checks it.
func (m *Manager) download(ctx context.Context, t target, name, sum string) (path string, err error) {
	f, err := os.CreateTemp(m.fetchDir(), "f-")
	if err != nil {
		return "", err
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	src, err := t.Open(ctx, name)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), src)
	src.Close()
	if err != nil {
		return "", err
	}
	if sum != "" {
		if hex.EncodeToString(h.Sum(nil)) != sum {
			return "", errDamaged
		}
		return f.Name(), nil
	}
	// Made before 2.0: reading it to the end proves it whole.
	return f.Name(), m.verifyFile(f.Name(), func(io.Reader) error { return nil })
}

func (m *Manager) decrypting(src io.Reader, end func() error) (io.ReadCloser, error) {
	rd, err := Decrypt(src, m.key)
	if err != nil {
		_ = end()
		return nil, err
	}
	return readCloser{rd, closerFunc(end)}, nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
