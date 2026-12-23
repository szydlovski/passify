package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"

	"passify/internal/mesh"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// A service can take its data along to another server:
//
//  1. While it still runs: get its image to the other server and look at
//     both disks.
//  2. Stop it, copy every volume over, and compare both sides file by file.
//  3. Deploy it on the other server.
//
// The old volumes are only read, and stay for a week. Until the service runs
// on the other server, any failure starts it again where it was. What is
// going on is written down first, as for a database upgrade (dbupgrade.go),
// so a move that was cut off is finished or undone, never left half done.

// dataMove is a move that is not finished.
type dataMove struct {
	ServiceID string `json:"serviceId"`
	Name      string `json:"name"` // project.environment.service
	From      string `json:"from"` // server ids, "" the main server
	To        string `json:"to"`
	// Volumes are the Docker volumes, named alike on both servers. Copying:
	// the ones on the new server are this move's.
	Volumes []string `json:"volumes"`
	Copying bool     `json:"copying,omitempty"`
	// Old is the container that served before; Stopped are a stack's, with
	// the restart policy they get back.
	Old     string             `json:"old,omitempty"`
	Project string             `json:"project,omitempty"` // a stack's compose project
	Stopped []stoppedContainer `json:"stopped,omitempty"`
	Commit  string             `json:"commit,omitempty"` // what a stack runs from Git
	// Image is the build an app from Git runs: a move never builds.
	Image string `json:"image,omitempty"`
	// Revision is the service's before. NewRevision is the one on the new
	// server: set once everything is copied, just before it is deployed.
	Revision    int `json:"revision"`
	NewRevision int `json:"newRevision,omitempty"`
	// Back: the new server didn't work out; only going back is left.
	Back bool `json:"back,omitempty"`
	// Addr is its address in the mesh before.
	Addr string `json:"addr,omitempty"`
}

// arrived: the service runs on the new server. An undo marks a newer revision
// as deployed too, so once one began, that says nothing.
func (m dataMove) arrived(s store.Service) bool {
	return m.NewRevision > 0 && !m.Back && s.DeployedRevision >= m.NewRevision
}

// copied: everything is on the new server, and it hasn't failed there.
func (m dataMove) copied() bool { return m.NewRevision > 0 && !m.Back }

const movesKey = "engine.moves"

