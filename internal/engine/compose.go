package engine

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// composeProject is the compose project a stack runs under: the one its
// spec names (a stack taken over under its old name), or its own.
func composeProject(s store.Service) string {
	if s.Spec != nil && s.Spec.Compose != nil && s.Spec.Compose.Project != "" {
		return s.Spec.Compose.Project
	}
	return slug(s.Project, s.Environment, s.Name)
}

// StackAliases are the names other services of the environment use for one
// service of a compose stack: always "<stack>-<service>", and plain
// "<stack>" when the stack has a single service or one named like it.
func StackAliases(stack, service string, count int) []string {
	out := []string{stack + "-" + service}
	if count == 1 || service == stack {
		out = append(out, stack)
	}
	return out
}

// composeAlias is the DNS name the proxy uses to reach one service of a stack.
func composeAlias(serviceID, target string) string {
	return strings.ReplaceAll(serviceID, "_", "-") + "-" + target
}

// composeRoot is a stable, persistent directory per stack. Relative bind
// mounts in a compose file (./data:/data) live here, so it is updated in
// place, never deleted and re-cloned.
func (e *Engine) composeRoot(s store.Service) string {
	return filepath.Join(e.cfg.DataDir, "compose", s.ID)
}

// composePaths returns the project directory and compose file of a stack.
func (e *Engine) composePaths(s store.Service) (string, string, error) {
	sp := s.Spec
	if sp == nil || sp.Compose == nil {
		return "", "", fmt.Errorf("service %s has no compose spec", s.ID)
	}
	root := e.composeRoot(s)
	if sp.Compose.Inline != "" {
		return root, filepath.Join(root, "docker-compose.yml"), nil
	}
	file := filepath.Join(root, "repo", filepath.FromSlash(strings.TrimPrefix(sp.Compose.Path, "./")))
	return filepath.Dir(file), file, nil
}

// commitKey holds the commit a stack is deployed at instead of its branch.
type commitKey struct{}

// syncComposeSource brings the stack's files up to date; with shared, a
// running stack can write to some of them meanwhile.
func (e *Engine) syncComposeSource(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, shared bool) error {
	root := e.composeRoot(s)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if sp.Compose.Inline != "" {
		return writeNew(filepath.Join(root, "docker-compose.yml"), []byte(sp.Compose.Inline))
	}
	repo := filepath.Join(root, "repo")
	if id, ok := UploadID(sp.Git.Repo); ok {
		// Unpacked over the last one: files the stack wrote stay.
		rep.Logf("unpacking upload %s", id)
		return e.extractUpload(id, repo)
	}
	url := repoURL(sp.Git.Repo)
	env := e.gitEnv(ctx, url)
	w := rep.Writer()
	defer w.Flush()
	if err := ownGit(ctx, root); err != nil {
		return fmt.Errorf("check the checkout's .git: %w", err)
	}
	reset := func(commit string) error {
		if shared {
			return checkoutBeside(ctx, w, env, root, commit)
		}
		return run(ctx, w, repo, env, "git", "reset", "--hard", commit)
	}
	if sha, _ := ctx.Value(commitKey{}).(string); sha != "" {
		// Going back to what ran before, whatever is on the branch now.
		rep.Logf("going back to commit %.12s", sha)
		if err := run(ctx, w, repo, env, "git", "cat-file", "-e", sha+"^{commit}"); err != nil {
			if err := run(ctx, w, repo, env, "git", "remote", "set-url", "origin", url); err != nil {
				return err
			}
			if err := run(ctx, w, repo, env, "git", "fetch", "--depth", "1", "origin", sha); err != nil {
				return err
			}
		}
		return reset(sha)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		rep.Logf("git clone %s (%s)", sp.Git.Repo, sp.Git.Branch)
		if err := run(ctx, w, "", env, "git", "clone", "--depth", "1", "--branch", sp.Git.Branch, "--single-branch", url, repo); err != nil {
			return err
		}
	} else {
		rep.Logf("git fetch %s (%s)", sp.Git.Repo, sp.Git.Branch)
		if err := run(ctx, w, repo, env, "git", "remote", "set-url", "origin", url); err != nil {
			return err
		}
		if err := run(ctx, w, repo, env, "git", "fetch", "--depth", "1", "origin", sp.Git.Branch); err != nil {
			return err
		}
		// reset keeps untracked files, which is where bind-mounted data lives.
		if err := reset("FETCH_HEAD"); err != nil {
			return err
		}
	}
	sha, _ := output(ctx, repo, nil, "git", "log", "-1", "--format=%h %s")
	rep.Logf("at %s", sha)
	return nil
}

