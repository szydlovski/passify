package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

// Moving a database out of a compose stack into a database service of its
// own, with its data:
//
//  1. While the stack still serves: start the new, empty database service
//     and check that it has what the data needs.
//  2. Stop the whole stack, start the old database again alone and without
//     a network, copy everything over, and compare the two.
//  3. A file kept in Passify changes and the stack is deployed. A file in
//     Git is the owner's to change: the stack stays stopped until a file
//     without the database is deployed, or the owner cancels.
//
// The old volume is never written to and never deleted. What is going on is
// written down first, so an interrupted conversion ends in one of two
// states: the stack runs as before, or on the new database.

type dbConvert struct {
	StackID string `json:"stackId"`
	Server  string `json:"server,omitempty"`
	Service string `json:"service"` // compose service
	DB      string `json:"db"`      // the new database service
	Name    string `json:"name"`    // its name
	// Stopped are the stack's containers that ran, with the restart policy
	// they get back when they start again.
	Stopped []stoppedContainer `json:"stopped,omitempty"`
	// Revision is the stack's before, NewRevision the one with the changed
	// file, set just before it is deployed.
	Revision    int `json:"revision"`
	NewRevision int `json:"newRevision,omitempty"`
	// Waiting: everything is copied and the owner changes the file in Git.
	Waiting bool `json:"waiting,omitempty"`
	// Named: the new database answers to its name in the environment. Until
	// then nothing can have used it.
	Named bool `json:"named,omitempty"`
	// Commit is what the stack ran from Git, FileSum the changed file kept
	// in Passify: going back needs to know both.
	Commit  string `json:"commit,omitempty"`
	FileSum string `json:"fileSum,omitempty"`
	// Back: only going back is left.
	Back bool `json:"back,omitempty"`
}

func fileSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type stoppedContainer struct {
	ID      string                      `json:"id"`
	Name    string                      `json:"name"`
	DB      bool                        `json:"db,omitempty"`
	Restart container.RestartPolicyMode `json:"restart,omitempty"`
	Retries int                         `json:"retries,omitempty"`
}

const convertsKey = "engine.converts"

func (e *Engine) converts(ctx context.Context) map[string]dbConvert {
	all := map[string]dbConvert{}
	if b, err := e.st.Setting(ctx, convertsKey); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	return all
}

func (e *Engine) editConverts(ctx context.Context, fn func(map[string]dbConvert)) error {
	e.main.upgradeMu.Lock()
	defer e.main.upgradeMu.Unlock()
	all := e.converts(ctx)
	fn(all)
	b, _ := json.Marshal(all)
	return e.st.SetSetting(ctx, convertsKey, b)
}

func (e *Engine) saveConvert(ctx context.Context, c dbConvert) error {
	return e.editConverts(ctx, func(all map[string]dbConvert) { all[c.StackID] = c })
}

func (e *Engine) forgetConvert(ctx context.Context, stackID string) error {
	return e.editConverts(ctx, func(all map[string]dbConvert) { delete(all, stackID) })
}

// Converting is the state of a stack's conversion, for the panel.
type Converting struct {
	Service string `json:"service"` // compose service
	Name    string `json:"name"`    // the new database service
	// Waiting for a changed compose file; false while copying.
	Waiting bool `json:"waiting"`
}

// Converting says whether a database of a stack is being moved out of it.
func (e *Engine) Converting(ctx context.Context, stackID string) *Converting {
	c, ok := e.converts(ctx)[stackID]
	if !ok {
		return nil
	}
	return &Converting{Service: c.Service, Name: c.Name, Waiting: c.Waiting}
}

// UnfinishedConverts lists the stacks whose conversion was interrupted or
// is under way; those that wait for the owner are fine as they are.
func (e *Engine) UnfinishedConverts(ctx context.Context) []string {
	all := e.converts(ctx)
	return slices.DeleteFunc(slices.Sorted(maps.Keys(all)), func(id string) bool { return all[id].Waiting && all[id].Named })
}

// ConvertUnreachable: the server a conversion runs on doesn't answer now.
func (e *Engine) ConvertUnreachable(ctx context.Context, stackID string) bool {
	srv := e.converts(ctx)[stackID].Server
	_, err := e.on(ctx, srv)
	return err != nil && !e.serverGone(ctx, srv)
}

// convertPending fails for a stack or database service that a conversion
// holds. services are what a new compose file runs, nil when nothing new is
// deployed.
func (e *Engine) convertPending(ctx context.Context, serviceID string, services []string) error {
	if ctx.Value(otherDataKey{}) != nil {
		return nil
	}
	if err := e.movePending(ctx, serviceID); err != nil {
		return err
	}
	for _, c := range e.converts(ctx) {
		switch {
		case !c.Waiting && (serviceID == c.StackID || serviceID == c.DB):
			return fmt.Errorf("the database %s is being moved to %s; try again when that is done", c.Service, c.Name)
		case serviceID == c.StackID && services == nil:
			return fmt.Errorf("the stack waits for a compose file without %s, whose data is in %s now: deploy it once the file is changed, or cancel the move", c.Service, c.Name)
		case serviceID == c.StackID && slices.Contains(services, c.Service):
			return fmt.Errorf("the compose file still runs %s, whose data is in %s now: take it out of the file, or cancel the move", c.Service, c.Name)
		}
	}
	return nil
}

