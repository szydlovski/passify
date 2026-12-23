package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client/pkg/versions"

	"passify/internal/ops"
	"passify/internal/spec"
)

// Database engines. Every engine runs its official image; what differs is
// how it is configured, checked, given extra databases, dumped and
// restored. Postgres and MySQL/MariaDB get logical dumps with their own
// tools, run inside the service's container so client and server match.
// MongoDB gets mongodump archives, also run inside its container. Redis is
// backed up as its data volume (an RDB/AOF snapshot).

// dbContainer sets the engine's environment, command and health check.
func dbContainer(d *spec.DB, env map[string]string, cfg *container.Config) {
	hc := func(script string) *container.HealthConfig {
		return dbHealth(script)
	}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		env["MYSQL_ROOT_PASSWORD"], env["MYSQL_DATABASE"] = d.Password, d.Database
		if d.User != "root" {
			env["MYSQL_USER"], env["MYSQL_PASSWORD"] = d.User, d.Password
		}
		// The image's first-start server listens on no TCP port, so a TCP
		// ping only succeeds once the real server is up.
		cfg.Healthcheck = hc(`MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "$(command -v mariadb-admin || command -v mysqladmin)" ping -h 127.0.0.1 -uroot --silent`)
	case spec.EngineMongo:
		env["MONGO_INITDB_ROOT_USERNAME"], env["MONGO_INITDB_ROOT_PASSWORD"], env["MONGO_INITDB_DATABASE"] = d.User, d.Password, d.Database
		// On first start the image runs a temporary server to create the
		// admin user; it is up while its pid file exists.
		cfg.Healthcheck = hc(`[ ! -e /tmp/docker-entrypoint-temp-mongod.pid ] && mongosh --quiet --norc --host 127.0.0.1 --eval 'db.runCommand({ping: 1}).ok' | grep -q 1`)
	case spec.EngineRedis:
		env["REDIS_PASSWORD"] = d.Password
		if len(cfg.Cmd) == 0 {
			cfg.Cmd = []string{"sh", "-c", `exec redis-server --requirepass "$REDIS_PASSWORD" --appendonly yes`}
		}
		cfg.Healthcheck = hc(`redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping | grep -q PONG`)
	default:
		env["POSTGRES_USER"], env["POSTGRES_PASSWORD"], env["POSTGRES_DB"] = d.User, d.Password, d.Database
		cfg.Healthcheck = hc("pg_isready -h 127.0.0.1 -U " + d.User + " -d " + d.Database)
	}
}

// dbHealth checks a database often while it starts, and seldom once it is up:
// each check starts a process in the container, which adds up on a server
// with many databases.
func dbHealth(script string) *container.HealthConfig {
	return &container.HealthConfig{Test: []string{"CMD-SHELL", script},
		Interval: 30 * time.Second, Timeout: 3 * time.Second, Retries: 3, StartPeriod: 2 * time.Minute, StartInterval: 2 * time.Second}
}

// oldHealth changes a check of dbHealth for a Docker before version 25, which
// has a single interval.
func (e *Engine) oldHealth(cfg *container.Config) {
	if h := cfg.Healthcheck; h != nil && h.StartInterval > 0 && versions.LessThan(e.docker.ClientVersion(), "1.44") {
		h.StartInterval, h.Interval, h.StartPeriod, h.Retries = 0, 2*time.Second, 2*time.Second, 60
	}
}

// ensureDatabases creates the extra databases and their owners.
func (e *Engine) ensureDatabases(ctx context.Context, rep *ops.Reporter, ctr string, d *spec.DB) error {
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		return e.ensureMySQLDatabases(ctx, rep, ctr, d)
	case spec.EngineMongo:
		return e.ensureMongoDatabases(ctx, rep, ctr, d)
	case spec.EngineRedis:
		return nil
	}
	return e.ensurePGDatabases(ctx, rep, ctr, d)
}

// mysqlAdmin is who dumps and restores: root, whose password is the
// service's, unless an adopted compose database only gave a user.
func mysqlAdmin(d *spec.DB) string {
	if d.Admin != "" {
		return d.Admin
	}
	return "root"
}

