package engine

import (
	"context"
	"strings"
	"time"

	"github.com/moby/moby/client"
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
