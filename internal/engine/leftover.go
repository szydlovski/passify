package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// A server can be out of reach when a service on it is deleted or moved
// away. Passify then lets go of the service at once and writes down what
// it left there; when the server answers again, exactly that is removed.
// Nothing is ever removed because Passify doesn't recognize it.

// Leftover is a service's containers on a server that couldn't be reached.
type Leftover struct {
	Server    string `json:"server"` // id
	ServiceID string `json:"serviceId"`
	Name      string `json:"name"` // project.environment.service
	// Project is the compose project of a stack.
	Project string `json:"project,omitempty"`
	// Volumes and PurgeProject: the owner asked to delete the data too.
	Volumes      []string `json:"volumes,omitempty"`
	PurgeProject bool     `json:"purgeProject,omitempty"`
}

const leftoverKey = "engine.leftovers"

// Leftovers lists what waits for a server to come back ("": every server).
func (e *Engine) Leftovers(ctx context.Context, serverID string) []Leftover {
	e.leftoverMu.Lock()
	defer e.leftoverMu.Unlock()
	return e.leftovers(ctx, serverID)
}

func (e *Engine) leftovers(ctx context.Context, serverID string) []Leftover {
	var all, out []Leftover
	if b, err := e.st.Setting(ctx, leftoverKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	for _, l := range all {
		if serverID == "" || l.Server == serverID {
			out = append(out, l)
		}
	}
	return out
}

func (e *Engine) editLeftovers(ctx context.Context, fn func([]Leftover) []Leftover) error {
	e.leftoverMu.Lock()
	defer e.leftoverMu.Unlock()
	b, _ := json.Marshal(fn(e.leftovers(ctx, "")))
	return e.st.SetSetting(ctx, leftoverKey, b)
}

// leaveBehind writes down a service's containers on a server that can't
// be reached now.
func (e *Engine) leaveBehind(ctx context.Context, l Leftover) error {
	return e.editLeftovers(ctx, func(all []Leftover) []Leftover {
		all = slices.DeleteFunc(all, func(o Leftover) bool { return o.Server == l.Server && o.ServiceID == l.ServiceID })
		return append(all, l)
	})
}

// ForgetServer drops what waited for a server that was removed, and what
// the engine kept about it.
func (e *Engine) ForgetServer(ctx context.Context, serverID string) {
	_ = e.editLeftovers(ctx, func(all []Leftover) []Leftover {
		return slices.DeleteFunc(all, func(o Leftover) bool { return o.Server == serverID })
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.views, serverID)
	delete(e.lists, serverID)
}

// CleanLeftovers removes what deleted and moved services left on a server
// while it was out of reach.
func (e *Engine) CleanLeftovers(ctx context.Context, serverID string) {
	e.cleanMu.Lock()
	defer e.cleanMu.Unlock()
	list := e.Leftovers(ctx, serverID)
	if len(list) == 0 {
		return
	}
	x, err := e.on(ctx, serverID)
	if err != nil {
		return
	}
	for _, l := range list {
		if _, err := e.st.Service(ctx, l.ServiceID); err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		} else if err == nil && e.Placement(l.ServiceID) == serverID {
			// It moved back since: these are its live containers.
			e.dropLeftover(ctx, l)
			continue
		}
		if err := x.clean(ctx, l); err != nil {
			e.log.Warn("leftovers: clean up", "server", serverID, "service", l.Name, "err", err)
			continue
		}
		e.dropLeftover(ctx, l)
		e.log.Info("removed what a service left on a server that was out of reach", "server", serverID, "service", l.Name)
	}
}

// comingBack removes what an earlier move left on the server a service is
// about to be deployed to, so the cleanup can't mistake its new containers
// for the old ones.
func (x *Engine) comingBack(ctx context.Context, serviceID string) error {
	e := x.main
	if !x.Remote() || e.Placement(serviceID) == x.server {
		return nil
	}
	e.cleanMu.Lock()
	defer e.cleanMu.Unlock()
	for _, l := range e.Leftovers(ctx, x.server) {
		if l.ServiceID != serviceID {
			continue
		}
		if err := x.clean(ctx, l); err != nil {
			return fmt.Errorf("remove the containers left on this server earlier: %w", err)
		}
		e.dropLeftover(ctx, l)
	}
	return nil
}

func (e *Engine) dropLeftover(ctx context.Context, l Leftover) {
	_ = e.editLeftovers(ctx, func(all []Leftover) []Leftover {
		return slices.DeleteFunc(all, func(o Leftover) bool { return o.Server == l.Server && o.ServiceID == l.ServiceID })
	})
}

func (x *Engine) clean(ctx context.Context, l Leftover) error {
	cs, err := x.containers(ctx, l.ServiceID)
	if err != nil {
		return err
	}
	grace := 10
	for _, c := range cs {
		_, _ = x.docker.ContainerStop(ctx, c.ID, client.ContainerStopOptions{Timeout: &grace})
		if _, err := x.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil {
			return err
		}
	}
	vols := l.Volumes
	if l.Project != "" {
		byProject := make(client.Filters).Add("label", "com.docker.compose.project="+l.Project)
		if nets, err := x.docker.NetworkList(ctx, client.NetworkListOptions{Filters: byProject}); err == nil {
			for _, n := range nets.Items {
				_, _ = x.docker.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{})
			}
		}
		if l.PurgeProject {
			res, err := x.docker.VolumeList(ctx, client.VolumeListOptions{Filters: byProject})
			if err != nil {
				return err
			}
			for _, v := range res.Items {
				vols = append(vols, v.Name)
			}
		}
	}
	for _, v := range vols {
		if _, err := x.docker.VolumeRemove(ctx, v, client.VolumeRemoveOptions{}); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such volume") {
			return fmt.Errorf("volume %s: %w", v, err)
		}
	}
	return nil
}

