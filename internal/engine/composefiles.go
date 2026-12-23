package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/store"
)

// A stack may mount folders of its checkout and write there. What a deploy
// reads must stay out of its reach, or the file that was checked is not the
// one that runs.

// checkedFile is the compose file as it was checked, all in one, for a stack
// that can write to its checkout.
const checkedFile = "passify.checked.json"

// within reports whether p is dir or something in it.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// realPath is p with its links resolved, also when it doesn't exist (yet).
func realPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, ok := resolveLinks(p); ok {
		return real
	}
	return filepath.Clean(p)
}

// ownFiles names what Passify reads itself that a writable mount of w would
// open to the stack, "" when there is nothing.
func (at stackPlace) ownFiles(w string) string {
	w = realPath(w)
	if within(w, realPath(at.dir)) {
		return "the folder of the compose file"
	}
	for _, root := range []string{at.dir, at.repo} {
		if root != "" && within(filepath.Join(realPath(root), ".git"), w) {
			return ".git"
		}
	}
	if filepath.Dir(w) == realPath(at.dir) && strings.HasPrefix(filepath.Base(w), "passify.") {
		return "a file Passify wrote"
	}
	return ""
}

// inWritable is the first of the writable folders that p leads through: the
// stack could put a link to anywhere in its place.
func inWritable(writes []string, p string) string {
	if len(writes) == 0 || !filepath.IsAbs(p) {
		return ""
	}
	found := ""
	walkLinks(p, func(step string) {
		for _, w := range writes {
			if found == "" && step != realPath(w) && within(realPath(w), step) {
				found = w
			}
		}
	})
	return found
}

// writableBinds are the folders and files of the server that a compose file
// (as composeConfig reads it) mounts writable.
func writableBinds(config []byte) ([]string, error) { return composeBinds(config, true) }

// plainConfig is a compose file, as composeConfig reads it, with the names it
// means: Docker Compose prints every $ twice.
func plainConfig(config []byte) []byte { return bytes.ReplaceAll(config, []byte("$$"), []byte("$")) }

// composeBinds are the folders and files that a compose file mounts, those of
// its secrets and configs too; with writable, only what the stack can write to.
func composeBinds(config []byte, writable bool) ([]string, error) {
	var doc struct {
		Services map[string]composeContainer `json:"services"`
		Jobs     map[string]composeContainer `json:"jobs"`
		Secrets  map[string]struct {
			File string `json:"file"`
		} `json:"secrets"`
		Configs map[string]struct {
			File string `json:"file"`
		} `json:"configs"`
	}
	if err := json.Unmarshal(plainConfig(config), &doc); err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	var out []string
	if !writable {
		for _, k := range sortedKeys(doc.Secrets) {
			if f := doc.Secrets[k].File; f != "" {
				out = append(out, f)
			}
		}
		for _, k := range sortedKeys(doc.Configs) {
			if f := doc.Configs[k].File; f != "" {
				out = append(out, f)
			}
		}
	}
	add := func(c composeContainer) {
		for _, v := range c.Volumes {
			if v.Type == "bind" && !(writable && v.ReadOnly) && !slices.Contains(out, v.Source) {
				out = append(out, v.Source)
			}
		}
	}
	for _, m := range []map[string]composeContainer{doc.Services, doc.Jobs} {
		for _, name := range sortedKeys(m) {
			add(m[name])
			for _, before := range m[name].PreStart {
				add(before)
			}
		}
	}
	return out, nil
}