func (e *Engine) deployCompose(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) (err error) {
	if s.DeployedRevision > 0 {
		// Under another project name this would be a second stack, and the
		// running one would be left behind.
		if was, err := e.st.Spec(ctx, s.ID, s.DeployedRevision); err == nil && was.Compose != nil {
			s.Spec = was
			old := composeProject(s)
			if s.Spec = sp; composeProject(s) != old {
				return fmt.Errorf("the stack runs as compose project %s: compose.project can't change once it is deployed", old)
			}
		}
	}
	s.Spec = sp
	target, err := e.ServerID(ctx, sp.Server)
	if err != nil {
		return err
	}
	x, err := e.on(ctx, target)
	if err != nil {
		return err
	}
	if x.Remote() {
		if err := stackPortClash(sp); err != nil {
			return err
		}
		if err := x.comingBack(ctx, rep, s); err != nil {
			return err
		}
	}
	dir, file, err := e.composePaths(s)
	if err != nil {
		return err
	}
	var writes []string
	if !sp.Compose.Host {
		if writes, err = e.checkRunning(ctx, x, s, file); err != nil {
			return err
		}
	}
	if sp.Git != nil {
		rep.Step("Fetch source")
	}
	if err := e.syncComposeSource(ctx, rep, s, sp, len(writes) > 0); err != nil {
		return err
	}
	if _, err := os.Stat(file); err != nil {
		return fmt.Errorf("compose file %s not found in the repository", sp.Compose.Path)
	}

	rep.Step("Compose up")
	// The mesh firewall must know the stack before its containers start.
	x.SyncMesh(ctx)
	if x.Remote() {
		rep.Logf("running on server %s", sp.Server)
	}
	xctx, err := x.withCLI(ctx)
	if err != nil {
		return err
	}
	env := cliEnvOf(xctx)
	if err := x.ensureNetwork(ctx, envNetwork(s.EnvID)); err != nil {
		return err
	}
	// The stack reads .env next to its compose file.
	if err := writeEnvFile(filepath.Join(dir, ".env"), sp.Env); err != nil {
		return err
	}
	override, services, err := e.composeOverride(ctx, x, s, dir, file, rev, x.extraHosts(ctx, s), env, writes)
	if err != nil {
		return err
	}
	// A database that is moving out of the stack must not start again.
	if err := e.convertPending(ctx, s.ID, services); err != nil {
		return err
	}
	if x.Remote() {
		// Compose runs here against that server's Docker: the files its
		// bind mounts name must be there too, at the same paths.
		if err := x.copyStackFiles(ctx, rep, s, rev); err != nil {
			return fmt.Errorf("copy the stack's files to %s: %w", sp.Server, err)
		}
	}
	proj := composeProject(s)
	files := append([]string{"compose", "-p", proj}, e.composeFileArgs(s, dir, file)...)
	compose := func(args ...string) []string {
		return slices.Concat(files, []string{"-f", override}, args)
	}
	env, loggedOut, err := e.withRegistries(ctx, env, e.composeImages(ctx, dir, files, env)...)
	if err != nil {
		return err
	}
	defer loggedOut()
	w := rep.Writer()
	if NoCache(ctx) {
		rep.Logf("rebuilding without cache and pulling fresh images")
		if err := run(ctx, w, dir, env, "docker", compose("pull", "--ignore-buildable")...); err != nil {
			rep.Logf("pull: %v", err)
		}
		if err := run(ctx, w, dir, env, "docker", compose("build", "--no-cache", "--pull")...); err != nil {
			w.Flush()
			return err
		}
	}
	if ctx.Value(prepareOnlyKey{}) != nil {
		err := run(ctx, w, dir, env, "docker", compose("pull", "--ignore-buildable", "--policy", "missing")...)
		if err == nil {
			err = run(ctx, w, dir, env, "docker", compose("build")...)
		}
		w.Flush()
		return err
	}
	tried := s.DeployedRevision == 0 && e.Placement(s.ID) != target && e.triedOn(ctx, s.ID, e.Placement(s.ID))
	if e.Placement(s.ID) != target && ctx.Value(otherDataKey{}) == nil { // else the move puts it right
		had := e.meshAddrs(ctx)[s.ID]
		defer func() {
			if err != nil {
				x.dropTried(ctx, rep, s, sp)
				x.addrBack(context.WithoutCancel(ctx), s.ID, had)
			}
		}()
	}
	up := compose("up", "-d", "--build", "--pull", "missing")
	if e.Converting(ctx, s.ID) == nil {
		up = append(up, "--remove-orphans")
	} // else the old database stays until the new file runs
	err = run(ctx, w, dir, env, "docker", up...)
	w.Flush()
	if !sp.Compose.Host && e.Converting(ctx, s.ID) == nil {
		if derr := x.dropOldWriters(context.WithoutCancel(ctx), rep, s, services); derr != nil {
			err = errors.Join(err, derr)
		}
	}
	if err != nil {
		return err
	}
	_ = run(ctx, w, dir, env, "docker", compose("ps", "-a",
		"--format", "table {{.Service}}\t{{.State}}\t{{.Status}}")...)
	w.Flush()
	if _, moving := e.moves(ctx)[s.ID]; moving {
		if err := x.stackSettles(ctx, s); err != nil {
			return err
		}
	}
	if x.Remote() || x.meshActive(ctx) {
		// Other servers reach the stack at its own address in the mesh.
		if err := x.rememberStack(ctx, s); err != nil {
			return err
		}
		ports := make([]int, 0)
		for p := range StackPorts(sp) {
			if p > 0 {
				ports = append(ports, p)
			}
		}
		sort.Ints(ports)
		addr, err := x.ensureMeshAddr(ctx, s.ID, ports)
		if err != nil {
			return err
		}
		rep.Logf("mesh address %s", addr)
	}

	rep.Step("Switch traffic")
	prev := e.Placement(s.ID)
	if err := e.st.MarkDeployed(ctx, s.ID, rev, ""); err != nil {
		return err
	}
	e.setPlaced(s.ID, target)
	if prev != target {
		e.backOnKept(ctx, s.ID, target)
	}
	x.convertDeployed(ctx, s.ID, services)
	if err := e.SyncRoutesLogged(ctx, rep, s.ID); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	if prev != target {
		if s.DeployedRevision > 0 || tried {
			e.retireStack(ctx, rep, s, prev, file, dir)
		}
		if target == "" && !e.meshActive(ctx) {
			_ = e.st.DeleteMeshAddr(ctx, s.ID)
			e.mu.Lock()
			delete(e.stacks, s.ID)
			e.mu.Unlock()
		}
	}
	e.pruneFiles(s.ID, rev)
	return nil
}

// composeImages lists the images a compose file names (best effort); files
// are the arguments that name it.
func (e *Engine) composeImages(ctx context.Context, dir string, files, env []string) []string {
	out, err := composeRead(ctx, dir, env, append(slices.Clone(files[1:]), "config", "--images")...)
	if err != nil {
		return nil
	}
	return strings.Fields(string(out))
}

// triedOn: a first deploy that failed left containers on a server.
func (e *Engine) triedOn(ctx context.Context, serviceID, serverID string) bool {
	x, err := e.on(ctx, serverID)
	if err != nil {
		return false
	}
	cs, err := x.containers(ctx, serviceID)
	return err == nil && len(cs) > 0
}

