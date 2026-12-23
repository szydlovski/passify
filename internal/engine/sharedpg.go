package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// Shared databases live on one Postgres server Passify runs for the whole
// instance, on the main server. Each shared database service gets its own
// database and login there, owned by that login and closed to everyone
// else, with a cap on its connections. The server joins every environment
// that has a shared database, under one host name
// (spec.SharedPostgresHost), so services connect with a normal URL.
//
// It is cheap: one server for many small apps. They share its CPU,
// memory, disk, version and restarts.

const (
	// SharedPGName is the shared server's container.
	SharedPGName = "passify-postgres"
	// SharedPGNetwork is its own network; environments are joined on top.
	SharedPGNetwork  = "passify-postgres"
	sharedPGVolume   = "passify_postgres_data"
	sharedPGPassword = "shared_postgres_password"
	sharedPGAdmin    = "postgres"
	// SharedImage marks a shared database's deploys in place of an image.
	SharedImage = "shared:postgres:" + spec.SharedPostgresVersion
	// SharedPGMeshID holds the shared server's address in the mesh, in
	// place of a service id: services on other servers reach it there.
	SharedPGMeshID = "shared-postgres"
	// sharedPGMaxConnections leaves room for many capped logins.
	sharedPGMaxConnections = 400
)

// sharedPGImage is the server's image.
func sharedPGImage() string { return "postgres:" + spec.SharedPostgresVersion }

var sharedPGMu sync.Mutex

// sharedAdminPassword is the server's superuser password, made on first use
// and kept sealed in the store.
func (e *Engine) sharedAdminPassword(ctx context.Context) (string, error) {
	b, err := e.st.Setting(ctx, sharedPGPassword)
	if err == nil && len(b) > 0 {
		return string(b), nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	pw := secret.Token(32)
	if err := e.st.SetSetting(ctx, sharedPGPassword, []byte(pw)); err != nil {
		return "", err
	}
	return pw, nil
}

// ensureSharedPG starts the shared server if it isn't running, creating it
// on first use, and waits until it takes connections.
func (e *Engine) ensureSharedPG(ctx context.Context, rep *ops.Reporter) error {
	e = e.main
	sharedPGMu.Lock()
	defer sharedPGMu.Unlock()
	if c, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{}); err == nil {
		if c.Container.State.Running {
			return nil
		}
		rep.Logf("starting the shared Postgres server")
		if _, err := e.docker.ContainerStart(ctx, SharedPGName, client.ContainerStartOptions{}); err != nil {
			return fmt.Errorf("start the shared Postgres server: %w", err)
		}
		return e.waitHealthy(ctx, rep, SharedPGName, &spec.Service{Kind: spec.KindDatabase})
	}
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		return err
	}
	image := sharedPGImage()
	w := rep.Writer()
	err = e.pull(ctx, image, w)
	w.Flush()
	if err != nil && !e.imageExists(ctx, image) {
		return err
	}
	if err := e.ensureNetwork(ctx, SharedPGNetwork); err != nil {
		return err
	}
	grace := 30
	cfg := &container.Config{
		Image: image,
		// Over the network every login needs its password (SCRAM).
		Env:         []string{"POSTGRES_USER=" + sharedPGAdmin, "POSTGRES_PASSWORD=" + pw, "POSTGRES_DB=postgres"},
		Cmd:         []string{"postgres", "-c", "max_connections=" + strconv.Itoa(sharedPGMaxConnections)},
		Labels:      map[string]string{LabelManaged: "true", LabelKind: "shared-postgres"},
		StopTimeout: &grace,
		Healthcheck: dbHealth(`PGPASSWORD="$POSTGRES_PASSWORD" pg_isready -h 127.0.0.1 -U postgres -d postgres`),
	}
	e.oldHealth(cfg)
	hc := &container.HostConfig{
		Mounts:        []mountT{namedVolume(sharedPGVolume, spec.PostgresDataDir(spec.SharedPostgresVersion))},
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		LogConfig:     logConfig(),
	}
	rep.Logf("creating the shared Postgres server (%s)", image)
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: SharedPGName, Config: cfg, HostConfig: hc,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{SharedPGNetwork: {}}},
	})
	if err != nil {
		return fmt.Errorf("create the shared Postgres server: %w", err)
	}
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start the shared Postgres server: %w", err)
	}
	if err := e.waitHealthy(ctx, rep, SharedPGName, &spec.Service{Kind: spec.KindDatabase}); err != nil {
		e.tailLogs(ctx, rep, SharedPGName, 30)
		return err
	}
	// Logins reach only their own database: nobody else may connect to
	// the built-in ones.
	if _, err := e.sharedSQL(ctx, `REVOKE CONNECT, TEMPORARY ON DATABASE postgres FROM PUBLIC; REVOKE CONNECT ON DATABASE template1 FROM PUBLIC;`, nil); err != nil {
		return err
	}
	rep.Logf("shared Postgres server ready")
	return nil
}

