package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"passify/internal/backup"
	"passify/internal/store"
)

const backupUsage = `Restore Passify backups. Backups are encrypted with the key in
data/backup.key (shown in the panel under Backups); keep a copy of it
somewhere other than the server.

  passifyd backup decrypt [-key FILE] IN [OUT]
      Decrypt any backup file (OUT defaults to stdout). A database dump
      decrypts to pg_dump's custom format, for pg_restore; the data
      archive decrypts to a .tar.gz.

  passifyd backup restore-data [-key FILE] [-force] ARCHIVE DATA_DIR
      Restore the data directory (database, master.key, api-token, …)
      from data.tar.gz.pfyb. Stop passifyd first. DATA_DIR must be empty
      unless -force is given. The key is saved as DATA_DIR/backup.key, so
      new backups keep using it.

The key comes from -key (a file holding "pfybk1:…"), else the
PASSIFY_BACKUP_KEY variable, else $PASSIFY_DATA/backup.key.
`

func backupCLI(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(backupUsage)
		return nil
	}
	fs := flag.NewFlagSet("backup "+args[0], flag.ContinueOnError)
	keyFile := fs.String("key", "", "file holding the backup key")
	force := fs.Bool("force", false, "restore into a data directory that isn't empty")
	fs.Usage = func() { fmt.Fprint(os.Stderr, backupUsage) }
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	key, err := cliKey(*keyFile)
	if err != nil {
		return err
	}
	rest := fs.Args()
	switch args[0] {
	case "decrypt":
		if len(rest) < 1 || len(rest) > 2 {
			return errors.New("usage: passifyd backup decrypt [-key FILE] IN [OUT]")
		}
		in, err := os.Open(rest[0])
		if err != nil {
			return err
		}
		defer in.Close()
		plain, err := backup.Decrypt(in, key)
		if err != nil {
			return err
		}
		var out io.Writer = os.Stdout
		if len(rest) == 2 {
			f, err := os.OpenFile(rest[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			out = f
		}
		if _, err := io.Copy(out, plain); err != nil {
			if len(rest) == 2 {
				_ = os.Remove(rest[1]) // never leave a silently partial file
			}
			return err
		}
		return nil
	case "restore-data":
		if len(rest) != 2 {
			return errors.New("usage: passifyd backup restore-data [-key FILE] [-force] ARCHIVE DATA_DIR")
		}
		in, err := os.Open(rest[0])
		if err != nil {
			return err
		}
		defer in.Close()
		plain, err := backup.Decrypt(in, key)
		if err != nil {
			return err
		}
		dest, err := filepath.Abs(rest[1])
		if err != nil {
			return err
		}
		if err := backup.RestoreDataArchive(plain, dest, *force, func(p string) error {
			return store.CheckFile(context.Background(), p)
		}); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dest, backup.KeyFile), []byte(key.String()+"\n"), 0o600); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Restored %s. Start passifyd with PASSIFY_DATA=%s; it redeploys nothing by itself, so deploy each service (and restore its database dump) from the panel.\n", dest, dest)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], backupUsage)
}

func cliKey(file string) (backup.Key, error) {
	if file != "" {
		return backup.LoadKey(file)
	}
	if v := os.Getenv("PASSIFY_BACKUP_KEY"); v != "" {
		return backup.ParseKey(v)
	}
	p := filepath.Join(env("PASSIFY_DATA", "data"), backup.KeyFile)
	k, err := backup.LoadKey(p)
	if errors.Is(err, os.ErrNotExist) {
		return k, fmt.Errorf("no backup key: pass -key FILE or set PASSIFY_BACKUP_KEY (%s doesn't exist)", p)
	}
	return k, err
}