// stackWrites are the places in the stack's folder that its containers on
// this server can write to; with running, only those that run now.
func (e *Engine) stackWrites(ctx context.Context, s store.Service, running bool) ([]string, error) {
	list, err := e.stackContainers(ctx, s)
	if err != nil {
		return nil, err
	}
	root := e.composeRoot(s)
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	var out []string
	for _, c := range list {
		if running && isStopped(c) {
			continue
		}
		for _, w := range writesIn(root, c) {
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
	}
	return out, nil
}

func isStopped(c container.Summary) bool {
	return slices.Contains([]container.ContainerState{container.StateCreated, container.StateExited, container.StateDead}, c.State)
}

// writesIn are the writable mounts of a container in root, or around it.
func writesIn(root string, c container.Summary) []string {
	var out []string
	for _, m := range c.Mounts {
		if m.Type == mount.TypeBind && m.RW && (within(root, m.Source) || within(m.Source, root)) {
			out = append(out, m.Source)
		}
	}
	return out
}

// dropOldWriters removes the stopped containers of services that the stack's
// file doesn't have (any more, or in a profile that is off) and that can write
// to the stack's folder. Docker Compose leaves them, and a later start would
// bring them back next to a stack that was checked without them.
func (e *Engine) dropOldWriters(ctx context.Context, rep *ops.Reporter, s store.Service, services []string) error {
	list, err := e.stackContainers(ctx, s)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(e.composeRoot(s))
	if err != nil {
		return err
	}
	for _, c := range list {
		name := c.Labels[composeServiceLabel]
		if slices.Contains(services, name) || !isStopped(c) || len(writesIn(root, c)) == 0 {
			continue
		}
		if _, err := e.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove the stopped container of %s: %w", name, err)
		}
		rep.Logf("removed the stopped container of %s, which isn't part of the stack now; its data stays", name)
	}
	return nil
}

// linkScript prints the first of its arguments, paths below /stack, that
// leads through a link.
const linkScript = `cd /stack || exit 1
for f; do
	p=.
	rest=$f/
	while [ -n "$rest" ]; do
		p=$p/${rest%%/*}
		rest=${rest#*/}
		if [ -L "$p" ]; then printf %s "$f"; exit 0; fi
	done
done`

// checkLinks refuses a stack on this other server when something it mounts
// leads through a link there. The check of the compose file sees only the
// main server's copy, and links aren't copied: one there is the stack's work,
// and Docker would follow it to anywhere on that server.
func (x *Engine) checkLinks(ctx context.Context, s store.Service, config []byte) error {
	binds, err := composeBinds(config, false)
	if err != nil || len(binds) == 0 {
		return err
	}
	root, err := filepath.Abs(x.composeRoot(s))
	if err != nil {
		return err
	}
	args := []string{"run", "--rm", "--network", "none", "-v", root + ":/stack:ro", volumeHelperImage, "sh", "-c", linkScript, "sh"}
	for _, b := range binds {
		rel, err := filepath.Rel(root, b)
		if err != nil || !within(root, b) {
			return fmt.Errorf("the bind mount %s leads through a link: mount the folder it stands for", b)
		}
		args = append(args, filepath.ToSlash(rel))
	}
	if ctx, err = x.withCLI(ctx); err != nil {
		return err
	}
	if err := x.volumeHelper(ctx); err != nil {
		return err
	}
	var out strings.Builder
	if err := runDocker(ctx, nil, &out, args...); err != nil {
		return fmt.Errorf("check the stack's folder on %s: %w", x.serverName(ctx), err)
	}
	if out.Len() > 0 {
		return fmt.Errorf("the stack mounts %s, which leads through a link in its folder on %s: mount the folder it stands for, or allow host access on the service's Compose tab if you trust everyone who can change the file", filepath.Join(root, out.String()), x.serverName(ctx))
	}
	return nil
}

// checkRunning refuses a deploy while the stack that runs, from an older
// version of Passify, can change the files the deploy is about to read. It
// returns the places it can write to. x is where the stack goes.
func (e *Engine) checkRunning(ctx context.Context, x *Engine, s store.Service, file string) ([]string, error) {
	writes, err := e.stackWrites(ctx, s, true)
	if err != nil {
		return nil, err
	}
	at := e.stackPlace(s, file)
	for _, w := range writes {
		if what := at.ownFiles(w); what != "" {
			return nil, fmt.Errorf("the running stack can write to %s (it mounts %s), so its files can't be checked: mount it read-only (:ro) or mount a folder inside it, stop the stack, then deploy; or allow host access on the service's Compose tab if you trust everyone who can change the file", what, w)
		}
	}
	if x.Remote() {
		more, err := x.stackWrites(ctx, s, true)
		if err != nil {
			return nil, err
		}
		writes = append(writes, more...)
	}
	return writes, nil
}

// composeFileArgs are the options that name a stack's compose file: the
// checked copy when there is one.
func (e *Engine) composeFileArgs(s store.Service, dir, file string) []string {
	if c := filepath.Join(e.composeRoot(s), checkedFile); fileExists(c) {
		return []string{"-f", c, "--project-directory", dir}
	}
	return []string{"-f", file}
}

