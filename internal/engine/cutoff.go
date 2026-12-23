package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// CutOff lists the services whose last operation ended with Passify itself
// (a crash, a reboot) and that CleanUp can put right now.
func (e *Engine) CutOff(ctx context.Context) []string {
	list, err := e.st.InterruptedOps(ctx)
	if err != nil {
		e.log.Warn("read interrupted operations", "err", err)
		return nil
	}
	var out []string
	for _, o := range list {
		if o.Kind == "delete" || o.Kind == "restore" || strings.HasPrefix(o.Kind, "job:") {
			continue // nothing to go back to: the owner tries again
		}
		if _, err := e.at(ctx, o.ServiceID); err != nil {
			continue // its server is away: later
		}
		out = append(out, o.ServiceID)
	}
	return out
}

// CleanUp ends what an operation that was cut off left behind: containers
// that never served go, and the one that did runs, or doesn't, as the owner
// wants.
func (e *Engine) CleanUp(ctx context.Context, rep *ops.Reporter, serviceID string) error {
	e = e.main
	s, err := e.st.Service(ctx, serviceID)
	if err != nil {
		return err
	}
	if s.Kind == spec.KindStatic || IsSharedDeploy(s.LiveImage) {
		return e.SyncRoutes(ctx)
	}
	if err := e.upgradePending(ctx, s.ID); err != nil {
		return nil // that puts it right
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return err
	}
	if s.Kind == spec.KindCompose {
		if e.convertPending(ctx, s.ID, nil) != nil {
			return nil
		}
		return x.cleanUpStack(ctx, rep, s)
	}
	sp := s.Spec
	if s.DeployedRevision > 0 {
		if sp, err = e.st.Spec(ctx, s.ID, s.DeployedRevision); err != nil {
			return err
		}
	}
	// A deploy to another server may have left one there.
	if id, err := e.ServerID(ctx, s.Spec.Server); err == nil && id != x.server {
		if y, err := e.on(ctx, id); err == nil {
			err = y.removeOthers(ctx, rep, s.ID, "", sp.Grace())
			if err != nil {
				return err
			}
		}
	}
	live := e.Live(s.ID)
	if !sp.Stateful() {
		// Nothing to save in one that never served: no need for a clean exit.
		if list, err := x.containers(ctx, s.ID); err == nil {
			for _, c := range list {
				if containerName(c) != live && c.State == container.StateRunning {
					_, _ = x.docker.ContainerKill(ctx, c.ID, client.ContainerKillOptions{Signal: "KILL"})
				}
			}
		}
	}
	if err := x.removeOthers(ctx, rep, s.ID, live, sp.Grace()); err != nil {
		return err
	}
	if live == "" {
		if s.DeployedRevision > 0 {
			return fmt.Errorf("%w: deploy it again", errNoLive)
		}
		return nil
	}
	in, err := x.docker.ContainerInspect(ctx, live, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	switch up := in.Container.State.Running || in.Container.State.Restarting; {
	case up && s.Desired == "stopped":
		if err := x.stop(ctx, rep, live, sp.Grace()); err != nil {
			return err
		}
	case !up && s.Desired == "running":
		if err := x.checkExternal(ctx, s, sp); err != nil {
			return err
		}
		if _, err := x.docker.ContainerStart(ctx, live, client.ContainerStartOptions{}); err != nil {
			return err
		}
		rep.Logf("started %s again", live)
		if err := x.waitHealthy(ctx, rep, live, sp); err != nil {
			return err
		}
	default:
		rep.Logf("%s is as it should be", live)
	}
	if err := e.SyncRoutes(ctx); err != nil {
		rep.Logf("warning: proxy update failed: %v", err) // the next sync tries again
	}
	return nil
}

// cleanUpStack starts the containers of a stack that were made but not
// started yet.
func (x *Engine) cleanUpStack(ctx context.Context, rep *ops.Reporter, s store.Service) error {
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return err
	}
	if s.Desired == "running" {
		for _, c := range list {
			if c.State != container.StateCreated {
				continue
			}
			if _, err := x.docker.ContainerStart(ctx, c.ID, client.ContainerStartOptions{}); err != nil {
				return err
			}
			rep.Logf("started %s", containerName(c))
		}
	}
	dockerChanged()
	if x.Remote() || x.meshActive(ctx) {
		if err := x.rememberStack(ctx, s); err != nil {
			return err
		}
	}
	return x.main.SyncRoutes(ctx)
}
