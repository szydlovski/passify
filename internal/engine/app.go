package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// DeploySteps lists the steps a deploy of sp will report, so the UI can
// show the whole plan before the first one starts.
func DeploySteps(sp *spec.Service) []string {
	steps := deploySteps(sp)
	if sp.PreDeploy != "" {
		// After the image is ready, before anything stops.
		for i, st := range steps {
			if st == "Build image" || st == "Pull image" {
				steps = append(steps[:i+1], append([]string{"Pre-deploy command"}, steps[i+1:]...)...)
				break
			}
		}
	}
	return steps
}

func deploySteps(sp *spec.Service) []string {
	switch {
	case sp.IsSharedBucket():
		return []string{"Prepare shared server", "Create bucket", "Connect environment"}
	case sp.IsShared():
		return []string{"Prepare shared server", "Create database", "Connect environment"}
	case sp.Kind == spec.KindStatic && sp.Server != "":
		return []string{"Fetch source", "Build site", "Publish files", "Package site", "Ship image", "Start new container", "Health check", "Switch traffic", "Retire old container"}
	case sp.Kind == spec.KindStatic:
		return []string{"Fetch source", "Build site", "Publish files", "Switch traffic"}
	case sp.Kind == spec.KindBucket:
		return []string{"Pull image", "Stop old container", "Start new container", "Health check", "Set up bucket", "Switch traffic", "Remove old container"}
	case sp.Kind == spec.KindCompose:
		s := []string{"Compose up", "Switch traffic"}
		if sp.Git != nil {
			s = append([]string{"Fetch source"}, s...)
		}
		return s
	case sp.Kind == spec.KindDatabase && sp.Database != nil && len(sp.Database.Databases) > 0:
		return []string{"Pull image", "Stop old container", "Start new container", "Health check", "Create databases", "Switch traffic", "Remove old container"}
	case sp.Stateful():
		return []string{"Pull image", "Stop old container", "Start new container", "Health check", "Switch traffic", "Remove old container"}
	case sp.Git != nil:
		return []string{"Fetch source", "Build image", "Start new container", "Health check", "Switch traffic", "Retire old container"}
	default:
		return []string{"Pull image", "Start new container", "Health check", "Switch traffic", "Retire old container"}
	}
}

// Deploy converges a service to sp at revision rev, on the server the
// spec names: images are built on the main server and, for another
// server, carried there through the registry.
func (e *Engine) Deploy(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) error {
	e = e.main
	if err := e.movePending(ctx, s.ID); err != nil {
		return err
	}
	sp, err := e.resolved(ctx, s.EnvID, sp)
	if err != nil {
		return err
	}
	if sp.Kind == spec.KindCompose {
		return e.deployCompose(ctx, rep, s, sp, rev)
	}
	if sp.Kind == spec.KindStatic {
		return e.deployStatic(ctx, rep, s, sp, rev)
	}
	if sp.IsSharedBucket() {
		return e.deploySharedBucket(ctx, rep, s, sp, rev)
	}
	if sp.IsShared() {
		return e.deployShared(ctx, rep, s, sp, rev)
	}
	target, err := e.ServerID(ctx, sp.Server)
	if err != nil {
		return err
	}
	x, err := e.on(ctx, target)
	if err != nil {
		return err
	}
	if x.Remote() {
		rep.Logf("deploying on server %s", sp.Server)
	}
	return x.deploy(ctx, rep, s, sp, rev)
}

