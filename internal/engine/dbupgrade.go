package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Upgrading a database to another major version. The servers can't read
// each other's files, so the data is copied from the old version into the
// new one, into a volume of its own:
//
//  1. While the database still serves: pull the image, check disk space,
//     start the new version next to it and check that it has everything
//     the data needs.
//  2. Stop the database, start its old version again without any network,
//     copy everything over, and compare the two.
//  3. Deploy the new version under the service's name.
//
// The old volume is never written to and stays for a week. Until the new
// version serves, any failure starts the old container again. What is
// going on is written down first, so a Passify that was killed on the way
// puts things right when it is back.
//
// From the moment the new version may be on the network, apps may have
// written to it. Its volume is never deleted from then on (going back keeps
// it as a copy), and the old container isn't started before it is written
// down that the way is back: the two sides never take turns.

// LabelUpgrade marks the containers a database upgrade starts for itself.
const LabelUpgrade = "dev.passify.upgrade"

// dbUpgrade is an upgrade that is not finished.
type dbUpgrade struct {
	ServiceID string `json:"serviceId"`
	Server    string `json:"server,omitempty"` // id
	Old       string `json:"old"`              // the container that served before
	Volume    string `json:"volume"`           // the new Docker volume
	// Revision is the service's before the upgrade. NewRevision is the one
	// with the new version: set once everything is copied and checked,
	// just before it is deployed.
	Revision    int `json:"revision"`
	NewRevision int `json:"newRevision,omitempty"`
	// Back: the new version didn't make it; only going back is left.
	Back bool `json:"back,omitempty"`
	// Kept: no upgrade but a return to this old copy, which Volume is.
	Kept string `json:"kept,omitempty"`
	// Drop: volumes to delete with the service, which was purged.
	Drop []string `json:"drop,omitempty"`
}

const upgradesKey = "engine.upgrades"