// sharedSQL runs a script as the superuser on the shared server. vars
// reach psql as variables (:'name'), never as SQL text.
func (e *Engine) sharedSQL(ctx context.Context, script string, vars map[string]string) (string, error) {
	e = e.main
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		return "", err
	}
	sh := `printf '%s' "$PFY_SQL" | psql -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d postgres -At`
	env := []string{"PFY_SQL=" + script, "PGPASSWORD=" + pw}
	for _, k := range sortedKeys(vars) {
		sh += ` -v ` + k + `="$PFY_V_` + k + `"`
		env = append(env, "PFY_V_"+k+"="+vars[k])
	}
	sh += ` -f -`
	var out string
	var code int
	for try := 0; ; try++ {
		out, code, err = e.execRun(ctx, SharedPGName, []string{"sh", "-c", sh}, env)
		if err != nil {
			return out, err
		}
		if code == 0 || try >= 20 || !pgNotReady(out) {
			break
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if code != 0 {
		return out, fmt.Errorf("shared Postgres: %s", strings.TrimSpace(out))
	}
	return out, nil
}

// sharedEnsure creates the database and its login if missing and keeps
// password, connection cap and ownership in step with the spec.
const sharedEnsure = `SELECT format('CREATE ROLE %I LOGIN PASSWORD %L', :'u', :'pw') WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = :'u') \gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %L CONNECTION LIMIT %s', :'u', :'pw', :'n'::int) \gexec
SELECT format('CREATE DATABASE %I OWNER %I', :'d', :'u') WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = :'d') \gexec
SELECT format('ALTER DATABASE %I OWNER TO %I', :'d', :'u') \gexec
SELECT format('REVOKE ALL ON DATABASE %I FROM PUBLIC', :'d') \gexec
SELECT format('GRANT ALL ON DATABASE %I TO %I', :'d', :'u') \gexec
`

// deployShared gives a shared database service its database and login on
// the shared server and joins the server to the service's environment.
func (e *Engine) deployShared(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) error {
	e = e.main
	d := sp.Database
	if !ValidPGName(d.Database) || !ValidPGName(d.User) {
		return fmt.Errorf("invalid database or login name %q/%q", d.Database, d.User)
	}
	rep.Step("Prepare shared server")
	if err := e.ensureSharedPG(ctx, rep); err != nil {
		return err
	}
	rep.Step("Create database")
	n := d.Connections
	if n <= 0 {
		n = spec.SharedConnections
	}
	n = min(n, spec.MaxSharedConnections) // a spec saved before the limit
	if _, err := e.sharedSQL(ctx, sharedEnsure, map[string]string{"u": d.User, "pw": d.Password, "d": d.Database, "n": strconv.Itoa(n)}); err != nil {
		return err
	}
	rep.Logf("database %s (login %s, up to %d connections) ready", d.Database, d.User, n)
	rep.Step("Connect environment")
	if err := e.joinSharedPG(ctx, s.EnvID); err != nil {
		return err
	}
	rep.Logf("services in %s reach it at %s:5432", s.Environment, spec.SharedPostgresHost)
	if e.meshActive(ctx) {
		// Services on other servers reach it through the mesh.
		addr, err := e.ensureMeshAddr(ctx, SharedPGMeshID, []int{5432})
		if err != nil {
			return err
		}
		rep.Logf("services on other servers reach it through the mesh (%s)", addr)
		if s.DeployedRevision == 0 {
			if stale := e.staleCallers(ctx, s, time.Now()); len(stale) > 0 {
				rep.Logf("redeploy %s on other servers so they know %s", strings.Join(stale, ", "), spec.SharedPostgresHost)
			}
		}
	}
	if err := e.st.MarkDeployed(ctx, s.ID, rev, SharedImage); err != nil {
		return err
	}
	_ = e.st.SetOpImage(ctx, rep.OpID(), SharedImage)
	return nil
}

// joinSharedPG connects the shared server to an environment's network
// under the shared host name, once.
func (e *Engine) joinSharedPG(ctx context.Context, envID string) error {
	return e.joinShared(ctx, envID, SharedPGName, spec.SharedPostgresHost)
}

func (e *Engine) joinShared(ctx context.Context, envID, ctr, host string) error {
	e = e.main
	net := envNetwork(envID)
	if err := e.ensureNetwork(ctx, net); err != nil {
		return err
	}
	c, err := e.docker.ContainerInspect(ctx, ctr, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	if c.Container.NetworkSettings != nil {
		if _, ok := c.Container.NetworkSettings.Networks[net]; ok {
			return nil
		}
	}
	_, err = e.docker.NetworkConnect(ctx, net, client.NetworkConnectOptions{Container: ctr,
		EndpointConfig: &network.EndpointSettings{Aliases: []string{host}}})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("connect the shared server to the environment: %w", err)
	}
	return nil
}

// leaveShared disconnects the shared servers from an environment's
// network, so the network can be removed.
func (e *Engine) leaveShared(ctx context.Context, envID string) {
	for _, ctr := range []string{SharedPGName, SharedStorageName} {
		_, _ = e.main.docker.NetworkDisconnect(ctx, envNetwork(envID), client.NetworkDisconnectOptions{Container: ctr, Force: true})
	}
}

// sharedLogin turns a shared database's login on or off. Off also ends
// the connections it has open.
func (e *Engine) sharedLogin(ctx context.Context, d *spec.DB, on bool) error {
	script := `SELECT format('ALTER ROLE %I WITH LOGIN', :'u') WHERE EXISTS (SELECT FROM pg_roles WHERE rolname = :'u') \gexec
`
	if !on {
		script = `SELECT format('ALTER ROLE %I WITH NOLOGIN', :'u') WHERE EXISTS (SELECT FROM pg_roles WHERE rolname = :'u') \gexec
SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE usename = :'u';
`
	}
	_, err := e.sharedSQL(ctx, script, map[string]string{"u": d.User})
	return err
}

// sharedKick ends a shared database's open connections (a restart: its
// clients reconnect).
func (e *Engine) sharedKick(ctx context.Context, d *spec.DB) (int, error) {
	out, err := e.sharedSQL(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE usename = :'u';`, map[string]string{"u": d.User})
	n, _ := strconv.Atoi(strings.TrimSpace(lastLine(out)))
	return n, err
}

// sharedDrop deletes a shared database and its login.
func (e *Engine) sharedDrop(ctx context.Context, d *spec.DB) error {
	_, err := e.sharedSQL(ctx, `SELECT format('DROP DATABASE IF EXISTS %I WITH (FORCE)', :'d') \gexec
SELECT format('DROP ROLE IF EXISTS %I', :'u') \gexec
`, map[string]string{"u": d.User, "d": d.Database})
	return err
}

// sharedRunning reports whether the shared server is up.
func (e *Engine) sharedRunning(ctx context.Context) bool {
	c, err := e.main.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{})
	return err == nil && c.Container.State.Running
}

// IsSharedDeploy reports whether a live image is a shared database's or
// bucket's.
func IsSharedDeploy(image string) bool { return strings.HasPrefix(image, "shared:") }

// ---- lifecycle of a shared database service ----

func (e *Engine) stopShared(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	// Only the server can close the login, so it must run for that.
	if err := e.ensureSharedPG(ctx, rep); err != nil {
		return fmt.Errorf("its login can't be closed: %w", err)
	}
	if err := e.st.SetDesired(ctx, s.ID, "stopped"); err != nil {
		return err
	}
	rep.Step("Close logins")
	if err := e.sharedLogin(ctx, sp.Database, false); err != nil {
		return err
	}
	rep.Logf("%s can't log in until it is started; its data stays", sp.Database.User)
	return nil
}

func (e *Engine) startShared(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service) error {
	rep.Step("Open logins")
	if err := e.ensureSharedPG(ctx, rep); err != nil {
		return err
	}
	if err := e.sharedLogin(ctx, sp.Database, true); err != nil {
		return err
	}
	return e.st.SetDesired(ctx, s.ID, "running")
}

func (e *Engine) restartShared(ctx context.Context, rep *ops.Reporter, sp *spec.Service) error {
	rep.Step("Close connections")
	if err := e.ensureSharedPG(ctx, rep); err != nil {
		return err
	}
	n, err := e.sharedKick(ctx, sp.Database)
	if err != nil {
		return err
	}
	rep.Logf("closed %d connection(s); clients reconnect. The shared server itself keeps running for the other databases on it", n)
	return nil
}

// removeShared deletes a shared database's data only with purge; without
// it the database stays on the server with its login closed.
func (e *Engine) removeShared(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, purge bool) error {
	if s.DeployedRevision == 0 && !e.sharedRunning(ctx) {
		return nil
	}
	if err := e.ensureSharedPG(ctx, rep); err != nil {
		return fmt.Errorf("its login can't be closed: %w", err)
	}
	if purge {
		rep.Step("Delete database")
		if err := e.sharedDrop(ctx, sp.Database); err != nil {
			return err
		}
		rep.Logf("database %s and login %s deleted", sp.Database.Database, sp.Database.User)
		return nil
	}
	rep.Step("Close logins")
	if err := e.sharedLogin(ctx, sp.Database, false); err != nil {
		return err
	}
	rep.Logf("database %s stays on the shared server, with its login closed", sp.Database.Database)
	return nil
}

// ---- dumps and restores ----

// dumpShared writes a shared database to w in pg_dump's custom format,
// without owners or grants, so it restores under any login (another
// shared database, a dedicated server, a drill).
func (e *Engine) dumpShared(ctx context.Context, d *spec.DB, db string, w io.Writer) error {
	e = e.main
	if !ValidPGName(db) {
		return fmt.Errorf("invalid database name %q", db)
	}
	if db != d.Database {
		return fmt.Errorf("%s is not this service's database", db)
	}
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		return err
	}
	return dockerExec(ctx, SharedPGName, map[string]string{"PGPASSWORD": pw, "PFY_D": db}, nil, w,
		`exec pg_dump -h 127.0.0.1 -U postgres -d "$PFY_D" --format=custom --no-owner --no-privileges --no-password`)
}

func (e *Engine) verifyShared(ctx context.Context, r io.Reader) error {
	var out strings.Builder
	if err := dockerExec(ctx, SharedPGName, nil, r, &limitedWriterN{w: &out, n: 1 << 20}, `exec pg_restore --list`); err != nil {
		return fmt.Errorf("pg_restore can't read the dump: %w", err)
	}
	if !strings.Contains(out.String(), "Archive created at") {
		return errors.New("pg_restore read the dump but found no archive header")
	}
	return nil
}

// restoreShared loads a dump as the database's own login. With create, db
// is a new database next to it, named <database>_<something>, owned by the
// same login; otherwise db is the service's database and is replaced
// object by object.
func (e *Engine) restoreShared(ctx context.Context, d *spec.DB, db string, create bool, r io.Reader, log io.Writer) error {
	e = e.main
	if !ValidPGName(db) {
		return fmt.Errorf("invalid database name %q", db)
	}
	if create && !strings.HasPrefix(db, d.Database+"_") {
		return fmt.Errorf("on the shared server a new database's name starts with %s_ (e.g. %s_restored)", d.Database, d.Database)
	}
	if !create && db != d.Database {
		return fmt.Errorf("%s is not this service's database", db)
	}
	if create {
		if _, err := e.sharedSQL(ctx, `SELECT format('CREATE DATABASE %I OWNER %I', :'d', :'u') \gexec
SELECT format('REVOKE ALL ON DATABASE %I FROM PUBLIC', :'d') \gexec
`, map[string]string{"d": db, "u": d.User}); err != nil {
			return fmt.Errorf("create database %s: %w", db, err)
		}
		fmt.Fprintf(log, "created database %s\n", db)
	}
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		return err
	}
	script := `exec pg_restore -h 127.0.0.1 -U postgres --role="$PFY_U" -d "$PFY_D" --no-owner --no-privileges --no-password --exit-on-error`
	if !create {
		script += ` --clean --if-exists`
	}
	return dockerExec(ctx, SharedPGName, map[string]string{"PGPASSWORD": pw, "PFY_U": d.User, "PFY_D": db}, r, log, script)
}

// limitedWriterN keeps the first n bytes written to it.
type limitedWriterN struct {
	w *strings.Builder
	n int
}

func (l *limitedWriterN) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		l.w.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// SharedStatus is the shared server at a glance, for Settings.
type SharedStatus struct {
	Running   bool   `json:"running"`
	Version   string `json:"version"`
	Databases int    `json:"databases"`
	SizeBytes int64  `json:"sizeBytes"`
}

// SharedPostgres reports the shared server's state; Running false when it
// was never started.
func (e *Engine) SharedPostgres(ctx context.Context) SharedStatus {
	st := SharedStatus{Version: spec.SharedPostgresVersion}
	if !e.sharedRunning(ctx) {
		return st
	}
	st.Running = true
	out, err := e.sharedSQL(ctx, `SELECT count(*), coalesce(sum(pg_database_size(datname)),0) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres';`, nil)
	if err == nil {
		f := strings.Split(strings.TrimSpace(lastLine(out)), "|")
		if len(f) == 2 {
			st.Databases, _ = strconv.Atoi(f[0])
			st.SizeBytes, _ = strconv.ParseInt(f[1], 10, 64)
		}
	}
	return st
}