func (x *Engine) deploy(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) (err error) {
	e := x.main // builds, routes and files stay on the main server
	if err := x.sameData(ctx, s, sp); err != nil {
		return err
	}
	if err := x.comingBack(ctx, rep, s); err != nil {
		return err
	}
	if ctx, err = x.withCLI(ctx); err != nil {
		return err
	}
	if err := x.ensureNetwork(ctx, envNetwork(s.EnvID)); err != nil {
		return err
	}

	// 1. Image.
	var image string
	switch {
	case Reuse(ctx) != "":
		image = Reuse(ctx)
		if strings.Contains(image, ":site-") {
			rep.Logf("using %s", image) // a static site's file server
		} else {
			rep.Logf("using %s, built for an earlier revision", image)
		}
		if x.Remote() || strings.HasPrefix(image, mesh.Registry+"/") {
			if x.Remote() {
				rep.Step("Ship image")
			}
			if image, err = x.ship(ctx, rep, image); err != nil {
				return err
			}
		}
	case sp.Git != nil:
		rep.Step("Fetch source")
		dir, sha, err := e.fetchSource(ctx, rep, s, sp.Git)
		if err != nil {
			return err
		}
		rep.Step("Build image")
		image = fmt.Sprintf("%s:%s-r%d", imageRepo(s), sha[:12], rev)
		if err := e.buildApp(ctx, rep, dir, image, sp, labels(s, rev), s.ID); err != nil {
			return err
		}
		e.cleanSource(s, rep.OpID())
		if x.Remote() {
			rep.Step("Ship image")
			if image, err = x.ship(ctx, rep, image); err != nil {
				return err
			}
		}
	default:
		rep.Step("Pull image")
		image = sp.Image
		if sp.Kind == spec.KindDatabase {
			image = sp.Database.Image()
		}
		if sp.Kind == spec.KindBucket {
			image = sp.Bucket.Image()
		}
		if x.Remote() && (strings.HasPrefix(image, "passify/") || strings.HasPrefix(image, mesh.Registry+"/")) {
			// An image built here earlier: through the registry.
			if image, err = x.ship(ctx, rep, image); err != nil {
				return err
			}
			break
		}
		if ctx.Value(otherDataKey{}) != nil && x.imageExists(ctx, image) {
			break // fetched while the service still ran
		}
		w := rep.Writer()
		var out io.Writer = w
		if sp.Kind == spec.KindBucket {
			// Which S3 server stands behind a bucket is Passify's business.
			out = io.Discard
			rep.Logf("fetching the storage server")
		}
		err := x.pull(ctx, image, out)
		w.Flush()
		if err != nil && sp.Kind == spec.KindBucket {
			err = errors.New(strings.ReplaceAll(err.Error(), image, "the storage server"))
		}
		if err != nil {
			if !x.imageExists(ctx, image) || !x.keepLocal(ctx, image, err) {
				return err
			}
			rep.Logf("pull failed, using the local copy: %v", err)
		}
	}

	// Railpack images listen on $PORT, like on Railway.
	if _, ok := sp.Env["PORT"]; !ok && len(sp.Served()) > 0 &&
		(x.builtBy(ctx, image) == spec.BuilderRailpack || (sp.Git != nil && sp.Build != nil && sp.Build.Builder == spec.BuilderRailpack)) {
		if sp.Env == nil {
			sp.Env = map[string]string{}
		}
		sp.Env["PORT"] = strconv.Itoa(sp.Served()[0].Port)
		rep.Logf("PORT=%d (the domain's port)", sp.Served()[0].Port)
	}

	if sp.Kind == spec.KindBucket {
		sp.Files = append(append([]spec.File{}, sp.Files...), spec.File{Target: "/etc/garage.toml", Content: garageConfig(sp.Bucket), Mode: "0400"})
	}

	// Other servers reach the service at its own address in the mesh.
	if x.meshActive(ctx) {
		had := x.meshAddrs(ctx)[s.ID]
		addr, aerr := x.ensureMeshAddr(ctx, s.ID, x.servicePorts(ctx, sp, image))
		if aerr != nil {
			return aerr
		}
		rep.Logf("mesh address %s", addr)
		if had.Addr != addr {
			defer func() {
				if err != nil {
					x.addrBack(context.WithoutCancel(ctx), s.ID, had)
				}
			}()
		}
		// Its containers may only call what the policy lets them: make
		// sure the policy knows the service before they start.
		x.SyncMesh(ctx)
		if had.Addr != addr {
			names := x.staleCallers(ctx, s, time.Now())
			if had.Addr != "" { // it had another address before
				apps, stacks := e.callersOf(ctx, s)
				names = append(apps, stacks...)
			}
			if len(names) > 0 && ctx.Value(otherDataKey{}) == nil {
				rep.Logf("%s now runs on another server than %s: redeploy them if they call it by name", s.Name, strings.Join(names, ", "))
			}
		}
	}

	if err := x.checkExternal(ctx, s, sp); err != nil {
		return err
	}

	// Migrations and the like, while the old version still serves.
	if sp.PreDeploy != "" {
		rep.Step("Pre-deploy command")
		if err := x.oneOff(ctx, rep, s, sp, rev, image, "pre-deploy", sp.PreDeploy, 30*time.Minute); err != nil {
			return fmt.Errorf("pre-deploy command: %w; the previous version keeps running", err)
		}
	}

	// The old container: on this server, or on the one the service moves from.
	old := e.Live(s.ID)
	var from *Engine // the server the service moves away from
	var fromErr error
	fromID := e.Placement(s.ID)
	if prev := fromID; prev != x.server {
		// Not known to run there (its server was away when Passify started)
		// is no proof that it doesn't.
		if old != "" || prev != "" {
			if from, err = e.on(ctx, prev); err != nil {
				from, fromErr = nil, err
			}
		}
		old = ""
	}
	if old != "" {
		if _, err := x.docker.ContainerInspect(ctx, old, client.ContainerInspectOptions{}); err != nil {
			old = "" // gone behind our back
		}
	}

	// 2. Stateful services can't overlap: stop the old one, but keep it
	// so it can come straight back if the new one fails.
	if sp.Stateful() && old != "" {
		rep.Step("Stop old container")
		if err := x.stop(ctx, rep, old, sp.Grace()); err != nil {
			return x.recover(ctx, rep, s, sp, old, "", err)
		}
	}

	// 3. New container.
	rep.Step("Start new container")
	name, err := x.createContainer(ctx, rep, s, sp, rev, image)
	if err != nil {
		return x.recover(ctx, rep, s, sp, old, name, err)
	}
	rep.Logf("container %s", name)

	// 4. Health.
	rep.Step("Health check")
	if err := x.waitHealthy(ctx, rep, name, sp); err != nil {
		x.tailLogs(ctx, rep, name, 40)
		return x.recover(ctx, rep, s, sp, old, name, err)
	}

	// Extra databases and their owners.
	if sp.Kind == spec.KindDatabase && len(sp.Database.Databases) > 0 {
		rep.Step("Create databases")
		if err := x.ensureDatabases(ctx, rep, name, sp.Database); err != nil {
			x.tailLogs(ctx, rep, name, 20)
			return x.recover(ctx, rep, s, sp, old, name, err)
		}
	}

	if sp.Kind == spec.KindBucket {
		rep.Step("Set up bucket")
		if err := x.setupBucket(ctx, rep, s, name, sp); err != nil {
			x.tailLogs(ctx, rep, name, 20)
			return x.recover(ctx, rep, s, sp, old, name, err)
		}
	}

	// 5. Traffic.
	rep.Step("Switch traffic")
	prevServer, prevLive := e.Placement(s.ID), e.Live(s.ID)
	x.setLive(s.ID, name)
	if err := e.st.MarkDeployed(ctx, s.ID, rev, image); err != nil {
		e.setPlaced(s.ID, prevServer)
		e.setLive(s.ID, prevLive)
		return x.recover(ctx, rep, s, sp, old, name, err)
	}
	if prevServer != x.server {
		e.backOnKept(ctx, s.ID, x.server)
	}
	_ = e.st.SetOpImage(ctx, rep.OpID(), image)
	if err := e.SyncRoutesLogged(ctx, rep, s.ID); err != nil {
		// Containers are fine; routes will be retried by the next sync.
		rep.Logf("warning: proxy update failed: %v", err)
	} else if n := len(sp.Domains); n > 0 {
		rep.Logf("routing %d domain(s) to %s", n, name)
	}

	// 6. Retire everything else.
	if sp.Stateful() {
		rep.Step("Remove old container")
	} else {
		rep.Step("Retire old container")
		if old != "" || from != nil {
			drain := e.cfg.Drain
			if drain <= 0 {
				drain = 2 * time.Second
			}
			time.Sleep(drain) // let in-flight requests drain
		}
	}
	if from != nil {
		rep.Logf("removing the service from %s", serverLabel(from.serverName(ctx)))
		fromErr = from.removeOthers(ctx, rep, s.ID, "", sp.Grace())
	}
	if fromErr != nil {
		e.retired(ctx, rep, s, sp, fromID, fromErr)
	}
	if err := x.removeOthers(ctx, rep, s.ID, name, sp.Grace()); err != nil {
		// The new one serves already; the next deploy tries again.
		rep.Logf("warning: an old container is still there: %v", err)
		x.settleLater(context.WithoutCancel(ctx), rep, s, sp)
	}
	e.pruneFiles(s.ID, rev)
	return nil
}

