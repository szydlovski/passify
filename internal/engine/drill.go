package engine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/secret"
	"passify/internal/spec"
)

// Restore drills prove that backups come back: each dump is loaded into a
// throwaway server of the same engine and version, with no network, and
// each volume archive is unpacked in a throwaway container. Nothing a
// drill starts touches a live service, and everything is removed after.

// LabelDrill marks drill containers, so leftovers can be found and removed.
const LabelDrill = "dev.passify.drill"

// DrillResult is what one restored file turned out to hold.
type DrillResult struct {
	Tables int   `json:"tables"`          // tables, or collections
	Rows   int64 `json:"rows"`            // rows, or documents (an estimate on SQL engines)
	Files  int64 `json:"files,omitempty"` // volume archives
	Bytes  int64 `json:"bytes,omitempty"`
}

// Summary says it in a few words: "12 tables, about 3,400 rows".
func (r DrillResult) Summary(engine string) string {
	switch engine {
	case "volume":
		return fmt.Sprintf("%s files, %s", commas(r.Files), humanBytes(r.Bytes))
	case "sqlite":
		return fmt.Sprintf("%d tables, %s rows", r.Tables, commas(r.Rows))
	case spec.EngineMongo:
		return fmt.Sprintf("%d collections, %s documents", r.Tables, commas(r.Rows))
	}
	return fmt.Sprintf("%d tables, about %s rows", r.Tables, commas(r.Rows))
}

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// drillServer is the throwaway server a drill of d loads its dump into:
// the same engine, version and image, so a dump that needs the image's
// extensions (TimescaleDB, pgvector) restores as it would on d.
func drillServer(d *spec.DB) (*spec.DB, error) {
	scratch := &spec.DB{Engine: d.Engine, Version: d.Version, CustomImage: d.CustomImage, Database: "drill", Password: secret.Token(16)}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		scratch.User = "root"
	case spec.EngineMongo:
		scratch.User = "drill"
	case spec.EngineRedis:
		return nil, fmt.Errorf("redis is backed up as its data volume")
	default:
		scratch.Engine, scratch.User = spec.EnginePostgres, "postgres"
	}
	if scratch.Version == "" {
		return nil, fmt.Errorf("the database's version is unknown")
	}
	return scratch, nil
}

// DrillDatabase starts a throwaway server like d (same engine and
// version), loads the dump in r into a fresh database and counts what
// arrived. log gets the tools' output.
func (e *Engine) DrillDatabase(ctx context.Context, d *spec.DB, r io.Reader, log io.Writer) (DrillResult, error) {
	if d == nil {
		return DrillResult{}, fmt.Errorf("no database settings")
	}
	scratch, err := drillServer(d)
	if err != nil {
		return DrillResult{}, err
	}
	image := scratch.Image()
	if !e.imageExists(ctx, image) {
		fmt.Fprintf(log, "pulling %s\n", image)
		if err := e.pull(ctx, image, io.Discard); err != nil {
			return DrillResult{}, fmt.Errorf("pull %s: %w", image, err)
		}
	}
	env := map[string]string{}
	cfg := &container.Config{Image: image, Labels: map[string]string{LabelManaged: "true", LabelDrill: "true"}}
	dbContainer(scratch, env, cfg)
	e.oldHealth(cfg)
	for k, v := range env {
		cfg.Env = append(cfg.Env, k+"="+v)
	}
	name := "passify-drill-" + suffix()
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:   name,
		Config: cfg,
		HostConfig: &container.HostConfig{
			NetworkMode: "none",
			// A volume of its own is anonymous: removed with the container.
			AutoRemove: false,
			LogConfig:  logConfig(),
		},
	})
	if err != nil {
		return DrillResult{}, fmt.Errorf("create drill container: %w", err)
	}
	defer func() {
		_, _ = e.docker.ContainerRemove(context.WithoutCancel(ctx), res.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	}()
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return DrillResult{}, fmt.Errorf("start drill container: %w", err)
	}
	fmt.Fprintf(log, "started %s (%s)\n", name, image)
	if err := e.waitDrillHealthy(ctx, res.ID, 4*time.Minute); err != nil {
		return DrillResult{}, err
	}
	var out bytes.Buffer
	switch scratch.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		env := map[string]string{"MYSQL_PWD": scratch.Password}
		client := `"$(command -v mariadb || command -v mysql)" -uroot -h 127.0.0.1`
		if err := dockerExec(ctx, name, env, r, log, `exec `+client+` drill`); err != nil {
			return DrillResult{}, fmt.Errorf("restore: %w", err)
		}
		if err := dockerExec(ctx, name, env, nil, &out, `exec `+client+` -N -B -e "SELECT COUNT(*), COALESCE(SUM(TABLE_ROWS),0) FROM information_schema.TABLES WHERE TABLE_SCHEMA='drill'"`); err != nil {
			return DrillResult{}, fmt.Errorf("count: %w", err)
		}
	case spec.EngineMongo:
		env := map[string]string{"PFY_U": scratch.User, "PFY_P": scratch.Password}
		if err := dockerExec(ctx, name, env, r, log,
			`exec mongorestore --quiet `+mongoAuth+` --archive --gzip --nsFrom '$db$.$coll$' --nsTo 'drill.$coll$'`); err != nil {
			return DrillResult{}, fmt.Errorf("restore: %w", err)
		}
		if err := dockerExec(ctx, name, env, nil, &out, `exec mongosh --quiet --norc `+mongoAuth+` --eval '
const d = db.getSiblingDB("drill"); let n = 0; const cs = d.getCollectionNames();
cs.forEach(c => { n += d.getCollection(c).countDocuments() }); print(cs.length + "\t" + n)'`); err != nil {
			return DrillResult{}, fmt.Errorf("count: %w", err)
		}
	default:
		env := map[string]string{"PGPASSWORD": scratch.Password}
		// Owners and grants name roles only the real server has, and are
		// left out; but data can name them too (TimescaleDB's jobs keep
		// their owner), so the server's own roles exist, without login.
		if sql := pgDrillRoles(d); sql != "" {
			if err := dockerExec(ctx, name, env, strings.NewReader(sql), log,
				`exec psql -h 127.0.0.1 -U postgres -d drill -q -v ON_ERROR_STOP=1`); err != nil {
				return DrillResult{}, fmt.Errorf("roles: %w", err)
			}
		}
		if err := dockerExec(ctx, name, env, r, log,
			`exec pg_restore -h 127.0.0.1 -U postgres -d drill --no-owner --no-privileges --exit-on-error`); err != nil {
			return DrillResult{}, fmt.Errorf("restore: %w", err)
		}
		if err := dockerExec(ctx, name, env, nil, &out, `psql -h 127.0.0.1 -U postgres -d drill -q -c ANALYZE >/dev/null &&
exec psql -h 127.0.0.1 -U postgres -d drill -At -F '	' -c "SELECT COUNT(*), COALESCE(SUM(n_live_tup),0) FROM pg_stat_user_tables"`); err != nil {
			return DrillResult{}, fmt.Errorf("count: %w", err)
		}
	}
	var dr DrillResult
	if _, err := fmt.Sscan(lastLine(out.String()), &dr.Tables, &dr.Rows); err != nil {
		return DrillResult{}, fmt.Errorf("count: unexpected output %q", strings.TrimSpace(out.String()))
	}
	return dr, nil
}

