package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"

	"passify/internal/ops"
	"passify/internal/spec"
)

// Database engines. Every engine runs its official image; what differs is
// how it is configured, checked, given extra databases, dumped and
// restored. Postgres and MySQL/MariaDB get logical dumps with their own
// tools, run inside the service's container so client and server match.
// Redis is backed up as its data volume (an RDB/AOF snapshot).

// dbContainer sets the engine's environment, command and health check.
func dbContainer(d *spec.DB, env map[string]string, cfg *container.Config) {
	hc := func(script string) *container.HealthConfig {
		return &container.HealthConfig{Test: []string{"CMD-SHELL", script},
			Interval: 2 * time.Second, Timeout: 3 * time.Second, Retries: 60, StartPeriod: 2 * time.Second}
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

// ensureDatabases creates the extra databases and their owners.
func (e *Engine) ensureDatabases(ctx context.Context, rep *ops.Reporter, ctr string, d *spec.DB) error {
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		return e.ensureMySQLDatabases(ctx, rep, ctr, d)
	case spec.EngineRedis:
		return nil
	}
	return e.ensurePGDatabases(ctx, rep, ctr, d)
}

// sqlString quotes s as a MySQL string literal.
func sqlString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (e *Engine) ensureMySQLDatabases(ctx context.Context, rep *ops.Reporter, ctr string, d *spec.DB) error {
	for _, x := range d.Databases {
		// Names are checked by the spec (lowercase letters, digits, _).
		if !ValidPGName(x.Name) || !ValidPGName(x.User) {
			return fmt.Errorf("unusual database or user name %q/%q", x.Name, x.User)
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

// DumpDatabase writes database db of a database service to w: pg_dump's
// custom format for Postgres, SQL text for MySQL/MariaDB.
func (e *Engine) DumpDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, w io.Writer) error {
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		if !ValidPGName(db) {
			return fmt.Errorf("unusual database name %q", db)
		}
		ctr, err := e.pgContainer(serviceID)
		if err != nil {
			return err
		}
		return dockerExec(ctx, ctr, map[string]string{"MYSQL_PWD": d.Password, "PFY_D": db}, nil, w,
			`exec "$(command -v mariadb-dump || command -v mysqldump)" -uroot -h 127.0.0.1 --single-transaction --routines --triggers --events --no-tablespaces "$PFY_D"`)
	case spec.EngineRedis:
		return errors.New("redis is backed up as its data volume")
	}
	return e.DumpPostgres(ctx, serviceID, d.User, db, w)
}

// VerifyDatabaseDump checks that a dump is complete: pg_restore reads it
// whole, or a MySQL dump ends with its "Dump completed" line.
func (e *Engine) VerifyDatabaseDump(ctx context.Context, serviceID string, d *spec.DB, r io.Reader) error {
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		return verifyMySQLDump(r)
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

// RestoreDatabase loads a dump into db. With create, db must not exist yet
// and is created first; otherwise its tables are replaced.
func (e *Engine) RestoreDatabase(ctx context.Context, serviceID string, d *spec.DB, db string, create bool, r io.Reader, log io.Writer) error {
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		if !ValidPGName(db) || strings.ContainsAny(db, "`$-") {
			return fmt.Errorf("unusual database name %q", db)
		}
		ctr, err := e.pgContainer(serviceID)
		if err != nil {
			return err
		}
		env := map[string]string{"MYSQL_PWD": d.Password, "PFY_D": db}
		client := `"$(command -v mariadb || command -v mysql)" -uroot -h 127.0.0.1`
		if create {
			if err := dockerExec(ctx, ctr, env, strings.NewReader("CREATE DATABASE `"+db+"`;\n"), log, "exec "+client); err != nil {
				return fmt.Errorf("create database %s: %w", db, err)
			}
			fmt.Fprintf(log, "created database %s\n", db)
		}
		return dockerExec(ctx, ctr, env, r, log, `exec `+client+` "$PFY_D"`)
	case spec.EngineRedis:
		return errors.New("redis is restored from its data volume")
	}
	return e.RestorePostgres(ctx, serviceID, d.User, db, create, r, log)
}
