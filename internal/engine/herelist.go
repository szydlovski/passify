package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"
)

// Every page asks for the state of its services, and Docker takes a tenth of
// a second and more to list a hundred containers. So one list serves
// everybody, until a container changes: Docker's own events say so, and
// Passify says so itself after what it did, as events take a moment. A
// request never gets a list that is older than the last change before it.

const (
	// hereWait is how long a request waits for this server's Docker.
	hereWait = 5 * time.Second
	// hereKeep is how long a list is used at most.
	hereKeep = 15 * time.Second
)

// changes counts what may have changed a container's state.
var changes atomic.Int64

// dockerChanged makes the next request read the containers again.
func dockerChanged() { changes.Add(1) }

var errDockerSilent = errors.New("Docker doesn't answer")

type hereList struct {
	watched atomic.Bool // events come in

	mu    sync.Mutex
	last  *hereRead // the last that worked
	under *hereRead // under way
}

// hereRead is one read of the containers.
type hereRead struct {
	began time.Time
	seen  int64 // changes, when it began
	done  chan struct{}
	items []container.Summary
	ended map[string]bool // see finishedOnes
	err   error
}

// localContainers lists the main server's Passify containers. The answer is
// shared: callers must not change it.
func (e *Engine) localContainers(ctx context.Context) ([]container.Summary, map[string]bool, error) {
	e = e.main
	l := &e.here
	if !l.watched.Load() {
		dockerChanged() // nobody would tell
	}
	want := changes.Load()
	late := time.NewTimer(hereWait)
	defer late.Stop()
	for {
		l.mu.Lock()
		if r := l.last; r != nil && r.seen >= want && time.Since(r.began) < hereKeep {
			l.mu.Unlock()
			return slices.Clip(r.items), r.ended, nil
		}
		r := l.under
		if r == nil {
			r = &hereRead{began: time.Now(), seen: changes.Load(), done: make(chan struct{})}
			l.under = r
			go e.readHere(r)
		}
		l.mu.Unlock()
		select {
		case <-r.done:
		case <-late.C:
			return nil, nil, errDockerSilent
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
		if r.err != nil {
			return nil, nil, r.err
		}
		if r.seen >= want {
			return slices.Clip(r.items), r.ended, nil
		}
	}
}

func (e *Engine) readHere(r *hereRead) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", LabelService),
	})
	if r.items, r.err = res.Items, err; err == nil {
		r.ended = finishedOnes(ctx, e.docker, r.items)
	}
	l := &e.here
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.under = nil; err == nil {
		l.last = r
	}
	close(r.done)
}

// WatchDocker follows what happens to containers on the main server, until
// ctx ends.
func (e *Engine) WatchDocker(ctx context.Context) {
	e = e.main
	f := make(client.Filters).Add("type", "container")
	for _, a := range []events.Action{events.ActionCreate, events.ActionStart, events.ActionRestart, events.ActionStop, events.ActionDie, events.ActionOOM,
		events.ActionPause, events.ActionUnPause, events.ActionRename, events.ActionUpdate, events.ActionDestroy, events.ActionHealthStatus} {
		f.Add("event", string(a))
	}
	for ctx.Err() == nil {
		res := e.docker.Events(ctx, client.EventsListOptions{Filters: f})
		dockerChanged()
		e.here.watched.Store(true)
		func() {
			for {
				select {
				case <-res.Messages:
					dockerChanged()
				case err := <-res.Err:
					e.here.watched.Store(false)
					if ctx.Err() == nil {
						e.log.Warn("lost Docker's events", "err", err)
					}
					return
				}
			}
		}()
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}
