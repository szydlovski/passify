package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"passify/scripts/internal/testserver"
)

// ---- large data ----

const rowsPerGB = 1_000_000 // of about 1 KB, which compress badly

// seedLarge makes a database and a volume of --gb each, both backed up.
func seedLarge(l *lab) error {
	if err := l.API("POST", "/projects", map[string]string{"name": "large"}, nil); err != nil {
		return err
	}
	start := func(name string, spec map[string]any) (string, error) {
		id, op, err := l.create("large", name, spec, true)
		if err == nil {
			_, err = l.Follow(op, 3*time.Minute)
		}
		return id, err
	}
	db, err := start("db", map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine", "user": "app", "database": "app", "password": "not-a-secret"}})
	if err != nil {
		return err
	}
	if out, err := l.sql(db, fmt.Sprintf(`create table big as select i, (select string_agg(md5(random()::text || i || j), '') from generate_series(1, 30) j) v from generate_series(1, %d) i`, l.gb*rowsPerGB)); err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	spec := app("files.stress.test")
	spec["volumes"] = []map[string]any{{"name": "data", "target": "/data"}}
	files, err := start("files", spec)
	if err != nil {
		return err
	}
	if _, err := l.inside(files, fmt.Sprintf("for i in $(seq %d); do head -c 1000000000 /dev/urandom > /data/$i; done", l.gb)); err != nil {
		return err
	}
	for id, what := range map[string]map[string]any{db: {"databases": []string{"app"}}, files: {"volumes": []string{"data"}}} {
		what["enabled"], what["hour"] = true, 2
		if err := l.API("PUT", "/backups/apps/services/"+id, what, nil); err != nil {
			return err
		}
	}
	l.ids = []string{db, files}
	return nil
}

func (l *lab) inside(id, cmd string) (string, error) { return l.insideOn("main", id, cmd) }

func (l *lab) insideOn(box, id, cmd string) (string, error) {
	out, err := l.Sh(box, `docker exec $(docker ps -q --filter label=dev.passify.service=`+id+` | head -1) sh -c '`+strings.ReplaceAll(cmd, "'", `'\''`)+`' 2>&1`)
	return strings.TrimSpace(out), err
}

func (l *lab) sql(id, q string) (string, error) {
	return l.inside(id, `psql -tA -h 127.0.0.1 -U app -d app -c "`+q+`"`)
}

// runLarge backs up and restores both. The data must be the same afterwards,
// and passifyd's memory may not grow with the size of it.
func runLarge(l *lab, r *result) error {
	db, files := l.ids[0], l.ids[1]
	sum, err := l.sql(db, "select count(*), sum(hashtext(v)) from big")
	if err != nil {
		return fmt.Errorf("%w %s", err, sum)
	}
	type run struct {
		ID, State, Error string
		Items            []struct{ Name string }
	}
	var last run
	err = l.peak(r, "backup", func() error {
		began := time.Now()
		if err := l.API("POST", "/backups/run", map[string]string{"kind": "apps"}, nil); err != nil {
			return err
		}
		for time.Since(began) < time.Hour {
			time.Sleep(time.Second)
			var a struct{ Apps struct{ Runs []run } }
			if err := l.API("GET", "/backups", nil, &a); err != nil {
				return err
			}
			if len(a.Apps.Runs) > 0 && a.Apps.Runs[0].State != "running" && a.Apps.Runs[0].State != "copying" {
				if last = a.Apps.Runs[0]; last.State != "succeeded" {
					return fmt.Errorf("the backup %s: %s", last.State, last.Error)
				}
				return nil
			}
		}
		return errors.New("the backup takes over an hour")
	})
	if err != nil {
		return err
	}
	follow := func(path string, body map[string]any) error {
		var a testserver.Started
		if err := l.API("POST", path, body, &a); err != nil {
			return err
		}
		_, err := l.Follow(a.Op(), time.Hour)
		return err
	}
	file := func(volume bool) string {
		for _, it := range last.Items {
			if strings.HasPrefix(it.Name, "vol-") == volume {
				return it.Name
			}
		}
		return ""
	}
	if out, err := l.sql(db, "truncate big"); err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	if err := l.peak(r, "restore of the database", func() error {
		return follow("/backups/restore", map[string]any{"run": last.ID, "file": file(false), "service": db, "database": "app"})
	}); err != nil {
		return err
	}
	if got, err := l.sql(db, "select count(*), sum(hashtext(v)) from big"); err != nil || got != sum {
		r.problem("the restored database holds %s, not %s (%v)", got, sum, err)
	}
	want, err := l.inside(files, "cat /data/* | md5sum; rm /data/1")
	if err != nil {
		return err
	}
	if err := follow("/services/"+files+"/stop", nil); err != nil {
		return err
	}
	if err := l.peak(r, "restore of the volume", func() error {
		return follow("/backups/restore", map[string]any{"run": last.ID, "file": file(true), "service": files, "volume": "data"})
	}); err != nil {
		return err
	}
	if err := l.Deploy(files); err != nil {
		return err
	}
	if got, err := l.inside(files, "cat /data/* | md5sum"); err != nil || got != want {
		r.problem("the restored volume differs (%v)", err)
	}
	return nil
}

// peak runs fn and notes how long it takes and how much memory passifyd
// needs meanwhile, which may not grow with the size of the data.
func (l *lab) peak(r *result, what string, fn func() error) error {
	start, err := l.Process()
	if err != nil {
		return err
	}
	done := make(chan struct{})
	top := make(chan float64)
	go func() {
		most := start.Memory
		for {
			select {
			case <-done:
				top <- most
				return
			case <-time.After(500 * time.Millisecond):
				if p, err := l.Process(); err == nil {
					most = max(most, p.Memory)
				}
			}
		}
	}()
	began := time.Now()
	err = fn()
	took := time.Since(began)
	close(done)
	most := <-top
	r.set(what+", seconds", took.Seconds())
	r.set(what+", most memory, MiB", most)
	if most > start.Memory+200 {
		r.problem("%s: passifyd's memory went from %.0f to %.0f MiB", what, start.Memory, most)
	}
	return err
}

// runMove moves both to the second server and back.
func runMove(l *lab, r *result) error {
	if _, err := l.Fleet("mesh-up", "120"); err != nil {
		return err
	}
	db, files := l.ids[0], l.ids[1]
	ask := map[string]string{
		db:    `psql -tA -h 127.0.0.1 -U app -d app -c "select count(*), sum(hashtext(v)) from big"`,
		files: "cat /data/* | md5sum",
	}
	for _, id := range l.ids {
		what := map[string]string{db: "the database", files: "the volume"}[id]
		want, err := l.inside(id, ask[id])
		if err != nil {
			return fmt.Errorf("%w %s", err, want)
		}
		for _, to := range []string{"node2", "main"} {
			server := to
			if to == "main" {
				server = ""
			}
			if err := l.peak(r, "move of "+what+" to "+to, func() error {
				var a testserver.Started
				if err := l.API("POST", "/services/"+id+"/move", map[string]any{"server": server, "replace": true}, &a); err != nil {
					return err
				}
				_, err := l.Follow(a.Op(), time.Hour)
				return err
			}); err != nil {
				return err
			}
			if got, err := l.insideOn(to, id, ask[id]); err != nil || got != want {
				r.problem("%s differs after the move to %s: %s, not %s (%v)", what, to, got, want, err)
			}
		}
	}
	return nil
}
