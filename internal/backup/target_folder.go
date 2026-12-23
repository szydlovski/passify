package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// The folder target is an absolute path on this server, meant for a network
// share its owner mounted (SMB, NFS, sshfs).
//
// A dead network mount can block a program forever, inside the kernel, where
// not even a kill reaches it. So Passify itself never touches the folder:
// each action runs in a short-lived copy of this program (HelperCommand)
// that is given up on when it stops making progress. While one is still
// stuck, further actions on that folder fail at once instead of piling up.

// FolderConfig is a folder on this server.
type FolderConfig struct {
	Path string `json:"path"`
	// SameDisk allows a folder on the server's own disk, which protects
	// against mistakes but not against losing the server. Without it,
	// Passify refuses to write there: the share must be mounted.
	SameDisk bool `json:"sameDisk,omitempty"`
}

func (c FolderConfig) Validate() error {
	switch {
	case c.Path == "":
		return errors.New("the folder is missing")
	case !filepath.IsAbs(c.Path):
		return errors.New("the folder must be a full path, such as /mnt/nas/passify")
	case c.Path != filepath.Clean(c.Path) || c.Path == "/" || strings.ContainsRune(c.Path, 0):
		return errors.New("that is not a folder backups can go to")
	}
	return nil
}

// markerName is the file that says "this really is the backup folder". It is
// written when the location is saved. When it is missing the share is not
// mounted, and writing would fill the server's own disk.
const markerName = ".passify-backups"

type folderTarget struct {
	cfg     FolderConfig
	dataDir string // compared with the folder's disk
	command []string
	stall   time.Duration
}

func newFolder(c FolderConfig, dataDir string) *folderTarget {
	if dataDir != "" { // the helper runs in another directory
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
		}
	}
	return &folderTarget{cfg: c, dataDir: dataDir, command: helperCommand(), stall: stallAfter}
}

func helperCommand() []string {
	if runtime.GOOS == "linux" {
		// Still this very program after an update replaced the file.
		return []string{"/proc/self/exe", HelperCommand}
	}
	exe, _ := os.Executable()
	return []string{exe, HelperCommand}
}

// stuck lists folders with a helper that could not be ended, and since when.
var stuck = struct {
	sync.Mutex
	since map[string]time.Time
}{since: map[string]time.Time{}}

// helper is one running action on a folder.
type helper struct {
	root    string
	cmd     *exec.Cmd
	out     *os.File // progress, a listing or the file's contents
	msgs    *os.File
	dec     *json.Decoder
	w       *watchdog
	exited  chan struct{}
	endOnce sync.Once
	unhook  func() bool
}

func (t *folderTarget) start(ctx context.Context, req helperRequest) (*helper, error) {
	stuck.Lock()
	since, bad := stuck.since[t.cfg.Path]
	stuck.Unlock()
	if bad {
		return nil, &targetError{code: codeUnreachable, msg: "the folder has not answered since " + since.Format("2 Jan 15:04") + "; is the share still there?"}
	}
	req.Root, req.DataDir, req.SameDisk = t.cfg.Path, t.dataDir, t.cfg.SameDisk
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	msgR, msgW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, err
	}
	cmd := exec.Command(t.command[0], append(t.command[1:], string(b))...)
	cmd.Stdout, cmd.Stderr = outW, msgW
	cmd.Dir = os.TempDir()
	err = cmd.Start()
	outW.Close()
	msgW.Close()
	if err != nil {
		outR.Close()
		msgR.Close()
		return nil, fmt.Errorf("start the folder helper: %w", err)
	}
	h := &helper{root: t.cfg.Path, cmd: cmd, out: outR, msgs: msgR, dec: json.NewDecoder(msgR), exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(h.exited)
	}()
	h.w = newWatchdog(t.stall, h.end)
	h.unhook = context.AfterFunc(ctx, h.end)
	return h, nil
}

// end kills the helper and lets go of it, without waiting for one that the
// kernel won't let go.
func (h *helper) end() {
	h.endOnce.Do(func() {
		_ = h.cmd.Process.Kill()
		h.out.Close()
		h.msgs.Close()
		go func() {
			select {
			case <-h.exited:
				return
			case <-time.After(2 * time.Second):
			}
			stuck.Lock()
			stuck.since[h.root] = time.Now()
			stuck.Unlock()
			<-h.exited
			stuck.Lock()
			delete(stuck.since, h.root)
			stuck.Unlock()
		}()
	})
}

// finish ends the action and picks the clearest error.
func (h *helper) finish(ctx context.Context, err error) error {
	h.unhook()
	fired := h.w.stop()
	h.end()
	switch {
	case fired:
		return h.w.err("the folder")
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return err
}

// result reads the helper's next message.
func (h *helper) result() (helperResult, error) {
	var r helperResult
	if err := h.dec.Decode(&r); err != nil {
		return r, errors.New("the folder helper ended without an answer")
	}
	return r, r.err()
}

// call runs an action to its end; each reads what it prints.
func (t *folderTarget) call(ctx context.Context, req helperRequest, each func(io.Reader) error) (helperResult, error) {
	h, err := t.start(ctx, req)
	if err != nil {
		return helperResult{}, err
	}
	out := progressReader{h.out, h.w}
	if each == nil {
		_, err = io.Copy(io.Discard, out)
	} else {
		err = each(out)
	}
	// The helper's own message explains a cut output better.
	r, rerr := h.result()
	if rerr != nil {
		err = rerr
	}
	return r, h.finish(ctx, err)
}

func (t *folderTarget) Put(ctx context.Context, name, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	_, err = t.call(ctx, helperRequest{Op: "put", Name: name, Source: abs}, nil)
	return err
}

func (t *folderTarget) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	h, err := t.start(ctx, helperRequest{Op: "open", Name: name})
	if err != nil {
		return nil, err
	}
	if _, err := h.result(); err != nil {
		return nil, h.finish(ctx, err)
	}
	h.w.pause()
	return &watchedBody{r: &helperFile{h}, w: h.w, what: "the folder", end: func() error {
		_ = h.finish(ctx, nil)
		return nil
	}}, nil
}

// helperFile reads a file's contents; its end only counts when the helper
// says it sent everything.
type helperFile struct{ h *helper }

func (f *helperFile) Read(p []byte) (int, error) {
	n, err := f.h.out.Read(p)
	if errors.Is(err, io.EOF) {
		if _, rerr := f.h.result(); rerr != nil {
			err = rerr
		}
	}
	return n, err
}

func (t *folderTarget) Delete(ctx context.Context, name string) error {
	_, err := t.call(ctx, helperRequest{Op: "delete", Name: name}, nil)
	return err
}

func (t *folderTarget) List(ctx context.Context) ([]Object, error) {
	var out []Object
	_, err := t.call(ctx, helperRequest{Op: "list"}, func(r io.Reader) error {
		dec := json.NewDecoder(r)
		for {
			var o Object
			if err := dec.Decode(&o); errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			out = append(out, o)
		}
	})
	return out, err
}

func (t *folderTarget) Check(ctx context.Context) error { return probe(ctx, t) }

func (t *folderTarget) Close() error { return nil }

// prepare writes the marker, when the location is saved or tested.
func (t *folderTarget) prepare(ctx context.Context) error {
	_, err := t.call(ctx, helperRequest{Op: "mark"}, nil)
	return err
}
