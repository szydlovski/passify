package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
)

// Railpack (github.com/railwayapp/railpack) turns a repository without a
// Dockerfile into an image: `railpack prepare` detects the language and
// writes a build plan, and Railpack's BuildKit frontend builds that plan
// with the docker build Passify already uses. Both come from one pinned
// image, so the server needs nothing installed and plan and frontend
// always match.
const (
	RailpackVersion = "v0.46.1"
	RailpackImage   = "ghcr.io/railwayapp/railpack-frontend:" + RailpackVersion

	// LabelBuilder marks images Railpack built: they listen on $PORT.
	LabelBuilder = "dev.passify.builder"
)

// railpackInfo is the part of `railpack prepare --info-out` Passify reads.
type railpackInfo struct {
	Success           bool              `json:"success"`
	DetectedProviders []string          `json:"detectedProviders"`
	Metadata          map[string]string `json:"metadata"`
}

// StaticDir is where the final image serves a static site from, when
// Railpack recognised one (a plain site or a Vite/Astro/CRA/... build).
func (i railpackInfo) StaticDir() string { return i.Metadata["staticOutputDir"] }

// OnlyFiles reports a site that needs no build at all: Railpack's
// staticfile provider only installs a web server, which Passify has.
func (i railpackInfo) OnlyFiles() bool {
	return len(i.DetectedProviders) == 1 && i.DetectedProviders[0] == "staticfile"
}

// resolveBuilder picks the builder for a checkout: the spec's choice, else
// the Dockerfile when there is one, else Railpack.
func resolveBuilder(dir string, b *spec.Build) string {
	if b == nil {
		b = &spec.Build{Dockerfile: "Dockerfile", Context: "."}
	}
	if b.Builder != spec.BuilderAuto {
		return b.Builder
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(b.Dockerfile))); err == nil {
		return spec.BuilderDockerfile
	}
	return spec.BuilderRailpack
}

// buildEnv is what a Railpack build sees: the service's variables (as on
// Railway, so frameworks can inline public ones), build arguments and
// build secrets. Values reach commands as BuildKit secrets, never layers.
func buildEnv(sp *spec.Service, extra map[string]string) map[string]string {
	env := map[string]string{}
	for k, v := range sp.Env {
		env[k] = v
	}
	if sp.Build != nil {
		for k, v := range sp.Build.Args {
			env[k] = v
		}
		for k, v := range sp.Build.Secrets {
			env[k] = v
		}
	}
	for k, v := range extra {
		env[k] = v
	}
	for _, k := range []string{"PATH", "HOME", "HOSTNAME", "PWD", "SHELL", "USER"} {
		delete(env, k) // would break the build's own tools
	}
	return env
}

// envFile renders variables for docker run --env-file. That format has
// no multi-line values; those only need their names at plan time.
func envFile(env map[string]string) []byte {
	var b strings.Builder
	for _, k := range sortedKeys(env) {
		v := env[k]
		if strings.ContainsAny(v, "\r\n") {
			v = "1"
		}
		b.WriteString(k + "=" + v + "\n")
	}
	return []byte(b.String())
}

// ensureRailpack pulls the Railpack image once.
func (e *Engine) ensureRailpack(ctx context.Context, rep *ops.Reporter) error {
	if e.imageExists(ctx, RailpackImage) {
		return nil
	}
	rep.Logf("pulling Railpack %s", RailpackVersion)
	if err := e.pull(ctx, RailpackImage, io.Discard); err != nil {
		return fmt.Errorf("pull Railpack: %w", err)
	}
	return nil
}