// ConvertPlan is what moving a database out of a stack does.
type ConvertPlan struct {
	Service   string   `json:"service"`
	Name      string   `json:"name"` // of the new database service
	Engine    string   `json:"engine"`
	Version   string   `json:"version"`
	Databases []string `json:"databases"`
	// Host is where the stack reaches the new database.
	Host string `json:"host"`
	// Inline: the file is kept in Passify and changed as part of the move.
	// Otherwise the owner changes it in Git; the stack is stopped until
	// then.
	Inline bool        `json:"inline"`
	Edit   ComposeEdit `json:"edit"`
	// EditProblem says why the file can't be changed automatically.
	EditProblem string `json:"editProblem,omitempty"`
	// Variables of the stack that point to the new database afterwards.
	Variables []string `json:"variables,omitempty"`
	// Lost is what of the old container the new service doesn't get.
	Lost []string `json:"lost,omitempty"`

	Spec *spec.Service `json:"-"` // the new database service
	Next *spec.Service `json:"-"` // the stack after it; nil for a file in Git
	db   ComposeDB
}

var hexName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PlanConvert works out how to move one database out of a deployed stack.
func (e *Engine) PlanConvert(ctx context.Context, s store.Service, service, name string) (*ConvertPlan, error) {
	e = e.main
	switch {
	case s.Spec == nil || s.Spec.Kind != spec.KindCompose:
		return nil, errors.New("only databases in compose stacks are moved this way")
	case s.DeployedRevision == 0:
		return nil, errors.New("the stack was never deployed")
	case s.Revision != s.DeployedRevision:
		return nil, errors.New("the stack has changes that aren't deployed yet: deploy or undo them first")
	}
	if c := e.Converting(ctx, s.ID); c != nil {
		return nil, fmt.Errorf("%s is being moved to %s already", c.Service, c.Name)
	}
	found, err := e.ComposeDatabases(ctx, s)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(found, func(d ComposeDB) bool { return d.Service == service })
	if i < 0 {
		return nil, fmt.Errorf("%s runs no database Passify knows", service)
	}
	d := found[i]
	if d.Problem != "" {
		return nil, fmt.Errorf("%s: %s", service, d.Problem)
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	in, err := x.docker.ContainerInspect(ctx, d.ctr, client.ContainerInspectOptions{})
	if err != nil {
		return nil, err
	}
	db := d.db
	switch d.Engine {
	case spec.EnginePostgres:
	case spec.EngineMySQL, spec.EngineMariaDB:
		if db.Admin != "" {
			return nil, fmt.Errorf("%s: the root password isn't in its environment, and accounts can't be copied without it", service)
		}
	default:
		return nil, fmt.Errorf("%s can't be moved this way yet: create a database and restore a backup into it", db.EngineName())
	}
	end := dbEnd{x, d.ctr, db}
	if err := dataOnVolume(ctx, end, in.Container); err != nil {
		return nil, fmt.Errorf("%s: %w", service, err)
	}
	next := &spec.Service{Kind: spec.KindDatabase, Server: s.Spec.Server, Database: &spec.DB{
		Engine: d.Engine, User: db.User, Password: db.Password, Database: db.Database}}
	nd := next.Database
	if nd.Version, err = x.runningVersion(ctx, d); err != nil {
		return nil, err
	}
	if engine, _ := imageEngine(in.Container.Config.Image); engine != "" && strings.Contains(in.Container.Config.Image, "postgis") {
		nd.CustomImage = in.Container.Config.Image
	}
	if d.Engine == spec.EnginePostgres {
		if nd.Password, err = adminPassword(ctx, end, in.Container.Config.Env); err != nil {
			return nil, fmt.Errorf("%s: %w", service, err)
		}
	}
	next.Normalize(name)
	if err := next.Validate(); err != nil {
		return nil, err
	}
	p := &ConvertPlan{Service: service, Name: name, Engine: d.Engine, Version: nd.Version, Databases: d.Databases, Host: name,
		Inline: s.Spec.Compose.Inline != "", Spec: next, db: d}
	img, err := x.docker.ImageInspect(ctx, in.Container.Image)
	if err != nil {
		return nil, fmt.Errorf("%s: read its image: %w", service, err)
	}
	p.Lost = carryOver(next, in.Container, img.Config)
	left, err := notCopied(ctx, end)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", service, err)
	}
	p.Lost = append(p.Lost, left...)
	file, err := e.ComposeFile(ctx, s)
	if err != nil {
		return nil, err
	}
	if p.Edit, err = composeWithout(file.Content, service, name); err != nil {
		p.EditProblem = err.Error()
		p.Edit = ComposeEdit{Changes: []string{}, names: []string{service}}
	} else if err := e.checkCompose(ctx, s, p.Edit.File); err != nil {
		p.EditProblem = err.Error()
		p.Edit = ComposeEdit{Changes: []string{}, names: p.Edit.names}
	}
	for _, host := range StackAliases(s.Name, service, 0) {
		if host == name {
			continue
		}
		lost := "the name " + host + ", by which services outside the stack reach it now"
		if users := e.usersOfHost(ctx, s, host); len(users) > 0 {
			lost += " (" + strings.Join(users, ", ") + ")"
		}
		p.Lost = append(p.Lost, lost)
	}
	after := cloneSpec(s.Spec)
	for _, k := range sortedKeys(after.Env) {
		if v := newHosts(after.Env[k], k, p.Edit.names, name); v != after.Env[k] {
			after.Env[k] = v
			p.Variables = append(p.Variables, k)
		} else if v != service && mentions(v, p.Edit.names) {
			p.Edit.Check = append(p.Edit.Check, "variable "+k)
		}
	}
	if p.Inline && p.EditProblem == "" {
		after.Compose.Inline = p.Edit.File
	}
	p.Next = after
	return p, nil
}

