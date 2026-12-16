package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/store"
)

// Logins for private image registries: one per registry host, used wherever
// Passify pulls (an image, a Dockerfile's base image, a compose stack). For
// ghcr.io the GitHub connection already works for the images it can see; a
// login saved here goes first.

const keyRegistries = "registries"

// DockerHub is how Docker names its own registry in image references.
const DockerHub = "docker.io"

// Registry is one saved login. Password never leaves the server.
type Registry struct {
	Host      string    `json:"host"`
	Username  string    `json:"username"`
	Password  string    `json:"password,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

var registryHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

// RegistryHost cleans up what someone typed as a registry: "" when it
// isn't one. Docker Hub has many names and one login.
func RegistryHost(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.TrimPrefix(strings.TrimPrefix(v, "https://"), "http://")
	v, _, _ = strings.Cut(v, "/")
	switch v {
	case "docker.io", "index.docker.io", "registry-1.docker.io", "hub.docker.com", "registry.hub.docker.com":
		return DockerHub
	}
	if !registryHostRe.MatchString(v) {
		return ""
	}
	return v
}

// ImageRegistry is the registry host an image reference names.
func ImageRegistry(ref string) string {
	first, _, ok := strings.Cut(ref, "/")
	if !ok || !strings.ContainsAny(first, ".:") && first != "localhost" {
		return DockerHub
	}
	return RegistryHost(first)
}

// ImageRepository is an image reference without its tag and digest, as
// Docker reads it: "nginx:1" and "docker.io/library/nginx" are the same.
func ImageRepository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	host := ImageRegistry(ref)
	if first, rest, ok := strings.Cut(ref, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		ref = rest
	}
	if host == DockerHub && !strings.Contains(ref, "/") {
		ref = "library/" + ref
	}
	return host + "/" + ref
}

func (e *Engine) registries(ctx context.Context) ([]Registry, error) {
	b, err := e.st.Setting(ctx, keyRegistries)
	if errors.Is(err, store.ErrNotFound) || len(b) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs []Registry
	return rs, json.Unmarshal(b, &rs)
}

// Registries lists the saved logins, without their passwords.
func (e *Engine) Registries(ctx context.Context) ([]Registry, error) {
	rs, err := e.registries(ctx)
	for i := range rs {
		rs[i].Password = ""
	}
	return rs, err
}

// SaveRegistry checks a login with the registry and saves it, replacing
// the one for the same host.
func (e *Engine) SaveRegistry(ctx context.Context, r Registry) error {
	addr := r.Host
	if addr == DockerHub {
		addr = "https://index.docker.io/v1/"
	}
	if _, err := e.Docker().RegistryLogin(ctx, client.RegistryLoginOptions{Username: r.Username, Password: r.Password, ServerAddress: addr}); err != nil {
		return fmt.Errorf("%s refused the login: %w", r.Host, err)
	}
	r.CreatedAt = time.Now().UTC()
	return e.changeRegistries(ctx, func(rs []Registry) []Registry { return append(dropRegistry(rs, r.Host), r) })
}

// RemoveRegistry forgets a login; false when there was none.
func (e *Engine) RemoveRegistry(ctx context.Context, host string) (bool, error) {
	had := false
	err := e.changeRegistries(ctx, func(rs []Registry) []Registry {
		out := dropRegistry(rs, host)
		had = len(out) < len(rs)
		return out
	})
	return had, err
}

func dropRegistry(rs []Registry, host string) []Registry {
	return slices.DeleteFunc(slices.Clone(rs), func(r Registry) bool { return r.Host == host })
}

func (e *Engine) changeRegistries(ctx context.Context, change func([]Registry) []Registry) error {
	e.registryMu.Lock()
	defer e.registryMu.Unlock()
	rs, err := e.registries(ctx)
	if err != nil {
		return err
	}
	rs = change(rs)
	slices.SortFunc(rs, func(a, b Registry) int { return strings.Compare(a.Host, b.Host) })
	b, _ := json.Marshal(rs)
	return e.st.SetSetting(ctx, keyRegistries, b)
}

// registryAuth is the login to pull ref with; ok is false for none.
func (e *Engine) registryAuth(ctx context.Context, ref string) (user, password string, ok bool) {
	host := ImageRegistry(ref)
	rs, err := e.registries(ctx)
	if err != nil {
		e.log.Warn("registry logins", "err", err)
	}
	for _, r := range rs {
		if r.Host == host {
			return r.Username, r.Password, true
		}
	}
	if host == "ghcr.io" {
		owner, _, _ := strings.Cut(strings.TrimPrefix(ref, "ghcr.io/"), "/")
		if tok := e.githubToken(ctx, owner); tok != "" {
			return "x-access-token", tok, true
		}
	}
	return "", "", false
}

// withRegistries gives the docker command line the saved logins: a
// configuration folder for this one command, holding what the usual one
// has plus the logins. images help pick the GitHub token for ghcr.io. The
// returned function removes the folder.
func (e *Engine) withRegistries(ctx context.Context, env []string, images ...string) ([]string, func(), error) {
	none := func() {}
	auths := map[string]string{}
	rs, err := e.registries(ctx)
	if err != nil {
		return env, none, err
	}
	for _, r := range rs {
		auths[r.Host] = r.Username + ":" + r.Password
	}
	for _, img := range images {
		if host := ImageRegistry(img); auths[host] == "" {
			if u, p, ok := e.registryAuth(ctx, img); ok {
				auths[host] = u + ":" + p
			}
		}
	}
	if len(auths) == 0 {
		return env, none, nil
	}
	base := dockerConfigDir(env)
	conf := map[string]any{}
	if b, err := os.ReadFile(filepath.Join(base, "config.json")); err == nil {
		_ = json.Unmarshal(b, &conf)
	}
	have, _ := conf["auths"].(map[string]any)
	if have == nil {
		have = map[string]any{}
	}
	helpers, _ := conf["credHelpers"].(map[string]any)
	if helpers == nil {
		helpers = map[string]any{}
	}
	for host, login := range auths {
		if host == DockerHub {
			host = "https://index.docker.io/v1/"
		}
		have[host] = map[string]any{"auth": base64.StdEncoding.EncodeToString([]byte(login))}
		if conf["credsStore"] != nil || helpers[host] != nil {
			helpers[host] = "" // read this one from the file
		}
	}
	conf["auths"] = have
	if len(helpers) > 0 {
		conf["credHelpers"] = helpers
	}
	root, err := e.workDir("docker-login")
	if err != nil {
		return env, none, err
	}
	dir, err := os.MkdirTemp(root, "")
	if err != nil {
		return env, none, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	// Plugins, builders and contexts stay where they are.
	if base != "" {
		entries, _ := os.ReadDir(base)
		for _, en := range entries {
			if en.Name() != "config.json" {
				_ = os.Symlink(filepath.Join(base, en.Name()), filepath.Join(dir, en.Name()))
			}
		}
	}
	b, _ := json.Marshal(conf)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		cleanup()
		return env, none, err
	}
	return append(slices.Clone(env), "DOCKER_CONFIG="+dir), cleanup, nil
}

// dockerConfigDir is where the docker command line would read its
// configuration with env on top of passifyd's own environment.
func dockerConfigDir(env []string) string {
	dir := os.Getenv("DOCKER_CONFIG")
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "DOCKER_CONFIG="); ok {
			dir = v
		}
	}
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".docker")
		}
	}
	if abs, err := filepath.Abs(dir); err == nil && dir != "" {
		return abs
	}
	return dir
}

// runDocker is run for the docker command line with the registry logins.
func (e *Engine) runDocker(ctx context.Context, w io.Writer, dir string, env []string, args ...string) error {
	env, done, err := e.withRegistries(ctx, env)
	if err != nil {
		return err
	}
	defer done()
	return run(ctx, w, dir, env, "docker", args...)
}

type mustPullKey struct{}

// WithMustPull makes a deploy fail when the image can't be pulled, even if
// the server has a copy: a CI deploy names an image it just pushed.
func WithMustPull(ctx context.Context) context.Context {
	return context.WithValue(ctx, mustPullKey{}, true)
}

// keepLocal says whether a deploy may run the server's own copy of an
// image it couldn't pull. A registry that can't be reached is no reason to
// fail; one that refuses a login Passify has would otherwise leave an old
// version running behind a deploy that says it succeeded.
func (e *Engine) keepLocal(ctx context.Context, image string, pullErr error) bool {
	if must, _ := ctx.Value(mustPullKey{}).(bool); must {
		return false
	}
	if _, _, ok := e.registryAuth(ctx, image); !ok {
		return true
	}
	msg := strings.ToLower(pullErr.Error())
	return !slices.ContainsFunc([]string{"denied", "unauthorized", "forbidden", "not found", "manifest unknown"}, func(s string) bool {
		return strings.Contains(msg, s)
	})
}