// railpackPrepare plans the build of appDir into work/plan.json.
func (e *Engine) railpackPrepare(ctx context.Context, rep *ops.Reporter, appDir, work string, sp *spec.Service, env map[string]string) (railpackInfo, error) {
	var info railpackInfo
	if err := e.ensureRailpack(ctx, rep); err != nil {
		return info, err
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return info, err
	}
	ef := filepath.Join(work, "build.env")
	if err := os.WriteFile(ef, envFile(env), 0o600); err != nil {
		return info, err
	}
	defer os.Remove(ef)
	args := []string{"run", "--rm", "--entrypoint", "/railpack", "--env-file", ef,
		"-v", appDir + ":/app:ro", "-v", work + ":/out",
		RailpackImage, "prepare", "/app", "--plan-out", "/out/plan.json", "--info-out", "/out/info.json"}
	for _, k := range sortedKeys(env) {
		args = append(args, "--env", k) // a bare name takes the value from the container's env
	}
	if b := sp.Build; b != nil {
		if b.Command != "" {
			args = append(args, "--build-cmd", b.Command)
		}
		if b.Start != "" {
			args = append(args, "--start-cmd", b.Start)
		}
	}
	rep.Logf("railpack prepare (%s)", RailpackVersion)
	for attempt := 0; ; attempt++ {
		w := rep.Writer()
		err := run(ctx, w, "", nil, "docker", args...)
		w.Flush()
		var ee *exec.ExitError
		if err != nil && errors.As(err, &ee) && ee.ExitCode() == 75 && attempt < 2 {
			rep.Logf("temporary failure, retrying")
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(work, "info.json"))
		if rerr == nil {
			_ = json.Unmarshal(raw, &info)
		}
		if err != nil || !info.Success {
			return info, errors.New("Railpack could not plan a build for this app (see above); add a Dockerfile or set build and start commands")
		}
		return info, nil
	}
}

// railpackBuild builds the plan with Railpack's BuildKit frontend.
// hashed is the part of env whose changes rebuild layers.
func (e *Engine) railpackBuild(ctx context.Context, rep *ops.Reporter, appDir, work, tag, cacheKey string, env, hashed, lbls map[string]string) error {
	plan := filepath.Join(work, "plan.json")
	raw, err := os.ReadFile(plan)
	if err != nil {
		return err
	}
	own := raw
	if next, secrets, ok := steadyPlan(own, env); ok {
		own, env = next, secrets
	}
	if !e.canMerge(ctx) {
		if next, ok := unmergedPlan(own); ok {
			own = next
		}
	}
	if !bytes.Equal(own, raw) {
		// Beside Railpack's own, which belongs to its container's root: a
		// Passify that doesn't run as root can read that, not change it.
		plan = filepath.Join(work, "steady.json")
		if err := os.WriteFile(plan, own, 0o600); err != nil {
			return err
		}
	}
	args := []string{"build", "--progress", "plain",
		"--build-arg", "BUILDKIT_SYNTAX=" + RailpackImage,
		"--build-arg", "cache-key=" + cacheKey,
		"--build-arg", "secrets-hash=" + secretsHash(hashed),
		"-f", plan, "-t", tag}
	if NoCache(ctx) {
		args = append(args, "--no-cache")
	}
	penv := []string{"DOCKER_BUILDKIT=1"}
	for i, k := range sortedKeys(env) {
		v := fmt.Sprintf("PASSIFY_BUILD_SECRET_%d", i)
		args = append(args, "--secret", "id="+k+",env="+v)
		penv = append(penv, v+"="+env[k])
	}
	for _, k := range sortedKeys(lbls) {
		args = append(args, "--label", k+"="+lbls[k])
	}
	args = append(args, appDir)
	w := rep.Writer()
	defer w.Flush()
	if err := e.runDocker(ctx, w, appDir, penv, args...); err != nil {
		return err
	}
	// Railpack's frontend ignores --label: stamp them in a one-line build.
	stamp := []string{"build", "--progress", "quiet", "-t", tag}
	for _, k := range sortedKeys(lbls) {
		stamp = append(stamp, "--label", k+"="+lbls[k])
	}
	stamp = append(stamp, "-")
	return runStdin(ctx, w, "FROM "+tag+"\n", "docker", stamp...)
}

// buildEnvSecret carries every variable of a build in one secret.
const buildEnvSecret = "PASSIFY_BUILD_ENV"