func (e *Engine) moves(ctx context.Context) map[string]dataMove {
	all := map[string]dataMove{}
	if b, err := e.st.Setting(ctx, movesKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	return all
}

func (e *Engine) editMoves(ctx context.Context, fn func(map[string]dataMove)) error {
	e.main.upgradeMu.Lock()
	defer e.main.upgradeMu.Unlock()
	all := e.moves(ctx)
	fn(all)
	b, _ := json.Marshal(all)
	return e.st.SetSetting(ctx, movesKey, b)
}

func (e *Engine) saveMove(ctx context.Context, m dataMove) error {
	return e.editMoves(ctx, func(all map[string]dataMove) { all[m.ServiceID] = m })
}

func (e *Engine) forgetMove(ctx context.Context, serviceID string) error {
	return e.editMoves(ctx, func(all map[string]dataMove) { delete(all, serviceID) })
}

// UnfinishedMoves lists the services whose move is under way or was cut off.
func (e *Engine) UnfinishedMoves(ctx context.Context) []string {
	return slices.Sorted(maps.Keys(e.moves(ctx)))
}

// MoveMustWait: a cut-off move can't be put right yet. Until everything is
// copied, the old server must answer. The new one is only waited for while
// patient, because without it the service goes back to where it was.
func (e *Engine) MoveMustWait(ctx context.Context, serviceID string, patient bool) bool {
	m := e.moves(ctx)[serviceID]
	away := func(id string) bool {
		_, err := e.on(ctx, id)
		return err != nil && !e.serverGone(ctx, id)
	}
	if m.copied() && !away(m.To) {
		return false
	}
	return away(m.From) || patient && away(m.To)
}

// MovePending is why nothing else may touch a service now: its move to
// another server is under way or being put right.
func (e *Engine) MovePending(ctx context.Context, serviceID string) error {
	return e.movePending(ctx, serviceID)
}

// Moving tells whether a move with data from or to a server is on its way.
func (e *Engine) Moving(ctx context.Context, serverID string) bool {
	for _, m := range e.moves(ctx) {
		if m.From == serverID || m.To == serverID {
			return true
		}
	}
	return false
}

// MovingFrom lists the services whose cut-off move waits for a server.
func (e *Engine) MovingFrom(ctx context.Context, serverID string) []string {
	var out []string
	for id, m := range e.moves(ctx) {
		if m.From == serverID {
			out = append(out, id)
		}
	}
	return out
}

func (e *Engine) movePending(ctx context.Context, serviceID string) error {
	if ctx.Value(otherDataKey{}) != nil {
		return nil
	}
	if m, ok := e.moves(ctx)[serviceID]; ok {
		if _, err := e.on(ctx, m.From); err != nil && !m.copied() {
			return errors.New("its move to another server was cut off and waits for the old server, which doesn't answer. If that one is gone for good, remove it with force")
		}
		return errors.New("it is being moved to another server; try again when that is done")
	}
	return nil
}

// OnMoved installs what follows once a service runs on another server with
// its data: callers are the services that must be deployed again to find it.
func (e *Engine) OnMoved(fn func(ctx context.Context, serviceID string, callers []string)) {
	e.main.relocated = fn
}

// MovePlan says what moving a service with its data takes.
type MovePlan struct {
	From    string       `json:"from"` // server names, "" the main server
	To      string       `json:"to"`
	Volumes []MoveVolume `json:"volumes"`
	Bytes   int64        `json:"bytes"`
	Free    int64        `json:"free"` // on the new server
	// Replaces are volumes on the new server that hold data of this service
	// from before and are deleted first.
	Replaces []string `json:"replaces,omitempty"`
	// Callers are deployed again after the move, to find it at its new
	// address.
	Callers []string `json:"callers,omitempty"`
	// Notes are things the owner should know.
	Notes []string `json:"notes,omitempty"`

	toID string
}

// MoveVolume is one volume of a move.
type MoveVolume struct {
	Name   string `json:"name"`
	Volume string `json:"volume"` // Docker's name
	Bytes  int64  `json:"bytes"`

	labels map[string]string
}

// ErrNoData: the service has nothing to take along.
var ErrNoData = errors.New("it keeps no data in volumes: change its server and deploy")

// PlanMove checks whether a service can take its data to another server,
// and says how much that is. It changes nothing.
func (e *Engine) PlanMove(ctx context.Context, s store.Service, to string) (*MovePlan, error) {
	e = e.main
	sp := s.Spec
	switch {
	case sp.OnSharedServer():
		return nil, errors.New("it lives on a shared server, which runs on the main server; create a dedicated one there and restore a backup into it")
	case sp.Kind == spec.KindStatic:
		return nil, ErrNoData
	case s.DeployedRevision == 0:
		return nil, errors.New("it isn't deployed yet: change its server instead")
	case s.Revision != s.DeployedRevision:
		return nil, errors.New("it has changes that aren't deployed yet: deploy or undo them first")
	case s.Desired != "running":
		return nil, errors.New("it is stopped: start it first, so it is known to work before it moves")
	}
	if err := e.upgradePending(ctx, s.ID); err != nil {
		return nil, err
	}
	p := &MovePlan{From: sp.Server, To: to, Volumes: []MoveVolume{}}
	var err error
	if p.toID, err = e.ServerID(ctx, to); err != nil {
		return nil, err
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	y, err := e.on(ctx, p.toID)
	if err != nil {
		return nil, err
	}
	if x == y {
		return nil, fmt.Errorf("it runs on %s already", serverLabel(to))
	}
	vols, err := x.movable(ctx, s, p)
	if err != nil {
		return nil, err
	}
	if len(vols) == 0 {
		return nil, ErrNoData
	}
	xctx, err := x.withCLI(ctx)
	if err != nil {
		return nil, err
	}
	yctx, err := y.withCLI(ctx)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(x.volumeHelper(xctx), y.volumeHelper(yctx)); err != nil {
		return nil, err
	}
	for _, name := range sortedKeys(vols) {
		v := MoveVolume{Name: name, Volume: vols[name]}
		in, err := x.docker.VolumeInspect(ctx, v.Volume, client.VolumeInspectOptions{})
		if err != nil {
			return nil, fmt.Errorf("volume %s: %w", name, err)
		}
		if in.Volume.Driver != "local" || len(in.Volume.Options) > 0 {
			return nil, fmt.Errorf("volume %s is not on the server's own disk (driver %s), so it can't be copied: change the server without the data, and give the volume the same settings there", name, in.Volume.Driver)
		}
		v.labels = in.Volume.Labels
		users, err := x.volumeUsers(ctx, v.Volume, s.ID)
		if err != nil {
			return nil, err
		}
		if len(users) > 0 {
			return nil, fmt.Errorf("volume %s is also used by %s, which would lose it", name, strings.Join(users, ", "))
		}
		if v.Bytes, err = volumeSize(xctx, v.Volume); err != nil {
			return nil, err
		}
		p.Bytes += v.Bytes
		if there, err := y.docker.VolumeInspect(ctx, v.Volume, client.VolumeInspectOptions{}); err == nil {
			const project = "com.docker.compose.project"
			if there.Volume.Labels[project] != v.labels[project] {
				return nil, fmt.Errorf("%s has a volume %s of something else", serverLabel(to), v.Volume)
			}
			if user, err := y.holds(ctx, v.Volume, s); err != nil {
				return nil, err
			} else if user != "" {
				return nil, fmt.Errorf("on %s the container %s uses the volume %s", serverLabel(to), user, v.Volume)
			}
			var out strings.Builder
			if err := runDocker(yctx, nil, &out, "run", "--rm", "--network", "none", "-v", v.Volume+":/v:ro", volumeHelperImage, "ls", "-A", "/v"); err != nil {
				return nil, err
			}
			if strings.TrimSpace(out.String()) != "" {
				p.Replaces = append(p.Replaces, name)
			}
		} else if !cerrdefs.IsNotFound(err) {
			return nil, err
		}
		p.Volumes = append(p.Volumes, v)
	}
	if err := y.checkExternal(ctx, s, sp); err != nil {
		return nil, fmt.Errorf("on %s: %w", serverLabel(to), err)
	}
	if p.Free, err = diskFree(yctx); err != nil {
		return nil, err
	}
	if need := p.Bytes + p.Bytes/10 + 200<<20; p.Free < need {
		return nil, fmt.Errorf("not enough disk space on %s: the copy needs about %s, %s are free", serverLabel(to), humanBytes(need), humanBytes(p.Free))
	}
	p.Notes = append(p.Notes, "Access lists (ACLs) and extended attributes of files aren't copied; owners, permissions and links are.")
	if y.meshActive(ctx) {
		var stacks []string
		p.Callers, stacks = e.callersOf(ctx, s)
		for _, o := range stacks {
			p.Notes = append(p.Notes, fmt.Sprintf("%s runs a compose file from Git, so it isn't deployed again by itself. Deploy it after the move if it calls %s by name.", o, s.Name))
		}
	}
	for _, k := range e.KeptCopies(ctx, s.ID) {
		if k.Server == y.server && k.Unfinished && len(p.Replaces) > 0 {
			p.Notes = append(p.Notes, fmt.Sprintf("The data on %s is from a move that failed on %s. If the service wrote anything there before it failed, only that copy has it.", serverLabel(to), k.Since.Format("2 January 15:04")))
		}
	}
	return p, nil
}

// movable are a service's volumes by name. It fails for data that can't be
// copied.
func (x *Engine) movable(ctx context.Context, s store.Service, p *MovePlan) (map[string]string, error) {
	const hint = "back it up and restore it on the other server instead"
	if s.Spec.Kind != spec.KindCompose {
		out := map[string]string{}
		for _, v := range s.Spec.Volumes {
			switch {
			case v.External != "":
				return nil, fmt.Errorf("the volume %s was there before the service, and other programs on that server may count on it; %s", v.External, hint)
			case v.Name == "":
				return nil, fmt.Errorf("it uses the folder %s of its server, which can't be moved; %s", v.Source, hint)
			}
			out[v.Name] = volumeName(s.ID, v.Name)
		}
		return out, nil
	}
	if dirs := x.main.composeDataDirs(ctx, s); len(dirs) > 0 {
		return nil, fmt.Errorf("the stack uses folders of its server (%s), which can't be moved; %s", strings.Join(dirs, ", "), hint)
	}
	dir, file, err := x.main.composePaths(s)
	if err != nil {
		return nil, err
	}
	raw, err := output(ctx, dir, nil, "docker", "compose", "-p", composeProject(s), "-f", file, "config", "--format", "json", "--no-env-resolution")
	if err != nil {
		return nil, fmt.Errorf("read the compose file: %w: %s", err, lastLine(raw))
	}
	var doc struct {
		Volumes map[string]struct {
			External any `json:"external"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("read the compose file: %w", err)
	}
	for _, name := range sortedKeys(doc.Volumes) {
		if ext := doc.Volumes[name].External; ext != nil && ext != false {
			return nil, fmt.Errorf("the volume %s belongs to someone else on that server (external in the compose file); %s", name, hint)
		}
	}
	all, err := x.main.ServiceVolumes(ctx, s)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, v := range all {
		known[v] = true
	}
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		for _, m := range c.Mounts {
			if m.Type == "volume" && !known[m.Name] && hexName.MatchString(m.Name) {
				p.Notes = append(p.Notes, fmt.Sprintf("%s keeps %s in a volume without a name, which stays behind. Give it a name in the compose file if it matters.", c.Labels[composeServiceLabel], m.Destination))
			}
		}
	}
	slices.Sort(p.Notes)
	p.Notes = slices.Compact(p.Notes)
	return all, nil
}

// volumeSizeScript prints the space a volume takes in KiB, and what its files
// take when they are written out in full: a copy fills the holes of sparse
// files. A file with several names counts once.
const volumeSizeScript = `set -e; du -sk /v | cut -f1
find /v -type f -print0 | xargs -0 -r stat -c '%i %s' | awk '!seen[$1]++ { n += $2 } END { printf "%.0f\n", n }'`

func volumeSize(ctx context.Context, vol string) (int64, error) {
	var out strings.Builder
	if err := runDocker(ctx, nil, &out, "run", "--rm", "--network", "none", "-v", vol+":/v:ro", volumeHelperImage, "sh", "-c", volumeSizeScript); err != nil {
		return 0, err
	}
	f := strings.Fields(out.String())
	if len(f) != 2 {
		return 0, fmt.Errorf("can't tell the size of volume %s: %q", vol, out.String())
	}
	kb, err := strconv.ParseInt(f[0], 10, 64)
	full, ferr := strconv.ParseInt(f[1], 10, 64)
	if err := errors.Join(err, ferr); err != nil {
		return 0, fmt.Errorf("can't tell the size of volume %s: %w", vol, err)
	}
	return max(kb<<10, full), nil
}

// diskFree is the space left where Docker keeps volumes.
func diskFree(ctx context.Context) (int64, error) {
	var out strings.Builder
	if err := runDocker(ctx, nil, &out, "run", "--rm", "--network", "none", volumeHelperImage, "df", "-Pk", "/"); err != nil {
		return 0, err
	}
	f := strings.Fields(lastLine(out.String()))
	if len(f) < 4 {
		return 0, fmt.Errorf("can't tell the free disk space: %q", out.String())
	}
	n, err := strconv.ParseInt(f[3], 10, 64)
	return n << 10, err
}

// MoveSteps are the steps of a move, for its operation.
func MoveSteps(sp *spec.Service) []string {
	steps := []string{"Check", "Prepare the new server", "Stop", "Copy"}
	if sp.Git != nil && sp.Kind != spec.KindCompose {
		return append(steps, ReuseSteps(sp)...)
	}
	return append(steps, DeploySteps(sp)...)
}

// MoveWithData runs a service on another server, with its data. replace
// agrees to deleting what MovePlan.Replaces names.
func (e *Engine) MoveWithData(ctx context.Context, rep *ops.Reporter, s store.Service, to string, replace bool, actor string) (err error) {
	e = e.main
	rep.Step("Check")
	s, err = e.st.Service(ctx, s.ID) // it may have changed while the plan was made
	if err != nil {
		return err
	}
	p, err := e.PlanMove(ctx, s, to)
	if err != nil {
		return err
	}
	if len(p.Replaces) > 0 && !replace {
		return fmt.Errorf("%s still has data of this service from before (%s)", serverLabel(to), strings.Join(p.Replaces, ", "))
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return err
	}
	y, err := e.on(ctx, p.toID)
	if err != nil {
		return err
	}
	sp, err := e.resolved(ctx, s.EnvID, s.Spec)
	if err != nil {
		return err
	}
	rep.Logf("%s in %d volumes from %s to %s, where %s are free", humanBytes(p.Bytes), len(p.Volumes), serverLabel(p.From), serverLabel(p.To), humanBytes(p.Free))
	m := dataMove{ServiceID: s.ID, Name: s.Project + "." + s.Environment + "." + s.Name, From: x.server, To: y.server, Revision: s.DeployedRevision}
	if x.meshActive(ctx) {
		m.Addr = x.meshAddrs(ctx)[s.ID].Addr
	}
	for _, v := range p.Volumes {
		m.Volumes = append(m.Volumes, v.Volume)
	}
	if sp.Kind == spec.KindCompose {
		s.Spec = sp
		m.Project = composeProject(s)
		if dir, _, err := e.composePaths(s); err == nil && sp.Git != nil {
			sha, _ := output(ctx, dir, nil, "git", "rev-parse", "HEAD")
			m.Commit = strings.TrimSpace(sha)
		}
	} else {
		if m.Old = e.Live(s.ID); m.Old == "" {
			return errNoLive
		}
		if sp.Git != nil {
			m.Image = s.LiveImage
		}
	}

	rep.Step("Prepare the new server")
	// Containers the service left there earlier would hold on to the volumes.
	if err := y.comingBack(ctx, rep, s); err != nil {
		return err
	}
	if err := y.cleanContainers(ctx, Leftover{ServiceID: s.ID, Project: m.Project}); err != nil {
		return fmt.Errorf("remove its old containers on %s: %w; nothing was changed", serverLabel(to), err)
	}
	if err := y.prepareMove(ctx, rep, s, sp, m); err != nil {
		return fmt.Errorf("prepare %s: %w; nothing was changed", serverLabel(to), err)
	}
	if err := e.saveMove(ctx, m); err != nil {
		return err
	}
	// No new job starts from here on.
	if err := x.jobsDone(ctx, rep, s.ID); err != nil {
		return errors.Join(err, e.forgetMove(context.WithoutCancel(ctx), s.ID))
	}
	defer func() {
		if err != nil {
			e.afterMove(ctx, rep, m)
		}
	}()

	base := ctx
	ctx, stopWatch := e.whileReachable(base, moveLost, x.server, y.server)
	defer func() {
		if lost := context.Cause(ctx); err != nil && errors.Is(lost, errServerLost) {
			err = lost
		}
		stopWatch()
	}()

	rep.Step("Stop")
	rep.Logf("the service is not available from now until it runs on %s", serverLabel(to))
	began := time.Now()
	if sp.Kind == spec.KindCompose {
		err = x.stopStack(ctx, rep, s, &m)
	} else {
		if err = x.stop(ctx, rep, m.Old, sp.Grace()); err == nil {
			err = x.onlyOne(ctx, rep, s.ID, m.Old, sp.Grace())
		}
	}
	if err != nil {
		return err
	}

	rep.Step("Copy")
	// Older copies there are deleted now or overwritten: not kept any more.
	for _, k := range e.KeptCopies(ctx, s.ID) {
		if k.Server == y.server && slices.ContainsFunc(k.Volumes, func(v string) bool { return slices.Contains(m.Volumes, v) }) {
			if err := e.forgetKept(ctx, k.ID); err != nil {
				return err
			}
		}
	}
	m.Copying = true
	if err := e.saveMove(ctx, m); err != nil {
		return err
	}
	for _, v := range p.Volumes {
		if err := copyVolume(ctx, rep, x, y, s.ID, v); err != nil {
			return fmt.Errorf("volume %s: %w", v.Name, err)
		}
	}

	// s.Spec may be filled in with variables: save the one from the store.
	full, err := e.st.Spec(ctx, s.ID, s.Revision)
	if err != nil {
		return err
	}
	next := cloneSpec(full)
	next.Server = y.serverName(ctx) // it may have been renamed since
	saved, err := e.st.UpdateSpec(ctx, s.ID, s.Revision, actor, next)
	if err != nil {
		return err
	}
	m.NewRevision = saved.Revision
	if err := e.saveMove(ctx, m); err != nil {
		return err
	}
	// The old server isn't needed any more.
	stopWatch()
	ctx, stopWatch = e.whileReachable(base, moveLost, y.server)
	if err := e.Deploy(m.deployCtx(ctx), rep, saved, next, saved.Revision); err != nil {
		return err
	}
	rep.Logf("the service was away for %s", time.Since(began).Round(time.Second))
	if err := e.finishMove(context.WithoutCancel(ctx), m); err != nil {
		e.log.Warn("move: keep the old data", "service", s.ID, "err", err)
	}
	rep.Logf("the old copy on %s stays until %s; delete it earlier under Settings, Volumes & files", serverLabel(p.From), time.Now().Add(KeepFor).Format("2 January"))
	return nil
}

func (m dataMove) deployCtx(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, otherDataKey{}, true)
	if m.Commit != "" {
		ctx = context.WithValue(ctx, commitKey{}, m.Commit)
	}
	if m.Image != "" {
		ctx = WithReuse(ctx, m.Image)
	}
	return ctx
}

// prepareOnlyKey ends a stack's deploy once its images are on the server.
type prepareOnlyKey struct{}

// prepareMove gets the images a service needs to this view's server, while
// it still runs on the other.
func (y *Engine) prepareMove(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, m dataMove) error {
	if sp.Kind == spec.KindCompose {
		next := cloneSpec(sp)
		if next.Server = ""; y.Remote() {
			next.Server = y.serverName(ctx)
		}
		return y.main.deployCompose(context.WithValue(m.deployCtx(ctx), prepareOnlyKey{}, true), rep, s, next, s.DeployedRevision)
	}
	cctx, err := y.withCLI(ctx)
	if err != nil {
		return err
	}
	image, what := sp.Image, ""
	switch {
	case m.Image != "":
		image = m.Image
	case sp.Kind == spec.KindDatabase:
		image = sp.Database.Image()
	case sp.Kind == spec.KindBucket:
		image, what = sp.Bucket.Image(), "the storage server"
	}
	if strings.HasPrefix(image, "passify/") || strings.HasPrefix(image, mesh.Registry+"/") {
		if y.Remote() {
			_, err := y.ship(cctx, rep, image)
			return err
		}
		if !y.imageExists(ctx, image) {
			return errors.New("the build it runs isn't on the main server any more: deploy it again first")
		}
		return nil
	}
	if y.imageExists(ctx, image) {
		return nil
	}
	w := rep.Writer()
	defer w.Flush()
	var out io.Writer = w
	if what != "" {
		out = io.Discard
	}
	if err := y.pull(cctx, image, out); err != nil {
		if what != "" {
			err = errors.New(strings.ReplaceAll(err.Error(), image, what))
		}
		return err
	}
	return nil
}

// stopStack stops a stack's containers and notes how to start them again.
func (x *Engine) stopStack(ctx context.Context, rep *ops.Reporter, s store.Service, m *dataMove) error {
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return err
	}
	dbs := map[string]bool{}
	if found, err := x.main.ComposeDatabases(ctx, s); err == nil {
		for _, d := range found {
			dbs[d.Service] = true
		}
	}
	for _, c := range list {
		if c.State != container.StateRunning && c.State != container.StateRestarting {
			continue
		}
		in, err := x.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		o := stoppedContainer{ID: c.ID, Name: strings.TrimPrefix(c.Names[0], "/"), DB: dbs[c.Labels[composeServiceLabel]]}
		if h := in.Container.HostConfig; h != nil {
			o.Restart, o.Retries = h.RestartPolicy.Name, h.RestartPolicy.MaximumRetryCount
		}
		m.Stopped = append(m.Stopped, o)
	}
	// The databases last, so nobody loses theirs while working.
	slices.SortStableFunc(m.Stopped, func(a, b stoppedContainer) int { return cmpBool(a.DB, b.DB) })
	if err := x.saveMove(ctx, *m); err != nil {
		return err
	}
	for _, o := range m.Stopped {
		// Not even a restart of the server may start it meanwhile.
		if _, err := x.docker.ContainerUpdate(ctx, o.ID, client.ContainerUpdateOptions{RestartPolicy: &container.RestartPolicy{Name: container.RestartPolicyDisabled}}); err != nil {
			return fmt.Errorf("stop %s: %w", o.Name, err)
		}
		grace := 30
		if o.DB {
			grace = 120
		}
		if err := x.stop(ctx, rep, o.Name, grace); err != nil {
			return err
		}
	}
	return nil
}

// stackSettles waits until what a deploy started stays up: compose is
// content once a container has started.
func (x *Engine) stackSettles(ctx context.Context, s store.Service) error {
	for i := 0; ; i++ {
		list, err := x.stackContainers(ctx, s)
		if err != nil {
			return err
		}
		busy := false
		for _, c := range list {
			in, err := x.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
			if err != nil {
				return err
			}
			st, name := in.Container.State, c.Labels[composeServiceLabel]
			switch {
			case st.Restarting || !st.Running && st.ExitCode != 0:
				return fmt.Errorf("%s exited with code %d: %s", name, st.ExitCode, x.lastOutput(ctx, c.ID))
			case st.Health != nil && st.Health.Status == container.Unhealthy:
				return fmt.Errorf("%s is not healthy: %s", name, x.lastOutput(ctx, c.ID))
			case st.Health != nil && st.Health.Status == container.Starting:
				busy = true
			}
		}
		if i >= 8 && !busy || i >= 300 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// ---- the copy ----

// LabelMove marks the containers that copy a service's data.
const LabelMove = "dev.passify.move"

// dropCopiers removes the ones of a move that was cut off.
func (x *Engine) dropCopiers(ctx context.Context, id string) error {
	res, err := x.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", LabelMove+"="+id)})
	if err != nil {
		return err
	}
	for _, c := range res.Items {
		if _, err := x.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) &&
			!strings.Contains(err.Error(), "already in progress") {
			return err
		}
	}
	return nil
}

// fingerprint sums up a volume: every file's content, owner, mode and time,
// and every folder and link. Sockets are left out; no copy has them.
const fingerprintScript = `set -eo pipefail; export LC_ALL=C; cd /v
{
	find . ! -type s ! -type d -print0 | sort -z | xargs -0 -r stat -c '%f %u %g %s %n'
	find . -type d -print0 | sort -z | xargs -0 -r stat -c '%f %u %g %n'
	find . -type f -print0 | sort -z | xargs -0 -r stat -c '%Y'
	find . -type f -print0 | sort -z | xargs -0 -r sha256sum
	find . -type l -print0 | sort -z | xargs -0 -r -n1 readlink
} | sha256sum | cut -d' ' -f1
find . -type f | wc -l`

func fingerprint(ctx context.Context, id, vol string) (sum, files string, err error) {
	var out strings.Builder
	if err := runDocker(ctx, nil, &out, "run", "--rm", "--label", LabelMove+"="+id, "--network", "none", "-v", vol+":/v:ro", volumeHelperImage, "sh", "-c", fingerprintScript); err != nil {
		return "", "", err
	}
	f := strings.Fields(out.String())
	if len(f) != 2 || len(f[0]) != 64 {
		return "", "", fmt.Errorf("can't read the volume: %q", out.String())
	}
	return f[0], f[1], nil
}

// moveLost is how long a server may be out of reach during a move before the
// move is given up: the service is stopped until then.
const moveLost = 45 * time.Second

var errServerLost = errors.New("the connection to the other server was lost")

// whileReachable ends its context when one of the servers doesn't answer for
// that long. A stream over a dead connection would wait many minutes.
func (e *Engine) whileReachable(ctx context.Context, limit time.Duration, servers ...string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(limit / 15)
		defer t.Stop()
		seen := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			up := true
			for _, id := range servers {
				if _, err := e.on(ctx, id); err != nil {
					up = false
				}
			}
			if up {
				seen = time.Now()
			} else if time.Since(seen) > limit {
				cancel(errServerLost)
				return
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// sameAs fails when a copy of a volume isn't what the original was.
func sameAs(ctx context.Context, id, vol, was string) error {
	now, _, err := fingerprint(ctx, id, vol)
	if err != nil {
		return err
	}
	if was != now {
		return errors.New("the copy is different from the original")
	}
	return nil
}

// copyVolume makes a volume on y with what the one on x holds, and compares
// them. Nothing may run on either.
func copyVolume(ctx context.Context, rep *ops.Reporter, x, y *Engine, id string, v MoveVolume) error {
	xctx, err := x.withCLI(ctx)
	if err != nil {
		return err
	}
	yctx, err := y.withCLI(ctx)
	if err != nil {
		return err
	}
	if err := volumeFree(xctx, v.Volume); err != nil {
		return err
	}
	if _, err := y.docker.VolumeRemove(ctx, v.Volume, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("delete the older one on the new server: %w", err)
	}
	if _, err := y.docker.VolumeCreate(ctx, client.VolumeCreateOptions{Name: v.Volume, Driver: "local", Labels: v.labels}); err != nil {
		return err
	}
	rep.Logf("copying %s (%s)", v.Name, humanBytes(v.Bytes))
	start := time.Now()
	g, gctx := errgroup.WithContext(ctx)
	xctx = withCancelOf(xctx, gctx)
	yctx2 := withCancelOf(yctx, gctx)
	pr, pw := io.Pipe()
	n := &counted{w: pw}
	g.Go(func() error {
		err := runDocker(xctx, nil, n, "run", "--rm", "--label", LabelMove+"="+id, "--network", "none", "-v", v.Volume+":/v:ro", volumeHelperImage,
			"sh", "-c", "set -o pipefail; tar -C /v -cf - . | gzip -1")
		_ = pw.CloseWithError(err)
		return err
	})
	g.Go(func() error {
		err := runDocker(yctx2, pr, io.Discard, "run", "--rm", "-i", "--label", LabelMove+"="+id, "--network", "none", "-v", v.Volume+":/v", volumeHelperImage,
			"tar", "-C", "/v", "-xzf", "-")
		_ = pr.CloseWithError(cmpErr(err, io.ErrClosedPipe))
		return err
	})
	var was, files string
	g.Go(func() (err error) {
		was, files, err = fingerprint(xctx, id, v.Volume)
		return err
	})
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				rep.Logf("%s sent (packed)", humanBytes(n.n.Load()))
			}
		}
	}()
	err = g.Wait()
	close(done)
	if err != nil {
		return err
	}
	if err := sameAs(yctx, id, v.Volume, was); err != nil {
		return err
	}
	rep.Logf("%s: %s files copied and compared in %s", v.Name, files, time.Since(start).Round(100*time.Millisecond))
	return nil
}

// withCancelOf is ctx, ending when other does as well.
func withCancelOf(ctx, other context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	context.AfterFunc(other, cancel)
	return ctx
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

type counted struct {
	w io.Writer
	n atomic.Int64
}

func (c *counted) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// ---- the end of a move ----

// afterMove ends a move that didn't get through: closed when the service
// runs on the new server after all, undone otherwise.
func (e *Engine) afterMove(ctx context.Context, rep *ops.Reporter, m dataMove) {
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
	defer cancel()
	if now, err := e.st.Service(bg, m.ServiceID); err == nil && m.arrived(now) {
		if err := e.finishMove(bg, m); err != nil {
			e.log.Warn("move: keep the old data", "service", m.ServiceID, "err", err)
		}
		return
	}
	if err := e.undoMove(bg, rep, m, true); err != nil {
		rep.Logf("could not start it on the old server yet (%v); Passify tries again", err)
	}
}

func (e *Engine) keepMoved(ctx context.Context, m dataMove, server string, rev int, note string) error {
	name := ""
	if server != "" {
		name = server
		if srv, err := e.st.RemoteServer(ctx, server); err == nil {
			name = srv.Name
		}
	}
	return e.keep(ctx, Kept{ServiceID: m.ServiceID, Service: m.Name, Kind: "move", Label: "copy on " + serverLabel(name) + note,
		Server: server, Volumes: m.Volumes, Revision: rev, Unfinished: note != ""})
}

// holds is another service's container that has a volume, running or not.
func (y *Engine) holds(ctx context.Context, vol string, s store.Service) (string, error) {
	res, err := y.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("volume", vol)})
	if err != nil {
		return "", err
	}
	for _, c := range res.Items {
		if !slices.Contains([]string{c.Labels[LabelService], c.Labels[LabelOneOff], c.Labels[LabelMove]}, s.ID) {
			return containerName(c), nil
		}
	}
	return "", nil
}

// jobsDone waits for the cron jobs a service has running: they write to its
// volumes too.
func (x *Engine) jobsDone(ctx context.Context, rep *ops.Reporter, id string) error {
	until, said := time.Now().Add(5*time.Minute), false
	for {
		res, err := x.docker.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("label", LabelOneOff+"="+id)})
		if err != nil || len(res.Items) == 0 {
			return err
		}
		if time.Now().After(until) {
			return fmt.Errorf("%s still runs: try again when it is done; nothing was changed", containerName(res.Items[0]))
		}
		if !said {
			rep.Logf("waiting for %s to finish", containerName(res.Items[0]))
			said = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (e *Engine) finishMove(ctx context.Context, m dataMove) error {
	if err := e.keepMoved(ctx, m, m.From, m.Revision, ""); err != nil {
		return err
	}
	// A cut-off deploy may not have come to removing the old containers.
	if m.From == "" || !e.serverGone(ctx, m.From) {
		l := Leftover{Server: m.From, ServiceID: m.ServiceID, Name: m.Name, Project: m.Project}
		x, err := e.on(ctx, m.From)
		if err == nil {
			err = x.cleanContainers(ctx, l)
		}
		if err != nil && m.From == "" {
			return err
		}
		if err != nil {
			if err := e.leaveBehind(ctx, l); err != nil {
				return err
			}
		}
	}
	if err := e.tellCallers(ctx, m.ServiceID); err != nil {
		return err
	}
	return e.forgetMove(ctx, m.ServiceID)
}

// tellCallers has the services that know this one by its old address deployed
// again.
func (e *Engine) tellCallers(ctx context.Context, serviceID string) error {
	if e.relocated == nil || !e.meshActive(ctx) {
		return nil
	}
	s, err := e.st.Service(ctx, serviceID)
	if err != nil {
		return err
	}
	callers, _ := e.callersOf(ctx, s)
	e.relocated(ctx, serviceID, callers)
	return nil
}

// undoMove puts a service back on the server it was on; start says whether
// to run it there.
func (e *Engine) undoMove(ctx context.Context, rep *ops.Reporter, m dataMove, start bool) error {
	x, err := e.on(ctx, m.From)
	if err != nil {
		return err
	}
	s, err := e.st.Service(ctx, m.ServiceID)
	if err != nil {
		return err
	}
	was, err := e.st.Spec(ctx, m.ServiceID, m.Revision)
	if err != nil {
		return err
	}
	rep.Logf("going back to %s", serverLabel(was.Server))
	if m.NewRevision > 0 && !m.Back {
		m.Back = true
		if err := e.saveMove(ctx, m); err != nil {
			return err
		}
	}
	if err := x.dropCopiers(ctx, m.ServiceID); err != nil {
		return err
	}
	if m.NewRevision > 0 {
		if err := e.clearTarget(ctx, rep, m); err != nil {
			return err
		}
	}
	// The settings next: nothing may start it over there again.
	if s.Spec.Server != was.Server {
		back := cloneSpec(s.Spec)
		back.Server = was.Server
		if s, err = e.st.UpdateSpec(ctx, s.ID, s.Revision, "Passify (undone)", back); err != nil {
			return err
		}
	}
	if s.Revision != s.DeployedRevision && spec.Diff(was, s.Spec).Effect == "none" { // else other changes wait for a deploy
		if err := e.st.MarkDeployed(ctx, s.ID, s.Revision, s.LiveImage); err != nil {
			return err
		}
	}
	e.setPlaced(m.ServiceID, m.From)
	if x.meshActive(ctx) {
		ports := []int{}
		if m.Project == "" {
			ports = x.servicePorts(ctx, was, s.LiveImage)
		} else {
			for p := range StackPorts(was) {
				if p > 0 {
					ports = append(ports, p)
				}
			}
			slices.Sort(ports)
		}
		addr, err := x.ensureMeshAddr(ctx, m.ServiceID, ports)
		if err != nil {
			return err
		}
		if m.Addr != "" && addr != m.Addr { // the old one was given away
			if err := e.tellCallers(ctx, m.ServiceID); err != nil {
				return err
			}
		}
	}
	if start {
		if err := x.startAgain(ctx, rep, s, was, m); err != nil {
			return err
		}
		rep.Logf("it is running on %s again", serverLabel(was.Server))
	}
	if err := e.SyncRoutes(ctx); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	if m.Copying && m.NewRevision == 0 {
		// It never ran over there: the service needn't wait for this.
		if err := e.clearTarget(ctx, rep, m); err != nil {
			return err
		}
	}
	return e.forgetMove(ctx, m.ServiceID)
}

// startAgain runs on this view's server what a move stopped there.
func (x *Engine) startAgain(ctx context.Context, rep *ops.Reporter, s store.Service, was *spec.Service, m dataMove) error {
	e := x.main
	redeploy := func() error {
		rep.Logf("its containers are gone: deploying it again")
		if err := e.Deploy(m.deployCtx(ctx), rep, s, was, s.DeployedRevision); err != nil {
			return err
		}
		x.restorePolicies(ctx, m.Stopped) // of the containers compose took over
		return nil
	}
	if m.Project != "" {
		for _, o := range m.Stopped {
			if _, err := x.docker.ContainerInspect(ctx, o.ID, client.ContainerInspectOptions{}); cerrdefs.IsNotFound(err) {
				return redeploy()
			}
		}
		if err := x.startStopped(ctx, rep, m.Stopped); err != nil {
			return err
		}
		if x.Remote() || x.meshActive(ctx) {
			s.Spec = was
			return x.rememberStack(ctx, s)
		}
		return nil
	}
	err := x.startOnly(ctx, rep, m.ServiceID, m.Old, was.Grace())
	if cerrdefs.IsNotFound(err) {
		return redeploy()
	}
	if err != nil {
		return fmt.Errorf("start %s: %w", m.Old, err)
	}
	x.setLive(m.ServiceID, m.Old)
	if err := x.waitHealthy(ctx, rep, m.Old, was); err != nil {
		rep.Logf("%s runs, but isn't healthy yet: %v", m.Old, err)
	}
	return nil
}

// clearTarget removes what a move made on the new server. A copy the service
// never ran on is deleted; one it may have written to is kept for a week.
func (e *Engine) clearTarget(ctx context.Context, rep *ops.Reporter, m dataMove) error {
	if e.serverGone(ctx, m.To) && m.To != "" {
		return nil
	}
	l := Leftover{Server: m.To, ServiceID: m.ServiceID, Name: m.Name, Project: m.Project}
	if m.NewRevision == 0 {
		l.Volumes = m.Volumes
	} else if err := e.keepMoved(ctx, m, m.To, m.NewRevision, " (unfinished move)"); err != nil {
		return err
	}
	y, err := e.on(ctx, m.To)
	if err == nil {
		err = y.cleanAll(ctx, l)
	}
	switch {
	case err == nil:
		return nil
	case m.To != "":
		// The service mustn't wait for this.
		rep.Logf("what the move left on the new server is removed later: %v", err)
		return e.leaveBehind(ctx, l)
	case m.NewRevision == 0:
		rep.Logf("the unfinished copy is still there: %v", err)
		return e.keepMoved(ctx, m, m.To, m.Revision, " (unfinished move)")
	}
	return err
}

// ResumeMove puts a cut-off move right: finished when everything was
// copied, undone otherwise.
func (e *Engine) ResumeMove(ctx context.Context, rep *ops.Reporter, serviceID string) error {
	e = e.main
	m, ok := e.moves(ctx)[serviceID]
	if !ok {
		return nil
	}
	s, err := e.st.Service(ctx, serviceID)
	if errors.Is(err, store.ErrNotFound) {
		if m.Copying {
			if err := e.clearTarget(ctx, rep, m); err != nil {
				return err
			}
		}
		return e.forgetMove(ctx, serviceID)
	} else if err != nil {
		return err
	}
	rep.Logf("the move to another server was cut off")
	if m.arrived(s) {
		rep.Logf("the service had started there already")
		return e.finishMove(ctx, m)
	}
	if m.From != "" && e.serverGone(ctx, m.From) && !m.copied() {
		return e.settleThere(ctx, rep, s, m)
	}
	if m.copied() {
		// It may have run over there for a moment, and hasn't here since:
		// on with the new server.
		rep.Logf("everything was copied: starting it on the new server")
		wctx, stopWatch := e.whileReachable(ctx, moveLost, m.To)
		err := e.redeployMove(wctx, rep, s, m)
		stopWatch()
		if err == nil {
			return e.finishMove(context.WithoutCancel(ctx), m)
		}
		rep.Logf("it didn't start there: %v", err)
		if m.From != "" && e.serverGone(ctx, m.From) {
			return e.settleThere(ctx, rep, s, m)
		}
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
	defer cancel()
	return e.undoMove(bg, rep, m, true)
}

// settleThere ends a move whose old server was removed from Passify: there is
// nothing to go back to. What was copied stays on the new server, and the
// owner deploys on it.
func (e *Engine) settleThere(ctx context.Context, rep *ops.Reporter, s store.Service, m dataMove) error {
	if m.Copying && (m.To == "" || !e.serverGone(ctx, m.To)) {
		if err := e.keepMoved(ctx, m, m.To, m.Revision, " (unfinished move)"); err != nil {
			return err
		}
		name := ""
		if y, err := e.on(ctx, m.To); err == nil {
			name = y.serverName(ctx)
			if err := y.dropCopiers(ctx, m.ServiceID); err != nil {
				return err
			}
		} else if srv, err := e.st.RemoteServer(ctx, m.To); err == nil {
			name = srv.Name
		}
		if m.NewRevision > 0 && s.Spec.Server != name {
			next := cloneSpec(s.Spec)
			next.Server = name
			if _, err := e.st.UpdateSpec(ctx, s.ID, s.Revision, "Passify", next); err != nil {
				return err
			}
		}
		whole := "has everything"
		if m.NewRevision == 0 {
			whole = "may not be whole"
		}
		rep.Logf("the old server is gone. The copy on %s %s: deploy the service there to run on it", serverLabel(name), whole)
	}
	return e.forgetMove(ctx, m.ServiceID)
}

func (e *Engine) redeployMove(ctx context.Context, rep *ops.Reporter, s store.Service, m dataMove) error {
	next, err := e.st.Spec(ctx, s.ID, m.NewRevision)
	if err != nil {
		return err
	}
	y, err := e.on(ctx, m.To)
	if err != nil {
		return err
	}
	if err := y.cleanContainers(ctx, Leftover{ServiceID: m.ServiceID, Project: m.Project}); err != nil {
		return err
	}
	if m.Old != "" {
		if x, err := e.on(ctx, m.From); err == nil {
			x.setLive(s.ID, m.Old)
		} // else: what is left there goes when it answers
	}
	e.setPlaced(s.ID, m.From)
	return e.Deploy(m.deployCtx(ctx), rep, s, next, m.NewRevision)
}

// abandonMove ends a cut-off move before the service is deleted.
func (e *Engine) abandonMove(ctx context.Context, rep *ops.Reporter, serviceID string, purge, force bool) error {
	m, ok := e.moves(ctx)[serviceID]
	if !ok {
		return nil
	}
	if now, err := e.st.Service(ctx, serviceID); err == nil && m.arrived(now) {
		return e.finishMove(ctx, m)
	}
	err := e.undoMove(ctx, rep, m, false)
	if err != nil && force {
		// The old server doesn't answer: the copy may be all there is, and
		// goes only when the owner deletes the data too.
		l := Leftover{Server: m.To, ServiceID: m.ServiceID, Name: m.Name, Project: m.Project}
		if m.Copying && purge {
			l.Volumes = m.Volumes
		}
		y, err := e.on(ctx, m.To)
		if err == nil {
			err = y.cleanAll(ctx, l)
		}
		if err != nil && m.To != "" && !e.serverGone(ctx, m.To) {
			err = e.leaveBehind(ctx, l)
		}
		if err != nil && m.To == "" {
			return err
		}
		return e.forgetMove(ctx, serviceID)
	}
	return err
}

// backOnKept: a deploy put a service back on a server where an older copy
// of its data was kept. It runs on that copy now, so it doesn't expire.
func (e *Engine) backOnKept(ctx context.Context, serviceID, server string) {
	for _, k := range e.KeptCopies(ctx, serviceID) {
		if k.Kind == "move" && k.Server == server {
			if err := e.forgetKept(ctx, k.ID); err != nil {
				e.log.Warn("old copy of a service's data is in use again", "service", serviceID, "err", err)
			}
		}
	}
}