// recover undoes a failed deploy: removes the new container and, for a
// stateful service, starts the old one again. What the server didn't answer
// for is written down, and put right when it does.
func (e *Engine) recover(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, old, failed string, cause error) error {
	bg := context.WithoutCancel(ctx)
	unsure := false
	if failed != "" {
		if _, err := e.docker.ContainerRemove(bg, failed, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			rep.Logf("could not remove the new container %s: %v", failed, err)
			unsure = true
		}
	}
	if ctx.Value(otherDataKey{}) != nil {
		return cause // the upgrade or the move puts it right
	}
	if old != "" {
		if sp.Stateful() {
			if err := e.startOnly(bg, rep, s.ID, old, sp.Grace()); err != nil {
				rep.Logf("could not restart the previous container %s: %v", old, err)
				unsure = true
			} else {
				rep.Logf("previous container %s is running again", old)
			}
		} else {
			rep.Logf("previous container %s kept serving traffic", old)
		}
	}
	if unsure {
		e.settleLater(bg, rep, s, sp)
	}
	return cause
}

func (e *Engine) createContainer(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int, image string) (string, error) {
	cfg, hc, err := e.containerConfig(s, sp, rev, image)
	if err != nil {
		return "", err
	}
	if sp.Kind == spec.KindBucket {
		cfg.Cmd = nil // the image runs the server
	}
	e.oldHealth(cfg)
	hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}
	hc.ExtraHosts = append(hc.ExtraHosts, e.extraHosts(ctx, s)...)
	name := slug(s.Project, s.Environment, s.Name) + "-" + suffix()
	// The proxy reaches a routed app on this network too (see edge.go).
	nets := map[string]*network.EndpointSettings{envNetwork(s.EnvID): {Aliases: append([]string{s.Name}, sp.Aliases...)}}
	if ctx.Value(unnamedKey{}) != nil {
		nets[envNetwork(s.EnvID)] = &network.EndpointSettings{}
	}
	for _, n := range sp.Networks {
		nets[n] = &network.EndpointSettings{Aliases: append([]string{}, sp.Aliases...)}
	}
	// From here on the container may exist, also when Docker's answer doesn't
	// arrive: the caller removes it by its name.
	res, err := e.create(ctx, client.ContainerCreateOptions{
		Name:             name,
		Config:           cfg,
		HostConfig:       hc,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: nets},
	})
	if err != nil {
		return name, fmt.Errorf("create container: %w", err)
	}
	if e.Remote() {
		if err := e.copyFiles(ctx, res.ID, sp); err != nil {
			return name, err
		}
	}
	if sp.Stateful() {
		if err := e.onlyOne(ctx, rep, s.ID, name, sp.Grace()); err != nil {
			return name, err
		}
	}
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return name, fmt.Errorf("start container: %w", err)
	}
	return name, nil
}