// pgDrillRoles creates, on a drill server, the roles d's server has
// besides postgres.
func pgDrillRoles(d *spec.DB) string {
	seen := map[string]bool{"postgres": true, "": true}
	var b strings.Builder
	add := func(role string) {
		if seen[role] {
			return
		}
		seen[role] = true
		lit := "'" + strings.ReplaceAll(role, "'", "''") + "'"
		fmt.Fprintf(&b, "SELECT format('CREATE ROLE %%I NOLOGIN', %s) WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %s)\\gexec\n", lit, lit)
	}
	add(d.User)
	add(d.Admin)
	for _, db := range d.Databases {
		if db.User != "" {
			add(db.User)
		} else {
			add(db.Name)
		}
	}
	return b.String()
}

func (e *Engine) waitDrillHealthy(ctx context.Context, id string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		res, err := e.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		c := res.Container
		if !c.State.Running {
			return fmt.Errorf("the drill database exited with code %d", c.State.ExitCode)
		}
		if c.State.Health != nil && c.State.Health.Status == container.Healthy {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the drill database didn't become ready in %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// DrillVolume unpacks a volume archive (tar.gz) in a throwaway container
// and counts its files.
func (e *Engine) DrillVolume(ctx context.Context, r io.Reader) (DrillResult, error) {
	if err := e.volumeHelper(ctx); err != nil {
		return DrillResult{}, err
	}
	var out bytes.Buffer
	err := runDocker(ctx, r, &out, "run", "--rm", "-i", "--network", "none", "--label", LabelDrill+"=true", volumeHelperImage,
		"sh", "-c", `mkdir /r && tar -C /r -xzf - && echo "$(find /r -type f | wc -l) $(du -sk /r | cut -f1)"`)
	if err != nil {
		return DrillResult{}, fmt.Errorf("unpack: %w", err)
	}
	var dr DrillResult
	var kb int64
	if _, err := fmt.Sscan(lastLine(out.String()), &dr.Files, &kb); err != nil {
		return DrillResult{}, fmt.Errorf("count: unexpected output %q", strings.TrimSpace(out.String()))
	}
	dr.Bytes = kb << 10
	return dr, nil
}

// RemoveDrillLeftovers removes drill containers a crash left behind.
func (e *Engine) RemoveDrillLeftovers(ctx context.Context) {
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", LabelDrill+"=true")})
	if err != nil {
		return
	}
	for _, c := range res.Items {
		_, _ = e.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	}
}