// byName reports whether a command must go by the stack's containers alone:
// an older version of Passify started them with a checkout they can write
// to, and no checked copy of the file.
func (e *Engine) byName(ctx context.Context, s store.Service) bool {
	if s.Spec.Compose.Host || fileExists(filepath.Join(e.composeRoot(s), checkedFile)) {
		return false
	}
	writes, err := e.stackWrites(ctx, s, false)
	return err != nil || len(writes) > 0
}

// writeNew puts a new file at path. What was there is replaced, not written
// to: it may be a link to somewhere else. A file keeps its mode, a new one is
// for the owner only.
func writeNew(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".passify-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode))
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

var (
	gitBranchRef = regexp.MustCompile(`^ref: (refs/heads/[A-Za-z0-9][\w./+@-]*)$`)
	gitCommit    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// ownGit makes root/repo/.git a folder with nothing but the history in it. A
// stack with host access, or one an older version of Passify started, could
// write there, and git runs the hooks and programs that its folder names. So
// this comes before git reads the checkout's files, each time.
func ownGit(ctx context.Context, root string) error {
	repo := filepath.Join(root, "repo")
	git := filepath.Join(repo, ".git")
	// Moved aside first; one that is still there was cut off: carry on.
	old := filepath.Join(root, "passify.old-git")
	fi, err := os.Lstat(old)
	if errors.Is(err, os.ErrNotExist) {
		if fi, err = os.Lstat(git); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err == nil {
			err = os.Rename(git, old)
		}
	}
	if err != nil {
		return err
	}
	read := func(name string, most int64) string {
		p := filepath.Join(old, filepath.FromSlash(name))
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() > most {
			return ""
		}
		b, _ := os.ReadFile(p)
		return strings.TrimSpace(string(b))
	}
	head, format := "", "sha1"
	if fi.IsDir() {
		head = read("HEAD", 1<<10)
		if m := gitBranchRef.FindStringSubmatch(head); m != nil && !strings.Contains(m[1], "..") {
			if head = read(m[1], 1<<10); head == "" {
				for _, l := range strings.Split(read("packed-refs", 4<<20), "\n") {
					if sha, ref, _ := strings.Cut(l, " "); ref == m[1] {
						head = sha
					}
				}
			}
		}
		if len(head) == 64 {
			format = "sha256"
		}
	}
	if err := run(ctx, nil, root, nil, "git", "init", "-q", "--template=", "--object-format="+format, repo); err != nil {
		return err
	}
	if fi.IsDir() {
		_ = os.Remove(filepath.Join(old, "objects", "info", "alternates"))
		for _, name := range []string{"objects", "index", "shallow"} {
			if fi, err := os.Lstat(filepath.Join(old, name)); err != nil || fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if err := os.RemoveAll(filepath.Join(git, name)); err != nil {
				return err
			}
			if err := os.Rename(filepath.Join(old, name), filepath.Join(git, name)); err != nil {
				return err
			}
		}
		if gitCommit.MatchString(head) {
			if err := writeNew(filepath.Join(git, "HEAD"), []byte(head+"\n")); err != nil {
				return err
			}
		}
	}
	if err := run(ctx, nil, repo, nil, "git", "config", "remote.origin.url", "."); err != nil { // set before each fetch
		return err
	}
	return os.RemoveAll(old)
}

// checkoutBeside is git reset --hard for a checkout that a running stack
// writes to. git would follow a link that takes a folder's place meanwhile, so
// the commit is written next to the checkout, and moved in with a Root, which
// doesn't. Files of the stack's own stay.
func checkoutBeside(ctx context.Context, w io.Writer, env []string, root, commit string) error {
	repo, side, index := filepath.Join(root, "repo"), filepath.Join(root, "passify.checkout"), filepath.Join(root, "passify.checkout-index")
	clear := func() error { return errors.Join(os.RemoveAll(side), os.RemoveAll(index)) }
	if err := clear(); err != nil {
		return err
	}
	defer func() { _ = clear() }()
	if err := os.Mkdir(side, 0o700); err != nil {
		return err
	}
	was, err := output(ctx, repo, nil, "git", "ls-files", "-z")
	if err != nil {
		return fmt.Errorf("git ls-files: %w", err)
	}
	if err := run(ctx, w, repo, append(slices.Clone(env), "GIT_DIR="+filepath.Join(repo, ".git"), "GIT_WORK_TREE="+side, "GIT_INDEX_FILE="+index), "git", "reset", "--hard", commit); err != nil {
		return err
	}
	to, err := os.OpenRoot(repo)
	if err != nil {
		return err
	}
	defer to.Close()
	from, err := os.OpenRoot(side)
	if err != nil {
		return err
	}
	defer from.Close()
	now := map[string]bool{}
	var names []string
	err = filepath.WalkDir(side, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == side {
			return err
		}
		name, err := filepath.Rel(side, p)
		if err == nil && !d.IsDir() {
			now[name] = true
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		return err
	}
	// First what went, or it could be in the way.
	for _, name := range strings.Split(was, "\x00") {
		if name = filepath.FromSlash(name); name == "" || now[name] {
			continue
		}
		if fi, err := to.Lstat(name); err != nil || fi.IsDir() {
			continue
		}
		if err := to.Remove(name); err != nil {
			return err
		}
		for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
			if to.Remove(dir) != nil { // not empty
				break
			}
		}
	}
	for _, name := range names {
		if err := copyInto(to, from, name); err != nil {
			return fmt.Errorf("update %s: %w", name, err)
		}
	}
	// A link inside the checkout can still have led to .git.
	if err := ownGit(ctx, root); err != nil {
		return err
	}
	return run(ctx, nil, repo, nil, "git", "read-tree", "HEAD")
}

// copyInto puts a file or link of one folder at the same place in another,
// unless it is there already.
func copyInto(to, from *os.Root, name string) error {
	fi, err := from.Lstat(name)
	if err != nil {
		return err
	}
	link := ""
	var data []byte
	if fi.Mode()&os.ModeSymlink != 0 {
		link, err = from.Readlink(name)
	} else {
		data, err = from.ReadFile(name)
	}
	if err != nil {
		return err
	}
	if there, err := to.Lstat(name); err == nil && there.Mode().Type() == fi.Mode().Type() && there.Mode()&0o100 == fi.Mode()&0o100 {
		if link != "" {
			if l, err := to.Readlink(name); err == nil && l == link {
				return nil
			}
		} else if there.Size() == fi.Size() {
			if b, err := to.ReadFile(name); err == nil && bytes.Equal(b, data) {
				return nil
			}
		}
	}
	// A file or link in place of a folder goes, as with git.
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		if fi, err := to.Lstat(dir); err == nil && !fi.IsDir() {
			if err := to.Remove(dir); err != nil {
				return err
			}
		}
	}
	if err := to.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	if err := to.RemoveAll(name); err != nil {
		return err
	}
	if link != "" {
		return to.Symlink(link, name)
	}
	f, err := to.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Chmod(fi.Mode().Perm()), f.Close())
}

