// Package swapbin replaces the running program's file with a new one, so
// that a crash or a power cut at any moment leaves a program that starts.
package swapbin

import (
	"io"
	"os"
	"path/filepath"
)

// Swap puts exe.new in exe's place and keeps the old one as exe.prev. With
// pending set, exe.pending holds it from before the swap: it tells the
// rollback unit that the new program hasn't started yet.
func Swap(exe, pending string) error {
	if err := sync(exe + ".new"); err != nil {
		return err
	}
	if err := keep(exe); err != nil {
		return err
	}
	if pending != "" {
		if err := os.WriteFile(exe+".pending", []byte(pending), 0o644); err != nil {
			return err
		}
	}
	dir := filepath.Dir(exe)
	if err := sync(dir); err != nil {
		return err
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		if pending != "" {
			_ = os.Remove(exe + ".pending")
		}
		return err
	}
	return sync(dir)
}

// keep makes exe.prev the same file as exe, which stays where it is.
func keep(exe string) error {
	tmp := exe + ".prev.tmp"
	_ = os.Remove(tmp)
	if err := os.Link(exe, tmp); err != nil {
		if err := duplicate(exe, tmp); err != nil { // no hard links here
			_ = os.Remove(tmp)
			return err
		}
	}
	return os.Rename(tmp, exe+".prev")
}

func duplicate(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if serr := out.Sync(); err == nil {
		err = serr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// sync waits until a file, or the names in a folder, are on the disk.
func sync(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