// create makes a container. Docker may still make one whose request was given
// up on, after the clean-up has looked for it: so a cancelled operation waits
// for the answer, for a while.
func (e *Engine) create(ctx context.Context, opts client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	if err := ctx.Err(); err != nil {
		return client.ContainerCreateResult{}, err
	}
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-bg.Done():
		case <-time.After(30 * time.Second):
			cancel()
		}
	})
	defer stop()
	return e.docker.ContainerCreate(bg, opts)
}

// containerConfig is what every container of a service shares: image,
// variables, files, volumes, limits. The caller adds the rest.
func (e *Engine) containerConfig(s store.Service, sp *spec.Service, rev int, image string) (*container.Config, *container.HostConfig, error) {
	env := make(map[string]string, len(sp.Env)+3)
	for k, v := range sp.Env {
		env[k] = v
	}
	grace := sp.Grace()
	// Docker's own stops (restart, daemon shutdown) wait as long as ours.
	cfg := &container.Config{Image: image, Labels: containerLabels(s, rev), Cmd: sp.Command, StopTimeout: &grace}
	if sp.Kind == spec.KindDatabase && sp.Database != nil {
		dbContainer(sp.Database, env, cfg)
	}
	for _, k := range sortedKeys(env) {
		cfg.Env = append(cfg.Env, k+"="+env[k])
	}

	var mounts []mount.Mount
	if !e.Remote() { // on another server they are copied in (copyFiles)
		files, err := e.writeFiles(s, sp, rev)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range files {
			mounts = append(mounts, bindMount(f.host, f.target, true))
		}
	}
	for _, v := range sp.Volumes {
		if dv := dockerVolume(s.ID, v); dv != "" {
			mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: dv, Target: v.Target, ReadOnly: v.ReadOnly})
		} else {
			mounts = append(mounts, bindMount(v.Source, v.Target, v.ReadOnly))
		}
	}
	hc := &container.HostConfig{Mounts: mounts, LogConfig: logConfig(), Resources: resources(sp.Limits)}
	if sp.Init {
		init := true
		hc.Init = &init
	}
	return cfg, hc, nil
}

// resources turns limits into Docker's. Swap is capped at the memory
// limit, so a limit means what it says.
func resources(l *spec.Limits) container.Resources {
	var r container.Resources
	if l == nil {
		return r
	}
	if l.CPUs > 0 {
		r.NanoCPUs = int64(l.CPUs * 1e9)
	}
	if l.Memory > 0 {
		r.Memory = int64(l.Memory) << 20
		r.MemorySwap = r.Memory
	}
	return r
}

// suffix makes container names unique: 5 lowercase letters/digits.
func suffix() string {
	return strings.TrimPrefix(store.NewID("x"), "x_")[:5]
}

// volumeName keeps volumes tied to the service id, so renaming a service
// never orphans its data.
func volumeName(serviceID, name string) string { return "pfy_" + serviceID + "_" + name }

// dockerVolume is the Docker volume behind a spec's volume, "" for a bind
// mount. An external volume keeps its own name.
func dockerVolume(serviceID string, v spec.Volume) string {
	switch {
	case v.External != "":
		return v.External
	case v.Name != "":
		return volumeName(serviceID, v.Name)
	}
	return ""
}

