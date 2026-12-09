package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"passify/internal/spec"
	"passify/internal/store"
)

type writtenFile struct{ host, target, service string }

// filesDir holds the files of one revision. Each revision gets its own
// directory, so a deploy that fails can hand back to the old container
// with its files untouched.
func (e *Engine) filesDir(serviceID string, rev int) (string, error) {
	return filepath.Abs(filepath.Join(e.cfg.DataDir, "files", serviceID, "r"+strconv.Itoa(rev)))
}

// writeFiles writes sp.Files for revision rev and returns where they are.
func (e *Engine) writeFiles(s store.Service, sp *spec.Service, rev int) ([]writtenFile, error) {
	if len(sp.Files) == 0 {
		return nil, nil
	}
	dir, err := e.filesDir(s.ID, rev)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var out []writtenFile
	for i, f := range sp.Files {
		mode := os.FileMode(0o444)
		if f.Mode != "" {
			m, err := strconv.ParseUint(f.Mode, 8, 32)
			if err != nil {
				return nil, fmt.Errorf("files[%d]: mode %q: %w", i, f.Mode, err)
			}
			mode = os.FileMode(m)
		}
		// Keep the file's own name: some programs look at it.
		host := filepath.Join(dir, fmt.Sprintf("%02d-%s", i, filepath.Base(f.Target)))
		_ = os.Chmod(host, 0o600)
		if err := os.WriteFile(host, []byte(f.Content), 0o600); err != nil {
			return nil, err
		}
		if err := os.Chmod(host, mode); err != nil {
			return nil, err
		}
		out = append(out, writtenFile{host: host, target: f.Target, service: f.Service})
	}
	return out, nil
}

// pruneFiles removes file directories of revisions older than keep-1.
func (e *Engine) pruneFiles(serviceID string, keep int) {
	root := filepath.Join(e.cfg.DataDir, "files", serviceID)
	ents, _ := os.ReadDir(root)
	for _, d := range ents {
		n, err := strconv.Atoi(strings.TrimPrefix(d.Name(), "r"))
		if err == nil && n < keep-1 {
			_ = os.RemoveAll(filepath.Join(root, d.Name()))
		}
	}
}

// removeFiles deletes every file Passify wrote for a service.
func (e *Engine) removeFiles(serviceID string) {
	_ = os.RemoveAll(filepath.Join(e.cfg.DataDir, "files", serviceID))
}
