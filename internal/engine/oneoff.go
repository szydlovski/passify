package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// LabelOneOff marks a one-off container (pre-deploy command or cron job
// run) with the service it belongs to. One-off containers carry no
// LabelService, so nothing mistakes them for the service's own.
const LabelOneOff = "dev.passify.oneoff"

// oneOff runs command with sh -c in a new container of image, with the
// service's variables, files, volumes, limits and network, streams its
// output into the operation and removes it afterwards. The image's
// entrypoint is skipped, so the command runs as written.
func (e *Engine) oneOff(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int, image, what, command string, timeout time.Duration) error {
	cfg, hc, err := e.containerConfig(s, sp, rev, image)
	if err != nil {
		return err
	}
	cfg.Labels = map[string]string{
		LabelManaged: "true", LabelOneOff: s.ID, LabelProject: s.Project, LabelEnv: s.Environment, LabelName: s.Name + "-" + what,
	}
	cfg.Entrypoint = []string{"/bin/sh", "-c"}
	cfg.Cmd = []string{command}
	cfg.Healthcheck = &container.HealthConfig{Test: []string{"NONE"}}
	hc.ExtraHosts = append(hc.ExtraHosts, e.extraHosts(ctx, s)...)
	name := slug(s.Project, s.Environment, s.Name) + "-" + slug(what) + "-" + suffix()
	nets := map[string]*network.EndpointSettings{envNetwork(s.EnvID): {}}
	for _, n := range sp.Networks {
		nets[n] = &network.EndpointSettings{} // no aliases: it doesn't serve
	}
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name, Config: cfg, HostConfig: hc,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: nets},
	})
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	bg := context.WithoutCancel(ctx)
	defer func() { _, _ = e.docker.ContainerRemove(bg, res.ID, client.ContainerRemoveOptions{Force: true}) }()
	if e.Remote() {
		if err := e.copyFiles(ctx, res.ID, sp); err != nil {
			return err
		}
	}

	// Attach before starting, so no output is lost.
	att, err := e.docker.ContainerAttach(ctx, res.ID, client.ContainerAttachOptions{Stream: true, Stdout: true, Stderr: true})
	if err != nil {
		return fmt.Errorf("attach: %w", err)
	}
	defer att.Close()
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	rep.Logf("$ %s", command)
	w := rep.Writer()
	copied := make(chan struct{})
	go func() {
		_, _ = stdcopy.StdCopy(w, w, att.Reader)
		close(copied)
	}()

	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wait := e.docker.ContainerWait(wctx, res.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	var code int64
	select {
	case r := <-wait.Result:
		code = r.StatusCode
	case err := <-wait.Error:
		t := 5
		_, _ = e.docker.ContainerStop(bg, res.ID, client.ContainerStopOptions{Timeout: &t})
		<-copied
		w.Flush()
		if errors.Is(wctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("%s still running after %s: stopped", what, timeout)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
	}
	w.Flush()
	if code != 0 {
		if code == 137 {
			if in, err := e.docker.ContainerInspect(bg, res.ID, client.ContainerInspectOptions{}); err == nil && in.Container.State != nil && in.Container.State.OOMKilled {
				return fmt.Errorf("%s ran out of memory (limit %s)", what, memLimit(sp.Limits))
			}
		}
		return fmt.Errorf("%s exited with code %d", what, code)
	}
	rep.Logf("%s finished (exit code 0)", what)
	return nil
}

func memLimit(l *spec.Limits) string {
	if l == nil || l.Memory == 0 {
		return "none"
	}
	return strconv.Itoa(l.Memory) + " MiB"
}

// RunJob runs one cron job of a deployed service in a one-off container
// of its live image.
func (e *Engine) RunJob(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, job spec.CronJob) error {
	if s.LiveImage == "" || s.DeployedRevision == 0 {
		return errors.New("the service isn't deployed yet")
	}
	if err := e.movePending(ctx, s.ID); err != nil {
		return err
	}
	if x, err := e.at(ctx, s.ID); err != nil {
		return err
	} else if x != e {
		return x.RunJob(ctx, rep, s, sp, job)
	}
	rsp, err := e.resolved(ctx, s.EnvID, sp)
	if err != nil {
		return err
	}
	rep.Step("Run " + job.Name)
	rep.Logf("image %s (r%d)", s.LiveImage, s.DeployedRevision)
	return e.oneOff(ctx, rep, s, rsp, s.DeployedRevision, s.LiveImage, job.Name, job.Command, time.Duration(job.JobTimeout())*time.Second)
}

// CleanOneOffs removes one-off containers left over from a daemon that
// stopped mid-run.
func (e *Engine) CleanOneOffs(ctx context.Context) {
	if e == e.main {
		var wg sync.WaitGroup
		for _, v := range e.allViews(ctx)[1:] {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Part of the start: a server that is away doesn't hold it up.
				vctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				v.CleanOneOffs(vctx)
			}()
		}
		wg.Wait()
	}
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", LabelOneOff),
	})
	if err != nil {
		return
	}
	for _, c := range res.Items {
		_, _ = e.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true})
		e.log.Info("removed a leftover one-off container", "name", strings.TrimPrefix(c.Names[0], "/"))
	}
}