// waitHealthy decides when a new container may take traffic:
//  1. a Docker HEALTHCHECK (from the image or Passify) must report healthy;
//  2. else an HTTP probe, when the daemon can reach containers directly;
//  3. else the container must stay up, without restarting, for a while.
func (e *Engine) waitHealthy(ctx context.Context, rep *ops.Reporter, name string, sp *spec.Service) error {
	h := sp.Health
	if h == nil {
		h = &spec.Health{}
	}
	timeout := time.Duration(h.Timeout) * time.Second
	if timeout == 0 {
		timeout = 90 * time.Second
	}
	stableFor := time.Duration(h.StableFor) * time.Second
	if stableFor == 0 {
		stableFor = 5 * time.Second
	}
	port := h.Port
	if port == 0 && len(sp.Served()) > 0 {
		port = sp.Served()[0].Port
	}
	probe := h.Path != "" && port > 0 && (e.cfg.ProbeDirect || e.Remote())
	if h.Path != "" && !probe {
		rep.Logf("HTTP probe skipped: the daemon cannot reach containers here; waiting for a stable container instead")
	}

	deadline := time.Now().Add(timeout)
	var upSince time.Time
	restarts := -1
	said := ""
	note := func(s string) {
		if s != said {
			rep.Logf("%s", s)
			said = s
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		c := res.Container
		if restarts == -1 {
			restarts = c.RestartCount
		}
		switch {
		case c.RestartCount > restarts || c.State.Restarting:
			if c.State.ExitCode == 0 {
				// Not a crash: the main process finished, as a one-off
				// script or a config check that gives up quietly does.
				return errors.New("container exited (code 0) instead of staying up, and was restarted")
			}
			return fmt.Errorf("container crashed and restarted (exit code %d)", c.State.ExitCode)
		case !c.State.Running:
			return fmt.Errorf("container exited with code %d", c.State.ExitCode)
		case c.State.Health != nil && c.State.Health.Status != container.NoHealthcheck:
			switch c.State.Health.Status {
			case container.Healthy:
				rep.Logf("healthy (container health check)")
				return nil
			case container.Unhealthy:
				return errors.New("container health check reports unhealthy")
			}
			note("waiting for the container health check")
		case probe:
			ip := containerIP(c.NetworkSettings.Networks)
			url := fmt.Sprintf("http://%s:%d%s", ip, port, h.Path)
			if code, err := e.probe(ctx, url); err == nil && code < 400 {
				rep.Logf("healthy: GET %s → %d", h.Path, code)
				return nil
			} else if err == nil {
				note(fmt.Sprintf("GET %s → %d, retrying", h.Path, code))
			} else {
				note(fmt.Sprintf("GET %s: not answering yet", h.Path))
			}
		default:
			if upSince.IsZero() {
				upSince = time.Now()
				note(fmt.Sprintf("running; waiting %s to make sure it stays up", stableFor))
			}
			if time.Since(upSince) >= stableFor {
				rep.Logf("stable for %s", stableFor)
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not healthy after %s", timeout)
		}
		time.Sleep(time.Second)
	}
}

func httpGet(ctx context.Context, url string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func (e *Engine) tailLogs(ctx context.Context, rep *ops.Reporter, name string, n int) {
	rc, err := e.docker.ContainerLogs(context.WithoutCancel(ctx), name, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(n),
	})
	if err != nil {
		return
	}
	defer rc.Close()
	var buf bytes.Buffer
	_, _ = stdcopy.StdCopy(&buf, &buf, rc)
	rep.Logf("── last %d lines from %s ──", n, name)
	w := rep.Writer()
	_, _ = w.Write(buf.Bytes())
	w.Flush()
	// The container is removed next, so these lines are all that's left
	// of it: keep them on the operation, where the panel shows them.
	if lines := outputLines(buf.String()); len(lines) > 0 {
		_ = e.st.SetOpOutput(context.WithoutCancel(ctx), rep.OpID(), lines)
	}
}

// outputLines is a container's output as lines without blank ones.
func outputLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, strings.TrimRight(l, " \r\t"))
		}
	}
	return out
}

// stop asks a container to exit and says so, because a process that ignores
// SIGTERM makes this the slowest step of a deploy.
func (e *Engine) stop(ctx context.Context, rep *ops.Reporter, name string, grace int) error {
	defer dockerChanged()
	rep.Logf("stopping %s (up to %ds for a clean exit)", name, grace)
	start := time.Now()
	e.stopAsks(ctx, name, grace)
	// Docker carries out a stop it was asked for, also when the operation is
	// cancelled: wait for it, or it would stop what is started again next.
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		time.AfterFunc(time.Duration(grace)*time.Second+stopMargin, cancel)
	})()
	if _, err := e.docker.ContainerStop(sctx, name, client.ContainerStopOptions{Timeout: &grace}); err != nil {
		return fmt.Errorf("stop %s: %w", name, err)
	}
	e.stopEnds(ctx, name)
	if err := ctx.Err(); err != nil {
		return err
	}
	took := time.Since(start).Round(100 * time.Millisecond)
	if in, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{}); err == nil &&
		in.Container.State != nil && in.Container.State.ExitCode == 137 && took >= time.Duration(grace)*time.Second {
		rep.Logf("%s ignored SIGTERM and was killed after %s. A main process running as PID 1 (node, python, a shell script) ignores SIGTERM unless it handles it: "+
			"handle SIGTERM in the app, or turn on init (Settings → Health and shutdown, spec init: true) so a tiny init passes it on; stopGrace changes the wait", name, took)
	} else {
		rep.Logf("%s exited in %s", name, took)
	}
	return nil
}

// containers lists every container of a service, running or not.
func (e *Engine) containers(ctx context.Context, serviceID string) ([]container.Summary, error) {
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", LabelService+"="+serviceID),
	})
	return res.Items, err
}

// removeOthers removes a service's containers except keep. It carries on
// past one that can't be removed, and returns that as an error.
func (e *Engine) removeOthers(ctx context.Context, rep *ops.Reporter, serviceID, keep string, grace int) error {
	cs, err := e.containers(ctx, serviceID)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range cs {
		name := strings.TrimPrefix(c.Names[0], "/")
		if name == keep {
			continue
		}
		if c.State == "running" {
			_ = e.stop(ctx, rep, name, grace)
		}
		if _, err := e.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			rep.Logf("could not remove %s: %v", name, err)
			if !strings.Contains(err.Error(), "already in progress") {
				errs = append(errs, fmt.Errorf("remove %s: %w", name, err))
			}
			continue
		}
		rep.Logf("removed %s", name)
	}
	return errors.Join(errs...)
}

// ---- lifecycle ----

