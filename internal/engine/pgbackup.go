package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
)

// Postgres dumps and restores run pg_dump / pg_restore inside the service's
// own container (so client and server versions always match) through the
// docker CLI, streaming the data over stdin/stdout. Names reach the shell as
// environment variables, never as command text.

var pgNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$-]{0,62}$`)

// ValidPGName reports whether name is safe as a database or role name.
func ValidPGName(name string) bool { return pgNameRe.MatchString(name) }

// pgContainer finds the container to run a database tool in: a database
// service's live container, or a compose service ("<id>/<service>").
func (e *Engine) pgContainer(ctx context.Context, serviceID string) (string, error) {
	if strings.Contains(serviceID, "/") {
		return e.composeContainer(ctx, serviceID)
	}
	name := e.Live(serviceID)
	if name == "" {
		return "", errNoLive
	}
	return name, nil
}

func dockerExec(ctx context.Context, ctr string, env map[string]string, stdin io.Reader, stdout io.Writer, script string) error {
	args := []string{"exec"}
	if stdin != nil {
		args = append(args, "-i")
	}
	for k, v := range env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, ctr, "sh", "-c", script)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = cliEnvOf(ctx)
	in := &inputReader{r: stdin}
	if stdin != nil {
		cmd.Stdin = in
	}
	cmd.Stdout = stdout
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{b: &stderr, max: 16 << 10}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		// The tool only saw its input end; say why it ended.
		if in.err != nil {
			msg = in.err.Error() + " (" + msg + ")"
		}
		return errors.New(msg)
	}
	return nil
}

// inputReader keeps the error that cut a command's input short.
type inputReader struct {
	r   io.Reader
	err error
}

func (i *inputReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if err != nil && err != io.EOF && i.err == nil {
		i.err = err
	}
	return n, err
}

type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// DumpPostgres writes database db of a Postgres service to w in pg_dump's
// custom format (compressed; restore with pg_restore).
func (e *Engine) DumpPostgres(ctx context.Context, serviceID, admin, db string, w io.Writer) error {
	{
		// On the server the service (or the stack, for "<id>/<service>") runs on.
		owner, _, _ := strings.Cut(serviceID, "/")
		x, cctx, err := e.atCLI(ctx, owner)
		if err != nil {
			return err
		}
		if x != e {
			return x.DumpPostgres(cctx, serviceID, admin, db, w)
		}
		ctx = cctx
	}
	if !ValidPGName(admin) || !ValidPGName(db) {
		return fmt.Errorf("invalid database or user name %q/%q", db, admin)
	}
	ctr, err := e.pgContainer(ctx, serviceID)
	if err != nil {
		return err
	}
	return dockerExec(ctx, ctr, map[string]string{"PFY_U": admin, "PFY_D": db}, nil, w,
		`exec pg_dump -U "$PFY_U" -d "$PFY_D" --format=custom --no-password`)
}

// VerifyDump checks that pg_restore can read a dump completely.
func (e *Engine) VerifyDump(ctx context.Context, serviceID string, r io.Reader) error {
	{
		// On the server the service (or the stack, for "<id>/<service>") runs on.
		owner, _, _ := strings.Cut(serviceID, "/")
		x, cctx, err := e.atCLI(ctx, owner)
		if err != nil {
			return err
		}
		if x != e {
			return x.VerifyDump(cctx, serviceID, r)
		}
		ctx = cctx
	}
	ctr, err := e.pgContainer(ctx, serviceID)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := dockerExec(ctx, ctr, nil, r, &limitedBuffer{b: &out, max: 1 << 20}, `exec pg_restore --list`); err != nil {
		return fmt.Errorf("pg_restore can't read the dump: %w", err)
	}
	if !strings.Contains(out.String(), "Archive created at") {
		return errors.New("pg_restore read the dump but found no archive header")
	}
	return nil
}

// RestorePostgres loads a custom-format dump into database db. With
// create, db must not exist yet and is created first (a safe trial
// restore next to the real database); otherwise db is replaced object by
// object (pg_restore --clean).
func (e *Engine) RestorePostgres(ctx context.Context, serviceID, admin, db string, create bool, r io.Reader, log io.Writer) error {
	{
		// On the server the service (or the stack, for "<id>/<service>") runs on.
		owner, _, _ := strings.Cut(serviceID, "/")
		x, cctx, err := e.atCLI(ctx, owner)
		if err != nil {
			return err
		}
		if x != e {
			return x.RestorePostgres(cctx, serviceID, admin, db, create, r, log)
		}
		ctx = cctx
	}
	if !ValidPGName(admin) || !ValidPGName(db) {
		return fmt.Errorf("invalid database or user name %q/%q", db, admin)
	}
	ctr, err := e.pgContainer(ctx, serviceID)
	if err != nil {
		return err
	}
	env := map[string]string{"PFY_U": admin, "PFY_D": db}
	if create {
		if err := dockerExec(ctx, ctr, env, nil, log, `exec createdb -U "$PFY_U" --no-password "$PFY_D"`); err != nil {
			return fmt.Errorf("create database %s: %w", db, err)
		}
		fmt.Fprintf(log, "created database %s\n", db)
	}
	script := `exec pg_restore -U "$PFY_U" -d "$PFY_D" --no-password --exit-on-error`
	if !create {
		script += ` --clean --if-exists`
	}
	return dockerExec(ctx, ctr, env, r, log, script)
}