// withBuildEnv starts a command with the variables in buildEnvSecret. The
// command follows as it is: Railpack splits it into words, not a shell.
const withBuildEnv = `sh -c 'eval "$` + buildEnvSecret + `"; unset ` + buildEnvSecret + `; exec "$@"' sh `

var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// shellOwn are names some shells don't let anyone set.
var shellOwn = map[string]bool{"UID": true, "EUID": true, "PPID": true}

// steadyPlan rewrites a build plan so that adding, removing or renaming a
// variable doesn't rebuild everything. Railpack gives each command every
// variable as a secret of its own, and BuildKit's cache looks at the names of
// a command's secrets, never at their values: one more variable and every
// layer is new, down to installing the language and the packages. Here each
// command gets the same single secret with all of them inside. The secrets a
// step names itself, such as an install step's NPM_TOKEN, stay as they were,
// because Railpack reruns the step when their values change.
//
// It returns the plan and the secrets it needs. ok is false when the plan
// isn't as expected or the variables are too many for one: build as before.
func steadyPlan(raw []byte, env map[string]string) (plan []byte, secrets map[string]string, ok bool) {
	var p map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&p) != nil {
		return nil, nil, false
	}
	names, _ := p["secrets"].([]any)
	steps, _ := p["steps"].([]any)
	if len(names) == 0 || len(steps) == 0 {
		return nil, nil, false
	}
	var all strings.Builder
	secrets = map[string]string{}
	for _, n := range names {
		k, _ := n.(string)
		v, known := env[k]
		switch {
		case !known: // railpack.json may name one that isn't set
		case !shellName.MatchString(k) || shellOwn[k]:
			return nil, nil, false // a shell can't pass it on
		default:
			all.WriteString("export " + k + "='" + strings.ReplaceAll(v, "'", `'\''`) + "'\n")
		}
	}
	if all.Len() > 100<<10 { // Linux takes 128 KiB in one variable
		return nil, nil, false
	}
	secrets[buildEnvSecret] = all.String()
	for _, s := range steps {
		step, _ := s.(map[string]any)
		// Some languages (Ruby) list the variables their build reads by
		// prefix. The app may read others, so the build counts them all.
		if step["name"] == "build" {
			step["secrets"] = []any{"*"}
		}
		own, _ := step["secrets"].([]any)
		for _, n := range own {
			if k, _ := n.(string); k != "*" {
				if v, known := env[k]; known {
					secrets[k] = v
				}
			}
		}
		cmds, _ := step["commands"].([]any)
		for _, c := range cmds {
			cmd, _ := c.(map[string]any)
			line, isExec := cmd["cmd"].(string)
			if !isExec {
				continue
			}
			if name, _ := cmd["customName"].(string); name == "" {
				cmd["customName"] = line // what the build log shows
			}
			cmd["cmd"] = withBuildEnv + line
		}
	}
	p["secrets"] = sortedKeys(secrets)
	plan, err := json.Marshal(p)
	return plan, secrets, err == nil
}

// canMerge reports whether this Docker's builds can merge layers: only with
// the containerd image store. A Docker that was installed before version 29
// and updated since still has the older one.
func (e *Engine) canMerge(ctx context.Context) bool {
	res, err := e.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return true
	}
	return mergesLayers(res.Info.DriverStatus)
}

func mergesLayers(status [][2]string) bool {
	for _, s := range status {
		if s[0] == "driver-type" && strings.HasPrefix(s[1], "io.containerd.snapshotter") {
			return true
		}
	}
	return false
}

// noFiles matches nothing in any image.
const noFiles = "/.passify-no-such-file-*"

