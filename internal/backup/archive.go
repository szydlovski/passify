package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// The data archive is a gzipped tar of the data directory: a consistent
// snapshot of the database as passify.db, plus master.key, api-token and
// every other file Passify keeps there. Left out: the live database files
// (the snapshot replaces them), the backup key, local backups and build
// checkouts (fetched again on the next deploy).

const dbName = "passify.db"

// skip reports whether rel (slash-separated, relative to the data dir) is
// left out of the data archive.
func skip(rel string, dir bool) bool {
	switch rel {
	case dbName, dbName + "-wal", dbName + "-shm", dbName + "-journal", KeyFile, "backups", "src":
		return true
	}
	return dir && path.Base(rel) == ".git"
}

// KeyFile is the backup key's name in the data directory.
const KeyFile = "backup.key"

// WriteDataArchive writes the archive of dataDir to w. snapshot writes a
// consistent copy of the database to the path it is given, in tmpDir.
func WriteDataArchive(ctx context.Context, w io.Writer, dataDir, tmpDir string, snapshot func(ctx context.Context, path string) error) error {
	tmp, err := os.MkdirTemp(tmpDir, snapPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	snap := filepath.Join(tmp, dbName)
	if err := snapshot(ctx, snap); err != nil {
		return err
	}

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	if err := addFile(tw, snap, dbName); err != nil {
		return err
	}
	err = filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p != dataDir {
			return nil // removed meanwhile, such as an upload that was used
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(dataDir, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if skip(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()})
		case info.Mode().IsRegular():
			if err := addFile(tw, p, rel); !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil // sockets, links: nothing Passify writes
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// moveOver moves the files of an unpacked archive over those in dest.
func moveOver(from, dest string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if rel == dbName {
			// Stale WAL files would be replayed onto the restored database.
			for _, sfx := range []string{"-wal", "-shm", "-journal"} {
				if err := os.Remove(target + sfx); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
		return os.Rename(p, target)
	})
}

func addFile(tw *tar.Writer, p, name string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: info.Size(), Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, info.Size())
	return err
}

// RestoreDataArchive unpacks a data archive into dest. dest must be empty
// (or missing) unless force is set; passifyd must not be running on it.
// check, when set, verifies the restored database.
//
// Over existing data the archive is unpacked next to it first, and only one
// that is whole replaces anything.
func RestoreDataArchive(r io.Reader, dest string, force bool, check func(path string) error) error {
	if ents, err := os.ReadDir(dest); err == nil && len(ents) > 0 && !force {
		return fmt.Errorf("%s is not empty; stop passifyd and pass -force to overwrite it", dest)
	} else if err == nil && len(ents) > 0 {
		aside := filepath.Join(dest, "backups")
		if err := os.MkdirAll(aside, 0o700); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(aside, snapPrefix)
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err := RestoreDataArchive(r, tmp, false, check); err != nil {
			return fmt.Errorf("%w; nothing in %s was changed", err, dest)
		}
		return moveOver(tmp, dest)
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not a data archive: %w", err)
	}
	tr := tar.NewReader(gz)
	sawDB, sawKey := false, false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("unsafe path in archive: %q", h.Name)
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			if name == dbName {
				// Stale WAL files would be replayed onto the restored database.
				for _, sfx := range []string{"-wal", "-shm", "-journal"} {
					_ = os.Remove(target + sfx)
				}
				sawDB = true
			}
			if name == "master.key" {
				sawKey = true
			}
			mode := os.FileMode(h.Mode).Perm()
			if mode == 0 {
				mode = 0o600
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected entry in archive: %q", h.Name)
		}
	}
	// Read to the very end, so a cut-short or altered backup fails here.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	if !sawDB || !sawKey {
		return errors.New("the archive has no passify.db or master.key; is it a data backup?")
	}
	if check != nil {
		return check(filepath.Join(dest, dbName))
	}
	return nil
}