// usersOfHost are the services of a stack's environment, outside of it,
// whose settings name a host.
func (e *Engine) usersOfHost(ctx context.Context, s store.Service, host string) (names []string) {
	list, err := e.st.Services(ctx, store.ServiceFilter{EnvID: s.EnvID})
	if err != nil {
		return nil
	}
	for _, o := range list {
		if o.ID == s.ID {
			continue
		}
		if o.Spec, err = e.st.Spec(ctx, o.ID, o.Revision); err != nil {
			continue
		}
		sp := o.Spec
		if r, err := e.resolved(ctx, o.EnvID, sp); err == nil {
			sp = r // with the values of the project's variables
		}
		b, _ := json.Marshal(sp)
		text := strings.NewReplacer(`\n`, " ", `\t`, " ").Replace(string(b))
		if o.Kind == spec.KindCompose {
			if f, err := e.ComposeFile(ctx, o); err == nil {
				text += "\n" + f.Content
			}
		}
		if mentions(text, []string{host}) {
			names = append(names, o.Name)
		}
	}
	return names
}

// dataOnVolume makes sure the data is in a volume with a name or a
// directory of the server: anything else goes with the container.
func dataOnVolume(ctx context.Context, s dbEnd, in container.InspectResponse) error {
	dir, err := dataDir(ctx, s)
	if err != nil {
		return err
	}
	under := func(path string) bool {
		path = strings.TrimSuffix(path, "/")
		return dir == path || strings.HasPrefix(dir, path+"/")
	}
	if in.HostConfig != nil {
		for path := range in.HostConfig.Tmpfs {
			if under(path) {
				return errors.New("its data is in memory only")
			}
		}
	}
	at := -1
	for i, m := range in.Mounts {
		if under(m.Destination) && (at < 0 || len(m.Destination) > len(in.Mounts[at].Destination)) {
			at = i
		}
	}
	switch {
	case at < 0, in.Mounts[at].Type != "volume" && in.Mounts[at].Type != "bind",
		in.Mounts[at].Type == "volume" && hexName.MatchString(in.Mounts[at].Name):
		return fmt.Errorf("its data (%s) isn't in a volume with a name, so going back could lose it: give it one, or restore a backup into a new database instead", dir)
	}
	return nil
}

// dataDir is where a running server keeps its data.
func dataDir(ctx context.Context, s dbEnd) (string, error) {
	env, ask, script := pgEnv(s.d, "template1"), "SHOW data_directory;", pgQuery
	if s.d.Engine != spec.EnginePostgres {
		env, ask, script = mysqlEnv(s.d), "SELECT @@datadir;", mysqlQuery
	}
	ls, err := s.lines(ctx, env, ask, script)
	if err != nil {
		return "", err
	}
	if len(ls) == 0 {
		return "", errors.New("it doesn't say where its data is")
	}
	ls, err = s.lines(ctx, map[string]string{"PFY_D": ls[0]}, "", `readlink -f "$PFY_D"`)
	if err != nil || len(ls) == 0 {
		return "", fmt.Errorf("can't tell where its data is: %v", err)
	}
	return ls[0], nil
}

// adminPassword finds the Postgres admin's password and tries it over the
// network, as the stack's services log in: they must get in afterwards.
func adminPassword(ctx context.Context, s dbEnd, env []string) (string, error) {
	pw := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "POSTGRES_PASSWORD="); ok && v != "" {
			pw = v
		} else if file, ok := strings.CutPrefix(kv, "POSTGRES_PASSWORD_FILE="); ok && file != "" {
			ls, err := s.lines(ctx, map[string]string{"PFY_F": file}, "", `cat "$PFY_F"`)
			if err != nil || len(ls) == 0 {
				return "", fmt.Errorf("can't read its password from %s", file)
			}
			pw = ls[0]
		}
	}
	login := func(pw string) error {
		_, err := s.lines(ctx, map[string]string{"PFY_U": s.d.User, "PGPASSWORD": pw, "PGCONNECT_TIMEOUT": "5"}, "",
			`set -- $(hostname -i); [ -n "$1" ] && exec psql -X -w -h "$1" -U "$PFY_U" -d template1 -Atc 'SELECT 1' 2>&1`)
		return err
	}
	if login(rand.Text()) == nil {
		return "", errors.New("it lets everyone in without a password; a database service always asks for one. Set a password first")
	}
	if pw == "" || login(pw) != nil {
		return "", fmt.Errorf("the password of %s isn't the one in its environment: set POSTGRES_PASSWORD to the real one, deploy the stack, and try again", s.d.User)
	}
	return pw, nil
}

