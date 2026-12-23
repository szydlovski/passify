package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"passify/internal/store"
)

// Copying a service's data somewhere else (a new database version, another
// server) leaves the old copy in place. It is written down here, so the
// owner can go back to it or delete it; otherwise it goes after a week.

// KeepFor is how long an old copy of a service's data stays.
const KeepFor = 7 * 24 * time.Hour

// Kept is an old copy of a service's data.
type Kept struct {
	ID        string `json:"id"`
	ServiceID string `json:"serviceId"`
	Service   string `json:"service"` // project.environment.service
	Kind      string `json:"kind"`    // upgrade or move
	// Label says what it is: "Postgres 16", "the main server".
	Label string `json:"label"`
	// Server is where it is (id; "" the main server).
	Server  string   `json:"server,omitempty"`
	Volumes []string `json:"volumes"` // Docker volumes
	// External: the volumes were there before the service. Passify forgets
	// them instead of deleting them.
	External bool `json:"external,omitempty"`
	// Unfinished: a move that failed left it, so it may be newer than what
	// the service runs on.
	Unfinished bool `json:"unfinished,omitempty"`
	// Revision is the service's last one that ran on this copy.
	Revision int       `json:"revision"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
}

const keptKey = "engine.kept"

// KeptCopies lists the old copies of a service's data ("": of all).
func (e *Engine) KeptCopies(ctx context.Context, serviceID string) []Kept {
	e.main.keptMu.Lock()
	defer e.main.keptMu.Unlock()
	return e.keptCopies(ctx, serviceID)
}

func (e *Engine) keptCopies(ctx context.Context, serviceID string) []Kept {
	var all []Kept
	if b, err := e.st.Setting(ctx, keptKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	return slices.DeleteFunc(all, func(k Kept) bool { return serviceID != "" && k.ServiceID != serviceID })
}

func (e *Engine) editKept(ctx context.Context, fn func([]Kept) []Kept) error {
	e.main.keptMu.Lock()
	defer e.main.keptMu.Unlock()
	b, _ := json.Marshal(fn(e.keptCopies(ctx, "")))
	return e.st.SetSetting(ctx, keptKey, b)
}

func (e *Engine) keep(ctx context.Context, k Kept) error {
	k.ID, k.Since = store.NewID("kept"), time.Now().UTC()
	k.Until = k.Since.Add(KeepFor)
	return e.editKept(ctx, func(all []Kept) []Kept {
		// Once per copy, also when an interrupted step runs again.
		all = slices.DeleteFunc(all, func(o Kept) bool {
			return o.ServiceID == k.ServiceID && o.Server == k.Server && slices.Equal(o.Volumes, k.Volumes)
		})
		return append(all, k)
	})
}

func (e *Engine) forgetKept(ctx context.Context, id string) error {
	return e.editKept(ctx, func(all []Kept) []Kept {
		return slices.DeleteFunc(all, func(k Kept) bool { return k.ID == id })
	})
}

// ErrNoKept: the service has no such old copy.
var ErrNoKept = errors.New("no such old copy; it may have been deleted already")

func (e *Engine) keptCopy(ctx context.Context, serviceID, id string) (Kept, error) {
	for _, k := range e.KeptCopies(ctx, serviceID) {
		if k.ID == id {
			return k, nil
		}
	}
	return Kept{}, ErrNoKept
}

// DropKept deletes an old copy of a service's data.
func (e *Engine) DropKept(ctx context.Context, serviceID, id string) error {
	k, err := e.keptCopy(ctx, serviceID, id)
	if err != nil {
		return err
	}
	return e.main.dropKept(ctx, k)
}

func (e *Engine) dropKept(ctx context.Context, k Kept) error {
	if k.Kind == "move" {
		if err := e.movePending(ctx, k.ServiceID); err != nil {
			return err
		}
		if s, err := e.st.Service(ctx, k.ServiceID); err == nil && s.DeployedRevision > 0 && e.Placement(k.ServiceID) == k.Server {
			return errors.New("the service runs on that server again")
		}
	}
	if !k.External && !(k.Server != "" && e.serverGone(ctx, k.Server)) {
		x, err := e.on(ctx, k.Server)
		if err != nil {
			return err
		}
		used := e.volumesInUse(ctx, k.ServiceID, k.Server)
		for _, v := range k.Volumes {
			if used[v] {
				return fmt.Errorf("%s is what the service runs on now", v)
			}
			if err := x.removeVolume(ctx, v); err != nil {
				return fmt.Errorf("delete volume %s: %w", v, err)
			}
		}
	}
	return e.forgetKept(ctx, k.ID)
}

// removeVolume deletes a volume. Docker holds on to it for a moment after the
// last container that used it was removed.
func (x *Engine) removeVolume(ctx context.Context, name string) error {
	for try := 0; ; try++ {
		_, err := x.docker.VolumeRemove(ctx, name, client.VolumeRemoveOptions{})
		if err == nil || cerrdefs.IsNotFound(err) {
			return nil
		}
		if !cerrdefs.IsConflict(err) || try == 10 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// volumesInUse are the volumes on a server that a service's saved or
// deployed settings name: never deleted as an old copy of it.
func (e *Engine) volumesInUse(ctx context.Context, serviceID, server string) map[string]bool {
	out := map[string]bool{}
	s, err := e.st.Service(ctx, serviceID)
	if err != nil {
		return out
	}
	for _, rev := range []int{s.Revision, s.DeployedRevision} {
		sp, err := e.st.Spec(ctx, serviceID, rev)
		if err != nil {
			continue
		}
		at, err := e.ServerID(ctx, sp.Server)
		if err == nil && at != server && e.Placement(serviceID) != server {
			continue
		}
		for _, v := range sp.Volumes {
			if dv := dockerVolume(serviceID, v); dv != "" {
				out[dv] = true
			}
		}
	}
	return out
}

// ExpireKept deletes the old copies whose week is over.
func (e *Engine) ExpireKept(ctx context.Context, now time.Time) {
	for _, k := range e.KeptCopies(ctx, "") {
		if now.Before(k.Until) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := e.main.dropKept(cctx, k)
		cancel()
		if err != nil {
			e.log.Warn("delete an old copy of a service's data", "service", k.Service, "copy", k.Label, "err", err)
			continue
		}
		e.log.Info("deleted an old copy of a service's data", "service", k.Service, "copy", k.Label)
	}
}
