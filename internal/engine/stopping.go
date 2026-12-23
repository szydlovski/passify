package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/store"
)

// Docker finishes a stop whose caller went away (Passify ended, or the
// operation was cancelled), and until then the container looks like one that
// just runs. Starting it does nothing, and a moment later it is down.

// stopMargin is how much longer than its grace a stop may take: Docker still
// has to kill the container.
const stopMargin = 5 * time.Second

// stoppingKey is the setting with the stops under way: container
// ("server/name") → the seconds it has to exit. Each is written down before
// Docker is asked, so that the next Passify knows which containers may be on
// their way down, and waits for no other.
const stoppingKey = "engine.stopping"

// stops are the stops under way.
type stops struct {
	mu     sync.Mutex
	loaded bool
	unsure bool // a Passify that wrote down no stops may have run before this one
	asked  map[string]stopAsked
}

type stopAsked struct {
	at    time.Time // when, or when this Passify started if that was before
	grace int
}

func (a stopAsked) until() time.Time {
	return a.at.Add(time.Duration(a.grace)*time.Second + stopMargin)
}

// loadStops reads what the Passify before this one was stopping. The caller
// holds stopping.mu.
func (e *Engine) loadStops(ctx context.Context) {
	st := &e.stopping
	if st.loaded {
		return
	}
	st.loaded, st.asked = true, map[string]stopAsked{}
	b, err := e.st.Setting(context.WithoutCancel(ctx), stoppingKey)
	var was map[string]int
	if err == nil {
		err = json.Unmarshal(b, &was)
	}
	if err != nil {
		st.unsure = true
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Warn("read the stops under way", "err", err)
		}
		e.saveStops(ctx)
		return
	}
	for key, grace := range was {
		st.asked[key] = stopAsked{e.started, grace}
	}
}

// saveStops writes them down. The caller holds stopping.mu.
func (e *Engine) saveStops(ctx context.Context) {
	now := map[string]int{}
	for key, a := range e.stopping.asked {
		if time.Now().After(a.until()) {
			delete(e.stopping.asked, key)
			continue
		}
		now[key] = a.grace
	}
	b, _ := json.Marshal(now)
	if err := e.st.KeepSetting(context.WithoutCancel(ctx), stoppingKey, b); err != nil {
		e.log.Warn("note a stop", "err", err) // it is written later
	}
}

// stopAsks notes that a container is about to be stopped.
func (x *Engine) stopAsks(ctx context.Context, name string, grace int) {
	x.stopping.mu.Lock()
	defer x.stopping.mu.Unlock()
	x.loadStops(ctx)
	x.stopping.asked[x.stopKey(name)] = stopAsked{time.Now(), grace}
	x.saveStops(ctx)
}

// stopEnds notes that it is no longer being stopped.
func (x *Engine) stopEnds(ctx context.Context, name string) {
	x.stopping.mu.Lock()
	defer x.stopping.mu.Unlock()
	x.loadStops(ctx)
	if _, ok := x.stopping.asked[x.stopKey(name)]; ok {
		delete(x.stopping.asked, x.stopKey(name))
		x.saveStops(ctx)
	}
}

// stopNoted says whether a stop of a container was asked for and hasn't been
// seen to end.
func (x *Engine) stopNoted(ctx context.Context, name string) bool {
	x.stopping.mu.Lock()
	defer x.stopping.mu.Unlock()
	x.loadStops(ctx)
	_, ok := x.stopping.asked[x.stopKey(name)]
	return ok
}

// stopUntil is until when a container may be on its way down; zero: it isn't.
// grace is what it has to exit where that wasn't written down.
func (x *Engine) stopUntil(ctx context.Context, name string, grace int) time.Time {
	x.stopping.mu.Lock()
	defer x.stopping.mu.Unlock()
	x.loadStops(ctx)
	if a, ok := x.stopping.asked[x.stopKey(name)]; ok {
		return a.until()
	}
	if x.stopping.unsure {
		return stopAsked{x.started, grace}.until()
	}
	return time.Time{}
}

// stopKey names a container of this view's server in shared.stopping.
func (x *Engine) stopKey(name string) string {
	return x.server + "/" + strings.TrimPrefix(name, "/")
}

// settleStop waits until a container is down for good or can't be in the middle
// of a stop any more. grace is what it was given to exit, for a stop that an
// older Passify began; its own when that is longer.
func (x *Engine) settleStop(ctx context.Context, name string, grace int) error {
	return x.waitDown(ctx, name, grace, x.stopUntil)
}

// settleCompose is settleStop for a stop that Compose may have begun: those
// aren't written down.
func (x *Engine) settleCompose(ctx context.Context, name string, grace int) error {
	return x.waitDown(ctx, name, grace, func(_ context.Context, _ string, grace int) time.Time {
		return stopAsked{x.started, grace}.until()
	})
}

func (x *Engine) waitDown(ctx context.Context, name string, grace int, until func(context.Context, string, int) time.Time) error {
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
		left := time.Until(until(ctx, c.Name, grace))
		if left <= 0 {
			x.stopEnds(ctx, c.Name)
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
