package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/spec"
	"passify/internal/store"
)

// A service can use things that were on the server before it: a Docker
// volume under its own name, other Docker networks, a compose project that
// already runs. That is how Passify takes services over from elsewhere
// without copying their data.

// checkExternal fails, before anything stops, when a volume or network the
// spec names isn't there (Docker would silently make an empty volume), or
// when a container of someone else still runs on the volume: two database
// servers on one data directory destroy it.
func (e *Engine) checkExternal(ctx context.Context, s store.Service, sp *spec.Service) error {
	for _, v := range sp.Volumes {
		if v.External == "" {
			continue
		}
		if _, err := e.docker.VolumeInspect(ctx, v.External, client.VolumeInspectOptions{}); err != nil {
			return fmt.Errorf("volume %s: %w", v.External, err)
		}
		if v.ReadOnly {
			continue
		}
		users, err := e.volumeUsers(ctx, v.External, s.ID)
		if err != nil {
			return err
		}
		if len(users) > 0 {
			return fmt.Errorf("volume %s is in use by %s: stop it first, two programs writing to one volume can destroy its data", v.External, strings.Join(users, ", "))
		}
	}
	for _, n := range sp.Networks {
		if _, err := e.docker.NetworkInspect(ctx, n, client.NetworkInspectOptions{}); err != nil {
			return fmt.Errorf("network %s: %w", n, err)
		}
	}
	return nil
}

// volumeUsers names the running containers that can write to a volume,
// other than the service's own.
func (e *Engine) volumeUsers(ctx context.Context, vol, serviceID string) ([]string, error) {
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		Filters: make(client.Filters).Add("volume", vol),
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range res.Items {
		if serviceID != "" && (c.Labels[LabelService] == serviceID || c.Labels[LabelOneOff] == serviceID) {
			continue
		}
		writes := slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool { return m.Name == vol && m.RW })
		if writes {
			out = append(out, containerName(c))
		}
	}
	return out, nil
}
