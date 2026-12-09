package engine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/spec"
)

// ensureDatabases creates each extra database and its owner if missing and
// sets the owner's password to the one in the spec. It is safe to run on
// every deploy. Names and passwords reach psql as variables, never as SQL
// text, so quoting is psql's job.
func (e *Engine) ensureDatabases(ctx context.Context, rep *ops.Reporter, ctr string, p *spec.Postgres) error {
	const script = `SELECT format('CREATE ROLE %I LOGIN PASSWORD %L', :'u', :'pw') WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = :'u') \gexec
SELECT format('ALTER ROLE %I WITH LOGIN PASSWORD %L', :'u', :'pw') \gexec
SELECT format('CREATE DATABASE %I OWNER %I', :'d', :'u') WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = :'d') \gexec
SELECT format('ALTER DATABASE %I OWNER TO %I', :'d', :'u') \gexec
`
	for _, d := range p.Databases {
		cmd := []string{"sh", "-c", `printf '%s' "$PFY_SQL" | psql -q -v ON_ERROR_STOP=1 -U "$PFY_ADMIN" -d "$PFY_MAIN" -v u="$PFY_U" -v pw="$PFY_PW" -v d="$PFY_D" -f -`}
		env := []string{"PFY_SQL=" + script, "PFY_ADMIN=" + p.User, "PFY_MAIN=" + p.Database,
			"PFY_U=" + d.User, "PFY_PW=" + d.Password, "PFY_D=" + d.Name}
		// On a new data directory the image runs a temporary server for
		// initdb, then restarts: wait out "starting up"/"shutting down".
		var out string
		var code int
		var err error
		for try := 0; ; try++ {
			out, code, err = e.execRun(ctx, ctr, cmd, env)
			if err != nil {
				return fmt.Errorf("database %s: %w", d.Name, err)
			}
			if code == 0 || try >= 30 || !pgNotReady(out) {
				break
			}
			if try == 0 {
				rep.Logf("waiting for Postgres to finish starting")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		if code != 0 {
			return fmt.Errorf("database %s: psql exited %d: %s", d.Name, code, strings.TrimSpace(out))
		}
		rep.Logf("database %s (owner %s) ready", d.Name, d.User)
	}
	return nil
}

// execRun runs cmd in a running container and returns its combined output.
func (e *Engine) execRun(ctx context.Context, ctr string, cmd, env []string) (string, int, error) {
	ex, err := e.docker.ExecCreate(ctx, ctr, client.ExecCreateOptions{
		TTY: true, AttachStdout: true, AttachStderr: true, Env: env, Cmd: cmd,
	})
	if err != nil {
		return "", 0, err
	}
	att, err := e.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{TTY: true})
	if err != nil {
		return "", 0, err
	}
	defer att.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, io.LimitReader(att.Reader, 1<<20))
	// The stream can close a moment before Docker records the exit code.
	for i := 0; ; i++ {
		r, err := e.docker.ExecInspect(ctx, ex.ID, client.ExecInspectOptions{})
		if err != nil {
			return buf.String(), 0, err
		}
		if !r.Running || i == 50 {
			return buf.String(), r.ExitCode, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// pgNotReady reports psql output that means "try again in a moment".
func pgNotReady(out string) bool {
	for _, m := range []string{"shutting down", "starting up", "No such file or directory", "Connection refused", "not yet accepting connections"} {
		if strings.Contains(out, m) {
			return true
		}
	}
	return false
}
