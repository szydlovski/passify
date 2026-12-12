package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/spec"
	"passify/internal/store"
)

// Databases inside compose stacks. A stack that runs an official database
// image (postgres, mysql, mariadb, mongo) carries its credentials in the
// container's environment. Once adopted, such a database gets logical
// backups with the engine's own tool, read from the running container,
// instead of a tar of its files. Adoption only changes backups: the stack
// runs exactly as its compose file says.

// ComposeDB is a database found in a compose stack.
type ComposeDB struct {
	Service string `json:"service"` // compose service name
	Engine  string `json:"engine"`
	Version string `json:"version"` // image tag
	// Databases are the ones the server holds (system databases left out),
	// or the configured one when the server can't be asked.
	Databases []string `json:"databases"`
	// Volumes are the Docker volumes its data lives in: left out of volume
	// backups once adopted.
	Volumes []string `json:"volumes,omitempty"`
	Adopted bool     `json:"adopted"`
	// Problem says why it can't be backed up as a database (not running,
	// no admin credentials in its environment, …).
	Problem string `json:"problem,omitempty"`
	ctr     string
	db      *spec.DB
}

// ComposeTarget names one compose service where the dump helpers expect a
// service id: "<service id>/<compose service>".
func ComposeTarget(serviceID, composeService string) string {
	return serviceID + "/" + composeService
}

func adoptKey(serviceID string) string { return "compose.adopted." + serviceID }

// Adopted lists the compose services of a stack adopted as databases.
func (e *Engine) Adopted(ctx context.Context, serviceID string) []string {
	var out []string
	if b, err := e.st.Setting(ctx, adoptKey(serviceID)); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// SetAdopted adopts (or releases) a compose service as a database.
func (e *Engine) SetAdopted(ctx context.Context, s store.Service, composeService string, adopted bool) error {
	cur := e.Adopted(ctx, s.ID)
	if adopted {
		found, err := e.ComposeDatabases(ctx, s)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(found, func(d ComposeDB) bool { return d.Service == composeService })
		if i < 0 {
			return fmt.Errorf("%s runs no database Passify knows", composeService)
		}
		if found[i].Problem != "" {
			return errors.New(found[i].Problem)
		}
		if !slices.Contains(cur, composeService) {
			cur = append(cur, composeService)
		}
	} else {
		cur = slices.DeleteFunc(cur, func(x string) bool { return x == composeService })
	}
	sort.Strings(cur)
	b, _ := json.Marshal(cur)
	return e.st.SetSetting(ctx, adoptKey(s.ID), b)
}

// imageEngine maps an image reference to an engine and its tag.
func imageEngine(ref string) (engine, tag string) {
	ref = strings.SplitN(ref, "@", 2)[0]
	name, tag := ref, "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		name, tag = ref[:i], ref[i+1:]
	}
	parts := strings.Split(name, "/")
	base := parts[len(parts)-1]
	// Official images only (docker.io/library/…, or no namespace), plus
	// PostGIS, which is the official image with an extension.
	official := len(parts) == 1 || (len(parts) == 2 && parts[0] == "library") ||
		(len(parts) == 3 && parts[0] == "docker.io" && parts[1] == "library")
	switch {
	case base == "postgis" && len(parts) >= 2 && parts[len(parts)-2] == "postgis":
		return spec.EnginePostgres, tag
	case !official:
		return "", ""
	case base == "postgres":
		return spec.EnginePostgres, tag
	case base == "mysql":
		return spec.EngineMySQL, tag
	case base == "mariadb":
		return spec.EngineMariaDB, tag
	case base == "mongo":
		return spec.EngineMongo, tag
	}
	return "", ""
}

// composeDB reads the engine's admin credentials from a container's
// environment, as the official images take them.
func composeDB(engine string, env []string) (*spec.DB, string) {
	m := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if m[k] != "" {
				return m[k]
			}
		}
		return ""
	}
	d := &spec.DB{Engine: engine}
	switch engine {
	case spec.EnginePostgres:
		// Inside the container the server trusts local connections.
		d.User = first("POSTGRES_USER")
		if d.User == "" {
			d.User = "postgres"
		}
		d.Database = first("POSTGRES_DB")
		if d.Database == "" {
			d.Database = d.User
		}
	case spec.EngineMySQL, spec.EngineMariaDB:
		d.User, d.Password = "root", first("MYSQL_ROOT_PASSWORD", "MARIADB_ROOT_PASSWORD")
		if d.Password == "" {
			d.User, d.Password = first("MYSQL_USER", "MARIADB_USER"), first("MYSQL_PASSWORD", "MARIADB_PASSWORD")
			d.Admin = d.User
		}
		if d.User == "" || d.Password == "" {
			return nil, "no root or user password in its environment (MYSQL_ROOT_PASSWORD or MYSQL_USER/MYSQL_PASSWORD)"
		}
		d.Database = first("MYSQL_DATABASE", "MARIADB_DATABASE")
	case spec.EngineMongo:
		d.User, d.Password = first("MONGO_INITDB_ROOT_USERNAME"), first("MONGO_INITDB_ROOT_PASSWORD")
		if d.User == "" || d.Password == "" {
			return nil, "no admin user in its environment (MONGO_INITDB_ROOT_USERNAME/PASSWORD)"
		}
		d.Database = first("MONGO_INITDB_DATABASE")
	}
	return d, ""
}

