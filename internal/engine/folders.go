package engine

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"passify/internal/store"
)

// What Passify keeps on disk for a service, next to its containers: files,
// builds, the source it built from, and a stack's folder. A stack may have
// data of its own in that folder (./data:/data), so like a volume it only
// goes when the owner says so. What Passify wrote there goes always.

const composeFileGlob = "*compose*.y*ml"

// removeFolders deletes a service's folders on the main server.
func (e *Engine) removeFolders(ctx context.Context, serviceID string, purge bool) {
	e.removeSites(serviceID)
	e.removeFiles(serviceID)
	_ = os.RemoveAll(filepath.Join(e.cfg.DataDir, "src", serviceID))
	root := e.composeRoot(store.Service{ID: serviceID})
	if purge {
		_ = os.RemoveAll(root)
		return
	}
	if err := clearStackFolder(ctx, root); err != nil {
		e.log.Warn("clear a deleted stack's folder", "service", serviceID, "err", err)
	}
}

// clearStackFolder takes what Passify wrote out of a stack's folder, and
// removes the folder when nothing of the stack's own is in it.
func clearStackFolder(ctx context.Context, root string) error {
	if !fileExists(root) {
		return nil
	}
	for _, name := range []string{"passify.override.json", checkedFile} {
		_ = os.Remove(filepath.Join(root, name))
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a folder the stack closed off: not Passify's
		}
		if d.Name() == ".env" && d.Type().IsRegular() {
			if near, _ := filepath.Glob(filepath.Join(globEscape(filepath.Dir(p)), composeFileGlob)); len(near) > 0 {
				return os.Remove(p)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, en := range entries {
		switch en.Name() {
		case "docker-compose.yml":
		case "repo":
			repo := filepath.Join(root, "repo")
			if !fileExists(filepath.Join(repo, ".git")) {
				return nil // an upload: no telling what the stack added
			}
			if err := ownGit(ctx, root); err != nil {
				return nil
			}
			out, err := output(ctx, repo, nil, "git", "status", "--porcelain", "--ignored", "--ignore-submodules=all")
			if err != nil {
				return nil
			}
			// git would run what a repository in a submodule's place names,
			// so whatever is there counts as the stack's own.
			links, err := output(ctx, repo, nil, "git", "ls-files", "-s", "-z")
			if err != nil {
				return nil
			}
			for _, l := range strings.Split(links, "\x00") {
				if name, ok := strings.CutPrefix(l, "160000 "); ok {
					_, name, _ = strings.Cut(name, "\t")
					if in, _ := os.ReadDir(filepath.Join(repo, filepath.FromSlash(name))); len(in) > 0 {
						return nil
					}
				}
			}
			for _, l := range strings.Split(out, "\n") {
				if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, " D ") && !strings.HasPrefix(l, "D ") {
					return nil
				}
			}
		default:
			return nil
		}
	}
	return os.RemoveAll(root)
}

func globEscape(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

const clearFolderScript = `cd /passify-data || exit 0
rm -rf "files/$1"
if [ "$2" = purge ]; then rm -rf "compose/$1"; exit 0; fi
[ -d "compose/$1" ] || exit 0
rm -f "compose/$1"/passify.*
find "compose/$1" -name .env -type f | while read -r f; do
	for c in "${f%/.env}"/*compose*.y*ml; do [ -e "$c" ] && rm -f "$f"; done
done
[ "$(ls -A "compose/$1")" = docker-compose.yml ] && rm -rf "compose/$1"; exit 0`

// removeStackFolders does the same for a stack on this (remote) server,
// where copyStackFiles put them.
func (x *Engine) removeStackFolders(ctx context.Context, serviceID string, purge bool) error {
	data, err := filepath.Abs(x.cfg.DataDir)
	if err != nil {
		return err
	}
	if ctx, err = x.withCLI(ctx); err != nil {
		return err
	}
	if err := x.volumeHelper(ctx); err != nil {
		return err
	}
	how := "keep"
	if purge {
		how = "purge"
	}
	return runDocker(ctx, nil, io.Discard, "run", "--rm", "--network", "none", "-v", data+":/passify-data", volumeHelperImage,
		"sh", "-c", clearFolderScript, "sh", serviceID, how)
}

// sweepFolders clears the folders of services that don't exist any more:
// older versions left them.
func (e *Engine) sweepFolders(ctx context.Context) {
	gone := map[string]bool{}
	for _, kind := range []string{"compose", "files", "src"} {
		entries, _ := os.ReadDir(filepath.Join(e.cfg.DataDir, kind))
		for _, en := range entries {
			if en.IsDir() && strings.HasPrefix(en.Name(), "svc_") {
				gone[en.Name()] = true
			}
		}
	}
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return
	}
	// Read after the folders: a new service has its row first.
	for _, s := range svcs {
		delete(gone, s.ID)
	}
	for id := range gone {
		e.removeFolders(ctx, id, false)
	}
}
