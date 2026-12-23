// Package sqlitefile copies and checks SQLite databases that belong to
// apps: files in their volumes, usually open in the app at the time.
package sqlitefile

import (
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// DumpArg makes passifyd write a gzipped copy of the database named by the
// next argument to stdout. The engine runs it in a container that has the
// app's volume, on whichever server that is.
const DumpArg = "sqlite-dump"

func open(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path), RawQuery: "mode=ro&_pragma=busy_timeout(20000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Copy writes a consistent copy of the database at src to dst, a new file,
// with SQLite's own backup: whatever the app committed (its write-ahead log
// included) is in it, nothing half-written is, and the app keeps running.
func Copy(ctx context.Context, src, dst string) error {
	db, err := open(src)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(c any) error {
		b, err := c.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		}).NewBackup(dst)
		if err != nil {
			return err
		}
		// All pages in one step, under one read lock.
		for try := 0; ; try++ {
			more, err := b.Step(-1)
			if err == nil && !more {
				break
			}
			if err == nil {
				continue
			}
			var se *sqlite.Error
			busy := errors.As(err, &se) && (se.Code()&0xff == 5 || se.Code()&0xff == 6) // SQLITE_BUSY, SQLITE_LOCKED
			if !busy || try == 20 || ctx.Err() != nil {
				_ = b.Finish()
				return err
			}
			time.Sleep(500 * time.Millisecond)
		}
		var out driver.Conn
		if out, err = b.Commit(); err != nil {
			return err
		}
		return out.Close()
	})
}

// Dump writes a gzipped consistent copy of the database at path to w.
func Dump(ctx context.Context, path string, w io.Writer) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return errors.New("not a SQLite database")
	}
	dir, err := os.MkdirTemp("", "passify-sqlite-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, "copy.db")
	if err := Copy(ctx, path, tmp); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(w)
	if _, err := io.Copy(gz, f); err != nil {
		return err
	}
	return gz.Close()
}

// Contents is what a restored copy holds.
type Contents struct {
	Tables int
	Rows   int64
}

// Check unpacks a dump to a temporary folder .snap-* in tmpDir, runs SQLite's integrity check
// on it and counts its tables and rows.
func Check(ctx context.Context, r io.Reader, tmpDir string) (Contents, error) {
	var c Contents
	dir, err := os.MkdirTemp(tmpDir, ".snap-")
	if err != nil {
		return c, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "copy.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return c, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(r)
	if err != nil {
		return c, err
	}
	if _, err := io.Copy(f, gz); err != nil {
		return c, err
	}
	if err := f.Close(); err != nil {
		return c, err
	}
	db, err := open(path)
	if err != nil {
		return c, err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return c, fmt.Errorf("integrity check: %w", err)
	}
	if res != "ok" {
		return c, fmt.Errorf("integrity check: %s", res)
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return c, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return c, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return c, err
	}
	for _, n := range names {
		var k int64
		// A virtual table of an extension we don't have can't be counted.
		if db.QueryRowContext(ctx, `SELECT count(*) FROM "`+strings.ReplaceAll(n, `"`, `""`)+`"`).Scan(&k) == nil {
			c.Tables++
			c.Rows += k
		}
	}
	return c, nil
}
