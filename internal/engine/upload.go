package engine

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"passify/internal/ops"
)

// Uploads are folders sent with passify up: a .tar.gz kept under
// data/uploads, named by its content hash. A service builds from one when
// its git.repo is "upload:<id>", exactly as it would from a clone.
const UploadPrefix = "upload:"

// UploadWaiting is the source of a service created to receive an upload
// that hasn't arrived yet; it can't deploy until one does.
const UploadWaiting = UploadPrefix + "waiting"

// MaxUpload is the largest upload accepted (compressed).
const MaxUpload = 512 << 20

// maxUploadBytes bounds what one upload unpacks to.
const maxUploadBytes = 2 << 30

var uploadIDRe = regexp.MustCompile(`^[0-9a-f]{24}$`)

// UploadID returns the upload a repository string names, if it is one.
func UploadID(repo string) (string, bool) {
	id, ok := strings.CutPrefix(repo, UploadPrefix)
	return id, ok && uploadIDRe.MatchString(id)
}

func (e *Engine) uploadsDir() string { return filepath.Join(e.cfg.DataDir, "uploads") }

func (e *Engine) uploadPath(id string) string { return filepath.Join(e.uploadsDir(), id+".tar.gz") }

// SaveUpload stores an uploaded .tar.gz and returns its id. The archive is
// checked by reading it through once.
func (e *Engine) SaveUpload(r io.Reader) (id string, size int64, err error) {
	if err := os.MkdirAll(e.uploadsDir(), 0o700); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(e.uploadsDir(), "incoming-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxUpload+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	if size > MaxUpload {
		return "", 0, fmt.Errorf("the upload is larger than %s", humanBytes(MaxUpload))
	}
	f, err := os.Open(tmp.Name())
	if err != nil {
		return "", 0, err
	}
	err = walkUpload(f, func(*tar.Header, io.Reader) error { return nil })
	f.Close()
	if err != nil {
		return "", 0, fmt.Errorf("not a .tar.gz archive: %w", err)
	}
	id = hex.EncodeToString(h.Sum(nil))[:24]
	if err := os.Rename(tmp.Name(), e.uploadPath(id)); err != nil {
		return "", 0, err
	}
	now := time.Now()
	_ = os.Chtimes(e.uploadPath(id), now, now)
	return id, size, nil
}

// UploadFile reads one file from an upload (nil, os.ErrNotExist if absent).
func (e *Engine) UploadFile(id, name string) ([]byte, error) {
	if !uploadIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	f, err := os.Open(e.uploadPath(id))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []byte
	found := false
	err = walkUpload(f, func(h *tar.Header, r io.Reader) error {
		if found || h.Typeflag != tar.TypeReg || cleanName(h.Name) != name {
			return nil
		}
		found = true
		out, err = io.ReadAll(io.LimitReader(r, 1<<20))
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, os.ErrNotExist
	}
	return out, nil
}

// PruneUploads removes uploads older than age that keep doesn't name.
func (e *Engine) PruneUploads(keep map[string]bool, age time.Duration) int {
	entries, _ := os.ReadDir(e.uploadsDir())
	n := 0
	for _, en := range entries {
		id, ok := strings.CutSuffix(en.Name(), ".tar.gz")
		if !ok || keep[id] {
			continue
		}
		if fi, err := en.Info(); err == nil && time.Since(fi.ModTime()) > age {
			if os.Remove(filepath.Join(e.uploadsDir(), en.Name())) == nil {
				n++
			}
		}
	}
	return n
}

func cleanName(n string) string {
	return strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(n, "./")), "/")
}

func walkUpload(r io.Reader, fn func(*tar.Header, io.Reader) error) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		total += h.Size
		if total > maxUploadBytes {
			return fmt.Errorf("unpacks to more than %s", humanBytes(maxUploadBytes))
		}
		if err := fn(h, tr); err != nil {
			return err
		}
	}
}

// extractUpload unpacks an upload into dst. Only files and directories
// are written, never outside dst; links are skipped.
func (e *Engine) extractUpload(id, dst string) error {
	f, err := os.Open(e.uploadPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("upload %s is gone from the server; run passify up again", id)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return walkUpload(f, func(h *tar.Header, r io.Reader) error {
		name := cleanName(h.Name)
		if name == "" || name == ".git" || strings.HasPrefix(name, ".git/") {
			return nil
		}
		target := filepath.Join(dst, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			return os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			_ = os.Remove(target)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, r)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			return err
		}
		return nil
	})
}

// fetchUpload is fetchSource for an upload.
func (e *Engine) fetchUpload(rep *ops.Reporter, id, dir string) (string, string, error) {
	fi, err := os.Stat(e.uploadPath(id))
	if err == nil {
		rep.Logf("unpacking upload %s (%s)", id, humanBytes(fi.Size()))
	}
	if err := e.extractUpload(id, dir); err != nil {
		return "", "", err
	}
	// Uploads stand in for commits: the id is the content hash.
	return dir, id + strings.Repeat("0", 16), nil
}
