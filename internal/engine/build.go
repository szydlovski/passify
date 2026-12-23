package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

var ownerRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// repoURL turns "owner/name" into a GitHub URL; URLs and local paths pass through.
func repoURL(repo string) string {
	if ownerRepo.MatchString(repo) {
		if _, err := os.Stat(repo); err != nil {
			return "https://github.com/" + repo + ".git"
		}
	}
	return repo
}

// githubToken prefers the GitHub App's installation for owner and falls
// back to a configured personal token.
func (e *Engine) githubToken(ctx context.Context, owner string) string {
	if e.cfg.GitHubTokens != nil {
		if tok := e.cfg.GitHubTokens(ctx, owner); tok != "" {
			return tok
		}
	}
	return e.cfg.GitHubToken
}

// gitEnv authenticates GitHub over HTTPS through env-only git config, so
// the token never appears in a process list or in .git/config.
func (e *Engine) gitEnv(ctx context.Context, url string) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never"} // no login windows either
	if !strings.HasPrefix(url, "https://github.com/") {
		return env
	}
	owner, _, _ := strings.Cut(strings.TrimPrefix(url, "https://github.com/"), "/")
	if tok := e.githubToken(ctx, owner); tok != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
		env = append(env, "GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.https://github.com/.extraheader",
			"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+basic)
	}
	return env
}

// fetchSource shallow-clones the branch into a fresh directory for this
// operation and returns the directory and commit sha.
func (e *Engine) fetchSource(ctx context.Context, rep *ops.Reporter, s store.Service, g *spec.Git) (string, string, error) {
	dir, err := e.workDir("src", s.ID, rep.OpID())
	if err != nil {
		return "", "", err
	}
	_ = os.RemoveAll(dir)
	if id, ok := UploadID(g.Repo); ok {
		return e.fetchUpload(rep, id, dir)
	}
	url := repoURL(g.Repo)
	rep.Logf("git clone %s (%s)", g.Repo, g.Branch)
	w := rep.Writer()
	err = run(ctx, w, "", e.gitEnv(ctx, url), "git", "clone", "--depth", "1", "--branch", g.Branch, "--single-branch", url, dir)
	w.Flush()
	if err != nil {
		return "", "", err
	}
	sha, err := output(ctx, dir, nil, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	msg, _ := output(ctx, dir, nil, "git", "log", "-1", "--format=%s")
	rep.Logf("at %s %s", sha[:12], msg)
	// Deploying what already runs asks for a new build, for example of a site
	// that reads its texts from elsewhere: there the checkout stays unlike the
	// last one, so what was built from the whole folder is built again.
	if s.Revision != s.DeployedRevision || !strings.Contains(s.LiveImage, sha[:12]) {
		settleCheckout(ctx, dir)
	}
	return dir, sha, nil
}

// settleCheckout takes out of .git what differs between two clones of the
// same commit: file times in the index and the log of the clone itself. A
// build copies the whole folder, so with them every layer after the copy is
// built again even when nothing changed. Git works in it as before.
func settleCheckout(ctx context.Context, dir string) {
	if _, err := output(ctx, dir, nil, "git", "read-tree", "HEAD"); err != nil {
		return // the build only loses its cache
	}
	_ = os.RemoveAll(filepath.Join(dir, ".git", "logs"))
	_ = os.Remove(filepath.Join(dir, ".git", "FETCH_HEAD"))
}

// cleanSource removes older checkouts of a service, keeping the newest.
func (e *Engine) cleanSource(s store.Service, keep string) {
	base := filepath.Join(e.cfg.DataDir, "src", s.ID)
	entries, _ := os.ReadDir(base)
	for _, en := range entries {
		if en.Name() != keep {
			_ = os.RemoveAll(filepath.Join(base, en.Name()))
		}
	}
}

// buildImage runs a BuildKit build. Build args and secrets reach docker
// through the environment, never the command line.
func (e *Engine) buildImage(ctx context.Context, rep *ops.Reporter, dir, tag string, b *spec.Build, lbls map[string]string) error {
	args := []string{"build", "--progress", "plain", "-f", filepath.Join(dir, filepath.FromSlash(b.Dockerfile)), "-t", tag}
	env := []string{"DOCKER_BUILDKIT=1"}
	if b.Target != "" {
		args = append(args, "--target", b.Target)
	}
	if NoCache(ctx) {
		args = append(args, "--no-cache", "--pull")
	}
	for _, k := range sortedKeys(b.Args) {
		args = append(args, "--build-arg", k) // value comes from env
		env = append(env, k+"="+b.Args[k])
	}
	for i, k := range sortedKeys(b.Secrets) {
		v := fmt.Sprintf("PASSIFY_BUILD_SECRET_%d", i)
		args = append(args, "--secret", "id="+k+",env="+v)
		env = append(env, v+"="+b.Secrets[k])
	}
	for _, k := range sortedKeys(lbls) {
		args = append(args, "--label", k+"="+lbls[k])
	}
	args = append(args, filepath.Join(dir, filepath.FromSlash(b.Context)))
	w := rep.Writer()
	defer w.Flush()
	return e.runDocker(ctx, w, dir, env, args...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

type noCacheKey struct{}

// WithNoCache marks a deploy as a rebuild: images are built from scratch,
// with fresh base images, instead of reusing cached layers.
func WithNoCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, noCacheKey{}, true)
}

// NoCache reports whether ctx belongs to a rebuild.
func NoCache(ctx context.Context) bool { v, _ := ctx.Value(noCacheKey{}).(bool); return v }

type reuseKey struct{}

// WithReuse makes a deploy run image (or serve a static site's earlier
// build) instead of fetching and building: an instant rollback.
func WithReuse(ctx context.Context, image string) context.Context {
	return context.WithValue(ctx, reuseKey{}, image)
}

// Reuse is the image WithReuse set, or "".
func Reuse(ctx context.Context) string { v, _ := ctx.Value(reuseKey{}).(string); return v }

// ReuseSteps are the steps of a deploy that reuses an earlier build.
func ReuseSteps(sp *spec.Service) []string {
	steps := DeploySteps(sp)
	out := []string{}
	for _, s := range steps {
		switch s {
		case "Fetch source", "Build image", "Build site", "Publish files", "Pull image":
			continue
		}
		out = append(out, s)
	}
	return out
}