func (e *Engine) upgrades(ctx context.Context) map[string]dbUpgrade {
	all := map[string]dbUpgrade{}
	if b, err := e.st.Setting(ctx, upgradesKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	return all
}

func (e *Engine) saveUpgrade(ctx context.Context, u dbUpgrade) error {
	e.main.upgradeMu.Lock()
	defer e.main.upgradeMu.Unlock()
	all := e.upgrades(ctx)
	all[u.ServiceID] = u
	b, _ := json.Marshal(all)
	return e.st.SetSetting(ctx, upgradesKey, b)
}

func (e *Engine) forgetUpgrade(ctx context.Context, serviceID string) error {
	e.main.upgradeMu.Lock()
	defer e.main.upgradeMu.Unlock()
	all := e.upgrades(ctx)
	delete(all, serviceID)
	b, _ := json.Marshal(all)
	return e.st.SetSetting(ctx, upgradesKey, b)
}

// UnfinishedUpgrades lists the services with an upgrade under way or
// interrupted.
func (e *Engine) UnfinishedUpgrades(ctx context.Context) []string {
	return slices.Sorted(maps.Keys(e.upgrades(ctx)))
}

// UpgradeUnreachable: the server an upgrade runs on doesn't answer now.
func (e *Engine) UpgradeUnreachable(ctx context.Context, serviceID string) bool {
	srv := e.upgrades(ctx)[serviceID].Server
	_, err := e.on(ctx, srv)
	return err != nil && !e.serverGone(ctx, srv)
}

// otherDataKey marks deploys that change a database's data on purpose. The
// caller puts the old container back when one fails.
type otherDataKey struct{}

// UpgradePending: an upgrade of the service is under way or interrupted.
func (e *Engine) UpgradePending(ctx context.Context, serviceID string) bool {
	_, ok := e.upgrades(ctx)[serviceID]
	return ok
}

// ErrOtherVersion: a deploy would start a database on data of another
// major version.
type ErrOtherVersion struct{ Engine, From, To string }

func (e *ErrOtherVersion) Error() string {
	if spec.CompareSeries(e.To, e.From) < 0 {
		return fmt.Sprintf("the data is %s %s and an older version (%s) can't read it", e.Engine, e.From, e.To)
	}
	return fmt.Sprintf("%s %s can't read the data of %s %s as it is: upgrade the database instead (panel: the database, Upgrade; MCP and API: services.database.upgrade), which copies it over",
		e.Engine, e.To, e.Engine, e.From)
}

// OtherVersion says whether a change between two settings of a database
// needs its data copied.
func OtherVersion(old, new *spec.Service) error {
	if old == nil || new == nil || old.Database == nil || new.Database == nil || old.Server != new.Server || old.IsShared() {
		return nil
	}
	a, b := old.Database, new.Database
	if a.Engine != b.Engine {
		return fmt.Errorf("a database can't change from %s to %s: create a new one", a.EngineName(), b.EngineName())
	}
	if spec.CompareSeries(a.Series(), b.Series()) != 0 {
		return &ErrOtherVersion{Engine: a.EngineName(), From: a.Series(), To: b.Series()}
	}
	return nil
}

// upgradePending fails while an interrupted upgrade isn't put right: its
// containers may still run on the database's volume.
func (e *Engine) upgradePending(ctx context.Context, serviceID string) error {
	if ctx.Value(otherDataKey{}) == nil && e.UpgradePending(ctx, serviceID) {
		return errors.New("an upgrade of this database was interrupted and is being put right; try again in a moment")
	}
	return e.convertPending(ctx, serviceID, nil)
}

// sameData fails before a database starts on data that isn't meant for it:
// another major version's, or while an upgrade is unfinished.
func (x *Engine) sameData(ctx context.Context, s store.Service, sp *spec.Service) error {
	if sp.Kind != spec.KindDatabase || ctx.Value(otherDataKey{}) != nil {
		return nil
	}
	if err := x.upgradePending(ctx, s.ID); err != nil {
		return err
	}
	now, err := x.st.Service(ctx, s.ID)
	if err != nil || now.DeployedRevision == 0 || x.main.Placement(s.ID) != x.server {
		return nil // nothing is there yet
	}
	was, err := x.st.Spec(ctx, s.ID, now.DeployedRevision)
	if err != nil || was.Database == nil {
		return nil
	}
	if err := OtherVersion(was, sp); err != nil {
		return err
	}
	i, j := was.DataVolume(), sp.DataVolume()
	if i < 0 || j < 0 {
		return nil
	}
	from, to := dockerVolume(s.ID, was.Volumes[i]), dockerVolume(s.ID, sp.Volumes[j])
	old := slices.ContainsFunc(x.main.KeptCopies(ctx, s.ID), func(k Kept) bool { return slices.Contains(k.Volumes, to) })
	if from != to && (old || was.Database.Volume != "" || sp.Database.Volume != "") {
		return errors.New("these settings are from before the database was upgraded and name its old data; go back to the old version under Databases instead")
	}
	return nil
}

// setVersion makes sp run the version and data that from does.
func setVersion(sp, from *spec.Service) {
	i, j := sp.DataVolume(), from.DataVolume()
	d, f := sp.Database, from.Database
	d.Version, d.CustomImage, d.Volume = f.Version, f.CustomImage, f.Volume
	if i >= 0 && j >= 0 {
		sp.Volumes = slices.Clone(sp.Volumes)
		sp.Volumes[i] = from.Volumes[j]
	}
}

func cloneSpec(sp *spec.Service) *spec.Service {
	b, _ := json.Marshal(sp)
	var out spec.Service
	_ = json.Unmarshal(b, &out)
	return &out
}

// UpgradeSteps are the steps of an upgrade, for its operation.
func UpgradeSteps(sp *spec.Service) []string {
	return append([]string{"Check", "Stop", "Copy", "Compare"}, append(DeploySteps(sp), "Finish")...)
}

// CheckUpgrade refuses an upgrade that can't work, from settings alone.
func (e *Engine) CheckUpgrade(ctx context.Context, s store.Service, version, image string) (*spec.Service, error) {
	sp := s.Spec
	if sp == nil || sp.Kind != spec.KindDatabase || sp.Database == nil {
		return nil, errors.New("only databases are upgraded this way")
	}
	d := sp.Database
	switch {
	case d.Shared:
		return nil, errors.New("a shared database has the version of the shared server")
	case d.Engine != spec.EnginePostgres && d.Engine != spec.EngineMySQL && d.Engine != spec.EngineMariaDB:
		return nil, fmt.Errorf("%s upgrades its files itself: change the version and deploy", d.EngineName())
	case s.DeployedRevision == 0:
		return nil, errors.New("it was never deployed: change the version and deploy")
	case s.Revision != s.DeployedRevision:
		return nil, errors.New("it has changes that aren't deployed yet: deploy or undo them first")
	case version == "":
		return nil, errors.New("name the version to upgrade to")
	case d.CustomImage != "" && image == "":
		return nil, fmt.Errorf("it runs the image %s: name the image of the new version too", d.CustomImage)
	}
	next := cloneSpec(sp)
	next.Database.Version, next.Database.CustomImage = version, image
	switch from, to := d.Series(), next.Database.Series(); {
	case from == "" || to == "":
		return nil, fmt.Errorf("can't tell the major version of %q", cmpOr(version, d.Version))
	case spec.CompareSeries(from, to) == 0:
		return nil, fmt.Errorf("%s and %s share their data format: change the version in the settings and deploy", d.Version, version)
	case spec.CompareSeries(from, to) > 0:
		return nil, fmt.Errorf("%s is older than %s: a database can only go up", to, from)
	}
	if v := (&spec.DB{Engine: d.Engine, Version: version}).Series(); image != "" && v != next.Database.Series() {
		// The folder the data goes to follows from the version.
		return nil, fmt.Errorf("the image %s is version %s, not %s: give both the same", image, next.Database.Series(), version)
	}
	i := sp.DataVolume()
	if i < 0 {
		return nil, errors.New("can't tell which of its volumes holds the data")
	}
	if sp.Volumes[i].Source != "" {
		return nil, fmt.Errorf("its data is in a folder of the server (%s): upgrade it by hand, or move it into a volume first", sp.Volumes[i].Source)
	}
	target := sp.Volumes[i].Target
	if target == d.DataDir() {
		target = next.Database.DataDir()
	}
	name := "data-" + strings.ReplaceAll(next.Database.Series(), ".", "-") + "-" + suffix()
	next.Database.Volume = name
	next.Volumes[i] = spec.Volume{Name: name, Target: target}
	if err := next.Validate(); err != nil {
		return nil, err
	}
	return next, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// UpgradeDatabase moves a database to another major version. next comes
// from CheckUpgrade.
func (e *Engine) UpgradeDatabase(ctx context.Context, rep *ops.Reporter, s store.Service, next *spec.Service, actor string) (err error) {
	e = e.main
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return err
	}
	old := e.Live(s.ID)
	if old == "" {
		return errNoLive
	}
	if err := e.upgradePending(ctx, s.ID); err != nil {
		return err
	}
	was, err := e.resolved(ctx, s.EnvID, s.Spec)
	if err != nil {
		return err
	}
	will, err := e.resolved(ctx, s.EnvID, next)
	if err != nil {
		return err
	}
	from, to := was.Database, will.Database

	rep.Step("Check")
	rep.Logf("%s %s to %s", from.EngineName(), from.Version, to.Version)
	in, err := x.docker.ContainerInspect(ctx, old, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	if !in.Container.State.Running {
		return errors.New("the database is stopped: start it first, so it can be checked")
	}
	if err := x.checkExternal(ctx, s, was); err != nil {
		return err
	}
	w := rep.Writer()
	perr := x.pull(ctx, to.Image(), w)
	w.Flush()
	if perr != nil {
		if !x.imageExists(ctx, to.Image()) {
			return perr
		}
		rep.Logf("pull failed, using the local copy: %v", perr)
	}
	// The old version runs again later from exactly the image it runs now.
	oldImage := in.Container.Image

	u := dbUpgrade{ServiceID: s.ID, Server: x.server, Old: old, Volume: volumeName(s.ID, to.Volume), Revision: s.DeployedRevision}
	if err := e.saveUpgrade(ctx, u); err != nil {
		return err
	}
	stopped := false
	defer func() {
		if err == nil {
			return
		}
		x.afterFailure(ctx, rep, u, stopped)
	}()
	if err := x.checkSpace(ctx, rep, old, "", u.Volume); err != nil {
		return err
	}
	fresh, err := x.startAlone(ctx, s, will, to.Image(), "new", false)
	if err != nil {
		return fmt.Errorf("start %s: %w", to.Image(), err)
	}
	src, dst := dbEnd{x, old, from}, dbEnd{x, fresh, to}
	if err := dataInVolume(ctx, src, was); err != nil {
		return err
	}
	if err := dataInVolume(ctx, dst, will); err != nil {
		return err
	}
	if err := missingInTarget(ctx, src, dst); err != nil {
		return err
	}
	left, err := notCopied(ctx, src)
	if err != nil {
		return err
	}
	rep.Logf("%s has everything the data needs", to.Image())
	if len(left) > 0 {
		rep.Logf("not copied, set it up again afterwards: %s", strings.Join(left, "; "))
	}

	rep.Step("Stop")
	rep.Logf("the database is not available from now until the new version starts")
	stopped = true
	began := time.Now()
	if err := x.stop(ctx, rep, old, was.Grace()); err != nil {
		return err
	}
	if err := x.stopLabelled(ctx, rep, s.ID, old, was.Grace(), LabelService); err != nil {
		return err
	}

	rep.Step("Copy")
	alone, err := x.startAlone(ctx, s, was, oldImage, "old", true)
	if err != nil {
		return fmt.Errorf("start the old version without its network: %w", err)
	}
	src.ctr = alone
	if err := copyDatabases(ctx, rep, src, dst); err != nil {
		return err
	}
	for _, c := range []string{alone, fresh} {
		// A clean stop, so the new version finds its files in order.
		if err := x.stop(ctx, rep, c, max(was.Grace(), 120)); err != nil {
			return err
		}
		in, err := x.docker.ContainerInspect(ctx, c, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if c == fresh && in.Container.State.ExitCode != 0 {
			return fmt.Errorf("the new version didn't stop cleanly (exit code %d)", in.Container.State.ExitCode)
		}
		if _, err := x.docker.ContainerRemove(ctx, c, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			return err
		}
	}
	saved, err := e.st.UpdateSpec(ctx, s.ID, s.Revision, actor, next)
	if err != nil {
		return err
	}
	u.NewRevision = saved.Revision
	if err := e.saveUpgrade(ctx, u); err != nil {
		return err
	}
	if err := e.Deploy(context.WithValue(ctx, otherDataKey{}, true), rep, saved, next, saved.Revision); err != nil {
		return err
	}
	rep.Logf("the database was away for %s", time.Since(began).Round(time.Second))
	// From here on the new version has data of its own: never go back.
	bg := context.WithoutCancel(ctx)
	if err := x.finishUpgrade(bg, u); err != nil {
		e.log.Warn("database upgrade: keep the old volume", "service", s.ID, "err", err)
	}
	rep.Logf("the old data stays until %s; go back to it or delete it under Databases", time.Now().Add(KeepFor).Format("2 January"))
	rep.Step("Finish")
	if err := refreshStatistics(bg, dbEnd{x, e.Live(s.ID), to}); err != nil {
		rep.Logf("could not update the statistics, queries may be slow for a while: %v", err)
	}
	if len(left) > 0 {
		rep.Logf("to set up again, it was not copied: %s", strings.Join(left, "; "))
	}
	return nil
}

// afterFailure ends an upgrade, or a return to an old copy, that didn't
// get through: closed when the new side serves after all, undone otherwise.
func (x *Engine) afterFailure(ctx context.Context, rep *ops.Reporter, u dbUpgrade, start bool) {
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	if now, err := x.st.Service(bg, u.ServiceID); err == nil && u.NewRevision > 0 && now.DeployedRevision >= u.NewRevision {
		if err := x.finishUpgrade(bg, u); err != nil {
			x.log.Warn("database upgrade: keep the old volume", "service", u.ServiceID, "err", err)
		}
		return
	}
	if err := x.undoUpgrade(bg, rep, u, start); err != nil {
		rep.Logf("could not put the old version back yet (%v); Passify tries again", err)
	}
}

// dataInVolume makes sure a server keeps its data in the service's data
// volume: a copy that went elsewhere would be gone with the container.
func dataInVolume(ctx context.Context, s dbEnd, sp *spec.Service) error {
	var ls []string
	var err error
	if s.d.Engine == spec.EnginePostgres {
		ls, err = s.lines(ctx, pgEnv(s.d, "template1"), "SHOW data_directory;", pgQuery)
	} else {
		ls, err = s.lines(ctx, mysqlEnv(s.d), "SELECT @@datadir;", mysqlQuery)
	}
	if err != nil {
		return err
	}
	dir, want := "", sp.Volumes[sp.DataVolume()].Target
	if len(ls) > 0 {
		dir = strings.TrimSuffix(ls[0], "/")
	}
	if dir != want && !strings.HasPrefix(dir, strings.TrimSuffix(want, "/")+"/") {
		return fmt.Errorf("%s keeps its data in %s, but the volume is at %s", s.d.Image(), dir, want)
	}
	return nil
}

// checkSpace makes the new volume and sees whether the data fits next to
// the old copy. dir is the data's folder in the container, when that may be
// a folder of the server instead of a volume.
func (x *Engine) checkSpace(ctx context.Context, rep *ops.Reporter, ctr, dir, vol string) error {
	ctx, err := x.withCLI(ctx)
	if err != nil {
		return err
	}
	size, err := x.dataSize(ctx, ctr, dir)
	if err != nil {
		return err
	}
	if err := x.volumeHelper(ctx); err != nil {
		return err
	}
	var out strings.Builder
	if err := runDocker(ctx, nil, &out, "run", "--rm", "--network", "none", "-v", vol+":/v", volumeHelperImage, "df", "-Pk", "/v"); err != nil {
		return err
	}
	f := strings.Fields(lastLine(out.String()))
	if len(f) < 4 {
		return fmt.Errorf("can't tell the free disk space: %q", out.String())
	}
	free, _ := strconv.ParseInt(f[3], 10, 64)
	free <<= 10
	// The write-ahead log of the restore comes on top.
	need := size + size/5 + min(size, 1<<30) + 200<<20
	rep.Logf("the data takes %s; %s of disk space are free", humanBytes(size), humanBytes(free))
	if free < need {
		return fmt.Errorf("not enough disk space: the copy needs about %s, %s are free", humanBytes(need), humanBytes(free))
	}
	return nil
}

// dataSize is how much a database's running container has in its volumes, and
// in the folder of the server that dir is in.
func (x *Engine) dataSize(ctx context.Context, ctr, dir string) (int64, error) {
	in, err := x.docker.ContainerInspect(ctx, ctr, client.ContainerInspectOptions{})
	if err != nil {
		return 0, err
	}
	var total int64
	for _, m := range in.Container.Mounts {
		if m.Type != "volume" && !(m.Type == "bind" && dir != "" && strings.HasPrefix(dir+"/", strings.TrimSuffix(m.Destination, "/")+"/")) {
			continue
		}
		var out strings.Builder
		if err := runDocker(ctx, nil, &out, "exec", "-u", "0", ctr, "du", "-sk", m.Destination); err != nil && out.Len() == 0 {
			return 0, err
		}
		var kb int64
		_, _ = fmt.Sscan(lastLine(out.String()), &kb)
		total += kb << 10
	}
	return total, nil
}

// startAlone runs a database's server on its data with no network at all
// and waits until it answers. It never restarts by itself.
func (x *Engine) startAlone(ctx context.Context, s store.Service, sp *spec.Service, image, role string, readOnly bool) (string, error) {
	cfg, hc, err := x.containerConfig(s, sp, s.Revision, image)
	if err != nil {
		return "", err
	}
	x.oldHealth(cfg)
	cfg.Labels = map[string]string{LabelManaged: "true", LabelUpgrade: s.ID}
	if readOnly && sp.Database.Engine == spec.EnginePostgres {
		// Nobody can reach it, but it has background jobs of its own.
		if len(cfg.Cmd) == 0 {
			cfg.Cmd = []string{"postgres"}
		}
		if cfg.Cmd[0] == "postgres" {
			cfg.Cmd = append(slices.Clone(cfg.Cmd), "-c", "default_transaction_read_only=on")
		}
	}
	if e := sp.Database.Engine; e == spec.EngineMySQL || e == spec.EngineMariaDB {
		// Its scheduled jobs would change the data while it is copied; the
		// binary log would double what a restore writes.
		args := []string{"--event-scheduler=OFF"}
		if !readOnly {
			args = append(args, "--skip-log-bin")
		}
		if len(cfg.Cmd) == 0 || strings.HasPrefix(cfg.Cmd[0], "-") || cfg.Cmd[0] == "mysqld" || cfg.Cmd[0] == "mariadbd" {
			cfg.Cmd = append(slices.Clone(cfg.Cmd), args...)
		}
	}
	hc.NetworkMode = "none"
	hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
	name := slug(s.Project, s.Environment, s.Name) + "-upgrade-" + role + "-" + suffix()
	res, err := x.docker.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: hc})
	if err != nil {
		return "", err
	}
	if x.Remote() {
		if err := x.copyFiles(ctx, res.ID, sp); err != nil {
			return "", err
		}
	}
	if _, err := x.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return "", err
	}
	if err := x.waitDatabase(ctx, name, 15*time.Minute); err != nil {
		return "", err
	}
	return name, nil
}