// leftover describes what a service has on a server.
func leftover(s store.Service, sp *spec.Service, serverID string, purge bool) Leftover {
	l := Leftover{Server: serverID, ServiceID: s.ID, Name: s.Project + "." + s.Environment + "." + s.Name}
	if sp != nil && sp.Kind == spec.KindCompose {
		s.Spec = sp
		l.Project, l.PurgeProject = composeProject(s), purge
	} else if purge && sp != nil {
		for _, v := range sp.Volumes {
			if v.Name != "" {
				l.Volumes = append(l.Volumes, volumeName(s.ID, v.Name))
			}
		}
	}
	return l
}

// Unreachable says why a service's server can't be driven now, or nil. A
// server that was removed from Passify counts as reachable: there is
// nothing left to wait for.
func (e *Engine) Unreachable(ctx context.Context, serviceID string) error {
	id := e.Placement(serviceID)
	if id == "" || e.serverGone(ctx, id) {
		return nil
	}
	_, err := e.on(ctx, id)
	return err
}

func (e *Engine) serverGone(ctx context.Context, serverID string) bool {
	_, err := e.st.RemoteServer(ctx, serverID)
	return errors.Is(err, store.ErrNotFound)
}

// ServicesOn lists the services whose live deployment is on a server.
func (e *Engine) ServicesOn(serverID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for id, srv := range e.placed {
		if srv == serverID {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// letGo forgets a service whose server can't be reached (or was removed),
// so it can be deleted; its containers are removed when the server is back.
func (e *Engine) letGo(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, purge bool, cause error) error {
	id := e.Placement(s.ID)
	if e.serverGone(ctx, id) {
		rep.Logf("the server it ran on was removed from Passify: nothing is cleaned up there")
	} else {
		if err := e.leaveBehind(ctx, leftover(s, sp, id, purge)); err != nil {
			return err
		}
		rep.Logf("%v", cause)
		what := "its containers are"
		if purge {
			what = "its containers and data are"
		}
		rep.Logf("deleting it here now; %s removed from the server when it answers again", what)
	}
	e.forgetPlaced(ctx, s.ID)
	e.setLive(s.ID, "")
	e.removeSites(s.ID)
	e.removeFiles(s.ID)
	return nil
}

// forgetPlaced: the service no longer runs on another server.
func (e *Engine) forgetPlaced(ctx context.Context, serviceID string) {
	e.setPlaced(serviceID, "")
	_ = e.st.DeleteMeshAddr(ctx, serviceID)
	e.mu.Lock()
	delete(e.stacks, serviceID)
	e.mu.Unlock()
}

// retired notes that a service moved away from a server that couldn't
// clean up after it.
func (e *Engine) retired(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, serverID string, cause error) {
	if serverID == "" || e.serverGone(ctx, serverID) {
		return
	}
	if err := e.leaveBehind(ctx, leftover(s, sp, serverID, false)); err != nil {
		rep.Logf("could not note the old containers for later: %v", err)
		return
	}
	rep.Logf("could not clean up the old server (%v); the old containers are removed when it answers again", cause)
}