var (
	// madeEnv are the variables Passify sets itself, or that only say how
	// the first start of the old database went.
	madeEnv = regexp.MustCompile(`^(PGDATA|HOSTNAME|POSTGRES_(USER|PASSWORD|DB)(_FILE)?|(MYSQL|MARIADB)_(ROOT_PASSWORD|USER|PASSWORD|DATABASE|ROOT_PASSWORD_HASH|PASSWORD_HASH|ALLOW_EMPTY_PASSWORD|ALLOW_EMPTY_ROOT_PASSWORD|RANDOM_ROOT_PASSWORD)(_FILE)?)$`)
	// lostEnv need something the new service doesn't have: a file, another
	// folder, a primary to follow.
	lostEnv = regexp.MustCompile(`_FILE$|^POSTGRES_(HOST_AUTH_METHOD|INITDB_WALDIR)$|^MARIADB_(MASTER|REPLICATION)_`)
)

// carryOver gives the new service the server flags and variables of the old
// container (its time zone, for one), and lists what it doesn't get. img is
// what the old container's image sets.
func carryOver(sp *spec.Service, in container.InspectResponse, img *dockerspec.DockerOCIImageConfig) (lost []string) {
	if img == nil {
		img = &dockerspec.DockerOCIImageConfig{}
	}
	var vars []string
	for _, kv := range in.Config.Env {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case slices.Contains(img.Env, kv) || madeEnv.MatchString(k):
		case lostEnv.MatchString(k) || strings.Contains(v, "${{"): // Passify would read that as a reference
			vars = append(vars, k)
		default:
			if sp.Env == nil {
				sp.Env = map[string]string{}
			}
			sp.Env[k] = v
		}
	}
	if slices.Sort(vars); len(vars) > 0 {
		lost = append(lost, "its variable "+strings.Join(vars, ", "))
	}
	if in.Config.User != "" && in.Config.User != img.User {
		lost = append(lost, "its user "+in.Config.User)
	}
	if !slices.Equal(in.Config.Entrypoint, img.Entrypoint) {
		lost = append(lost, "its entrypoint")
	}
	cmd := in.Config.Cmd
	if len(cmd) > 1 || len(cmd) == 1 && strings.HasPrefix(cmd[0], "-") {
		flags := strings.ToLower(strings.Join(cmd, " "))
		own := cmd[0] == "postgres" || cmd[0] == "mysqld" || cmd[0] == "mariadbd" || strings.HasPrefix(cmd[0], "-")
		if own && !regexp.MustCompile(`(^| )-d( |/|$)|_file|-file|datadir|data_directory|port|socket|ssl|tls`).MatchString(flags) {
			sp.Command = slices.Clone(cmd)
		} else {
			lost = append(lost, "its command")
		}
	}
	for _, m := range in.Mounts {
		if m.Type == "bind" && !strings.HasPrefix(m.Destination, "/docker-entrypoint-initdb.d") && !strings.HasPrefix(m.Destination, "/var/lib/") {
			lost = append(lost, "the mounted "+m.Destination)
		}
	}
	if h := in.HostConfig; h != nil {
		var ports []string
		for port, to := range h.PortBindings {
			if len(to) > 0 {
				ports = append(ports, port.String())
			}
		}
		if slices.Sort(ports); len(ports) > 0 {
			lost = append(lost, "its published port "+strings.Join(ports, ", "))
		}
		if h.Resources.Memory > 0 || h.Resources.NanoCPUs > 0 {
			lost = append(lost, "its CPU and memory limits")
		}
		if h.ShmSize > 0 && h.ShmSize != 64<<20 { // Docker's own
			lost = append(lost, "its shared memory size (shm_size)")
		}
		if len(h.Resources.Ulimits) > 0 {
			lost = append(lost, "its ulimits")
		}
		if len(h.Sysctls) > 0 {
			lost = append(lost, "its sysctls")
		}
	}
	return lost
}

// checkCompose has compose itself read a changed file, before anything is
// stopped for it.
func (e *Engine) checkCompose(ctx context.Context, s store.Service, file string) error {
	dir, _, err := e.composePaths(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "passify-compose-*.yml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(file)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if out, err := output(ctx, dir, nil, "docker", "compose", "-p", composeProject(s), "--project-directory", dir, "-f", f.Name(), "config", "-q"); err != nil {
		return fmt.Errorf("compose refuses the changed file: %w: %s", err, lastLine(out))
	}
	return nil
}

// runningVersion is the image tag for a new server of the same version:
// the tag in use, or the one that names the version "latest" stands for.
func (x *Engine) runningVersion(ctx context.Context, d ComposeDB) (string, error) {
	probe := &spec.DB{Engine: d.Engine, Version: d.Version}
	if probe.Series() != "" && (d.Engine == spec.EnginePostgres || strings.Contains(probe.Series(), ".")) {
		return d.Version, nil
	}
	db := dbEnd{x, d.ctr, d.db}
	var ls []string
	var err error
	if d.Engine == spec.EnginePostgres {
		ls, err = db.lines(ctx, pgEnv(d.db, "template1"), "SHOW server_version;", pgQuery)
	} else {
		ls, err = db.lines(ctx, mysqlEnv(d.db), "SELECT VERSION();", mysqlQuery)
	}
	if err != nil {
		return "", err
	}
	if len(ls) == 0 {
		return "", errors.New("it doesn't tell its version")
	}
	v := (&spec.DB{Engine: d.Engine, Version: ls[0]}).Series()
	if v == "" {
		return "", fmt.Errorf("can't tell the major version of %q", ls[0])
	}
	if d.Engine == spec.EnginePostgres && strings.Contains(d.Version, "alpine") {
		v += "-alpine"
	}
	return v, nil
}

