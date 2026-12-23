package store

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// How something ended must not get lost because the disk was full at that
// moment. What can't be written is kept here, readers get it from here, and
// it is written as soon as that works again.
type late struct {
	write sync.Mutex // one write at a time, so that a retry never undoes a newer one

	mu       sync.Mutex
	again    map[string]func(context.Context) error // by what it writes
	ops      map[string]Operation
	runs     map[[2]string][]byte // backup runs by kind and id
	settings map[string][]byte
	trying   bool
	closed   bool
	stop     chan struct{}
	every    time.Duration
}

func newLate() *late {
	return &late{again: map[string]func(context.Context) error{}, ops: map[string]Operation{}, runs: map[[2]string][]byte{},
		settings: map[string][]byte{}, stop: make(chan struct{}), every: lateEvery}
}

// lateEvery is how often writing is tried again.
var lateEvery = 3 * time.Second

// save writes, and forgets what was kept under key. When that fails, keep
// (if set) puts it where readers look.
func (l *late) save(ctx context.Context, key string, write func(context.Context) error, keep func()) error {
	l.write.Lock()
	defer l.write.Unlock()
	err := write(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case err == nil:
		l.forget(key)
	case keep != nil && !l.closed:
		keep()
		l.again[key] = write
		if !l.trying {
			l.trying = true
			go l.retry()
		}
	}
	return err
}

// forget drops what was kept under key. The caller holds mu.
func (l *late) forget(key string) {
	if _, ok := l.again[key]; !ok {
		return
	}
	delete(l.again, key)
	for id := range l.ops {
		if opKey(id) == key {
			delete(l.ops, id)
		}
	}
	for r := range l.runs {
		if runKey(r[0], r[1]) == key {
			delete(l.runs, r)
		}
	}
	for k := range l.settings {
		if settingKey(k) == key {
			delete(l.settings, k)
		}
	}
}

func opKey(id string) string        { return "op/" + id }
func runKey(kind, id string) string { return "run/" + kind + "/" + id }
func settingKey(key string) string  { return "setting/" + key }

func (l *late) retry() {
	for {
		select {
		case <-l.stop:
			return
		case <-time.After(l.every):
		}
		if l.flush(context.Background()) {
			return
		}
	}
}

// flush writes what is kept and reports whether nothing is left.
func (l *late) flush(ctx context.Context) bool {
	l.write.Lock()
	defer l.write.Unlock()
	l.mu.Lock()
	todo := make(map[string]func(context.Context) error, len(l.again))
	for k, w := range l.again {
		todo[k] = w
	}
	l.mu.Unlock()
	for k, w := range todo {
		if w(ctx) == nil {
			l.mu.Lock()
			l.forget(k)
			l.mu.Unlock()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trying = len(l.again) > 0
	return !l.trying
}

// close tries once more and ends the retries.
func (l *late) close() {
	l.mu.Lock()
	first, left := !l.closed, len(l.again) > 0
	l.closed = true
	l.mu.Unlock()
	if !first {
		return
	}
	close(l.stop)
	if left {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		l.flush(ctx)
	}
}

// op is an operation as it really stands.
func (l *late) op(o Operation) Operation {
	l.mu.Lock()
	defer l.mu.Unlock()
	if k, ok := l.ops[o.ID]; ok {
		o.State, o.Error, o.StartedAt, o.FinishedAt = k.State, k.Error, k.StartedAt, k.FinishedAt
		o.Steps = append([]Step(nil), k.Steps...)
	}
	return o
}

// opIDs lists the operations kept here, as JSON for a query.
func (l *late) opIDs() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	ids := make([]string, 0, len(l.ops))
	for id := range l.ops {
		ids = append(ids, id)
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// KeepSetting is SetSetting for something that must not get lost: when it
// can't be written now, it still counts, and is written later.
func (s *Store) KeepSetting(ctx context.Context, key string, value []byte) error {
	if value == nil {
		return errors.New("nothing to keep")
	}
	return s.late.save(ctx, settingKey(key), func(ctx context.Context) error { return s.setSetting(ctx, key, value) },
		func() { s.late.settings[key] = value })
}