// sqlString quotes s as a MySQL string literal.
func sqlString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (e *Engine) ensureMySQLDatabases(ctx context.Context, rep *ops.Reporter, ctr string, d *spec.DB) error {
	for _, x := range d.Databases {
		// Names are checked by the spec (lowercase letters, digits, _).
		if !ValidPGName(x.Name) || !ValidPGName(x.User) {
			return fmt.Errorf("invalid database or user name %q/%q", x.Name, x.User)
		}
		sql := fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s`;\nCREATE USER IF NOT EXISTS %s@'%%' IDENTIFIED BY %s;\nALTER USER %s@'%%' IDENTIFIED BY %s;\nGRANT ALL PRIVILEGES ON `%s`.* TO %s@'%%';\n",
			x.Name, sqlString(x.User), sqlString(x.Password), sqlString(x.User), sqlString(x.Password), x.Name, sqlString(x.User))
		var err error
		for try := 0; ; try++ {
			var out bytes.Buffer
			err = dockerExec(ctx, ctr, map[string]string{"MYSQL_PWD": d.Password}, strings.NewReader(sql), &out,
				`exec "$(command -v mariadb || command -v mysql)" -uroot -h 127.0.0.1`)
			if err == nil || try >= 30 || !strings.Contains(err.Error(), "Can't connect") {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		if err != nil {
			return fmt.Errorf("database %s: %w", x.Name, err)
		}
		rep.Logf("database %s (user %s) ready", x.Name, x.User)
	}
	return nil
}

// mongoAuth logs the shell tools in as the admin user, whose password is
// in $PFY_P.
// Joined with "=", because a password can start with a dash.
const mongoAuth = `--username="$PFY_U" --password="$PFY_P" --authenticationDatabase admin --host 127.0.0.1`

// mongoEnsure creates a database's owner, or resets its password. Values
// come in through the environment, so nothing is quoted into the script.
const mongoEnsure = `const d = db.getSiblingDB(process.env.PFY_D);
const spec = {pwd: process.env.PFY_DP, roles: [{role: "dbOwner", db: process.env.PFY_D}]};
if (d.getUser(process.env.PFY_DU)) d.updateUser(process.env.PFY_DU, spec);
else d.createUser(Object.assign({user: process.env.PFY_DU}, spec));`

func (e *Engine) ensureMongoDatabases(ctx context.Context, rep *ops.Reporter, ctr string, d *spec.DB) error {
	for _, x := range d.Databases {
		if !ValidPGName(x.Name) || !ValidPGName(x.User) {
			return fmt.Errorf("invalid database or user name %q/%q", x.Name, x.User)
		}
		env := map[string]string{"PFY_U": d.User, "PFY_P": d.Password, "PFY_D": x.Name, "PFY_DU": x.User, "PFY_DP": x.Password}
		var out bytes.Buffer
		if err := dockerExec(ctx, ctr, env, nil, &out, `exec mongosh --quiet --norc `+mongoAuth+` --eval '`+mongoEnsure+`'`); err != nil {
			return fmt.Errorf("database %s: %w", x.Name, err)
		}
		rep.Logf("database %s (user %s) ready", x.Name, x.User)
	}
	return nil
}

// DumpDatabase writes database db of a database service to w: pg_dump's
// custom format for Postgres, SQL text for MySQL/MariaDB, a gzipped
// mongodump archive for MongoDB.
func (e *Engine) DumpDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, w io.Writer) error {
	if d != nil && d.Shared {
		return e.dumpShared(ctx, d, db, w)
	}
	{
		// On the server the service (or the stack, for "<id>/<service>") runs on.
		owner, _, _ := strings.Cut(serviceID, "/")
		x, cctx, err := e.atCLI(ctx, owner)
		if err != nil {
			return err
		}
		if x != e {
			return x.DumpDatabase(cctx, serviceID, d, db, w)
		}
		ctx = cctx
	}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		if !ValidPGName(db) {
			return fmt.Errorf("invalid database name %q", db)
		}
		ctr, err := e.pgContainer(ctx, serviceID)
		if err != nil {
			return err
		}
		return dockerExec(ctx, ctr, map[string]string{"MYSQL_PWD": d.Password, "PFY_U": mysqlAdmin(d), "PFY_D": db}, nil, w,
			`exec "$(command -v mariadb-dump || command -v mysqldump)" -u"$PFY_U" -h 127.0.0.1 --single-transaction --routines --triggers --events --no-tablespaces "$PFY_D"`)
	case spec.EngineMongo:
		if !ValidPGName(db) {
			return fmt.Errorf("invalid database name %q", db)
		}
		ctr, err := e.pgContainer(ctx, serviceID)
		if err != nil {
			return err
		}
		return dockerExec(ctx, ctr, map[string]string{"PFY_U": d.User, "PFY_P": d.Password, "PFY_D": db}, nil, w,
			`exec mongodump --quiet `+mongoAuth+` --db "$PFY_D" --archive --gzip`)
	case spec.EngineRedis:
		return errors.New("redis is backed up as its data volume")
	}
	return e.DumpPostgres(ctx, serviceID, d.User, db, w)
}

// VerifyDatabaseDump checks that a dump is complete: pg_restore reads it
// whole, a MySQL dump ends with its "Dump completed" line, a MongoDB
// archive is whole gzip around mongodump's archive header.
func (e *Engine) VerifyDatabaseDump(ctx context.Context, serviceID string, d *spec.DB, r io.Reader) error {
	if d != nil && d.Shared {
		return e.main.verifyShared(ctx, r)
	}
	{
		// On the server the service (or the stack, for "<id>/<service>") runs on.
		owner, _, _ := strings.Cut(serviceID, "/")
		x, cctx, err := e.atCLI(ctx, owner)
		if err != nil {
			return err
		}
		if x != e {
			return x.VerifyDatabaseDump(cctx, serviceID, d, r)
		}
		ctx = cctx
	}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		return verifyMySQLDump(r)
	case spec.EngineMongo:
		return verifyMongoDump(r)
	}
	return e.VerifyDump(ctx, serviceID, r)
}

func verifyMySQLDump(r io.Reader) error {
	tail := make([]byte, 0, 512)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		tail = append(tail, buf[:n]...)
		if len(tail) > 512 {
			tail = tail[len(tail)-512:]
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if !bytes.Contains(tail, []byte("-- Dump completed")) {
		return errors.New("the dump is incomplete: it lacks the closing \"Dump completed\" line")
	}
	return nil
}

// mongoArchiveMagic opens every mongodump archive (little-endian 0x8199e26d).
var mongoArchiveMagic = []byte{0x6d, 0xe2, 0x99, 0x81}

func verifyMongoDump(r io.Reader) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("the dump is not gzip: %w", err)
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(zr, head); err != nil || !bytes.Equal(head, mongoArchiveMagic) {
		return errors.New("the dump is not a mongodump archive")
	}
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return fmt.Errorf("the dump is incomplete: %w", err)
	}
	return nil
}

// RestoreDatabase loads a dump into db. With create, db must not exist yet
// and is created first; otherwise its tables are replaced.
func (e *Engine) RestoreDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, create bool, r io.Reader, log io.Writer) error {
	if d != nil && d.Shared {
		return e.restoreShared(ctx, d, db, create, r, log)
	}
	{
		// On the server the service (or the stack, for "<id>/<service>") runs on.
		owner, _, _ := strings.Cut(serviceID, "/")
		x, cctx, err := e.atCLI(ctx, owner)
		if err != nil {
			return err
		}
		if x != e {
			return x.RestoreDatabase(cctx, serviceID, d, db, create, r, log)
		}
		ctx = cctx
	}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		if !ValidPGName(db) || strings.ContainsAny(db, "`$-") {
			return fmt.Errorf("invalid database name %q", db)
		}
		ctr, err := e.pgContainer(ctx, serviceID)
		if err != nil {
			return err
		}
		env := map[string]string{"MYSQL_PWD": d.Password, "PFY_U": mysqlAdmin(d), "PFY_D": db}
		client := `"$(command -v mariadb || command -v mysql)" -u"$PFY_U" -h 127.0.0.1`
		if create {
			if err := dockerExec(ctx, ctr, env, strings.NewReader("CREATE DATABASE `"+db+"`;\n"), log, "exec "+client); err != nil {
				return fmt.Errorf("create database %s: %w", db, err)
			}
			fmt.Fprintf(log, "created database %s\n", db)
		}
		return dockerExec(ctx, ctr, env, r, log, `exec `+client+` "$PFY_D"`)
	case spec.EngineMongo:
		if !ValidPGName(db) {
			return fmt.Errorf("invalid database name %q", db)
		}
		ctr, err := e.pgContainer(ctx, serviceID)
		if err != nil {
			return err
		}
		// Whatever database the archive came from, its collections land in
		// db; without create, each one is dropped before it is restored.
		drop := " --drop"
		if create {
			drop = ""
		}
		return dockerExec(ctx, ctr, map[string]string{"PFY_U": d.User, "PFY_P": d.Password, "PFY_D": db}, r, log,
			`exec mongorestore --quiet `+mongoAuth+` --archive --gzip`+drop+` --nsFrom '$db$.$coll$' --nsTo "$PFY_D"'.$coll$'`)
	case spec.EngineRedis:
		return errors.New("redis is restored from its data volume")
	}
	return e.RestorePostgres(ctx, serviceID, d.User, db, create, r, log)
}