// retireStack takes a stack down on the server it moved away from. Its
// volumes stay there.
func (e *Engine) retireStack(ctx context.Context, rep *ops.Reporter, s store.Service, serverID, file, dir string) {
	from, err := e.on(ctx, serverID)
	if err != nil {
		e.retired(ctx, rep, s, s.Spec, serverID, err)
		return
	}
	fctx, err := from.withCLI(ctx)
	if err != nil {
		e.retired(ctx, rep, s, s.Spec, serverID, err)
		return
	}
	rep.Logf("taking the stack down on %s (its volumes stay there)", serverLabel(from.serverName(ctx)))
	w := rep.Writer()
	defer w.Flush()
	down := slices.Concat([]string{"compose", "-p", composeProject(s)}, e.composeFileArgs(s, dir, file), []string{"down", "--remove-orphans"})
	if err := run(fctx, w, dir, cliEnvOf(fctx), "docker", down...); err != nil {
		if from.Remote() {
			e.retired(ctx, rep, s, s.Spec, serverID, err)
			return
		}
		rep.Logf("could not clean up the old server: %v", err)
	}
	if from.Remote() {
		if err := from.removeStackFolders(fctx, s.ID, false); err != nil {
			rep.Logf("its variables are still in its folder there: %v", err)
		}
	}
}

// rememberStack learns which container serves each service of a stack
// on this (remote) server, for the mesh relays.
func (e *Engine) rememberStack(ctx context.Context, s store.Service) error {
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		Filters: make(client.Filters).Add("label", "com.docker.compose.project="+composeProject(s)),
	})
	if err != nil {
		return err
	}
	m := map[string]string{}
	for _, c := range res.Items {
		if name := c.Labels[composeServiceLabel]; name != "" && len(c.Names) > 0 {
			m[name] = strings.TrimPrefix(c.Names[0], "/")
		}
	}
	e.mu.Lock()
	e.stacks[s.ID] = m
	e.mu.Unlock()
	return nil
}