// checkedCopy is a compose file, as composeConfig reads it, ready to be
// deployed from. Docker Compose leaves out the services of a profile that is
// off, but not what waits for them.
func checkedCopy(config []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	var services map[string]map[string]json.RawMessage
	if err := json.Unmarshal(config, &doc); err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	if doc["services"] == nil {
		return config, nil
	}
	if err := json.Unmarshal(doc["services"], &services); err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	changed := false
	for _, sv := range services {
		if sv["depends_on"] == nil {
			continue
		}
		var on map[string]json.RawMessage
		if err := json.Unmarshal(sv["depends_on"], &on); err != nil {
			return nil, fmt.Errorf("compose config: depends_on: %w", err)
		}
		before := len(on)
		for name := range on {
			if _, ok := services[name]; !ok {
				delete(on, name)
			}
		}
		if len(on) == before {
			continue
		}
		changed = true
		b, err := json.Marshal(on)
		if err != nil {
			return nil, err
		}
		sv["depends_on"] = b
	}
	if !changed {
		return config, nil
	}
	b, err := json.Marshal(services)
	if err != nil {
		return nil, err
	}
	doc["services"] = b
	return json.Marshal(doc)
}

// noFileLists reports whether a compose file plainly names no env or label
// file, itself or through another file. With anything that could hide the
// word, it says no.
func noFileLists(file string) bool {
	b, err := os.ReadFile(file)
	if err != nil || !utf8.Valid(b) {
		return false
	}
	for _, s := range []string{"env_file", "label_file", "include", "extends", "\\", "!", "\x00"} {
		if bytes.Contains(b, []byte(s)) {
			return false
		}
	}
	return true
}