// unmergedPlan makes Railpack copy files from step to step instead of merging
// layers. It has no setting for that, but it copies when two inputs overlap:
// each list of inputs gets two that are the same and bring no files.
func unmergedPlan(raw []byte) ([]byte, bool) {
	var p map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&p) != nil {
		return nil, false
	}
	overlap := func(of map[string]any) {
		inputs, _ := of["inputs"].([]any)
		if len(inputs) == 0 {
			return
		}
		last, _ := inputs[len(inputs)-1].(map[string]any)
		none := map[string]any{"include": []any{noFiles}}
		for _, k := range []string{"step", "image"} {
			if v, ok := last[k]; ok {
				none[k] = v
			}
		}
		if len(none) == 1 {
			return // the app's own files, which Railpack never merges
		}
		of["inputs"] = append(inputs, none, none)
	}
	steps, _ := p["steps"].([]any)
	for _, s := range steps {
		step, _ := s.(map[string]any)
		if inputs, _ := step["inputs"].([]any); len(inputs) > 1 {
			overlap(step)
		}
	}
	if deploy, ok := p["deploy"].(map[string]any); ok {
		overlap(deploy) // on top of its base
	}
	plan, err := json.Marshal(p)
	return plan, err == nil
}

// runStdin runs a command with input on stdin, output to w.
func runStdin(ctx context.Context, w io.Writer, input, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = append(os.Environ(), "DOCKER_BUILDKIT=1")
	return cmd.Run()
}

// hashedEnv is what invalidates an app's Railpack layers: build args,
// build secrets, Railpack's own settings and variables frameworks inline
// into the bundle. Other runtime variables reach the build too, but
// changing their values only restarts the app on its cached build.
func hashedEnv(sp *spec.Service, env map[string]string) map[string]string {
	if sp.Kind == spec.KindStatic {
		return env // a site is all build output
	}
	out := map[string]string{}
	keep := map[string]bool{}
	if sp.Build != nil {
		for k := range sp.Build.Args {
			keep[k] = true
		}
		for k := range sp.Build.Secrets {
			keep[k] = true
		}
	}
	for k, v := range env {
		if keep[k] || inlinedVar(k) {
			out[k] = v
		} else {
			// A new variable may be one the app's build was waiting for, so
			// its name counts: the app is built again, its packages stay.
			out[k] = ""
		}
	}
	return out
}

func inlinedVar(k string) bool {
	for _, p := range []string{"RAILPACK_", "NIXPACKS_", "NEXT_PUBLIC_", "VITE_", "PUBLIC_", "REACT_APP_", "NUXT_PUBLIC_", "EXPO_PUBLIC_", "GATSBY_", "GO_VERSION",
		// What package managers read; Railpack installs again when one that
		// the app's manager uses has a new value.
		"NODE", "NPM", "BUN", "PNPM", "YARN", "CI", "PIP", "UV", "PDM", "POETRY", "PYTHON", "BUNDLE", "GEM", "RUBY", "COMPOSER", "PHP", "MIX", "ERL", "ELIXIR", "OTP"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// secretsHash changes when any build variable does, so layers that read
// them are rebuilt; the values themselves never leave the build.
func secretsHash(env map[string]string) string {
	h := sha256.New()
	for _, k := range sortedKeys(env) {
		fmt.Fprintf(h, "%s=%s\x00", k, env[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// buildApp builds an app's image from a checkout with the right builder.
func (e *Engine) buildApp(ctx context.Context, rep *ops.Reporter, dir, tag string, sp *spec.Service, lbls map[string]string, cacheKey string) error {
	b := sp.Build
	if resolveBuilder(dir, b) == spec.BuilderDockerfile {
		if b.Builder == spec.BuilderAuto {
			rep.Logf("building with %s", b.Dockerfile)
		}
		return e.buildImage(ctx, rep, dir, tag, b, lbls)
	}
	if b.Builder == spec.BuilderAuto {
		rep.Logf("no %s: building with Railpack", b.Dockerfile)
	}
	appDir := filepath.Join(dir, filepath.FromSlash(b.Context))
	work := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".railpack")
	defer os.RemoveAll(work)
	env := buildEnv(sp, nil)
	if _, err := e.railpackPrepare(ctx, rep, appDir, work, sp, env); err != nil {
		return err
	}
	l := map[string]string{LabelBuilder: spec.BuilderRailpack}
	for k, v := range lbls {
		l[k] = v
	}
	return e.railpackBuild(ctx, rep, appDir, work, tag, cacheKey, env, hashedEnv(sp, env), l)
}
