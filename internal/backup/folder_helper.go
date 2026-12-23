package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// HelperCommand is the hidden passifyd command behind folder locations (see
// target_folder.go): `passifyd folder-helper '<request>'`.
const HelperCommand = "folder-helper"

type helperRequest struct {
	Op       string `json:"op"` // mark, put, open, delete, list
	Root     string `json:"root"`
	Name     string `json:"name,omitempty"`
	Source   string `json:"source,omitempty"` // put: the local file
	DataDir  string `json:"dataDir,omitempty"`
	SameDisk bool   `json:"sameDisk,omitempty"`
}

type helperResult struct {
	Size  int64  `json:"size,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

const codeNotThere = "not_there"

func (r helperResult) err() error {
	switch {
	case r.Error == "":
		return nil
	case r.Code == codeNotThere:
		return errNotThere
	case r.Code != "":
		return &targetError{code: r.Code, msg: r.Error}
	}
	return errors.New(r.Error)
}

// RunHelper carries out one action on a folder and returns the exit code.
// Messages go to stderr as JSON; stdout carries progress, a listing or the
// contents of a file.
func RunHelper(args []string) int {
	var req helperRequest
	if len(args) != 1 || json.Unmarshal([]byte(args[0]), &req) != nil {
		fmt.Fprintln(os.Stderr, `{"error":"this command is only for passifyd itself"}`)
		return 2
	}
	say := json.NewEncoder(os.Stderr)
	size, err := folderAction(req, os.Stdout, func(size int64) { _ = say.Encode(helperResult{Size: size}) })
	if err != nil {
		var te *targetError
		switch {
		case errors.As(err, &te):
			_ = say.Encode(helperResult{Error: te.Error(), Code: te.code})
		case errors.Is(err, errNotThere):
			_ = say.Encode(helperResult{Error: err.Error(), Code: codeNotThere})
		default:
			_ = say.Encode(helperResult{Error: err.Error()})
		}
		return 1
	}
	_ = say.Encode(helperResult{Size: size})
	return 0
}

func folderAction(req helperRequest, out io.Writer, opened func(int64)) (int64, error) {
	if err := (FolderConfig{Path: req.Root}).Validate(); err != nil {
		return 0, err
	}
	if req.Name != "" && (path.IsAbs(req.Name) || path.Clean(req.Name) != req.Name || strings.HasPrefix(req.Name, "..")) {
		return 0, errors.New("that is not a backup file")
	}
	if err := checkFolder(req); err != nil {
		return 0, err
	}
	p := filepath.Join(req.Root, filepath.FromSlash(req.Name))
	switch req.Op {
	case "mark":
		return 0, writeMarker(req.Root)
	case "put":
		return putFile(req, p, out)
	case "open":
		f, err := os.Open(p)
		if err != nil {
			return 0, folderError(err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return 0, folderError(err)
		}
		opened(st.Size())
		n, err := io.Copy(out, f)
		if err == nil && n != st.Size() {
			err = errors.New("the file changed while it was read")
		}
		return n, folderError(err)
	case "delete":
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, folderError(err)
		}
		if dir := filepath.Dir(p); dir != filepath.Clean(req.Root) {
			_ = os.Remove(dir) // only when that was the run's last file
		}
		return 0, nil
	case "list":
		return 0, folderError(listFolder(req.Root, json.NewEncoder(out)))
	}
	return 0, fmt.Errorf("unknown action %q", req.Op)
}

// checkFolder makes sure the share is really there.
func checkFolder(req helperRequest) error {
	st, err := os.Stat(req.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return &targetError{code: codeNotMounted, msg: req.Root + " doesn't exist; is the share mounted?"}
	}
	if err != nil {
		return folderError(err)
	}
	if !st.IsDir() {
		return errors.New(req.Root + " is not a folder")
	}
	if !req.SameDisk {
		for _, own := range []string{"/", req.DataDir} {
			if own != "" && sameDisk(req.Root, own) {
				return &targetError{code: codeNotMounted, msg: req.Root + " is on this server's own disk; is the share mounted?"}
			}
		}
	}
	if within(req.Root, req.DataDir) {
		return errors.New("backups can't go inside Passify's own data folder; pick another one")
	}
	if req.Op == "mark" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(req.Root, markerName)); errors.Is(err, fs.ErrNotExist) {
		return &targetError{code: codeNotMounted, msg: req.Root + " has no " + markerName + " file, so this may not be the backup folder; is the share mounted? If it is, save the location again"}
	} else if err != nil {
		return folderError(err)
	}
	return nil
}

// within reports whether path lies in dir, or is it.
func within(path, dir string) bool {
	if dir == "" {
		return false
	}
	for _, p := range []*string{&path, &dir} {
		if real, err := filepath.EvalSymlinks(*p); err == nil {
			*p = real
		}
		if abs, err := filepath.Abs(*p); err == nil {
			*p = abs
		}
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func writeMarker(root string) error {
	p := filepath.Join(root, markerName)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return folderError(os.WriteFile(p, []byte("Passify keeps backups in this folder. Leave this file here: without it Passify\nassumes the share is not mounted and writes nothing.\n"), 0o600))
}

// syncEvery keeps the last wait short: without it a large file sits in memory
// and the final flush to a slow share takes many silent minutes.
const syncEvery = 16 << 20

func putFile(req helperRequest, p string, progress io.Writer) (size int64, err error) {
	src, err := os.Open(req.Source)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return 0, err
	}
	if free, ok := freeSpace(req.Root); ok && free < uint64(st.Size()) {
		return 0, &targetError{code: codeFull, msg: fmt.Sprintf("the folder is full: the file needs %s and %s is free", human(uint64(st.Size())), human(free))}
	}
	dir := filepath.Dir(p)
	if dir != filepath.Clean(req.Root) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return 0, folderError(err)
		}
	}
	tmp := filepath.Join(dir, "."+filepath.Base(p)+partialSuffix)
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
			if dir != filepath.Clean(req.Root) {
				_ = os.Remove(dir)
			}
		}
	}()
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, folderError(err)
	}
	for {
		n, err := io.CopyN(dst, src, syncEvery)
		size += n
		if err == nil || errors.Is(err, io.EOF) {
			if serr := dst.Sync(); serr != nil && !errors.Is(serr, syscall.EINVAL) && !errors.Is(serr, syscall.ENOTSUP) {
				dst.Close()
				return size, folderError(serr)
			}
			_, _ = io.WriteString(progress, ".")
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			dst.Close()
			return size, folderError(err)
		}
	}
	if err := dst.Close(); err != nil {
		return size, folderError(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return size, folderError(err)
	}
	got, err := os.Stat(p)
	if err != nil {
		return size, folderError(err)
	}
	if got.Size() != st.Size() {
		_ = os.Remove(p)
		return size, fmt.Errorf("the copy is %d bytes, the backup %d", got.Size(), st.Size())
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync() // best effort: some shares refuse
		d.Close()
	}
	return size, nil
}

func listFolder(root string, out *json.Encoder) error {
	for _, k := range []Kind{System, Apps} {
		runs, err := os.ReadDir(filepath.Join(root, string(k)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, r := range runs {
			if !r.IsDir() || !runIDRe.MatchString(r.Name()) {
				continue
			}
			files, err := os.ReadDir(filepath.Join(root, string(k), r.Name()))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			for _, f := range files {
				st, err := f.Info()
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				if !st.Mode().IsRegular() {
					continue
				}
				if err := out.Encode(Object{Key: string(k) + "/" + r.Name() + "/" + f.Name(), Size: st.Size(), LastModified: st.ModTime()}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// folderError says what a file system error means for a backup folder.
func folderError(err error) error {
	is := func(errs ...error) bool {
		for _, e := range errs {
			if errors.Is(err, e) {
				return true
			}
		}
		return false
	}
	switch {
	case err == nil:
		return nil
	case is(fs.ErrNotExist):
		return errNotThere
	case is(syscall.ENOSPC, syscall.EDQUOT):
		return &targetError{code: codeFull, msg: "the folder is full", err: err}
	case is(syscall.EROFS):
		return &targetError{code: codeDenied, msg: "the folder is read-only", err: err}
	case is(fs.ErrPermission):
		return &targetError{code: codeDenied, msg: "Passify may not write in the folder", err: err}
	case is(syscall.ENOTCONN, syscall.ESTALE, syscall.EIO, syscall.EHOSTDOWN, syscall.EHOSTUNREACH, syscall.ETIMEDOUT, syscall.ECONNABORTED, syscall.ECONNRESET):
		return &targetError{code: codeUnreachable, msg: "the share behind the folder doesn't answer", err: err}
	}
	return err
}

func human(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, i := float64(n)/unit, 0
	for v >= unit && i < 4 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %cB", v, "KMGTP"[i])
}