// ConvertSteps are the steps of a conversion, for its operation.
func ConvertSteps(p *ConvertPlan) []string {
	out := []string{"New database", "Stop the stack", "Copy", "Compare"}
	if p.Inline {
		out = append(out, "Compose up", "Switch traffic")
	}
	return out
}

// ConvertDatabase carries out a plan. db is the new service, not deployed.
func (e *Engine) ConvertDatabase(ctx context.Context, rep *ops.Reporter, s, db store.Service, p *ConvertPlan, actor string) (err error) {
	e = e.main
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return err
	}
	c := dbConvert{StackID: s.ID, Server: x.server, Service: p.Service, DB: db.ID, Name: db.Name, Revision: s.DeployedRevision}
	if p.Inline {
		c.FileSum = fileSum(p.Edit.File)
	} else if dir, _, err := e.composePaths(s); err == nil {
		c.Commit, _ = output(ctx, dir, nil, "git", "rev-parse", "HEAD")
		c.Commit = strings.TrimSpace(c.Commit)
	}
	if len(p.Lost) > 0 {
		rep.Logf("%s doesn't get %s", db.Name, strings.Join(p.Lost, "; "))
	}
	if err := e.saveConvert(ctx, c); err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		if now, serr := e.st.Service(bg, s.ID); serr == nil && c.NewRevision > 0 && now.DeployedRevision >= c.NewRevision {
			x.convertDeployed(bg, s.ID, nil)
			return
		}
		if uerr := x.undoConvert(bg, rep, c); uerr != nil {
			rep.Logf("could not start the stack as it was yet (%v); Passify tries again", uerr)
		}
	}()
	own := context.WithValue(ctx, otherDataKey{}, true)

	rep.Step("New database")
	rep.Logf("%s %s as %s", db.Spec.Database.EngineName(), db.Spec.Database.Version, db.Name)
	// The stack or others may use its name for the old database still.
	if err := e.Deploy(context.WithValue(own, unnamedKey{}, true), rep, db, db.Spec, db.Revision); err != nil {
		return fmt.Errorf("start %s: %w", db.Name, err)
	}
	src, dst := dbEnd{x, p.db.ctr, p.db.db}, dbEnd{x, e.Live(db.ID), db.Spec.Database}
	if err := missingInTarget(ctx, src, dst); err != nil {
		return err
	}
	dir, err := dataDir(ctx, src)
	if err != nil {
		return err
	}
	if err := x.checkSpace(ctx, rep, p.db.ctr, dir, dockerVolume(db.ID, db.Spec.Volumes[db.Spec.DataVolume()])); err != nil {
		return err
	}

	rep.Step("Stop the stack")
	rep.Logf("%s is not available from now until its database has moved", s.Name)
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return err
	}
	for _, ctr := range list {
		if ctr.State != container.StateRunning {
			continue
		}
		in, err := x.docker.ContainerInspect(ctx, ctr.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		o := stoppedContainer{ID: ctr.ID, Name: strings.TrimPrefix(in.Container.Name, "/"), DB: ctr.Labels[composeServiceLabel] == p.Service}
		if in.Container.HostConfig != nil {
			o.Restart, o.Retries = in.Container.HostConfig.RestartPolicy.Name, in.Container.HostConfig.RestartPolicy.MaximumRetryCount
		}
		c.Stopped = append(c.Stopped, o)
	}
	if err := e.saveConvert(ctx, c); err != nil {
		return err
	}
	// The database last, so the others can finish what they do.
	slices.SortStableFunc(c.Stopped, func(a, b stoppedContainer) int { return cmpBool(a.DB, b.DB) })
	for _, o := range c.Stopped {
		// Not even a restart of the server may start it meanwhile.
		if _, err := x.docker.ContainerUpdate(ctx, o.Name, client.ContainerUpdateOptions{RestartPolicy: &container.RestartPolicy{Name: container.RestartPolicyDisabled}}); err != nil {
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

	rep.Step("Copy")
	alone, err := x.cloneAlone(ctx, s, p.db)
	if err != nil {
		return fmt.Errorf("start the old database without its network: %w", err)
	}
	src.ctr = alone
	if err := copyDatabases(ctx, rep, src, dst); err != nil {
		return err
	}
	if err := setAdminPassword(ctx, dst); err != nil {
		return err
	}
	if err := x.removeUpgradeContainers(ctx, s.ID); err != nil {
		return err
	}
	if err := refreshStatistics(ctx, dst); err != nil {
		rep.Logf("could not update the statistics, queries may be slow for a while: %v", err)
	}

	next := cloneSpec(p.Next)
	if !p.Inline || p.EditProblem != "" {
		c.Waiting = true
		if err := e.saveConvert(ctx, c); err != nil {
			return err
		}
		if len(p.Variables) > 0 {
			if _, err := e.st.UpdateSpec(ctx, s.ID, s.Revision, actor, next); err != nil {
				return err
			}
		}
		if err := x.nameDatabase(ctx, &c); err != nil {
			return err
		}
		_ = e.st.SetDesired(ctx, s.ID, "stopped")
		_ = e.SyncRoutes(ctx)
		rep.Logf("all data is in %s. The stack stays stopped: change its compose file as shown under Databases and deploy it, or cancel the move to start it as it was", db.Name)
		return nil
	}
	saved, err := e.st.UpdateSpec(ctx, s.ID, s.Revision, actor, next)
	if err != nil {
		return err
	}
	c.NewRevision = saved.Revision
	if err := e.saveConvert(ctx, c); err != nil {
		return err
	}
	if err := x.nameDatabase(ctx, &c); err != nil {
		return err
	}
	if err := e.Deploy(own, rep, saved, next, saved.Revision); err != nil {
		return err
	}
	rep.Logf("%s runs on %s now. The old volume of %s is kept", s.Name, db.Name, p.Service)
	return nil
}

// unnamedKey marks a deploy whose container doesn't take the service's name
// in the environment yet; nameDatabase gives it.
type unnamedKey struct{}

// nameDatabase lets the environment reach the new database by its name.
// The journal says already that it may be in use.
func (x *Engine) nameDatabase(ctx context.Context, c *dbConvert) error {
	if c.Named {
		return nil
	}
	db, err := x.st.Service(ctx, c.DB)
	if err != nil {
		return err
	}
	net, ctr := envNetwork(db.EnvID), x.Live(db.ID)
	in, err := x.docker.ContainerInspect(ctx, ctr, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	// Cut off right here before, it is off the network already.
	if ns := in.Container.NetworkSettings; ns != nil && ns.Networks[net] != nil {
		if _, err := x.docker.NetworkDisconnect(ctx, net, client.NetworkDisconnectOptions{Container: ctr, Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	if _, err := x.docker.NetworkConnect(ctx, net, client.NetworkConnectOptions{Container: ctr,
		EndpointConfig: &network.EndpointSettings{Aliases: []string{db.Name}}}); err != nil {
		return fmt.Errorf("connect %s to the environment: %w", c.Name, err)
	}
	c.Named = true
	return x.saveConvert(ctx, *c)
}

// convertDeployed ends a conversion once a file without the database runs:
// what kept its containers gets its restart policy back, and the old
// database's container goes. Its volume stays.
func (x *Engine) convertDeployed(ctx context.Context, stackID string, services []string) {
	c, ok := x.converts(ctx)[stackID]
	if !ok || c.Back || slices.Contains(services, c.Service) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, o := range c.Stopped {
		if o.DB {
			if _, err := x.docker.ContainerRemove(ctx, o.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
				x.log.Warn("remove the old database's container", "container", o.Name, "err", err)
			}
		}
	}
	x.restorePolicies(ctx, c.Stopped)
	if err := x.forgetConvert(ctx, stackID); err != nil {
		x.log.Warn("end a database move", "service", stackID, "err", err)
	}
	if fn := x.main.moved; fn != nil {
		fn(ctx, stackID, c.Service, c.DB)
	}
}

func (x *Engine) restorePolicies(ctx context.Context, list []stoppedContainer) {
	for _, o := range list {
		if _, err := x.docker.ContainerUpdate(ctx, o.ID, client.ContainerUpdateOptions{RestartPolicy: &container.RestartPolicy{Name: o.Restart, MaximumRetryCount: o.Retries}}); err != nil && !cerrdefs.IsNotFound(err) {
			x.log.Warn("restore a restart policy", "container", o.Name, "err", err)
		}
	}
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

func (x *Engine) stackContainers(ctx context.Context, s store.Service) ([]container.Summary, error) {
	res, err := x.docker.ContainerList(ctx, client.ContainerListOptions{All: true,
		Filters: make(client.Filters).Add("label", "com.docker.compose.project="+composeProject(s))})
	return res.Items, err
}

// cloneAlone runs a stopped compose database again on the same volumes,
// with no network, so nothing can write to it while it is copied.
func (x *Engine) cloneAlone(ctx context.Context, s store.Service, d ComposeDB) (string, error) {
	in, err := x.docker.ContainerInspect(ctx, d.ctr, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	was := in.Container.Config
	cfg := &container.Config{Image: in.Container.Image, Env: was.Env, Cmd: was.Cmd, Entrypoint: was.Entrypoint, User: was.User, WorkingDir: was.WorkingDir,
		Labels: map[string]string{LabelManaged: "true", LabelUpgrade: s.ID}}
	hc := &container.HostConfig{NetworkMode: "none", VolumesFrom: []string{d.ctr}, RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled}}
	if h := in.Container.HostConfig; h != nil {
		hc.ShmSize, hc.Resources.Ulimits, hc.Tmpfs, hc.Init = h.ShmSize, h.Resources.Ulimits, h.Tmpfs, h.Init
	}
	health := "pg_isready -h 127.0.0.1"
	if d.Engine != spec.EnginePostgres {
		health = `"$(command -v mariadb-admin || command -v mysqladmin)" ping -h 127.0.0.1 --silent`
		if len(cfg.Cmd) == 0 || strings.HasPrefix(cfg.Cmd[0], "-") || cfg.Cmd[0] == "mysqld" || cfg.Cmd[0] == "mariadbd" {
			cfg.Cmd = append(slices.Clone(cfg.Cmd), "--event-scheduler=OFF")
		}
	} else if len(cfg.Cmd) > 0 && cfg.Cmd[0] == "postgres" {
		cfg.Cmd = append(slices.Clone(cfg.Cmd), "-c", "default_transaction_read_only=on")
	}
	cfg.Healthcheck = &container.HealthConfig{Test: []string{"CMD-SHELL", health}, Interval: time.Second, Timeout: 3 * time.Second, Retries: 900}
	name := slug(s.Project, s.Environment, s.Name) + "-move-" + suffix()
	res, err := x.docker.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: hc})
	if err != nil {
		return "", err
	}
	if _, err := x.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return "", err
	}
	return name, x.waitDatabase(ctx, name, 15*time.Minute)
}

// setAdminPassword gives the admin the password Passify has for it: the
// copied roles brought the old server's.
func setAdminPassword(ctx context.Context, s dbEnd) error {
	if s.d.Engine != spec.EnginePostgres {
		return nil // root isn't copied
	}
	q := `SET password_encryption = 'scram-sha-256'; SET log_statement = 'none'; ALTER ROLE "` + strings.ReplaceAll(s.d.User, `"`, `""`) + `" LOGIN PASSWORD '` + strings.ReplaceAll(s.d.Password, "'", "''") + `';`
	if _, err := s.lines(ctx, pgEnv(s.d, "template1"), q, pgQuery); err != nil {
		return errors.New("could not set the password of the new database's admin")
	}
	return nil
}

// undoConvert starts a stack as it was before a conversion. The new
// database is deleted when nothing can have used it.
func (x *Engine) undoConvert(ctx context.Context, rep *ops.Reporter, c dbConvert) error {
	e := x.main
	rep.Logf("starting the stack as it was")
	untouched := c.NewRevision == 0 && !c.Waiting
	if !c.Back && !untouched {
		c.Back, c.Waiting = true, false
		if c.NewRevision == 0 {
			c.NewRevision = -1 // it waited: the new database may be in use
		}
		if err := e.saveConvert(ctx, c); err != nil {
			return err
		}
	}
	if err := x.removeUpgradeContainers(ctx, c.StackID); err != nil {
		return err
	}
	s, err := e.st.Service(ctx, c.StackID)
	if err != nil {
		return err
	}
	was, err := e.st.Spec(ctx, c.StackID, c.Revision)
	if err != nil {
		return err
	}
	own := context.WithValue(ctx, otherDataKey{}, true)
	// The new database goes first: its copy may have filled the disk, and
	// nothing may use it next to the old one.
	left := x.retireNew(own, rep, c, untouched)
	back := cloneSpec(s.Spec)
	if back.Compose == nil {
		back.Compose = was.Compose
	} else if c.FileSum != "" && fileSum(back.Compose.Inline) == c.FileSum {
		back.Compose.Inline = was.Compose.Inline // not what someone saved meanwhile
	}
	for k, v := range was.Env {
		if have, ok := back.Env[k]; ok && have != v && have == newHosts(v, k, []string{c.Service}, c.Name) {
			back.Env[k] = v // what the move changed, and nothing else
		}
	}
	if spec.Diff(s.Spec, back).Effect != "none" {
		if s, err = e.st.UpdateSpec(ctx, s.ID, s.Revision, "Passify (undone)", back); err != nil {
			return err
		}
	}
	replaced, err := x.stopOthers(ctx, rep, s, c)
	if err != nil {
		return err
	}
	if c.NewRevision > 0 || replaced {
		// A deploy of the changed file replaced some of them: run the old
		// one again, not what is in Git now.
		if err := e.Deploy(context.WithValue(own, commitKey{}, c.Commit), rep, s, was, c.Revision); err != nil {
			return err
		}
		x.restorePolicies(ctx, c.Stopped)
		s.DeployedRevision = c.Revision
	} else if err := x.startStopped(ctx, rep, c.Stopped); err != nil {
		return err
	}
	if s.Revision != s.DeployedRevision && spec.Diff(was, s.Spec).Effect != "none" {
		// other changes wait for a deploy
	} else if s.Revision != s.DeployedRevision {
		if err := e.st.MarkDeployed(ctx, s.ID, s.Revision, s.LiveImage); err != nil {
			return err
		}
	}
	_ = e.st.SetDesired(ctx, s.ID, "running")
	if left != nil {
		return left
	}
	if err := e.forgetConvert(ctx, c.StackID); err != nil {
		return err
	}
	if err := e.SyncRoutes(ctx); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	return nil
}

// retireNew deletes the new database when nothing can have used it, and
// stops it otherwise.
func (x *Engine) retireNew(ctx context.Context, rep *ops.Reporter, c dbConvert, untouched bool) error {
	db, err := x.st.Service(ctx, c.DB)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if !untouched {
		rep.Logf("%s is stopped and keeps the data copied so far; delete it when you don't need it", c.Name)
		if err := x.main.Stop(ctx, rep, db, db.Spec); err != nil && !errors.Is(err, errNoLive) && x.Live(db.ID) != "" {
			if in, ierr := x.docker.ContainerInspect(ctx, x.Live(db.ID), client.ContainerInspectOptions{}); ierr != nil || in.Container.State.Running {
				return fmt.Errorf("stop %s: %w", c.Name, err)
			}
		}
		return nil
	}
	if err := x.main.Remove(ctx, rep, db, db.Spec, true, false); err != nil {
		return fmt.Errorf("remove %s: %w", c.Name, err)
	}
	return x.st.DeleteService(ctx, db.ID)
}

// stopOthers stops what a deploy of the changed file started, and says
// whether containers from before are gone.
func (x *Engine) stopOthers(ctx context.Context, rep *ops.Reporter, s store.Service, c dbConvert) (replaced bool, err error) {
	if len(c.Stopped) == 0 {
		return false, nil // it never got that far
	}
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return false, err
	}
	was := func(id string) bool {
		return slices.ContainsFunc(c.Stopped, func(o stoppedContainer) bool { return o.ID == id })
	}
	for _, o := range c.Stopped {
		if !slices.ContainsFunc(list, func(l container.Summary) bool { return l.ID == o.ID }) {
			replaced = true
		}
	}
	for _, l := range list {
		if l.State == container.StateRunning && !was(l.ID) {
			if err := x.stop(ctx, rep, strings.TrimPrefix(l.Names[0], "/"), 30); err != nil {
				return replaced, err
			}
		}
	}
	return replaced, nil
}

// startStopped starts what a conversion stopped, the database first.
func (x *Engine) startStopped(ctx context.Context, rep *ops.Reporter, list []stoppedContainer) error {
	for _, db := range []bool{true, false} {
		grace := 30 // what they were stopped with
		if db {
			grace = 120
		}
		for _, o := range list {
			if o.DB != db {
				continue
			}
			in, err := x.docker.ContainerInspect(ctx, o.ID, client.ContainerInspectOptions{})
			if err != nil {
				return err
			}
			// Each lost its restart policy right before it was stopped: one
			// that still has it was never asked to go.
			h := in.Container.HostConfig
			if h == nil || h.RestartPolicy.IsNone() || h.RestartPolicy.Name != o.Restart {
				if err := x.settleStop(ctx, o.ID, grace); err != nil {
					return err
				}
			}
			if _, err := x.docker.ContainerUpdate(ctx, o.ID, client.ContainerUpdateOptions{RestartPolicy: &container.RestartPolicy{Name: o.Restart, MaximumRetryCount: o.Retries}}); err != nil {
				return err
			}
			if _, err := x.docker.ContainerStart(ctx, o.ID, client.ContainerStartOptions{}); err != nil {
				return fmt.Errorf("start %s: %w", o.Name, err)
			}
			rep.Logf("started %s", o.Name)
			if db {
				if err := x.settle(ctx, o); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// settle waits a moment until a database's container stays up, or its own
// health check passes.
func (x *Engine) settle(ctx context.Context, o stoppedContainer) error {
	for i := range 120 {
		in, err := x.docker.ContainerInspect(ctx, o.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		st := in.Container.State
		switch {
		case !st.Running && !st.Restarting:
			return fmt.Errorf("%s exited with code %d: %s", o.Name, st.ExitCode, x.lastOutput(ctx, o.ID))
		case st.Health == nil && i >= 3, st.Health != nil && st.Health.Status != container.Starting:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil // it is busy, but it runs
}

// CancelConvert starts a stack that waits for its file as it was.
func (e *Engine) CancelConvert(ctx context.Context, rep *ops.Reporter, stackID string) error {
	c, ok := e.converts(ctx)[stackID]
	if !ok {
		return errors.New("no database of this stack is being moved")
	}
	x, err := e.main.on(ctx, c.Server)
	if err != nil {
		return err
	}
	return x.undoConvert(ctx, rep, c)
}

// ResumeConvert puts an interrupted conversion right: finished when the
// changed file was being deployed, undone otherwise.
func (e *Engine) ResumeConvert(ctx context.Context, rep *ops.Reporter, stackID string) error {
	e = e.main
	c, ok := e.converts(ctx)[stackID]
	if !ok || c.Waiting && c.Named {
		return nil
	}
	x, err := e.on(ctx, c.Server)
	if err != nil {
		if e.serverGone(ctx, c.Server) {
			return e.forgetConvert(ctx, stackID)
		}
		return err
	}
	s, err := e.st.Service(ctx, stackID)
	if errors.Is(err, store.ErrNotFound) {
		return x.abandonConvert(ctx, stackID)
	} else if err != nil {
		return err
	}
	rep.Logf("Passify stopped while it moved %s out of the stack", c.Service)
	if c.Waiting {
		if err := x.removeUpgradeContainers(ctx, stackID); err != nil {
			return err
		}
		_ = e.st.SetDesired(ctx, stackID, "stopped")
		return x.nameDatabase(ctx, &c)
	}
	if !c.Back && c.NewRevision > 0 {
		if s.DeployedRevision >= c.NewRevision {
			x.convertDeployed(ctx, stackID, nil)
			return nil
		}
		// Apps may have written to the new database already: on with it.
		next, err := e.st.Spec(ctx, stackID, c.NewRevision)
		if err != nil {
			return err
		}
		if err = x.removeUpgradeContainers(ctx, stackID); err == nil {
			err = x.nameDatabase(ctx, &c)
		}
		if err == nil {
			err = e.Deploy(context.WithValue(ctx, otherDataKey{}, true), rep, s, next, c.NewRevision)
		}
		if err == nil {
			return nil
		}
		rep.Logf("the stack didn't start on %s: %v", c.Name, err)
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	return x.undoConvert(bg, rep, c)
}

// abandonConvert forgets a conversion when its stack is deleted.
func (x *Engine) abandonConvert(ctx context.Context, stackID string) error {
	if _, ok := x.converts(ctx)[stackID]; !ok {
		return nil // the containers went with the stack
	}
	if err := x.removeUpgradeContainers(ctx, stackID); err != nil {
		return err
	}
	return x.forgetConvert(ctx, stackID)
}
