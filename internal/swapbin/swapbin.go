// Package swapbin replaces the running program's file with a new one, so
// that a crash or a power cut at any moment leaves a program that starts.
package swapbin

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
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

// GiveUp counts the starts of a version that was just installed and hasn't
// come up yet (exe.pending). Once three of them failed and a minute passed, it
// puts the previous program back and reports true: the caller exits, and that
// one starts. The rollback unit does the same for a version that fails within
// seconds; it never sees one that takes longer.
func GiveUp(exe, version string, now time.Time) (bool, error) {
	raw, err := os.ReadFile(exe + ".pending")
	if err != nil {
		return false, nil // nothing to prove
	}
	lines := strings.Fields(string(raw))
	if len(lines) == 0 || lines[0] != version {
		return false, nil // not about this program
	}
	starts := lines[1:]
	if len(starts) >= 3 {
		first, _ := strconv.ParseInt(starts[0], 10, 64)
		if _, err := os.Stat(exe + ".prev"); err == nil && now.Unix()-first >= 60 {
			return true, back(exe)
		}
	}
	lines = append(lines, strconv.FormatInt(now.Unix(), 10))
	return false, os.WriteFile(exe+".pending", []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// back puts exe.prev in exe's place and keeps the failed one as exe.failed.
func back(exe string) error {
	_ = os.Remove(exe + ".failed")
	if err := os.Link(exe, exe+".failed"); err != nil {
		_ = duplicate(exe, exe+".failed") // only kept to look at
	}
	if err := os.Rename(exe+".prev", exe); err != nil {
		return err
	}
	_ = os.Remove(exe + ".pending")
	return sync(filepath.Dir(exe))
}

// Version runs a program that was just written and returns the version it
// names. Any process this one starts at the same time holds the file open for
// a moment, and until then Linux refuses to run it ("text file busy").
func Version(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		out, err := exec.CommandContext(ctx, path, "--version").Output()
		if !errors.Is(err, syscall.ETXTBSY) {
			return strings.TrimSpace(string(out)), err
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(20 * time.Millisecond):
		}
	}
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
