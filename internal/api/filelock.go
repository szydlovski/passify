package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"passify/internal/engine"
	"passify/internal/github"
	"passify/internal/spec"
	"passify/internal/stack"
	"passify/internal/store"
)

// An environment that follows a stack file (passify.json) is managed by
// it: the file is the only place its services' settings change. The
// panel, the MCP server and the CLI can still deploy, restart, stop,
// start, roll back, read logs, run backups and set project variables
// (input values), but creating, editing, renaming and deleting the
// services the file names are refused with a pointer to the file.
// Services the file doesn't name (left from before it was followed) can
// only be deleted, or added to the file. Pull request previews aren't
// locked: they are throwaway copies. To edit by hand again, stop
// following the file (PUT …/stack with repo "").

// fileLockCode is the error code of a refused change.
const fileLockCode = "managed_by_file"

// fileSource says where an environment's file lives, for messages.
func fileSource(st *store.Stack) string {
	path := firstNonEmpty(st.Path, stack.FileName)
	if _, ok := engine.UploadID(st.Repo); ok {
		return path + " (uploaded with passify up)"
	}
	if st.Branch != "" {
		return fmt.Sprintf("%s in %s@%s", path, st.Repo, st.Branch)
	}
	return fmt.Sprintf("%s in %s", path, st.Repo)
}

func fileHint(st *store.Stack) string {
	how := "commit the change to the file and push (or review and apply it in the panel)"
	if _, ok := engine.UploadID(st.Repo); ok {
		how = "edit the file and run passify up again"
	}
	return how + "; deploys, restarts, rollbacks, logs, backups and project variables still work here. " +
		"To edit services by hand instead, stop following the file (PUT /api/v1/projects/{project}/environments/{env}/stack with repo \"\", or the panel's stack file settings)"
}

// lockedEnv returns the stack an environment follows when that locks it.
// A file applied inline (no repository or upload behind it) doesn't lock:
// there is nowhere to change it.
func lockedEnv(env store.Environment) *store.Stack {
	if env.Stack == nil || env.Stack.Repo == "" || env.Preview != nil {
		return nil
	}
	return env.Stack
}

// checkEnvLock refuses adding services to a file-managed environment.
func (s *Server) checkEnvLock(ctx context.Context, envID, envName string) error {
	env, err := s.st.Environment(ctx, envID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	st := lockedEnv(env)
	if st == nil {
		return nil
	}
	return errf(409, fileLockCode, "add the service to the file instead: "+fileHint(st),
		"%s is managed by %s: add services there", firstNonEmpty(envName, env.Name), fileSource(st))
}

// checkServiceLock refuses a change to a service's settings in a
// file-managed environment; what says how to make it instead. allowLeftover lets the change through for a
// service the file doesn't name (deleting one).
func (s *Server) checkServiceLock(ctx context.Context, v store.Service, what string, allowLeftover bool) error {
	env, err := s.st.Environment(ctx, v.EnvID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	st := lockedEnv(env)
	if st == nil {
		return nil
	}
	_, named := st.Managed[v.Name]
	if !named && st.SyncedAt == "" {
		named = true // never applied yet: we don't know what it names, so lock everything
	}
	if !named {
		if allowLeftover {
			return nil
		}
		return errf(409, fileLockCode, "add "+v.Name+" to the file to change it there, or delete it: "+fileHint(st),
			"%s is managed by %s, which doesn't name %s: its settings can't change outside the file", target(v), fileSource(st), v.Name)
	}
	return errf(409, fileLockCode, fileHint(st), "%s is managed by %s: %s", target(v), fileSource(st), what)
}

// repoStackFile reports whether a Git service's repository has a
// passify.json at its root on the branch. Errors count as no: this only
// steers people towards the file.
func (s *Server) repoStackFile(ctx context.Context, g *spec.Git) bool {
	if s.gh == nil || g == nil || g.Repo == "" || g.Repo == engine.UploadWaiting || strings.HasPrefix(g.Repo, engine.UploadPrefix) {
		return false
	}
	repo := stack.NormRepo(g.Repo)
	if strings.Count(repo, "/") != 1 {
		return false
	}
	_, _, err := s.gh.FileAt(ctx, repo, g.Branch, stack.FileName)
	if err != nil && !errors.Is(err, github.ErrNoFile) {
		return false
	}
	return err == nil
}

// keepFields returns old with the top-level fields a stack file sets taken
// from cur. The source fields (image, git, build) go together: whichever
// the file names decides where the code comes from.
func keepFields(old, cur *spec.Service, fields []string) (*spec.Service, error) {
	var o, c map[string]json.RawMessage
	ob, _ := json.Marshal(old)
	cb, _ := json.Marshal(cur)
	if err := json.Unmarshal(ob, &o); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(cb, &c); err != nil {
		return nil, err
	}
	keep := slices.Clone(fields)
	if slices.ContainsFunc(keep, func(f string) bool { return f == "image" || f == "git" || f == "build" }) {
		keep = append(keep, "image", "git", "build")
	}
	for _, f := range keep {
		if v, ok := c[f]; ok {
			o[f] = v
		} else {
			delete(o, f)
		}
	}
	b, _ := json.Marshal(o)
	var out spec.Service
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
