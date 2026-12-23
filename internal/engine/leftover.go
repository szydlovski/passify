package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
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

// cleanTimeout bounds one leftover's cleanup, on a server whose Docker hangs.
const cleanTimeout = 3 * time.Minute

// cleaning is the lock for one server's cleanup.
func (e *Engine) cleaning(serverID string) *sync.Mutex {
	mu, _ := e.cleanMu.LoadOrStore(serverID, &sync.Mutex{})
	return mu.(*sync.Mutex)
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
		all = slices.DeleteFunc(all, func(o Leftover) bool {
			if o.Server != l.Server || o.ServiceID != l.ServiceID {
				return false
			}
			for _, v := range o.Volumes { // still to be deleted
				if !slices.Contains(l.Volumes, v) {
					l.Volumes = append(l.Volumes, v)
				}
			}
			l.PurgeProject = l.PurgeProject || o.PurgeProject
			return true
		})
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
	mu := e.cleaning(serverID)
	if !mu.TryLock() {
		return // the previous report's cleanup still runs
	}
	defer mu.Unlock()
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
		if err := x.cleanAll(ctx, l); err != nil {
			e.log.Warn("leftovers: clean up", "server", serverID, "service", l.Name, "err", err)
			continue
		}
		e.dropLeftover(ctx, l)
		e.log.Info("removed what a service left on a server that was out of reach", "server", serverID, "service", l.Name)
	}
}