func (e *Engine) Stop(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	if sp.Kind == spec.KindCompose {
		return e.composeCmd(ctx, rep, s, "stop")
	}
	if sp.IsSharedBucket() {
		return e.main.stopSharedBucket(ctx, rep, s, sp)
	}
	if sp.IsShared() {
		return e.main.stopShared(ctx, rep, s, sp)
	}
	if x, err := e.at(ctx, s.ID); err != nil {
		return err
	} else if x != e {
		return x.Stop(ctx, rep, s, sp)
	}
	if err := e.st.SetDesired(ctx, s.ID, "stopped"); err != nil {
		return err
	}
	rep.Step("Remove routes")
	if err := e.SyncRoutes(ctx); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	if sp.Kind == spec.KindStatic {
		rep.Logf("the site answers 503 until it is started")
		return nil
	}
	rep.Step("Stop container")
	live := e.Live(s.ID)
	if live == "" {
		return errNoLive
	}
	return e.stop(ctx, rep, live, sp.Grace())
}

func (e *Engine) Start(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	if sp.Kind == spec.KindCompose {
		if err := e.convertPending(ctx, s.ID, nil); err != nil {
			return err
		}
		return e.composeCmd(ctx, rep, s, "start")
	}
	if sp.IsSharedBucket() {
		return e.main.startSharedBucket(ctx, rep, s, sp)
	}
	if sp.IsShared() {
		return e.main.startShared(ctx, rep, s, sp)
	}
	if x, err := e.at(ctx, s.ID); err != nil {
		return err
	} else if x != e {
		return x.Start(ctx, rep, s, sp)
	}
	if sp.Kind == spec.KindStatic {
		rep.Step("Restore routes")
		if err := e.st.SetDesired(ctx, s.ID, "running"); err != nil {
			return err
		}
		return e.SyncRoutes(ctx)
	}
	live := e.Live(s.ID)
	if live == "" {
		return fmt.Errorf("%w: deploy it first", errNoLive)
	}
	if err := e.upgradePending(ctx, s.ID); err != nil {
		return err
	}
	// Something else may have started on its volume while it was stopped.
	if err := e.checkExternal(ctx, s, sp); err != nil {
		return err
	}
	// Written down first: cut off from here on, it still ends up running.
	if err := e.st.SetDesired(ctx, s.ID, "running"); err != nil {
		return err
	}
	rep.Step("Start container")
	var err error
	if e.stopNoted(ctx, live) { // a stop that was cancelled
		err = e.settleStop(ctx, live, sp.Grace())
	}
	if err == nil {
		err = e.onlyOne(ctx, rep, s.ID, live, sp.Grace())
	}
	if err == nil {
		_, err = e.docker.ContainerStart(ctx, live, client.ContainerStartOptions{})
	}
	dockerChanged()
	if err != nil {
		return errors.Join(err, e.st.SetDesired(context.WithoutCancel(ctx), s.ID, "stopped"))
	}
	rep.Step("Health check")
	sick := e.waitHealthy(ctx, rep, live, sp)
	rep.Step("Restore routes") // unhealthy or not, it runs
	return errors.Join(sick, e.SyncRoutes(context.WithoutCancel(ctx)))
}

func (e *Engine) Restart(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	if sp.Kind == spec.KindCompose {
		if err := e.convertPending(ctx, s.ID, nil); err != nil {
			return err
		}
		return e.composeCmd(ctx, rep, s, "restart")
	}
	if sp.IsSharedBucket() {
		return e.main.restartSharedBucket(ctx, rep, s, sp)
	}
	if sp.IsShared() {
		return e.main.restartShared(ctx, rep, sp)
	}
	if x, err := e.at(ctx, s.ID); err != nil {
		return err
	} else if x != e {
		return x.Restart(ctx, rep, s, sp)
	}
	if sp.Kind == spec.KindStatic {
		rep.Step("Reload routes")
		return e.SyncRoutes(ctx)
	}
	live := e.Live(s.ID)
	if live == "" {
		return errNoLive
	}
	if err := e.upgradePending(ctx, s.ID); err != nil {
		return err
	}
	rep.Step("Restart container")
	if err := e.onlyOne(ctx, rep, s.ID, live, sp.Grace()); err != nil {
		return err
	}
	t := 30
	e.stopAsks(ctx, live, t)
	if _, err := e.docker.ContainerRestart(ctx, live, client.ContainerRestartOptions{Timeout: &t}); err != nil {
		return err
	}
	e.stopEnds(ctx, live)
	rep.Step("Health check")
	return e.waitHealthy(ctx, rep, live, sp)
}

// Remove deletes a service's containers. Named volumes are kept unless
// purge is set: deleting data should never be a side effect. When the
// service's server can't be reached, it fails unless force is set: then
// the service is let go now and cleaned up there when the server is back.
func (e *Engine) Remove(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, purge, force bool) error {
	if err := e.main.abandonMove(ctx, rep, s.ID, purge, force); err != nil {
		return err
	}
	if sp.Kind == spec.KindDatabase {
		if err := e.convertPending(ctx, s.ID, nil); err != nil {
			return err
		}
	}
	if purge {
		if err := e.purgeUpgrade(ctx, s); err != nil {
			return err
		}
	}
	was := e.Placement(s.ID)
	if err := e.remove(ctx, rep, s, sp, purge, force); err != nil {
		return err
	}
	e.removeTried(ctx, rep, s, was, purge)
	if !purge {
		return nil
	}
	for _, k := range e.KeptCopies(ctx, s.ID) {
		if err := e.main.dropKept(ctx, k); err != nil {
			rep.Logf("an old copy of the data (%s) goes later: %v", k.Label, err)
		} else {
			rep.Logf("deleted the old copy of the data (%s)", k.Label)
		}
	}
	return nil
}