// listDatabasesScript asks each engine for its user databases, one per line.
var listDatabasesScript = map[string]string{
	spec.EnginePostgres: `exec psql -U "$PFY_U" -d postgres -Atc "select datname from pg_database where not datistemplate order by 1"`,
	spec.EngineMySQL:    `exec "$(command -v mariadb || command -v mysql)" -u"$PFY_U" -h 127.0.0.1 -N -e "show databases"`,
	spec.EngineMongo:    `exec mongosh --quiet --norc ` + mongoAuth + ` --eval 'db.adminCommand({listDatabases: 1}).databases.forEach(d => print(d.name))'`,
}

var systemDatabases = []string{"postgres", "information_schema", "mysql", "performance_schema", "sys", "admin", "config", "local"}

func (e *Engine) listDatabases(ctx context.Context, ctr string, d *spec.DB) ([]string, error) {
	eng := d.Engine
	if eng == spec.EngineMariaDB {
		eng = spec.EngineMySQL
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	env := map[string]string{"PFY_U": d.User, "PFY_P": d.Password, "MYSQL_PWD": d.Password}
	if err := dockerExec(ctx, ctr, env, nil, &out, listDatabasesScript[eng]); err != nil {
		return nil, err
	}
	var dbs []string
	for _, l := range strings.Split(out.String(), "\n") {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(systemDatabases, l) && ValidPGName(l) {
			dbs = append(dbs, l)
		}
	}
	return dbs, nil
}

// ComposeDatabases finds the databases in a deployed compose stack.
func (e *Engine) ComposeDatabases(ctx context.Context, s store.Service) ([]ComposeDB, error) {
	if s.Spec == nil || s.Spec.Kind != spec.KindCompose {
		return nil, nil
	}
	if x, cctx, err := e.atCLI(ctx, s.ID); err != nil {
		return nil, err
	} else if x != e {
		return x.ComposeDatabases(cctx, s)
	}
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", "com.docker.compose.project="+composeProject(s)),
	})
	if err != nil {
		return nil, err
	}
	adopted := e.Adopted(ctx, s.ID)
	var out []ComposeDB
	for _, c := range res.Items {
		engine, tag := imageEngine(c.Image)
		if engine == "" {
			continue
		}
		in, err := e.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			continue
		}
		svc := c.Labels["com.docker.compose.service"]
		if slices.ContainsFunc(out, func(x ComposeDB) bool { return x.Service == svc }) {
			continue // a second replica
		}
		x := ComposeDB{Service: svc, Engine: engine, Version: tag, Adopted: slices.Contains(adopted, svc), Databases: []string{},
			ctr: strings.TrimPrefix(in.Container.Name, "/")}
		for _, m := range in.Container.Mounts {
			if m.Type == "volume" && m.Name != "" {
				x.Volumes = append(x.Volumes, m.Name)
			}
		}
		var problem string
		if x.db, problem = composeDB(engine, in.Container.Config.Env); problem != "" {
			x.Problem = problem
		} else if c.State != container.StateRunning {
			x.Problem = "not running"
		}
		if x.db != nil {
			x.db.Version = tag
			if x.db.Database != "" {
				x.Databases = []string{x.db.Database}
			}
			if x.Problem == "" {
				if dbs, err := e.listDatabases(ctx, x.ctr, x.db); err == nil {
					x.Databases = dbs
				}
			}
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Service < out[j].Service })
	return out, nil
}

// ComposeDatabase is what the dump helpers need for one adopted database
// of a stack: the target to pass as service id, and the engine settings.
func (e *Engine) ComposeDatabase(ctx context.Context, s store.Service, composeService string) (string, *spec.DB, error) {
	dbs, err := e.ComposeDatabases(ctx, s)
	if err != nil {
		return "", nil, err
	}
	for _, d := range dbs {
		if d.Service != composeService {
			continue
		}
		if d.Problem != "" {
			return "", nil, fmt.Errorf("%s: %s", composeService, d.Problem)
		}
		return ComposeTarget(s.ID, composeService), d.db, nil
	}
	return "", nil, fmt.Errorf("%s runs no database (is the stack deployed?)", composeService)
}

// composeContainer finds the running container of one stack service.
func (e *Engine) composeContainer(ctx context.Context, target string) (string, error) {
	id, svc, _ := strings.Cut(target, "/")
	s, err := e.st.Service(ctx, id)
	if err != nil {
		return "", err
	}
	res, err := e.docker.ContainerList(ctx, client.ContainerListOptions{
		Filters: make(client.Filters).Add("label", "com.docker.compose.project="+composeProject(s)).
			Add("label", "com.docker.compose.service="+svc),
	})
	if err != nil {
		return "", err
	}
	for _, c := range res.Items {
		if c.State == container.StateRunning {
			return strings.TrimPrefix(c.Names[0], "/"), nil
		}
	}
	return "", fmt.Errorf("%s is not running", svc)
}