// composeOverride writes a second compose file that joins every service to
// the edge network (with a stable alias the proxy can dial) and labels
// containers so Passify can find them. The user's file is never modified.
// x is the server the stack goes to, and writes are the places the running
// stack can write to.
func (e *Engine) composeOverride(ctx context.Context, x *Engine, s store.Service, dir, file string, rev int, hosts, env, writes []string) (path string, names []string, err error) {
	// Read as the deploy will run it: variables filled in from .env.
	raw, err := composeConfig(ctx, dir, file, composeProject(s), env)
	if err != nil {
		return "", nil, err
	}
	var parsed struct {
		Services map[string]struct {
			NetworkMode string         `json:"network_mode"`
			Networks    map[string]any `json:"networks"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return "", nil, fmt.Errorf("compose config: %w", err)
	}
	checked := filepath.Join(e.composeRoot(s), checkedFile)
	if err := os.Remove(checked); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", nil, err
	}
	if s.Spec == nil || s.Spec.Compose == nil || !s.Spec.Compose.Host {
		at := e.stackPlace(s, file)
		at.writes = writes
		risks, err := composeHostAccess(raw, composeProject(s), at)
		if err != nil {
			return "", nil, err
		}
		if len(risks) > 0 {
			return "", nil, fmt.Errorf("the compose file reaches the server itself (%s); allow host access on the service's Compose tab if you trust everyone who can change it", strings.Join(risks, "; "))
		}
		if x.Remote() {
			if err := x.checkLinks(ctx, s, raw); err != nil {
				return "", nil, err
			}
		}
	}
	if s.Spec != nil && s.Spec.Compose != nil && !s.Spec.Compose.Host {
		more, err := writableBinds(raw)
		if err != nil {
			return "", nil, err
		}
		if len(writes)+len(more) > 0 {
			b, err := checkedCopy(raw)
			if err != nil {
				return "", nil, err
			}
			if err := writeNew(checked, b); err != nil {
				return "", nil, err
			}
		}
	}
	services := map[string]any{}
	lbls := labels(s, rev)
	files, err := e.writeFiles(s, s.Spec, rev)
	if err != nil {
		return "", nil, err
	}
	envNet := envNetwork(s.EnvID)
	targets := edgeTargets(s.Spec)
	for name, svc := range parsed.Services {
		o := map[string]any{"labels": lbls}
		if svc.NetworkMode == "" && len(hosts) > 0 {
			// Services of the environment on other servers, by name.
			o["extra_hosts"] = hosts
		}
		if svc.NetworkMode == "" {
			// Other services of the environment reach this stack by name;
			// the proxy, also on this network, by the routed service's alias.
			aliases := StackAliases(s.Name, name, len(parsed.Services))
			if targets[name] {
				aliases = append(aliases, composeAlias(s.ID, name))
			}
			nets := map[string]any{envNet: map[string]any{"aliases": aliases}}
			if len(svc.Networks) == 0 {
				// Naming any network drops the implicit default one, which
				// the stack's own services use to find each other.
				nets["default"] = map[string]any{}
			}
			o["networks"] = nets
		}
		var vols []string
		for _, f := range files {
			if f.service == "" || f.service == name {
				vols = append(vols, f.host+":"+f.target+":ro")
			}
		}
		if len(vols) > 0 {
			o["volumes"] = vols
		}
		services[name] = o
	}
	doc := map[string]any{
		"services": services,
		"networks": map[string]any{
			envNet: map[string]any{"external": true, "name": envNet},
		},
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	path = filepath.Join(e.composeRoot(s), "passify.override.json")
	return path, sortedKeys(parsed.Services), writeNew(path, b)
}

func (e *Engine) composeCmd(ctx context.Context, rep *ops.Reporter, s store.Service, args ...string) error {
	if err := e.composeRun(ctx, rep, s, args...); err != nil {
		return err
	}
	err := e.SyncRoutes(ctx)
	if err != nil && args[0] == "down" {
		rep.Logf("warning: proxy update failed: %v", err)
		return nil
	}
	return err
}

func (e *Engine) composeRun(ctx context.Context, rep *ops.Reporter, s store.Service, args ...string) error {
	dir, file, err := e.composePaths(s)
	if err != nil {
		return err
	}
	rep.Step("compose " + args[0])
	x, xctx, err := e.atCLI(ctx, s.ID)
	if err != nil {
		return err
	}
	full := []string{"compose", "-p", composeProject(s)}
	if e.byName(ctx, s) || x != e && x.byName(ctx, s) {
		dir = e.cfg.DataDir // has no compose file to find
	} else {
		full = append(full, e.composeFileArgs(s, dir, file)...)
		if o := filepath.Join(e.composeRoot(s), "passify.override.json"); fileExists(o) {
			full = append(full, "-f", o)
		}
	}
	// Written down first, so that it is finished when it is cut off.
	ran := false
	if want := map[string]string{"stop": "stopped", "start": "running", "restart": "running"}[args[0]]; want != "" {
		was := s.Desired
		if now, err := e.st.Service(ctx, s.ID); err == nil {
			was = now.Desired
		}
		if err := e.st.SetDesired(ctx, s.ID, want); err != nil {
			return err
		}
		defer func() {
			if !ran && was != "" {
				_ = e.st.SetDesired(context.WithoutCancel(ctx), s.ID, was)
			}
		}()
	}
	w := rep.Writer()
	defer w.Flush()
	if err := run(xctx, w, dir, cliEnvOf(xctx), "docker", append(full, args...)...); err != nil {
		return err
	}
	ran = true
	if x.Remote() && args[0] != "down" {
		_ = x.rememberStack(ctx, s) // containers may have been recreated
	}
	return nil
}

func writeEnvFile(path string, env map[string]string) error {
	var b strings.Builder
	for _, k := range sortedKeys(env) {
		v := env[k]
		if strings.ContainsAny(v, " #\"'\n$") {
			v = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "$", "$$").Replace(v) + `"`
		}
		fmt.Fprintf(&b, "%s=%s\n", k, v)
	}
	return writeNew(path, []byte(b.String()))
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// ComposeFile is what the panel shows for a compose service.
type ComposeFile struct {
	Source  string `json:"source"` // "inline" or "repo"
	Path    string `json:"path"`
	Content string `json:"content"`
	// Commit is the checked-out commit a repo file was read from; empty
	// before the first deploy.
	Commit string `json:"commit,omitempty"`
}

// ComposeFile returns the compose file of a service: the saved YAML for an
// inline stack, or the file as last checked out for one from a repository.
func (e *Engine) ComposeFile(ctx context.Context, s store.Service) (ComposeFile, error) {
	sp := s.Spec
	if sp == nil || sp.Compose == nil {
		return ComposeFile{}, fmt.Errorf("service %s is not a compose stack", s.ID)
	}
	if sp.Compose.Inline != "" {
		return ComposeFile{Source: "inline", Path: "docker-compose.yml", Content: sp.Compose.Inline}, nil
	}
	out := ComposeFile{Source: "repo", Path: sp.Compose.Path}
	_, file, err := e.composePaths(s)
	if err != nil {
		return out, err
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return out, nil // not deployed yet
	}
	out.Content = string(b)
	if head, err := output(ctx, filepath.Join(e.composeRoot(s), "repo"), nil, "git", "rev-parse", "--short", "HEAD"); err == nil {
		out.Commit = strings.TrimSpace(head)
	}
	return out, nil
}

// stackPlace is where a stack's files are and where it runs.
type stackPlace struct {
	dir    string   // the compose file's folder
	repo   string   // the checkout around it, "" when that is dir
	remote bool     // on another server
	writes []string // where its running containers can write
}

func (e *Engine) stackPlace(s store.Service, file string) stackPlace {
	at := stackPlace{dir: filepath.Dir(file), remote: e.Remote()}
	if s.Spec != nil && s.Spec.Compose != nil && s.Spec.Compose.Inline == "" {
		at.repo = filepath.Join(e.composeRoot(s), "repo")
	}
	return at
}

// checkComposeFile reads a compose file the way a deploy runs it (same
// folder, project name and environment, variables filled in) and lists
// what it asks for that reaches past its own containers. Reading it with
// variables left unfilled would miss network_mode: ${X:-host} and the like.
func checkComposeFile(ctx context.Context, dir, file, proj string, env []string) ([]string, error) {
	raw, err := composeConfig(ctx, dir, file, proj, env)
	if err != nil {
		return nil, err
	}
	return composeHostAccess(raw, proj, stackPlace{dir: filepath.Dir(file)})
}

// composeRead is what a docker compose command prints, without its warnings
// (an old "version" line, a variable without a value).
func composeRead(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	var out, warnings bytes.Buffer
	if err := runTo(ctx, &out, &warnings, dir, env, "docker", append([]string{"compose"}, args...)...); err != nil {
		return nil, fmt.Errorf("%w: %s", err, lastLine(warnings.String()))
	}
	return out.Bytes(), nil
}

// composeConfig is a compose file as JSON, the way a deploy runs it.
func composeConfig(ctx context.Context, dir, file, proj string, env []string) ([]byte, error) {
	read := func(more ...string) ([]byte, error) {
		raw, err := composeRead(ctx, dir, env, append([]string{"-p", proj, "-f", file, "config", "--format", "json", "--no-env-resolution"}, more...)...)
		if err != nil {
			return nil, fmt.Errorf("compose config: %w", err)
		}
		return raw, nil
	}
	raw, err := read()
	if err != nil {
		return nil, err
	}
	if composeListsFiles(ctx) {
		return raw, nil
	}
	// Some versions of Docker Compose list the files a service reads its
	// variables and labels from only with the variables left unfilled, which
	// they refuse where a value is checked, such as pull_policy: ${X:-always}.
	plain, err := read("--no-interpolate")
	if err != nil && noFileLists(file) {
		return raw, nil
	}
	if err != nil {
		return nil, err
	}
	return addFileLists(raw, plain)
}

// composeListsFiles reports whether this Docker Compose lists the env and
// label files of a service in one reading, so that composeConfig needs no
// other.
func composeListsFiles(ctx context.Context) bool {
	dir, err := os.MkdirTemp("", "passify-compose-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "probe.yml")
	if os.WriteFile(file, []byte("services: {a: {image: x, env_file: [probe.yml], label_file: [probe.yml]}}\n"), 0o600) != nil {
		return false
	}
	raw, err := composeRead(ctx, dir, nil, "-p", "probe", "-f", file, "config", "--format", "json", "--no-env-resolution")
	if err != nil {
		return false
	}
	var doc struct {
		Services map[string]composeContainer `json:"services"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	a := doc.Services["a"]
	return len(a.EnvFile) > 0 && len(a.LabelFile) > 0
}

// addFileLists puts the env and label files that only one reading of a
// compose file lists into another one.
func addFileLists(raw, from []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	var services map[string]map[string]json.RawMessage
	var listed struct {
		Services map[string]map[string]json.RawMessage `json:"services"`
	}
	if err := errors.Join(json.Unmarshal(raw, &doc), json.Unmarshal(from, &listed)); err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	if err := json.Unmarshal(doc["services"], &services); err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	for name, sv := range services {
		for _, k := range []string{"env_file", "label_file"} {
			if f := listed.Services[name][k]; f != nil && sv != nil && sv[k] == nil {
				sv[k] = f
			}
		}
	}
	b, err := json.Marshal(services)
	if err != nil {
		return nil, err
	}
	doc["services"] = b
	return json.Marshal(doc)
}

// composeEnvKeep are the variables of passifyd's own environment that the
// docker command line needs; nothing else (PASSIFY_TOKEN, …) reaches a
// stack, whose ${…} come from its .env only.
var composeEnvKeep = []string{"PATH", "HOME", "TMPDIR", "LANG", "USER", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// composeEnv is the environment for docker compose: the command line's
// own settings (DOCKER_*) from env or passifyd's environment, and nothing
// a compose file could interpolate into a container.
func composeEnv(env []string) []string {
	keep := func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(composeEnvKeep, k) || strings.HasPrefix(k, "DOCKER_") || strings.HasPrefix(k, "BUILDKIT_")
	}
	out := []string{}
	for _, kv := range append(os.Environ(), env...) {
		if keep(kv) {
			out = append(out, kv)
		}
	}
	return out
}

// composeContainer is what composeHostAccess reads of a service, a job, or
// a container that runs before a service starts.
type composeContainer struct {
	PreStart          []composeContainer `json:"pre_start"`
	Privileged        bool               `json:"privileged"`
	CapAdd            []string           `json:"cap_add"`
	Devices           []any              `json:"devices"`
	DeviceCgroupRules []string           `json:"device_cgroup_rules"`
	NetworkMode       string             `json:"network_mode"`
	Pid               string             `json:"pid"`
	Ipc               string             `json:"ipc"`
	Uts               string             `json:"uts"`
	UsernsMode        string             `json:"userns_mode"`
	Cgroup            string             `json:"cgroup"`
	CgroupParent      string             `json:"cgroup_parent"`
	SecurityOpt       []string           `json:"security_opt"`
	UseAPISocket      bool               `json:"use_api_socket"`
	Runtime           string             `json:"runtime"`
	Gpus              []any              `json:"gpus"`
	Deploy            struct {
		Resources struct {
			Reservations struct {
				Devices []any `json:"devices"`
			} `json:"reservations"`
		} `json:"resources"`
	} `json:"deploy"`
	Provider    any           `json:"provider"`
	PostStart   []composeHook `json:"post_start"`
	PreStop     []composeHook `json:"pre_stop"`
	LabelFile   []string      `json:"label_file"`
	VolumesFrom []string      `json:"volumes_from"`
	Volumes     []struct {
		Type     string `json:"type"`
		Source   string `json:"source"`
		ReadOnly bool   `json:"read_only"`
	} `json:"volumes"`
	Networks map[string]any `json:"networks"`
	Secrets  []composeUse   `json:"secrets"`
	Configs  []composeUse   `json:"configs"`
	EnvFile  []struct {
		Path string `json:"path"`
	} `json:"env_file"`
	Build *struct {
		Secrets            []composeUse      `json:"secrets"`
		Context            string            `json:"context"`
		Dockerfile         string            `json:"dockerfile"`
		AdditionalContexts map[string]string `json:"additional_contexts"`
		Entitlements       []string          `json:"entitlements"`
		Network            string            `json:"network"`
		Privileged         bool              `json:"privileged"`
		SSH                []string          `json:"ssh"`
		CacheFrom          []string          `json:"cache_from"`
		CacheTo            []string          `json:"cache_to"`
	} `json:"build"`
}

// composeUse names a secret or config of the file.
type composeUse struct {
	Source string `json:"source"`
}

type composeHook struct {
	Privileged bool `json:"privileged"`
}

// composeHostAccess lists what a compose file (docker compose config
// output, variables filled in) asks for that reaches past its containers:
// root on the server, or another project's data or network, for anyone
// who can change the file. Bind mounts and files inside dir, the
// checkout, are fine unless a link inside it leads out. proj is the
// compose project name: volumes and networks it names itself are
// "<proj>_<key>"; any other name belongs to someone else.
func composeHostAccess(config []byte, proj string, at stackPlace) ([]string, error) {
	type fileRef struct {
		File     string `json:"file"`
		External any    `json:"external"`
	}
	var doc struct {
		Services map[string]composeContainer `json:"services"`
		Jobs     map[string]composeContainer `json:"jobs"`
		Volumes  map[string]struct {
			Driver     string         `json:"driver"`
			DriverOpts map[string]any `json:"driver_opts"`
			External   any            `json:"external"`
			Name       string         `json:"name"`
		} `json:"volumes"`
		Networks map[string]struct {
			Driver     string         `json:"driver"`
			DriverOpts map[string]any `json:"driver_opts"`
			External   any            `json:"external"`
			Name       string         `json:"name"`
			IPAM       struct {
				Config []struct {
					Subnet string `json:"subnet"`
				} `json:"config"`
			} `json:"ipam"`
		} `json:"networks"`
		Secrets map[string]fileRef `json:"secrets"`
		Configs map[string]fileRef `json:"configs"`
	}
	if err := json.Unmarshal(plainConfig(config), &doc); err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	under := func(dir, p string) bool {
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			root = dir
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		} else if !filepath.IsAbs(p) {
			return false
		} else if real, ok := resolveLinks(p); ok {
			// A link whose target doesn't exist (yet): Docker follows
			// it at mount time, so judge where it points.
			p = real
		} else {
			return false
		}
		rel, err := filepath.Rel(root, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	inside := func(p string) bool { return under(at.dir, p) }
	// Builds and labels only read files, so anything in the checkout is fine.
	inRepo := func(p string) bool { return inside(p) || at.repo != "" && under(at.repo, p) }
	// A build context can also be a Git URL or another context's name.
	localPath := func(p string) bool {
		return p != "" && !strings.Contains(p, "://") && !strings.HasPrefix(p, "git@") && !strings.HasPrefix(p, "service:") && !strings.HasPrefix(p, "docker-image:")
	}
	external := func(v any) bool { b, ok := v.(bool); return v != nil && (!ok || b) }
	own := func(key, name string) bool { return name == "" || name == proj+"_"+key }
	// "service:x" stays inside the stack; "container:x" joins any
	// container on the server, another project's included.
	shared := func(mode string) bool { return mode == "host" || strings.HasPrefix(mode, "container:") }
	// network_mode can also name any network of the server.
	joins := func(mode string) bool {
		if slices.Contains([]string{"", "none", "bridge", "default"}, mode) || strings.HasPrefix(mode, "service:") || shared(mode) {
			return false
		}
		key, ok := strings.CutPrefix(mode, proj+"_")
		_, declared := doc.Networks[key]
		return !ok || !declared
	}
	mounted, err := writableBinds(config)
	if err != nil {
		return nil, err
	}
	writes := append(slices.Clone(at.writes), mounted...)
	var out []string
	if at.repo != "" && !under(at.repo, at.dir) {
		out = append(out, "the compose file's folder is a link out of the repository")
	}
	// steady flags what a deploy reads from a folder the stack can write to.
	steady := func(add func(string), what, p string) {
		if w := inWritable(writes, p); w != "" {
			add(what + " " + p + " is inside " + w + ", which the stack can change (mount that read-only, or move one of them)")
		}
	}
	check := func(name string, sv composeContainer) {
		add := func(what string) { out = append(out, name+": "+what) }
		if sv.Privileged {
			add("privileged")
		}
		if len(sv.CapAdd) > 0 {
			add("cap_add " + strings.Join(sv.CapAdd, ","))
		}
		if len(sv.Devices) > 0 {
			add("devices")
		}
		// These reach what the server's owner installed besides Docker: a
		// GPU, a device plugin, another container runtime.
		if len(sv.Gpus) > 0 {
			add("gpus")
		}
		if len(sv.Deploy.Resources.Reservations.Devices) > 0 {
			add("deploy.resources.reservations.devices")
		}
		if sv.Runtime != "" {
			add("runtime " + sv.Runtime)
		}
		if len(sv.DeviceCgroupRules) > 0 {
			add("device_cgroup_rules")
		}
		if sv.CgroupParent != "" {
			add("cgroup_parent " + sv.CgroupParent)
		}
		if sv.UseAPISocket {
			add("use_api_socket (the Docker API)")
		}
		for _, m := range []struct{ key, v string }{{"network_mode", sv.NetworkMode}, {"pid", sv.Pid}, {"ipc", sv.Ipc}, {"uts", sv.Uts}, {"userns_mode", sv.UsernsMode}, {"cgroup", sv.Cgroup}} {
			if shared(m.v) {
				add(m.key + " " + m.v)
			}
		}
		if joins(sv.NetworkMode) {
			add("network_mode " + sv.NetworkMode)
		}
		if sv.Provider != nil {
			add("provider (a program run on the server)")
		}
		if slices.ContainsFunc(append(sv.PostStart, sv.PreStop...), func(h composeHook) bool { return h.Privileged }) {
			add("a privileged hook")
		}
		for _, f := range sv.LabelFile {
			if strings.Contains(f, "$") || !inRepo(f) {
				add("label_file " + f)
			}
			steady(add, "label_file", f)
		}
		for _, o := range sv.SecurityOpt {
			// Everything else replaces a limit Docker sets on its own.
			if k, _, _ := strings.Cut(strings.ReplaceAll(o, ":", "="), "="); k != "no-new-privileges" {
				add("security_opt " + o)
			}
		}
		for _, v := range sv.VolumesFrom {
			if strings.HasPrefix(v, "container:") {
				add("volumes_from " + v)
			}
		}
		for _, v := range sv.Volumes {
			if v.Type != "bind" {
				continue
			}
			if !inside(v.Source) {
				add("bind mount " + v.Source)
				continue
			}
			if what := at.ownFiles(v.Source); what != "" && !v.ReadOnly {
				add("writable bind mount " + v.Source + " (" + what + "; add :ro, or mount a folder inside it)")
			}
			steady(add, "bind mount", v.Source)
		}
		// What only a job or a pre_start container uses is missing from
		// Docker Compose's lists, so it can't be checked, and such a volume
		// is mounted by its plain name, whoever it belongs to.
		for _, v := range sv.Volumes {
			if _, listed := doc.Volumes[v.Source]; v.Source != "" && !listed && (v.Type == "volume" || v.Type == "cluster") {
				add("volume " + v.Source + " is used only here, so it isn't the stack's own (mount it in a service of the stack too)")
			}
		}
		for _, k := range sortedKeys(sv.Networks) {
			if _, listed := doc.Networks[k]; !listed && k != "default" {
				add("network " + k + " is used only here (add it to a service of the stack too)")
			}
		}
		for _, u := range []struct {
			what string
			uses []composeUse
			all  map[string]fileRef
		}{{"secret", sv.Secrets, doc.Secrets}, {"config", sv.Configs, doc.Configs}} {
			for _, x := range u.uses {
				if _, listed := u.all[x.Source]; !listed {
					add(u.what + " " + x.Source + " is used only here (add it to a service of the stack too)")
				}
			}
		}
		for _, f := range sv.EnvFile {
			// One with a variable still in it (see composeConfig) could be
			// any file.
			if f.Path != "" && (strings.Contains(f.Path, "$") || !inside(f.Path)) {
				add("env_file " + f.Path)
			}
			steady(add, "env_file", f.Path)
		}
		if b := sv.Build; b != nil {
			if localPath(b.Context) && !inRepo(b.Context) {
				add("build context " + b.Context)
			}
			steady(add, "build context", b.Context)
			for k, c := range b.AdditionalContexts {
				if (localPath(c) || strings.HasPrefix(strings.ToLower(c), "oci-layout:")) && !inRepo(c) {
					add("build additional_contexts " + k + " " + c)
				}
				steady(add, "build additional_contexts "+k, c)
			}
			if len(b.Entitlements) > 0 {
				add("build entitlements " + strings.Join(b.Entitlements, ","))
			}
			for _, x := range b.Secrets {
				if _, listed := doc.Secrets[x.Source]; !listed {
					add("build secret " + x.Source + " is used only here (add it to a service of the stack too)")
				}
			}
			if b.Privileged {
				add("build privileged")
			}
			if b.Network != "" && b.Network != "none" && b.Network != "default" {
				add("build network " + b.Network)
			}
			if f := b.Dockerfile; f != "" && localPath(b.Context) {
				if !filepath.IsAbs(f) {
					f = filepath.Join(b.Context, f)
				}
				if !inRepo(f) {
					add("build dockerfile " + b.Dockerfile)
				}
				steady(add, "build dockerfile in", filepath.Dir(f))
			}
			for _, k := range b.SSH {
				if strings.Contains(k, "=") {
					add("build ssh " + k)
				}
			}
			for _, c := range append(b.CacheFrom, b.CacheTo...) {
				if localCache(c) {
					add("build cache " + c)
				}
			}
		}
	}
	for _, name := range sortedKeys(doc.Services) {
		sv := doc.Services[name]
		check(name, sv)
		for _, before := range sv.PreStart {
			check(name+" pre_start", before)
		}
	}
	for _, name := range sortedKeys(doc.Jobs) {
		check("job "+name, doc.Jobs[name])
	}
	for _, k := range sortedKeys(doc.Volumes) {
		v := doc.Volumes[k]
		switch {
		case external(v.External) || !own(k, v.Name):
			out = append(out, "volume "+k+": "+cmp.Or(v.Name, k)+" belongs to someone else")
		case v.Driver != "" && v.Driver != "local", len(v.DriverOpts) > 0:
			out = append(out, "volume "+k+": driver options (can mount any host path)")
		}
	}
	for _, k := range sortedKeys(doc.Networks) {
		n := doc.Networks[k]
		switch {
		case external(n.External) || !own(k, n.Name):
			out = append(out, "network "+k+": "+cmp.Or(n.Name, k)+" belongs to someone else")
		case n.Driver != "" && n.Driver != "bridge":
			out = append(out, "network "+k+": driver "+n.Driver)
		case n.DriverOpts["com.docker.network.bridge.name"] != nil:
			out = append(out, "network "+k+": a bridge by name (can be one of the server's own)")
		}
		for _, c := range n.IPAM.Config {
			if c.Subnet != "" && !freeSubnet(c.Subnet, at.remote) {
				out = append(out, "network "+k+": subnet "+c.Subnet+" (not a free private range)")
			}
		}
	}
	for _, kind := range []struct {
		what string
		m    map[string]fileRef
	}{{"secret", doc.Secrets}, {"config", doc.Configs}} {
		for _, k := range sortedKeys(kind.m) {
			f := kind.m[k]
			if f.File != "" && !inside(f.File) {
				out = append(out, kind.what+" "+k+": reads "+f.File)
			}
			steady(func(what string) { out = append(out, what) }, kind.what+" "+k+":", f.File)
			if external(f.External) {
				out = append(out, kind.what+" "+k+": external")
			}
		}
	}
	return out, nil
}

// localCache reports whether a build cache entry is a folder of the server.
func localCache(entry string) bool {
	for _, f := range strings.Split(entry, ",") {
		k, v, _ := strings.Cut(f, "=")
		if strings.EqualFold(strings.Trim(k, " \"'"), "type") && strings.EqualFold(strings.Trim(v, " \"'"), "local") {
			return true
		}
	}
	return false
}

// freeSubnet reports whether a stack may use a subnet of its choice: a
// private one that neither Passify nor the server's own network is in.
// Docker would send the server's own traffic for it to the stack. Another
// server's networks aren't known here: remote leaves them out.
func freeSubnet(subnet string, remote bool) bool {
	p, err := netip.ParsePrefix(subnet)
	if err != nil {
		return false
	}
	private := false
	for _, r := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
		r := netip.MustParsePrefix(r)
		private = private || r.Bits() <= p.Bits() && r.Contains(p.Addr())
	}
	if !private || p.Overlaps(mesh.Prefix) {
		return false
	}
	if remote {
		return true
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "docker") {
			continue // Docker's own: the stack's network from last time, or refused by Docker
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if q, err := netip.ParsePrefix(a.String()); err == nil && p.Overlaps(q) {
				return false
			}
		}
	}
	return true
}

// resolveLinks follows the symbolic links along an absolute path whose
// end may not exist, as the kernel would when the path gets created. It
// gives up (false) on a loop or anything it can't read.
func resolveLinks(p string) (string, bool) { return walkLinks(p, func(string) {}) }

// walkLinks is resolveLinks that also shows each place on the way.
func walkLinks(p string, visit func(string)) (string, bool) {
	p = filepath.Clean(p)
	for hops := 0; hops < 40; hops++ {
		parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
		cur := "/"
		linked := false
		for i, part := range parts {
			next := filepath.Join(cur, part)
			visit(next)
			fi, err := os.Lstat(next)
			if os.IsNotExist(err) {
				visit(filepath.Join(append([]string{next}, parts[i+1:]...)...))
				return filepath.Join(append([]string{next}, parts[i+1:]...)...), true
			}
			if err != nil {
				return "", false
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				target, err := os.Readlink(next)
				if err != nil {
					return "", false
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(cur, target)
				}
				p = filepath.Clean(filepath.Join(append([]string{target}, parts[i+1:]...)...))
				linked = true
				break
			}
			cur = next
		}
		if !linked {
			return p, true
		}
	}
	return "", false
}

// composeDataDirs lists the folders a stack bind-mounts (relative to its
// compose file where they are inside it): where a stack keeps data that
// isn't in a volume. Mounted files, like a config from the repository,
// don't count.
func (e *Engine) composeDataDirs(ctx context.Context, s store.Service) []string {
	dir, file, err := e.composePaths(s)
	if err != nil || !fileExists(file) {
		return nil
	}
	raw, err := composeRead(ctx, dir, nil, "-f", file, "config", "--format", "json")
	if err != nil {
		return nil
	}
	var doc struct {
		Services map[string]struct {
			Volumes []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
			} `json:"volumes"`
		} `json:"services"`
	}
	if json.Unmarshal(plainConfig(raw), &doc) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, name := range sortedKeys(doc.Services) {
		for _, v := range doc.Services[name].Volumes {
			if v.Type != "bind" || v.Source == "" {
				continue
			}
			if fi, err := os.Stat(v.Source); err == nil && !fi.IsDir() {
				continue
			}
			src := v.Source
			if rel, err := filepath.Rel(dir, src); err == nil && !strings.HasPrefix(rel, "..") {
				src = "./" + filepath.ToSlash(rel)
			}
			if !seen[src] {
				seen[src] = true
				out = append(out, src)
			}
		}
	}
	return out
}

// maxStackCopy stops a huge checkout being copied to another server.
const maxStackCopy = 512 << 20

// copyStackFiles puts a stack's compose files, its checkout (tracked
// files only: not what the stack wrote) and its secret files on this
// (remote) server at the same paths they have on the main server, so the
// stack's bind mounts find them. A throwaway container with those paths
// mounted receives them.
func (e *Engine) copyStackFiles(ctx context.Context, rep *ops.Reporter, s store.Service, rev int) error {
	m := e.main
	root := m.composeRoot(s)
	var files []string // absolute paths on the main server
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, en := range entries {
		if en.Type().IsRegular() {
			files = append(files, filepath.Join(root, en.Name()))
		}
	}
	repo := filepath.Join(root, "repo")
	if fileExists(filepath.Join(repo, ".git")) {
		out, err := output(ctx, repo, nil, "git", "ls-files", "-z")
		if err != nil {
			return fmt.Errorf("git ls-files: %w", err)
		}
		for _, f := range strings.Split(out, "\x00") {
			if f != "" {
				files = append(files, filepath.Join(repo, filepath.FromSlash(f)))
			}
		}
	} else if fileExists(repo) {
		_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				files = append(files, p)
			}
			return nil
		})
	}
	if dir, _, err := m.composePaths(s); err == nil && fileExists(filepath.Join(dir, ".env")) {
		files = append(files, filepath.Join(dir, ".env"))
	}
	if fdir, err := m.filesDir(s.ID, rev); err == nil {
		_ = filepath.WalkDir(fdir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				files = append(files, p)
			}
			return nil
		})
	}

	// One tar, paths relative to the data directory.
	data, err := filepath.Abs(m.cfg.DataDir)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	var total int64
	seen := map[string]bool{}
	for _, f := range files {
		rel, err := filepath.Rel(data, f)
		if err != nil || strings.HasPrefix(rel, "..") || seen[rel] {
			continue
		}
		seen[rel] = true
		fi, err := os.Lstat(f)
		if err != nil || !fi.Mode().IsRegular() {
			continue // links stay behind, as on the main server's proxy
		}
		if total += fi.Size(); total > maxStackCopy {
			return fmt.Errorf("the stack's files are larger than %s", humanBytes(maxStackCopy))
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		// Owned by whoever passifyd runs as, as on the main server (root in
		// production), so compose can read them where both share a disk.
		h := &tar.Header{Name: filepath.ToSlash(rel), Mode: int64(fi.Mode().Perm()), Size: int64(len(b)), ModTime: fi.ModTime(), Typeflag: tar.TypeReg,
			Uid: os.Getuid(), Gid: os.Getgid()}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(b); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := e.volumeHelper(ctx); err != nil {
		return err
	}
	// Only the stack's own folders: it may have left links in them.
	var binds []string
	for _, own := range []string{"compose/" + s.ID, "files/" + s.ID} {
		if slices.ContainsFunc(slices.Collect(maps.Keys(seen)), func(f string) bool { return strings.HasPrefix(filepath.ToSlash(f), own+"/") }) {
			binds = append(binds, filepath.Join(data, filepath.FromSlash(own))+":/passify-data/"+own)
		}
	}
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     &container.Config{Image: volumeHelperImage, Cmd: []string{"true"}, Labels: map[string]string{LabelManaged: "true"}},
		HostConfig: &container.HostConfig{Binds: binds},
	})
	if err != nil {
		return err
	}
	defer e.docker.ContainerRemove(context.WithoutCancel(ctx), res.ID, client.ContainerRemoveOptions{Force: true})
	if _, err := e.docker.CopyToContainer(ctx, res.ID, client.CopyToContainerOptions{DestinationPath: "/passify-data", Content: &buf, CopyUIDGID: true}); err != nil {
		return err
	}
	rep.Logf("copied %d file(s), %s", len(seen), humanBytes(total))
	return nil
}
