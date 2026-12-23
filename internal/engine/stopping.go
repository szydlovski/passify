package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/ops"
)

// Docker finishes a stop whose caller went away (Passify ended, or the
// operation was cancelled), and until then the container looks like one that
// just runs. Starting it does nothing, and a moment later it is down.

// stopMargin is how much longer than its grace a stop may take: Docker still
// has to kill the container.
const stopMargin = 5 * time.Second

// stopKey names a container of this view's server in shared.stopping.
func (x *Engine) stopKey(name string) string {
	return x.server + "/" + strings.TrimPrefix(name, "/")
}

// settleStop waits until a container is down for good or can't be in the middle
// of a stop any more. grace is what it was given to exit; its own when that
// is longer.
func (x *Engine) settleStop(ctx context.Context, name string, grace int) error {
	for {
		in, err := x.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		c := in.Container
		if c.State == nil || !c.State.Running {
			return nil
		}
		if c.Config != nil && c.Config.StopTimeout != nil {
			grace = max(grace, *c.Config.StopTimeout)
		}
		// Stopped by this Passify, or by the one before it.
		since := x.started
		if at, ok := x.stopping.Load(x.stopKey(c.Name)); ok {
			since = at.(time.Time)
		}
		left := time.Until(since.Add(time.Duration(grace)*time.Second + stopMargin))
		if left <= 0 {
			x.stopping.Delete(x.stopKey(c.Name))
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(left, 300*time.Millisecond)):
		}
	}
}

// startSettled starts a container that may still be on its way down.
func (x *Engine) startSettled(ctx context.Context, name string, grace int) error {
	if err := x.settleStop(ctx, name, grace); err != nil {
		return err
	}
	_, err := x.docker.ContainerStart(ctx, name, client.ContainerStartOptions{})
	return err
}

// onlyOne makes sure that no other container of a service runs on this
// view's server, so that keep can be started on its data. It asks Docker and
// not the records: an operation that lost the link to the server can leave a
// container that nothing here knows of. Cron jobs and other one-off commands
// run beside their service on purpose.
func (x *Engine) onlyOne(ctx context.Context, rep *ops.Reporter, serviceID, keep string, grace int) error {
	return x.stopLabelled(ctx, rep, serviceID, keep, grace, LabelService, LabelUpgrade, LabelMove)
}

// stopLabelled stops the running containers that carry one of the labels for a
// service, except keep.
func (x *Engine) stopLabelled(ctx context.Context, rep *ops.Reporter, serviceID, keep string, grace int, labels ...string) error {
	for _, label := range labels {
		res, err := x.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", label+"="+serviceID)})
		if err != nil {
			return fmt.Errorf("look for other containers of this service: %w", err)
		}
		for _, c := range res.Items {
			name := containerName(c)
			switch c.State {
			case container.StateCreated, container.StateExited, container.StateDead:
				continue
			}
			if name == keep {
				continue
			}
			rep.Logf("%s, left by an earlier operation, still runs", name)
			if err := x.stop(ctx, rep, name, grace); err != nil && !cerrdefs.IsNotFound(err) {
				return fmt.Errorf("another container of this service may still use its data: %w", err)
			}
		}
	}
	return nil
}

// startOnly starts a service's container, which may still be on its way
// down, once no other one runs.
func (x *Engine) startOnly(ctx context.Context, rep *ops.Reporter, serviceID, name string, grace int) error {
	if err := x.onlyOne(ctx, rep, serviceID, name, grace); err != nil {
		return err
	}
	return x.startSettled(ctx, name, grace)
}
