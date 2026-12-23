package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// A target is a place outside Passify's data directory that keeps copies of
// backup files: an S3 bucket, a folder (a mounted NAS share), or a folder
// reached over SFTP. Names are slash-separated and relative to the target's
// own folder: "apps/20261210-030000/pg-acme.production.db-db.dump.pfyb".
//
// Every call gives up by itself when the other side stops answering, so a
// dead target never holds up a backup.
type target interface {
	// Put sends the file at path as name. The name appears only once the
	// whole file is there; a failed Put leaves nothing under it.
	Put(ctx context.Context, name, path string) error
	// Open reads name back; errNotThere when it is gone.
	Open(ctx context.Context, name string) (io.ReadCloser, error)
	// Delete removes name; one that is already gone is fine.
	Delete(ctx context.Context, name string) error
	// List returns every backup file, whatever the run.
	List(ctx context.Context) ([]Object, error)
	// Check proves the target takes, lists, returns and deletes a file.
	Check(ctx context.Context) error
	// Close ends any connection.
	Close() error
}

// Object is one stored backup file.
type Object struct {
	Key          string    `json:"key"`
	Size         int64     `json:"size"`
	LastModified time.Time `json:"lastModified"`
}

// errNotThere means the target answered and has no such file.
var errNotThere = errors.New("the file is not there")

// A targetError is a failure of the target as a whole: trying the next file
// right away would fail the same way.
type targetError struct {
	code string // see below
	msg  string
	err  error
}

const (
	codeUnreachable = "unreachable" // no connection, or it stopped answering
	codeFull        = "full"
	codeNotMounted  = "not_mounted"
	codeDenied      = "denied" // wrong password or key, read-only
	codeHostKey     = "host_key"
)

func (e *targetError) Error() string {
	if e.err != nil {
		return e.msg + ": " + e.err.Error()
	}
	return e.msg
}

func (e *targetError) Unwrap() error { return e.err }

// ErrorCode says what kind of failure of a storage location err is:
// unreachable, full, not_mounted, denied, host_key, or "".
func ErrorCode(err error) string { return errCode(err) }

func errCode(err error) string {
	var te *targetError
	if errors.As(err, &te) {
		return te.code
	}
	return ""
}

var errStalled = errors.New("nothing happened")

const probeName = ".passify-write-test"

// partialSuffix marks a file that is still being written. Leftovers of cut
// connections are cleaned up with the old backups.
const partialSuffix = ".partial"

// stallAfter is how long a target may make no progress at all before it
// counts as hanging.
var stallAfter = 2 * time.Minute

// watchdog calls kill once when touch wasn't called for a while. It is
// stopped or paused while nobody waits for the target.
type watchdog struct {
	mu    sync.Mutex
	d     time.Duration
	t     *time.Timer
	fired bool
	off   bool
}

func newWatchdog(d time.Duration, kill func()) *watchdog {
	w := &watchdog{d: d}
	w.t = time.AfterFunc(d, func() {
		w.mu.Lock()
		if w.off {
			w.mu.Unlock()
			return
		}
		w.fired = true
		w.mu.Unlock()
		kill()
	})
	return w
}

// touch reports progress (and ends a pause).
func (w *watchdog) touch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.fired {
		w.off = false
		w.t.Reset(w.d)
	}
}

// alive reports progress the caller didn't see itself; it ends no pause.
func (w *watchdog) alive() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.fired && !w.off {
		w.t.Reset(w.d)
	}
}

// pause stops the clock until the next touch.
func (w *watchdog) pause() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.off = true
	w.t.Stop()
}

// stop ends the watch and says whether it had fired.
func (w *watchdog) stop() bool {
	w.pause()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fired
}

func (w *watchdog) err(what string) error {
	return &targetError{code: codeUnreachable, msg: what + " stopped answering", err: fmt.Errorf("%w for %s", errStalled, w.d)}
}

// progressReader touches w for every byte read from r.
type progressReader struct {
	r io.Reader
	w *watchdog
}

func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.w.touch()
	}
	return n, err
}

// watchedBody is a download that fails when a single read hangs. Time the
// caller spends between reads (loading a dump into a database) is free.
type watchedBody struct {
	r    io.Reader
	w    *watchdog
	what string
	end  func() error
	once sync.Once
	cerr error
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.w.touch()
	n, err := b.r.Read(p)
	b.w.mu.Lock()
	fired := b.w.fired
	b.w.mu.Unlock()
	if fired {
		return n, b.w.err(b.what)
	}
	b.w.pause()
	if err != nil && !errors.Is(err, io.EOF) && errCode(err) == "" {
		// The file was found and opened, so this is the way there breaking.
		err = &targetError{code: codeUnreachable, msg: "the connection broke while reading", err: err}
	}
	return n, err
}

func (b *watchedBody) Close() error {
	b.once.Do(func() {
		b.w.stop()
		b.cerr = b.end()
	})
	return b.cerr
}

// probe is Check for every kind of target: write a small file, find it in
// the listing, read it back and delete it.
func probe(ctx context.Context, t target) error {
	want := []byte("passify write test " + time.Now().UTC().Format(time.RFC3339Nano) + "\n")
	f, err := os.CreateTemp("", "passify-probe-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(want)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := t.Put(ctx, probeName, f.Name()); err != nil {
		return fmt.Errorf("write a test file: %w", err)
	}
	defer func() { _ = t.Delete(context.WithoutCancel(ctx), probeName) }()
	if _, err := t.List(ctx); err != nil {
		return fmt.Errorf("list the files: %w", err)
	}
	rc, err := t.Open(ctx, probeName)
	if err != nil {
		return fmt.Errorf("read the test file back: %w", err)
	}
	got, err := io.ReadAll(io.LimitReader(rc, 1<<10))
	rc.Close()
	if err != nil {
		return fmt.Errorf("read the test file back: %w", err)
	}
	if !bytes.Equal(got, want) {
		return errors.New("the test file came back different")
	}
	if err := t.Delete(ctx, probeName); err != nil {
		return fmt.Errorf("delete the test file: %w", err)
	}
	return nil
}
