package engine

import (
	"context"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/spec"
)

// finished reports whether a compose container did its one job and ended
// well, such as a database migration: it exited with code 0 and Docker
// wasn't told to keep it running. One with a restart policy that was
// stopped by hand also exits with 0, and that is a stack not fully up.
func finished(ctx context.Context, dc *client.Client, c container.Summary) bool {
	if c.State != container.StateExited || c.Labels[LabelKind] != string(spec.KindCompose) || !strings.HasPrefix(c.Status, "Exited (0)") {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	in, err := dc.ContainerInspect(cctx, c.ID, client.ContainerInspectOptions{})
	if err != nil || in.Container.HostConfig == nil {
		return false
	}
	return in.Container.HostConfig.RestartPolicy.IsNone() || in.Container.HostConfig.RestartPolicy.IsOnFailure()
}

// finishedOnes are the ids of the finished containers in a list.
func finishedOnes(ctx context.Context, dc *client.Client, items []container.Summary) map[string]bool {
	out := map[string]bool{}
	for _, c := range items {
		if finished(ctx, dc, c) {
			out[c.ID] = true
		}
	}
	return out
}

// done marks a stack's finished one-shot containers: they don't count as
// missing while the rest of the stack runs.
func (s Status) done(n int) Status {
	if s.Running > 0 && n > 0 {
		s.Total -= n
	}
	return s
}
