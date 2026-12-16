package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Taking a service over from Dokploy without a rebuild or a data copy.
//
// The new container runs the very image that runs now, with the same
// variables and volumes, and answers to the old name on Dokploy's network.
// So Traefik and the other services keep finding it, whichever side runs
// it, and services move one at a time. An app without a volume overlaps
// with the old one; anything that writes to a volume stops first, and
// comes back if the new one fails. Dokploy's side is only scaled to zero:
// giving a service back scales it up again.

const keyDokploy = "dokploy"

const (
	dokployNotOurs  = "dokploy"
	dokployImported = "imported"
	dokployTaken    = "passify"
)

// dokployRecord links something of Dokploy's to the service made from it.
type dokployRecord struct {
	ServiceID string    `json:"serviceId"`
	State     string    `json:"state"`
	Replicas  uint64    `json:"replicas,omitempty"` // what Dokploy ran
	File      string    `json:"file,omitempty"`     // a stack's compose file in Dokploy
	At        time.Time `json:"at"`
}

func (e *Engine) dokployRecords(ctx context.Context) (map[string]dokployRecord, error) {
	m := map[string]dokployRecord{}
	b, err := e.st.Setting(ctx, keyDokploy)
	if errors.Is(err, store.ErrNotFound) || err == nil && len(b) == 0 {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(b, &m)
}

func (e *Engine) setDokployRecord(ctx context.Context, name string, r dokployRecord) error {
	e.dokployMu.Lock()
	defer e.dokployMu.Unlock()
	m, err := e.dokployRecords(ctx)
	if err != nil {
		return err
	}
	r.At = time.Now().UTC()
	m[name] = r
	b, _ := json.Marshal(m)
	return e.st.SetSetting(ctx, keyDokploy, b)
}

// dokployName is what Dokploy calls the thing a service was made from, ""
// for any other service.
func (e *Engine) dokployName(ctx context.Context, serviceID string) (string, dokployRecord, error) {
	m, err := e.dokployRecords(ctx)
	if err != nil {
		return "", dokployRecord{}, err
	}
	for n, r := range m {
		if r.ServiceID == serviceID {
			return n, r, nil
		}
	}
	return "", dokployRecord{}, nil
}

// Dokploy lists what Dokploy runs here and what became of it.
func (e *Engine) Dokploy(ctx context.Context) ([]DokployItem, error) {
	src, err := e.dokploySource(ctx)
	if err != nil {
		return nil, err
	}
	recs, err := e.dokployRecords(ctx)
	if err != nil {
		return nil, err
	}
	names := src.names()
	for _, n := range sortedKeys(recs) { // a stack taken over runs from Passify's files now
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	out := []DokployItem{}
	for _, n := range names {
		rec := recs[n]
		sv, err := e.st.Service(ctx, rec.ServiceID)
		linked := err == nil // deleted here: it can be imported again
		it, _, err := src.describe(n)
		if err != nil {
			if !linked {
				continue
			}
			it = DokployItem{Name: n, Kind: string(sv.Kind), Suggested: sv.Name, Restart: sv.Kind == spec.KindCompose}
			if sv.Spec != nil {
				it.Domains = domainNames(sv.Spec.Domains)
			}
		}
		it.State = dokployNotOurs
		if linked {
			it.State, it.ServiceID, it.Service = rec.State, sv.ID, sv.Project+"."+sv.Environment+"."+sv.Name
		}
		if it.State == dokployTaken {
			it.Warnings, it.Blocked = nil, ""
			if it.Running {
				it.warn("Dokploy started it again, so it runs twice: stop it in Dokploy, and make CI deploy to Passify")
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// DokploySpec is the spec something of Dokploy's gets here, with its
// variables' values in it.
func (e *Engine) DokploySpec(ctx context.Context, name string) (DokployItem, *spec.Service, error) {
	src, err := e.dokploySource(ctx)
	if err != nil {
		return DokployItem{}, nil, err
	}
	recs, err := e.dokployRecords(ctx)
	if err != nil {
		return DokployItem{}, nil, err
	}
	if sv, err := e.st.Service(ctx, recs[name].ServiceID); err == nil {
		return DokployItem{}, nil, fmt.Errorf("%s was imported already, as %s.%s.%s", name, sv.Project, sv.Environment, sv.Name)
	}
	it, sp, err := src.describe(name)
	if err == nil && it.Blocked != "" {
		err = fmt.Errorf("%s can't be imported: %s", name, it.Blocked)
	}
	it.State = dokployNotOurs
	return it, sp, err
}

// LinkDokploy remembers which service was made from name.
func (e *Engine) LinkDokploy(ctx context.Context, name, serviceID string) error {
	return e.setDokployRecord(ctx, name, dokployRecord{ServiceID: serviceID, State: dokployImported})
}

type takeoverKey struct{}

// checkTakeover keeps an ordinary deploy from running a service next to
// the one Dokploy still runs.
func (e *Engine) checkTakeover(ctx context.Context, serviceID string) error {
	if ctx.Value(takeoverKey{}) != nil {
		return nil
	}
	name, r, err := e.dokployName(ctx, serviceID)
	if err != nil || name == "" || r.State == dokployTaken {
		return err
	}
	return fmt.Errorf("Dokploy still runs it, as %s: take it over first (passify dokploy takeover %s)", name, name)
}

// heldHosts are the domains of services that came from Dokploy, while
// Traefik still has the server's port 443: Caddy can't prove it serves
// them, so asking for certificates would only use up rate limits.
func (e *Engine) heldHosts(ctx context.Context) []string {
	if e.cfg.HTTPSPort == 443 {
		return nil
	}
	recs, err := e.dokployRecords(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range recs {
		if sv, err := e.st.Service(ctx, r.ServiceID); err == nil && sv.Spec != nil {
			for _, d := range sv.Spec.Domains {
				out = append(out, d.Host)
			}
		}
	}
	return out
}

// writesVolume: the service can't overlap with the one it replaces.
func writesVolume(sp *spec.Service) bool {
	return slices.ContainsFunc(sp.Volumes, func(v spec.Volume) bool { return v.External != "" && !v.ReadOnly })
}

const (
	stepStopDokploy  = "Stop in Dokploy"
	stepStartDokploy = "Start in Dokploy"
	stepStopPassify  = "Stop in Passify"
)

// TakeOverSteps are the steps of TakeOver, shown before it runs.
func TakeOverSteps(sp *spec.Service) []string {
	switch {
	case sp.Kind == spec.KindCompose:
		return DeploySteps(sp)
	case writesVolume(sp):
		return append([]string{stepStopDokploy}, ReuseSteps(sp)...)
	}
	return append(ReuseSteps(sp), stepStopDokploy)
}

// GiveBackSteps are the steps of GiveBack.
func GiveBackSteps(sp *spec.Service) []string {
	if sp.Kind == spec.KindCompose || writesVolume(sp) {
		return []string{stepStopPassify, stepStartDokploy}
	}
	return []string{stepStartDokploy, stepStopPassify}
}

// TakeOver moves a service from Dokploy to Passify. When it returns an
// error, the service runs under Dokploy as before, or the error says that
// it doesn't.
func (e *Engine) TakeOver(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) error {
	e = e.main
	name, rec, err := e.dokployName(ctx, s.ID)
	switch {
	case err != nil:
		return err
	case name == "":
		return errors.New("it wasn't imported from Dokploy")
	case rec.State == dokployTaken:
		return errors.New("Passify runs it already")
	case sp.Server != "":
		return errors.New("it runs on the main server; take it over first, then move it")
	}
	ctx = context.WithValue(ctx, takeoverKey{}, true)
	bg := context.WithoutCancel(ctx)

	if sp.Kind == spec.KindCompose {
		src, err := e.dokploySource(ctx)
		if err != nil {
			return err
		}
		cs := src.stack(name)
		if len(cs) == 0 {
			return fmt.Errorf("the stack %s isn't running in Dokploy", name)
		}
		rec.File = cs[0].Labels[composeFilesLabel]
		if err := e.Deploy(ctx, rep, s, sp, rev); err != nil {
			rep.Logf("starting the stack from Dokploy's file again")
			if err2 := e.dokployCompose(bg, name, rec.File); err2 != nil {
				return fmt.Errorf("%w; and the stack didn't come back, deploy it in Dokploy: %v", err, err2)
			}
			return err
		}
		rec.State = dokployTaken
		return e.setDokployRecord(bg, name, rec)
	}

	res, err := e.docker.ServiceInspect(ctx, name, client.ServiceInspectOptions{})
	if err != nil {
		return fmt.Errorf("Dokploy's service %s: %w", name, err)
	}
	r := res.Service.Spec.Mode.Replicated
	if r == nil || r.Replicas == nil || *r.Replicas == 0 {
		return fmt.Errorf("%s is stopped in Dokploy: start it there first, so the version that runs can be taken over", name)
	}
	rec.Replicas = *r.Replicas
	// Everything that can be checked, before anything stops.
	for _, v := range sp.Volumes {
		if v.External == "" {
			continue
		}
		if _, err := e.docker.VolumeInspect(ctx, v.External, client.VolumeInspectOptions{}); err != nil {
			return fmt.Errorf("volume %s: %w", v.External, err)
		}
	}
	image, err := e.takenImage(ctx, name, s)
	if err != nil {
		return err
	}
	rep.Logf("taking over %s with the image it runs", name)

	stopFirst := writesVolume(sp)
	back := func(cause error) error {
		rep.Logf("starting %s in Dokploy again", name)
		if err := e.scaleSwarm(bg, name, rec.Replicas); err != nil {
			return fmt.Errorf("%w; and %s didn't come back, start it in Dokploy: %v", cause, name, err)
		}
		return cause
	}
	if stopFirst {
		rep.Step(stepStopDokploy)
		if err := e.scaleSwarm(ctx, name, 0); err != nil {
			return back(err)
		}
	}
	if err := e.Deploy(WithReuse(ctx, image), rep, s, sp, rev); err != nil {
		if stopFirst {
			return back(err)
		}
		return err // the old one never stopped
	}
	// From here on Passify's copy is the one to keep.
	rec.State = dokployTaken
	if err := e.setDokployRecord(bg, name, rec); err != nil {
		return err
	}
	if !stopFirst {
		rep.Step(stepStopDokploy)
		if err := e.scaleSwarm(bg, name, 0); err != nil {
			rep.Logf("warning: it runs in Passify, but is still up in Dokploy too, stop it there: %v", err)
		}
	}
	return nil
}

// GiveBack moves a service back to Dokploy and stops it here.
func (e *Engine) GiveBack(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	e = e.main
	name, rec, err := e.dokployName(ctx, s.ID)
	if err != nil {
		return err
	}
	if name == "" || rec.State != dokployTaken {
		return errors.New("Passify didn't take it over from Dokploy")
	}
	ctx = context.WithoutCancel(ctx) // half way is the one place not to stop
	stop := func() error {
		rep.Step(stepStopPassify)
		if err := e.Stop(ctx, rep, s, sp); err != nil && !errors.Is(err, errNoLive) {
			return err
		}
		return nil
	}
	done := func() error {
		rec.State = dokployImported
		return e.setDokployRecord(ctx, name, rec)
	}
	if sp.Kind == spec.KindCompose {
		if err := stop(); err != nil {
			return err
		}
		rep.Step(stepStartDokploy)
		if err := e.dokployCompose(ctx, name, rec.File); err != nil {
			return fmt.Errorf("deploy %s in Dokploy to bring it back: %w", name, err)
		}
		return done()
	}
	if _, err := e.docker.ServiceInspect(ctx, name, client.ServiceInspectOptions{}); err != nil {
		return fmt.Errorf("Dokploy doesn't have %s any more: %w", name, err)
	}
	if !writesVolume(sp) {
		rep.Step(stepStartDokploy)
		if err := e.scaleSwarm(ctx, name, rec.Replicas); err != nil {
			_ = e.scaleSwarm(ctx, name, 0)
			return fmt.Errorf("%w; Passify keeps running it", err)
		}
		if err := stop(); err != nil {
			return err
		}
		return done()
	}
	if err := stop(); err != nil {
		return err
	}
	for _, v := range sp.Volumes {
		if v.External == "" || v.ReadOnly {
			continue
		}
		users, err := e.volumeUsers(ctx, v.External, "")
		if err != nil {
			return err
		}
		if len(users) > 0 {
			return fmt.Errorf("volume %s is still in use by %s", v.External, strings.Join(users, ", "))
		}
	}
	rep.Step(stepStartDokploy)
	if err := e.scaleSwarm(ctx, name, rec.Replicas); err != nil {
		if e.scaleSwarm(ctx, name, 0) != nil {
			return err
		}
		if err2 := e.Start(ctx, rep, s, sp); err2 != nil {
			return fmt.Errorf("%w; and it didn't start in Passify again: %v", err, err2)
		}
		return fmt.Errorf("%w; Passify runs it again", err)
	}
	return done()
}

// takenImage tags the image a Dokploy service runs right now, so the first
// deploy here uses exactly that one.
func (e *Engine) takenImage(ctx context.Context, name string, s store.Service) (string, error) {
	list, err := e.swarmContainers(ctx, name)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "", fmt.Errorf("%s has no running container in Dokploy", name)
	}
	c, err := e.docker.ContainerInspect(ctx, list[0], client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	id := strings.TrimPrefix(c.Container.Image, "sha256:")
	tag := imageRepo(s) + ":dokploy-" + id[:min(12, len(id))]
	if _, err := e.docker.ImageTag(ctx, client.ImageTagOptions{Source: c.Container.Image, Target: tag}); err != nil {
		return "", fmt.Errorf("tag the running image: %w", err)
	}
	return tag, nil
}

// swarmContainers are the running containers of a Swarm service. Ours
// carry its label too.
func (e *Engine) swarmContainers(ctx context.Context, name string) ([]string, error) {
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("label", LabelSwarmService+"="+name)})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range res.Items {
		if c.Labels[LabelManaged] == "" {
			out = append(out, c.ID)
		}
	}
	return out, nil
}

// scaleSwarm sets a service's replicas and waits until that many run and
// keep running (for 0: until none does).
func (e *Engine) scaleSwarm(ctx context.Context, name string, n uint64) error {
	for try := 0; ; try++ {
		res, err := e.docker.ServiceInspect(ctx, name, client.ServiceInspectOptions{})
		if err != nil {
			return err
		}
		sp := res.Service.Spec
		if sp.Mode.Replicated == nil {
			return fmt.Errorf("%s isn't a replicated Swarm service", name)
		}
		r := *sp.Mode.Replicated
		r.Replicas = &n
		sp.Mode.Replicated = &r
		if _, err = e.docker.ServiceUpdate(ctx, name, client.ServiceUpdateOptions{Version: res.Service.Version, Spec: sp}); err == nil {
			break
		}
		if try >= 4 || !strings.Contains(err.Error(), "out of sequence") {
			return fmt.Errorf("scale %s: %w", name, err)
		}
	}
	deadline, steady := time.Now().Add(2*time.Minute), 0
	for {
		list, err := e.swarmContainers(ctx, name)
		if err != nil {
			return err
		}
		steady++
		if uint64(len(list)) != n {
			steady = 0
		}
		if steady >= 5 || steady > 0 && n == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: %d of %d containers run in Dokploy after two minutes", name, len(list), n)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// dokployCompose starts a stack from Dokploy's own file, in Dokploy's
// container: it has the file, its .env and a docker command line.
func (e *Engine) dokployCompose(ctx context.Context, project, file string) error {
	src, err := e.dokploySource(ctx)
	if err != nil {
		return err
	}
	ctr := src.running("dokploy")
	if ctr == "" {
		return errors.New("Dokploy isn't running")
	}
	out, code, err := e.execRun(ctx, ctr, []string{"sh", "-c", `cd "$(dirname "$PFY_FILE")" && exec docker compose -p "$PFY_P" -f "$PFY_FILE" up -d --remove-orphans 2>&1`},
		[]string{"PFY_P=" + project, "PFY_FILE=" + file})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("docker compose up: %s", lastLine(out))
	}
	return nil
}