// waitDatabase waits for a container's health check to pass.
func (x *Engine) waitDatabase(ctx context.Context, ctr string, timeout time.Duration) error {
	for deadline := time.Now().Add(timeout); ; {
		res, err := x.docker.ContainerInspect(ctx, ctr, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		st := res.Container.State
		if !st.Running {
			return fmt.Errorf("it exited with code %d: %s", st.ExitCode, x.lastOutput(ctx, ctr))
		}
		if st.Health != nil && st.Health.Status == container.Healthy {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("it didn't answer within %s: %s", timeout, x.lastOutput(ctx, ctr))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// lastOutput is the last line a container printed that says something.
func (x *Engine) lastOutput(ctx context.Context, ctr string) string {
	cctx, err := x.withCLI(ctx)
	if err != nil {
		return ""
	}
	var out strings.Builder
	_ = run(cctx, &out, "", cliEnvOf(cctx), "docker", "logs", "--tail", "20", ctr)
	ls := strings.Split(strings.TrimSpace(out.String()), "\n")
	for _, l := range slices.Backward(ls) {
		if u := strings.ToUpper(l); strings.Contains(u, "FATAL") || strings.Contains(u, "ERROR") {
			return strings.TrimSpace(l)
		}
	}
	return strings.TrimSpace(ls[len(ls)-1])
}

// removeUpgradeContainers removes what an upgrade started for itself.
func (x *Engine) removeUpgradeContainers(ctx context.Context, serviceID string) error {
	res, err := x.docker.ContainerList(ctx, client.ContainerListOptions{All: true,
		Filters: make(client.Filters).Add("label", LabelUpgrade+"="+serviceID)})
	if err != nil {
		return err
	}
	grace := 60
	for _, c := range res.Items {
		if c.State == container.StateRunning {
			// The one on the old volume deserves a clean stop.
			_, _ = x.docker.ContainerStop(ctx, c.ID, client.ContainerStopOptions{Timeout: &grace})
		}
		if _, err := x.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// undoUpgrade puts a service back to how it ran before an upgrade.
func (x *Engine) undoUpgrade(ctx context.Context, rep *ops.Reporter, u dbUpgrade, start bool) error {
	e := x.main
	rep.Logf("going back to the old version")
	if u.NewRevision > 0 && !u.Back {
		u.Back = true
		if err := e.saveUpgrade(ctx, u); err != nil {
			return err
		}
	}
	if err := x.removeUpgradeContainers(ctx, u.ServiceID); err != nil {
		return err
	}
	if u.NewRevision == 0 && u.Kept == "" {
		// Nothing ever used it. It may be what fills the disk, so it goes
		// before anything else is started or saved.
		if _, err := x.docker.VolumeRemove(ctx, u.Volume, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			rep.Logf("could not delete the unfinished copy %s: %v", u.Volume, err)
		}
	}
	// The settings next: nothing may start the new version again.
	s, err := e.st.Service(ctx, u.ServiceID)
	if err != nil {
		return err
	}
	was, err := e.st.Spec(ctx, u.ServiceID, u.Revision)
	if err != nil {
		return err
	}
	if s.Spec.Database.DataVolume() != was.Database.DataVolume() {
		back := cloneSpec(s.Spec)
		setVersion(back, was)
		if s, err = e.st.UpdateSpec(ctx, s.ID, s.Revision, "Passify (undone)", back); err != nil {
			return err
		}
	}
	if s.Revision != s.DeployedRevision && spec.Diff(was, s.Spec).Effect == "none" { // else other changes wait for a deploy
		if err := e.st.MarkDeployed(ctx, s.ID, s.Revision, s.LiveImage); err != nil {
			return err
		}
	}
	// A new version that was being deployed.
	if err := x.removeOthers(ctx, rep, u.ServiceID, u.Old, 60); err != nil {
		return err
	}
	if u.NewRevision > 0 && u.Kept == "" {
		// Apps may have reached it for a moment.
		tried, err := e.st.Spec(ctx, u.ServiceID, u.NewRevision)
		if err != nil {
			return err
		}
		if err := e.keepVersion(ctx, s, tried, x.server, u.NewRevision, " (unfinished upgrade)"); err != nil {
			return err
		}
	}
	if start && u.Old != "" {
		if err := x.startOnly(ctx, rep, u.ServiceID, u.Old, was.Grace()); err != nil {
			return fmt.Errorf("start %s: %w", u.Old, err)
		}
		if err := x.waitDatabase(ctx, u.Old, 4*time.Minute); err != nil {
			return fmt.Errorf("the old version: %w", err)
		}
		rep.Logf("the old version is running again")
	}
	x.setLive(u.ServiceID, u.Old)
	return e.forgetUpgrade(ctx, u.ServiceID)
}

// finishUpgrade keeps the data the service left for a while and closes the
// books.
func (x *Engine) finishUpgrade(ctx context.Context, u dbUpgrade) error {
	e := x.main
	was, err := e.st.Spec(ctx, u.ServiceID, u.Revision)
	if err != nil {
		return err
	}
	s, err := e.st.Service(ctx, u.ServiceID)
	if err != nil {
		return err
	}
	if err := e.keepVersion(ctx, s, was, x.server, u.Revision, ""); err != nil {
		return err
	}
	if u.Kept != "" {
		if err := e.forgetKept(ctx, u.Kept); err != nil {
			return err
		}
	}
	return e.forgetUpgrade(ctx, u.ServiceID)
}

// keepVersion writes down the data of a version a database left.
func (e *Engine) keepVersion(ctx context.Context, s store.Service, was *spec.Service, server string, rev int, note string) error {
	v := was.Volumes[was.DataVolume()]
	return e.keep(ctx, Kept{ServiceID: s.ID, Service: s.Project + "." + s.Environment + "." + s.Name, Kind: "upgrade",
		Label: was.Database.EngineName() + " " + was.Database.Version + note, Server: server, Volumes: []string{dockerVolume(s.ID, v)},
		External: v.External != "", Revision: rev})
}

// ResumeUpgrade puts an interrupted upgrade right: finished when everything
// was copied, undone otherwise.
func (e *Engine) ResumeUpgrade(ctx context.Context, rep *ops.Reporter, serviceID string) error {
	e = e.main
	u, ok := e.upgrades(ctx)[serviceID]
	if !ok {
		return nil
	}
	x, err := e.on(ctx, u.Server)
	if err != nil {
		if e.serverGone(ctx, u.Server) {
			return e.forgetUpgrade(ctx, serviceID)
		}
		return err
	}
	s, err := e.st.Service(ctx, serviceID)
	if errors.Is(err, store.ErrNotFound) {
		return x.abandonUpgrade(ctx, serviceID)
	} else if err != nil {
		return err
	}
	rep.Logf("Passify stopped in the middle of upgrading this database")
	switch {
	case u.Back || u.NewRevision == 0:
	case s.DeployedRevision >= u.NewRevision:
		rep.Logf("the new version had started already")
		return x.finishUpgrade(ctx, u)
	default:
		// The new version may have served for a moment before Passify
		// stopped, and the old one hasn't since: on with the new one.
		rep.Logf("everything was copied: starting the new version")
		err := x.redeployUpgrade(ctx, rep, s, u)
		if err == nil {
			return x.finishUpgrade(context.WithoutCancel(ctx), u)
		}
		rep.Logf("the new version didn't start: %v", err)
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	return x.undoUpgrade(bg, rep, u, true)
}

func (x *Engine) redeployUpgrade(ctx context.Context, rep *ops.Reporter, s store.Service, u dbUpgrade) error {
	next, err := x.st.Spec(ctx, s.ID, u.NewRevision)
	if err != nil {
		return err
	}
	if err := x.removeUpgradeContainers(ctx, s.ID); err != nil {
		return err
	}
	if err := x.removeOthers(ctx, rep, s.ID, u.Old, 60); err != nil {
		return err
	}
	x.setLive(s.ID, u.Old)
	return x.main.Deploy(context.WithValue(ctx, otherDataKey{}, true), rep, s, next, u.NewRevision)
}

// purgeUpgrade notes the volumes of an unfinished upgrade for deletion with
// the service.
func (e *Engine) purgeUpgrade(ctx context.Context, s store.Service) error {
	u, ok := e.upgrades(ctx)[s.ID]
	if !ok {
		return nil
	}
	for _, rev := range []int{u.Revision, u.NewRevision} {
		sp, err := e.st.Spec(ctx, s.ID, rev)
		if err != nil {
			continue
		}
		if i := sp.DataVolume(); i >= 0 && sp.Volumes[i].Name != "" {
			u.Drop = append(u.Drop, dockerVolume(s.ID, sp.Volumes[i]))
		}
	}
	return e.saveUpgrade(ctx, u)
}

// abandonUpgrade removes what an unfinished upgrade left, when the service
// is deleted and its containers are gone.
func (x *Engine) abandonUpgrade(ctx context.Context, serviceID string) error {
	u, ok := x.upgrades(ctx)[serviceID]
	if !ok {
		return nil
	}
	if err := x.removeUpgradeContainers(ctx, serviceID); err != nil {
		return err
	}
	drop := u.Drop
	if u.NewRevision == 0 && u.Kept == "" {
		drop = append(drop, u.Volume)
	}
	for _, v := range drop {
		if _, err := x.docker.VolumeRemove(ctx, v, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("volume %s: %w", v, err)
		}
	}
	return x.forgetUpgrade(ctx, serviceID)
}

// SwitchBack runs a database on an old copy of its data again. The data it
// leaves is kept in turn. It is written down like an upgrade, so one that
// was interrupted is put right the same way.
func (e *Engine) SwitchBack(ctx context.Context, rep *ops.Reporter, s store.Service, k Kept, actor string) (err error) {
	e = e.main
	if err := e.upgradePending(ctx, s.ID); err != nil {
		return err
	}
	if s.Revision != s.DeployedRevision {
		return errors.New("it has changes that aren't deployed yet: deploy or undo them first")
	}
	if at := e.Placement(s.ID); at != k.Server {
		return errors.New("the service has moved to another server since; move it back first")
	}
	was, err := e.st.Spec(ctx, s.ID, k.Revision)
	if err != nil {
		return err
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return err
	}
	for _, v := range k.Volumes {
		// Docker would make a missing volume, and the database start empty.
		if _, err := x.docker.VolumeInspect(ctx, v, client.VolumeInspectOptions{}); err != nil {
			return fmt.Errorf("the old data: %w", err)
		}
	}
	u := dbUpgrade{ServiceID: s.ID, Server: x.server, Old: e.Live(s.ID), Volume: k.Volumes[0], Revision: s.DeployedRevision, Kept: k.ID}
	if err := e.saveUpgrade(ctx, u); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			x.afterFailure(ctx, rep, u, true)
		}
	}()
	next := cloneSpec(s.Spec)
	setVersion(next, was)
	saved, err := e.st.UpdateSpec(ctx, s.ID, s.Revision, actor, next)
	if err != nil {
		return err
	}
	u.NewRevision = saved.Revision
	if err := e.saveUpgrade(ctx, u); err != nil {
		return err
	}
	if err := e.Deploy(context.WithValue(ctx, otherDataKey{}, true), rep, saved, next, saved.Revision); err != nil {
		return err
	}
	if err := x.finishUpgrade(context.WithoutCancel(ctx), u); err != nil {
		e.log.Warn("back to an old copy: keep the data it left", "service", s.ID, "err", err)
	}
	return nil
}

// refreshStatistics lets the query planner know the copied data.
func refreshStatistics(ctx context.Context, db dbEnd) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if db.d.Engine != spec.EnginePostgres {
		return nil // MySQL and MariaDB keep them up by themselves
	}
	return db.exec(ctx, pgEnv(db.d, "template1"), nil, new(strings.Builder), `exec vacuumdb -U "$PFY_U" --all --analyze-in-stages --quiet --no-password`)
}