// comingBack settles what was left on the server a service is about to be
// deployed to, by the service itself or by a deleted stack with the same
// compose project, so a later cleanup can't mistake the new containers and
// volumes for the old ones.
func (x *Engine) comingBack(ctx context.Context, rep *ops.Reporter, s store.Service) error {
	e := x.main
	if !x.Remote() {
		return nil
	}
	project := ""
	if s.Spec != nil && s.Spec.Kind == spec.KindCompose {
		project = composeProject(s)
	}
	concerns := func(l Leftover) bool {
		if l.ServiceID == s.ID {
			return e.Placement(s.ID) != x.server
		}
		return project != "" && l.Project == project
	}
	if !slices.ContainsFunc(e.Leftovers(ctx, x.server), concerns) {
		return nil
	}
	mu := e.cleaning(x.server)
	mu.Lock()
	defer mu.Unlock()
	for _, l := range e.Leftovers(ctx, x.server) {
		if !concerns(l) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, cleanTimeout)
		err := x.cleanContainers(cctx, l)
		if err == nil {
			if verr := x.cleanVolumes(cctx, l); verr != nil {
				// Never delete them later, under the new deployment.
				rep.Logf("kept data that was to be deleted on this server: %v", verr)
			}
		}
		cancel()
		if err != nil {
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

func (x *Engine) cleanAll(ctx context.Context, l Leftover) error {
	ctx, cancel := context.WithTimeout(ctx, cleanTimeout)
	defer cancel()
	if err := x.cleanContainers(ctx, l); err != nil {
		return err
	}
	return x.cleanVolumes(ctx, l)
}

func (x *Engine) cleanContainers(ctx context.Context, l Leftover) error {
	if err := x.dropCopiers(ctx, l.ServiceID); err != nil {
		return err
	}
	cs, err := x.containers(ctx, l.ServiceID)
	if err != nil {
		return err
	}
	grace := 10
	for _, c := range cs {
		_, _ = x.docker.ContainerStop(ctx, c.ID, client.ContainerStopOptions{Timeout: &grace})
		if _, err := x.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	if l.Project != "" {
		byProject := make(client.Filters).Add("label", "com.docker.compose.project="+l.Project)
		if nets, err := x.docker.NetworkList(ctx, client.NetworkListOptions{Filters: byProject}); err == nil {
			for _, n := range nets.Items {
				_, _ = x.docker.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{})
			}
		}
		if x.Remote() {
			return x.removeStackFolders(ctx, l.ServiceID, l.PurgeProject)
		}
	}
	return nil
}

func (x *Engine) cleanVolumes(ctx context.Context, l Leftover) error {
	vols := slices.Clone(l.Volumes)
	if l.Project != "" && l.PurgeProject {
		res, err := x.docker.VolumeList(ctx, client.VolumeListOptions{
			Filters: make(client.Filters).Add("label", "com.docker.compose.project="+l.Project)})
		if err != nil {
			return err
		}
		for _, v := range res.Items {
			vols = append(vols, v.Name)
		}
	}
	for _, v := range vols {
		if _, err := x.docker.VolumeRemove(ctx, v, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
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

// DeployMustWait tells whether the server a service is to run on doesn't
// answer now. It asks the server: after a start of Passify nothing is known
// of it yet.
func (e *Engine) DeployMustWait(ctx context.Context, s store.Service) bool {
	id, err := e.ServerID(ctx, s.Spec.Server)
	if err != nil || id == "" {
		return false // the deploy says what is wrong
	}
	x, err := e.on(ctx, id)
	if err != nil {
		return !e.serverGone(ctx, id)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = x.docker.Ping(ctx, client.PingOptions{})
	return err != nil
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
		l := leftover(s, sp, id, purge)
		if s.DeployedRevision > 0 && s.DeployedRevision != s.Revision {
			// What runs there is the deployed spec, not the edited one.
			if was, err := e.st.Spec(ctx, s.ID, s.DeployedRevision); err == nil {
				w := leftover(s, was, id, purge)
				l.Project, l.PurgeProject = w.Project, w.PurgeProject
				for _, v := range w.Volumes {
					if !slices.Contains(l.Volumes, v) {
						l.Volumes = append(l.Volumes, v)
					}
				}
			}
		}
		if err := e.leaveBehind(ctx, l); err != nil {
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
	e.removeFolders(ctx, s.ID, purge)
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
	if serverID == "" {
		rep.Logf("could not clean up the old server: %v", cause)
		e.main.cleanUpLater(ctx, s.ID)
		return
	}
	if e.serverGone(ctx, serverID) {
		rep.Logf("could not clean up the old server: %v", cause)
		return
	}
	if err := e.leaveBehind(ctx, leftover(s, sp, serverID, false)); err != nil {
		rep.Logf("could not note the old containers for later: %v", err)
		return
	}
	rep.Logf("could not clean up the old server (%v); the old containers are removed when it answers again", cause)
}

// settleLater has what a failed deploy may have left on this view's server
// put right when the server answers again: removed where the service doesn't
// run, and otherwise all but the container that serves.
func (x *Engine) settleLater(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) {
	if x.Remote() && x.Placement(s.ID) != x.server {
		if err := x.leaveBehind(ctx, leftover(s, sp, x.server, false)); err != nil {
			rep.Logf("could not note the new containers for later: %v", err)
			return
		}
		rep.Logf("what this left on the server is removed when it answers again")
		return
	}
	x.cleanUpLater(ctx, s.ID)
	rep.Logf("the containers there are put in order when Docker answers again")
}

// dropTried takes down what a failed deploy started on this view's server,
// when the service doesn't run there: nobody would see it.
func (x *Engine) dropTried(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) {
	ctx = context.WithoutCancel(ctx)
	rep.Logf("removing what was started on %s", serverLabel(x.serverName(ctx)))
	if cs, err := x.containers(ctx, s.ID); err == nil {
		for _, c := range cs { // their output goes with them
			if c.State == container.StateExited || c.State == container.StateRestarting || strings.Contains(c.Status, "unhealthy") {
				x.tailLogs(ctx, rep, containerName(c), 40)
			}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, cleanTimeout)
	defer cancel()
	if err := x.cleanContainers(cctx, leftover(s, sp, x.server, false)); err != nil {
		rep.Logf("%v", err)
		x.settleLater(ctx, rep, s, sp)
	}
	dockerChanged()
}

const unsettledKey = "engine.unsettled"

// unsettled lists the services that wait for a CleanUp, also when the
// operation that left something behind is no longer their last one.
func (e *Engine) unsettled(ctx context.Context) []string {
	var ids []string
	if b, err := e.st.Setting(ctx, unsettledKey); err == nil {
		_ = json.Unmarshal(b, &ids)
	}
	return ids
}

func (e *Engine) editUnsettled(ctx context.Context, serviceID string, on bool) {
	e.leftoverMu.Lock()
	defer e.leftoverMu.Unlock()
	was := e.unsettled(ctx)
	if slices.Contains(was, serviceID) == on {
		return
	}
	ids := slices.DeleteFunc(slices.Clone(was), func(id string) bool { return id == serviceID })
	if on {
		ids = append(ids, serviceID)
	}
	b, _ := json.Marshal(ids)
	if err := e.st.KeepSetting(ctx, unsettledKey, b); err != nil {
		e.log.Warn("note a service to clean up", "service", serviceID, "err", err)
	}
}

func (e *Engine) cleanUpLater(ctx context.Context, serviceID string) {
	e.editUnsettled(ctx, serviceID, true)
}
