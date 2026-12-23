package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// CleanUpKind is the kind of the operation that runs CleanUp.
const CleanUpKind = "clean up"

// CutOff lists the services whose last operation ended with Passify itself
// (a crash, a reboot) or lost its server, or whose CleanUp failed, and that
// can be put right now.
func (e *Engine) CutOff(ctx context.Context) []string {
	var out []string
	for _, o := range e.noteCutOff(ctx) {
		if _, err := e.at(ctx, o.ServiceID); err != nil {
			continue // its server is away: later
		}
		out = append(out, o.ServiceID)
	}
	for _, id := range e.unsettled(ctx) {
		if _, err := e.st.Service(ctx, id); errors.Is(err, store.ErrNotFound) {
			e.editUnsettled(ctx, id, false)
			continue
		}
		if _, err := e.at(ctx, id); err == nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// noteCutOff returns the operations that were cut off, and has their services
// wait for a CleanUp until one succeeds. An operation is only found while it
// is its service's last one, and a newer one may fail without having touched
// anything.
func (e *Engine) noteCutOff(ctx context.Context) []store.Operation {
	list, err := e.st.InterruptedOps(ctx, CleanUpKind)
	if err != nil {
		e.log.Warn("read interrupted operations", "err", err)
		return nil
	}
	list = slices.DeleteFunc(list, func(o store.Operation) bool {
		return o.Kind == "delete" || o.Kind == "restore" // nothing to go back to: the owner tries again
	})
	for _, o := range list {
		if e.upgradePending(ctx, o.ServiceID) == nil { // else that puts it right
			e.cleanUpLater(ctx, o.ServiceID)
		}
	}
	return list
}

// CleanUp ends what an operation that was cut off left behind: containers
// that never served go, and the one that did runs, or doesn't, as the owner
// wants. Nothing is removed before the one that serves is known.
func (e *Engine) CleanUp(ctx context.Context, rep *ops.Reporter, serviceID string) (err error) {
	e = e.main
	defer func() {
		if err == nil {
			e.editUnsettled(context.WithoutCancel(ctx), serviceID, false)
		}
	}()
	s, err := e.st.Service(ctx, serviceID)
	if err != nil {
		return err
	}
	sync := func() {
		if err := e.SyncRoutes(ctx); err != nil {
			rep.Logf("warning: proxy update failed: %v", err) // the next sync tries again
		}
	}
	if IsSharedDeploy(s.LiveImage) {
		sync()
		return e.cleanUpShared(ctx, rep, s)
	}
	if e.upgradePending(ctx, s.ID) != nil || e.convertPending(ctx, s.ID, nil) != nil {
		return nil // that puts it right
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return err
	}
	sp, wanted := s.Spec, s.Spec
	if s.DeployedRevision > 0 {
		if sp, err = e.st.Spec(ctx, s.ID, s.DeployedRevision); err != nil {
			return err
		}
	}
	var done error
	switch {
	case s.DeployedRevision == 0:
		done = x.removeOthers(ctx, rep, s.ID, "", sp.Grace()) // it never ran
	case s.Kind == spec.KindCompose:
		s.Spec = sp
		done = x.cleanUpStack(ctx, rep, s)
	case s.Kind == spec.KindStatic && !x.Remote(): // files, no container
	default:
		var ok bool
		if ok, done = x.cleanUpContainers(ctx, rep, s, sp); !ok {
			return done
		}
	}
	if s.DeployedRevision > 0 && x.meshActive(ctx) && (s.Kind != spec.KindStatic || x.Remote()) {
		// A deploy to another server takes the address along.
		if err := x.ownAddr(ctx, s, sp); err != nil {
			done = errors.Join(done, err)
		}
	}
	// A deploy to another server, or from one, may have left some there.
	for _, y := range e.allViews(ctx) {
		if y != x {
			done = errors.Join(done, y.removeOthers(ctx, rep, s.ID, "", sp.Grace()))
		}
	}
	if id, err := e.ServerID(ctx, wanted.Server); err == nil && id != x.server {
		if _, err := e.on(ctx, id); err != nil { // away: later
			done = errors.Join(done, e.leaveBehind(ctx, leftover(s, wanted, id, false)))
		}
	}
	dockerChanged()
	sync()
	return done
}

// ownAddr makes a service's address in the mesh one of this view's server.
func (x *Engine) ownAddr(ctx context.Context, s store.Service, sp *spec.Service) error {
	var ports []int
	if s.Kind == spec.KindCompose {
		for p := range StackPorts(sp) {
			if p > 0 {
				ports = append(ports, p)
			}
		}
		slices.Sort(ports)
	} else {
		ports = x.servicePorts(ctx, sp, s.LiveImage)
	}
	_, err := x.ensureMeshAddr(ctx, s.ID, ports)
	return err
}

// cleanUpContainers leaves a service the container that served last. ok is
// false when that one is not known: then nothing was touched.
func (x *Engine) cleanUpContainers(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) (ok bool, err error) {
	if x.Live(s.ID) == "" {
		if err := x.discoverLive(ctx); err != nil { // its server has just come back
			return false, err
		}
	}
	live := x.Live(s.ID)
	if live == "" {
		rep.Logf("no container of it is left: deploy it again")
		return false, nil
	}
	in, err := x.docker.ContainerInspect(ctx, live, client.ContainerInspectOptions{})
	if err != nil {
		return false, err
	}
	if rev, _ := strconv.Atoi(in.Container.Config.Labels[LabelRevision]); rev > s.DeployedRevision && s.Desired == "running" {
		// Cut off just when it had taken over.
		if sp, err = x.st.Spec(ctx, s.ID, rev); err != nil {
			return false, err
		}
		if err := x.st.MarkDeployed(ctx, s.ID, rev, in.Container.Config.Image); err != nil {
			return false, err
		}
	}
	others := func(running func(container.Summary)) error {
		list, err := x.containers(ctx, s.ID)
		for _, c := range list {
			if containerName(c) != live && c.State == container.StateRunning {
				running(c)
			}
		}
		return err
	}
	if !sp.Stateful() {
		// Nothing to save in one that never served: no need for a clean exit.
		_ = others(func(c container.Summary) {
			_, _ = x.docker.ContainerKill(ctx, c.ID, client.ContainerKillOptions{Signal: "KILL"})
		})
	}
	left := x.removeOthers(ctx, rep, s.ID, live, sp.Grace())
	if sp.Stateful() && left != nil {
		// Never two on the same data.
		busy := false
		if err := others(func(container.Summary) { busy = true }); err != nil || busy {
			return true, errors.Join(left, err)
		}
	}
	if s.Desired == "running" {
		// What was cut off may have been stopping it.
		if err := x.settleStop(ctx, live, sp.Grace()); err != nil {
			return true, err
		}
		if in, err = x.docker.ContainerInspect(ctx, live, client.ContainerInspectOptions{}); err != nil {
			return true, err
		}
	}
	switch up := in.Container.State.Running || in.Container.State.Restarting; {
	case up && s.Desired == "stopped":
		if err := x.stop(ctx, rep, live, sp.Grace()); err != nil {
			return true, err
		}
	case !up && s.Desired == "running":
		if err := x.checkExternal(ctx, s, sp); err != nil {
			return true, err
		}
		if err := x.startOnly(ctx, rep, s.ID, live, sp.Grace()); err != nil {
			return true, err
		}
		rep.Logf("started %s again", live)
		if err := x.waitHealthy(ctx, rep, live, sp); err != nil {
			rep.Logf("it isn't healthy: %v", err)
		}
	default:
		rep.Logf("%s is as it should be", live)
	}
	return true, left
}

// cleanUpStack finishes what compose had begun: a container that was to
// replace another goes when that one is still there, and the rest runs, or
// doesn't, as the owner wants.
func (x *Engine) cleanUpStack(ctx context.Context, rep *ops.Reporter, s store.Service) error {
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return err
	}
	if s.Desired != "running" {
		for _, c := range list {
			if c.State == container.StateRunning || c.State == container.StateRestarting {
				return x.main.composeRun(ctx, rep, s, "stop")
			}
		}
		return nil
	}
	for _, c := range list {
		if c.State == container.StateRunning { // or on its way down
			if err := x.settleCompose(ctx, c.ID, 10); err != nil && !cerrdefs.IsNotFound(err) {
				return err
			}
		}
	}
	if list, err = x.stackContainers(ctx, s); err != nil {
		return err
	}
	place := func(c container.Summary) string {
		return c.Labels[composeServiceLabel] + " " + cmp.Or(c.Labels["com.docker.compose.container-number"], "1")
	}
	older := map[string]bool{} // places that have a container which was started
	replaced := map[string]bool{}
	oneShots := false
	for _, c := range list {
		if c.State != container.StateCreated {
			older[place(c)] = true
		}
		oneShots = oneShots || finished(ctx, x.docker, c)
	}
	rest := false
	for _, c := range list {
		switch {
		case c.State == container.StateCreated && older[place(c)]:
			if _, err := x.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{}); err != nil {
				return fmt.Errorf("remove %s: %w", containerName(c), err)
			}
			replaced[place(c)] = true
			rep.Logf("removed %s, which was to replace a container that is still there; deploy again to get the new version", containerName(c))
		case c.State == container.StateCreated, c.State == container.StateExited:
			rest = true
		}
	}
	if rest && !oneShots {
		return x.main.composeRun(ctx, rep, s, "start")
	}
	// Ones that had done their work must not do it again.
	for _, c := range list {
		start := c.State == container.StateCreated && !older[place(c)]
		if c.State == container.StateExited {
			in, err := x.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
			if err != nil {
				return err
			}
			p := in.Container.HostConfig.RestartPolicy
			start = replaced[place(c)] || p.IsAlways() || p.IsUnlessStopped()
		}
		if !start {
			continue
		}
		if _, err := x.docker.ContainerStart(ctx, c.ID, client.ContainerStartOptions{}); err != nil {
			return fmt.Errorf("start %s: %w", containerName(c), err)
		}
		rep.Logf("started %s", containerName(c))
	}
	if x.Remote() || x.meshActive(ctx) {
		return x.rememberStack(ctx, s)
	}
	return nil
}

// cleanUpShared closes a stopped database or bucket on a shared server: a
// stop that was cut off may have left it open. The next start opens it, and
// one that runs is opened again the way it was deployed.
func (e *Engine) cleanUpShared(ctx context.Context, rep *ops.Reporter, s store.Service) error {
	sp, err := e.st.Spec(ctx, s.ID, s.DeployedRevision)
	if err != nil {
		return err
	}
	stopped := s.Desired == "stopped"
	if sp.Kind == spec.KindBucket {
		if !e.storageRunning(ctx) {
			return errors.New("the shared storage server isn't running")
		}
		if stopped {
			return e.closeBucket(ctx, s, sp.Bucket)
		}
		return e.setupOne(ctx, rep, s, SharedStorageName, sp)
	}
	if !e.sharedRunning(ctx) {
		return errors.New("the shared Postgres server isn't running")
	}
	return e.sharedLogin(ctx, sp.Database, !stopped)
}