// removeTried cleans up on a server that a service was to run on, but never
// did: its deploy there failed. was is where it ran.
func (e *Engine) removeTried(ctx context.Context, rep *ops.Reporter, s store.Service, was string, purge bool) {
	if s.Spec == nil {
		return
	}
	id, err := e.ServerID(ctx, s.Spec.Server)
	if err != nil || id == was {
		return
	}
	tried, err := e.st.Ops(ctx, store.OpFilter{ServiceID: s.ID}, 100)
	if err == nil && !slices.ContainsFunc(tried, func(o store.Operation) bool { return o.Kind != "delete" }) {
		return
	}
	l := leftover(s, s.Spec, id, purge)
	y, err := e.on(ctx, id)
	if err == nil {
		err = y.cleanAll(ctx, l)
	}
	if err != nil {
		rep.Logf("what a failed deploy left on %s goes when it answers again: %v", serverLabel(s.Spec.Server), err)
		if err := e.leaveBehind(ctx, l); err != nil {
			e.log.Warn("note a leftover", "service", s.ID, "err", err)
		}
	}
}

func (e *Engine) remove(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, purge, force bool) error {
	if sp.IsSharedBucket() {
		return e.main.removeSharedBucket(ctx, rep, s, sp, purge)
	}
	if sp.IsShared() {
		return e.main.removeShared(ctx, rep, s, sp, purge)
	}
	if e == e.main && e.Placement(s.ID) != "" {
		srv := e.Placement(s.ID)
		x, err := e.on(ctx, srv)
		if err == nil {
			err = x.remove(ctx, rep, s, sp, purge, force)
		}
		if err != nil {
			_, down := e.on(ctx, srv)
			if e.serverGone(ctx, srv) || (force && (down != nil || x == nil)) {
				return e.letGo(ctx, rep, s, sp, purge, err)
			}
			return err
		}
		e.forgetPlaced(ctx, s.ID)
		e.removeFolders(ctx, s.ID, purge) // builds and sources are on the main server
		return nil
	}
	if sp.Kind == spec.KindCompose {
		args := []string{"down", "--remove-orphans"}
		if purge {
			args = append(args, "--volumes")
		}
		if err := e.composeCmd(ctx, rep, s, args...); err != nil {
			rep.Logf("compose down: %v", err)
			if purge && e.Remote() {
				return err // its volumes are still there: let the owner retry, or force it
			}
		}
		e.mu.Lock()
		delete(e.stacks, s.ID)
		e.mu.Unlock()
	}
	rep.Step("Remove containers")
	if sp.Kind == spec.KindCompose {
		if err := e.abandonConvert(ctx, s.ID); err != nil {
			return err
		}
	}
	e.setLive(s.ID, "")
	if err := e.removeOthers(ctx, rep, s.ID, "", sp.Grace()); err != nil {
		return err
	}
	// Cron jobs, which use its volumes too.
	if jobs, err := e.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", LabelOneOff+"="+s.ID)}); err == nil {
		for _, c := range jobs.Items {
			_, _ = e.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true})
		}
	}
	if sp.Kind == spec.KindDatabase {
		if err := e.abandonUpgrade(ctx, s.ID); err != nil {
			return err
		}
	}
	if sp.Kind == spec.KindCompose {
		s.Spec = sp
		if purge {
			// Also volumes that the compose file doesn't name any more.
			if err := e.cleanVolumes(ctx, Leftover{Project: composeProject(s), PurgeProject: true}); err != nil {
				return err
			}
		}
		if e.Remote() {
			if err := e.removeStackFolders(ctx, s.ID, purge); err != nil {
				rep.Logf("its folder on the server is still there: %v", err)
			}
		}
	}
	if !e.Remote() {
		e.removeFolders(ctx, s.ID, purge)
		_ = e.st.DeleteMeshAddr(ctx, s.ID)
	}
	if purge && sp.Kind != spec.KindCompose {
		rep.Step("Remove volumes")
		var errs []error
		for _, v := range sp.Volumes {
			if v.External != "" {
				rep.Logf("volume %s was here before the service and is kept; remove it with docker volume rm when its data is no longer needed", v.External)
			}
			if v.Name == "" {
				continue
			}
			if _, err := e.docker.VolumeRemove(ctx, volumeName(s.ID, v.Name), client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
				rep.Logf("volume %s: %v", v.Name, err)
				errs = append(errs, fmt.Errorf("volume %s: %w", v.Name, err))
			}
		}
		if e.Remote() {
			return errors.Join(errs...)
		}
	}
	return nil
}

// ---- status & logs ----

type Status struct {
	State     string `json:"state"` // running, stopped, restarting, missing, partial
	Health    string `json:"health,omitempty"`
	Container string `json:"container,omitempty"`
	Running   int    `json:"running"`
	Total     int    `json:"total"`
}

// Statuses reads live state for every managed container in one call.
func (e *Engine) Statuses(ctx context.Context) (map[string]Status, error) {
	e = e.main
	items, finished, err := e.localContainers(ctx)
	if err != nil {
		return nil, err
	}
	where := map[string]string{} // container id → server
	unreachable := map[string]bool{}
	ended := maps.Clone(finished)
	if e.fleet != nil {
		servers, _ := e.st.RemoteServers(ctx)
		type answer struct {
			items []container.Summary
			ended map[string]bool
			ok    bool
		}
		answers := make([]answer, len(servers))
		var wg sync.WaitGroup
		for i, srv := range servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				answers[i].items, answers[i].ended, answers[i].ok = e.remoteContainers(ctx, srv.ID)
			}()
		}
		wg.Wait()
		for i, srv := range servers {
			if !answers[i].ok {
				unreachable[srv.ID] = true
				continue
			}
			for _, c := range answers[i].items {
				where[c.ID] = srv.ID
			}
			items = append(items, answers[i].items...)
			maps.Copy(ended, answers[i].ended)
		}
	}
	out := map[string]Status{}
	done := map[string]int{}
	for _, c := range items {
		id := c.Labels[LabelService]
		if where[c.ID] != e.Placement(id) {
			continue // a leftover on a server the service moved away from
		}
		st := out[id]
		name := strings.TrimPrefix(c.Names[0], "/")
		isLive := c.Labels[LabelKind] == string(spec.KindCompose) || name == e.Live(id)
		if !isLive {
			continue
		}
		st.Total++
		if c.State == container.StateRunning {
			st.Running++
		}
		if ended[c.ID] {
			done[id]++
		}
		if c.State == container.StateRestarting {
			st.State = "restarting"
		}
		if c.Labels[LabelKind] != string(spec.KindCompose) {
			st.Container = name
			if i := strings.Index(c.Status, "("); i >= 0 && c.State == container.StateRunning {
				st.Health = strings.Trim(c.Status[i:], "()")
			}
		}
		out[id] = st
	}
	// Services on a server that doesn't answer: state unknown.
	e.mu.Lock()
	for id, srv := range e.placed {
		if unreachable[srv] {
			out[id] = Status{State: "unreachable", Container: e.live[id]}
		}
	}
	e.mu.Unlock()
	// Static sites run no container: they are up when their files are.
	// Shared databases and buckets are up when their shared server is.
	if svcs, err := e.st.Services(ctx, store.ServiceFilter{}); err == nil {
		up := map[string]bool{}
		for _, v := range svcs {
			if IsSharedDeploy(v.LiveImage) {
				ctr, running := SharedPGName, e.sharedRunning
				if v.Kind == spec.KindBucket {
					ctr, running = SharedStorageName, e.storageRunning
				}
				if _, asked := up[ctr]; !asked {
					up[ctr] = running(ctx)
				}
				st := Status{State: "missing", Container: ctr}
				if up[ctr] {
					st.State, st.Total = "stopped", 1
					if v.Desired == "running" {
						st.State, st.Running = "running", 1
					}
				}
				out[v.ID] = st
				continue
			}
			if v.Kind != spec.KindStatic || v.DeployedRevision == 0 || e.Placement(v.ID) != "" {
				continue // a site on another server has a container: as above
			}
			st := Status{State: "missing", Container: SiteBuild(v.LiveImage)}
			if e.SiteExists(v.ID, v.LiveImage) {
				st.State, st.Total = "stopped", 1
				if v.Desired == "running" {
					st.State, st.Running = "running", 1
				}
			}
			out[v.ID] = st
		}
	}
	for id, st := range out {
		st = st.done(done[id])
		if st.State == "" {
			switch {
			case st.Running == st.Total:
				st.State = "running"
			case st.Running == 0:
				st.State = "stopped"
			default:
				st.State = "partial"
			}
		}
		out[id] = st
	}
	return out, nil
}

// Logs streams a service's container output (all containers for Compose).
func (e *Engine) Logs(ctx context.Context, s store.Service, tail int, follow bool, w io.Writer) error {
	if s.Kind == spec.KindCompose {
		dir, file, err := e.composePaths(s)
		if err != nil {
			return err
		}
		args := []string{"compose", "-p", composeProject(s), "-f", file, "logs", "--no-color", "--tail", strconv.Itoa(tail)}
		if follow {
			args = append(args, "--follow")
		}
		_, xctx, err := e.atCLI(ctx, s.ID)
		if err != nil {
			return err
		}
		return run(xctx, w, dir, cliEnvOf(xctx), "docker", args...)
	}
	if s.Kind == spec.KindStatic && e.Placement(s.ID) == "" {
		return errors.New("static sites have no container logs; see the deploy log")
	}
	if s.Kind == spec.KindBucket && IsSharedDeploy(s.LiveImage) {
		return errors.New("a shared bucket has no logs of its own: its server is shared with other buckets; see the deploy log")
	}
	if s.Kind == spec.KindDatabase && IsSharedDeploy(s.LiveImage) {
		return errors.New("a shared database has no logs of its own: its server is shared with other databases; see the deploy log")
	}
	if x, err := e.at(ctx, s.ID); err != nil {
		return err
	} else if x != e {
		return x.Logs(ctx, s, tail, follow, w)
	}
	live := e.Live(s.ID)
	if live == "" {
		return errNoLive
	}
	rc, err := e.docker.ContainerLogs(ctx, live, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Follow: follow, Timestamps: true, Tail: strconv.Itoa(tail),
	})
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = stdcopy.StdCopy(w, w, rc)
	return err
}
