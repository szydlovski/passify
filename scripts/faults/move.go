package main

import (
	"fmt"
	"strings"
	"time"
)

// killConvert moves a compose stack's database into a service of its own
// and kills passifyd on the way. Afterwards the stack runs again, on the
// old database or the new one, with all rows, and the move can be done.
func killConvert(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	const file = `services:
  front:
    image: nginx:alpine
    environment:
      DATABASE_URL: postgres://app:not-a-secret@pg:5432/app
    command: ["sh", "-c", "echo here. > /usr/share/nginx/html/index.html; exec nginx -g 'daemon off;'"]
  pg:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: not-a-secret
    volumes: ["pgdata:/var/lib/postgresql/data"]
volumes:
  pgdata: {}
`
	old := func(id string) string {
		return `c=$(docker ps -q --filter label=dev.passify.service=` + id + ` --filter label=com.docker.compose.service=pg | head -1); [ -n "$c" ] || { echo "the old database doesn't run" >&2; exit 1; }
docker exec "$c" psql -tA -h 127.0.0.1 -U app -d app -c `
	}
	host := func(i int) string { return fmt.Sprintf("stack-%d.faults.test", i) }
	fresh := func(i int) (string, error) {
		id, err := l.create(fmt.Sprintf("stack-%d", i), map[string]any{"kind": "compose", "compose": map[string]any{"inline": file},
			"domains": []map[string]any{{"host": host(i), "port": 80, "target": "front", "https": false}}})
		if err != nil {
			return "", err
		}
		return id, within(60*time.Second, func() error {
			out, err := l.Sh("main", old(id)+`"create table if not exists t as select 'kept'::text v; create table if not exists big as select i, md5(i::text) m from generate_series(1,200000) i"`)
			if err != nil {
				return fmt.Errorf("%w %s", err, out)
			}
			return nil
		})
	}
	move := func(id string) func() (string, error) {
		return func() (string, error) {
			return l.begin("POST", "/services/"+id+"/databases/pg/move", map[string]string{"name": "moved"})
		}
	}
	// moved is the new database service, "" when there is none.
	moved := func() (string, error) {
		var all []struct{ ID, Name string }
		if err := l.API("GET", "/services", nil, &all); err != nil {
			return "", err
		}
		for _, s := range all {
			if s.Name == "moved" {
				return s.ID, nil
			}
		}
		return "", nil
	}
	remove := func(ids ...string) error {
		for _, id := range ids {
			if id == "" {
				continue
			}
			op, err := l.begin("DELETE", "/services/"+id+"?purge=1", nil)
			if err == nil {
				_, err = l.Follow(op, time.Minute)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	complete := func(db string) error {
		if err := l.rows(db, "kept")(); err != nil {
			return err
		}
		if n, err := l.psql(db, "select count(*) from big"); err != nil || n != "200000" {
			return fmt.Errorf("%s rows of 200000 (%v)", n, err)
		}
		return nil
	}

	// The project's network stays for its next service.
	if _, err := l.create("stays", web("stays.faults.test", "here.")); err != nil {
		return err
	}
	before, err := l.stuff()
	if err != nil {
		return err
	}
	id, err := fresh(0)
	if err != nil {
		return err
	}
	ms, err := l.moments(id, move(id))
	if err != nil {
		if strings.Contains(err.Error(), ": 404") || strings.Contains(err.Error(), ": 405") {
			l.say("this build can't move a database out of a stack")
			return nil
		}
		return err
	}
	db, err := moved()
	if err != nil {
		return err
	}
	if err := complete(db); err != nil {
		l.problem("an undisturbed move: %v", err)
	}
	l.serves("an undisturbed move", id, 30*time.Second, l.says(host(0), "here."))
	if err := remove(id, db); err != nil {
		return err
	}

	for i, m := range ms {
		when := "database move, killed " + m.String()
		if id, err = fresh(i + 1); err != nil {
			return err
		}
		op, err := l.killAt(id, m, move(id))
		if err != nil {
			return err
		}
		if !l.back(when) {
			return fmt.Errorf("Passify doesn't start again")
		}
		l.ended(when, op)
		l.serves(when, id, 90*time.Second, l.says(host(i+1), "here."))
		// The rows are in the old database, or the new one took over.
		wentBack := func() error {
			out, err := l.Sh("main", old(id)+`"select (select v from t), count(*) from big"`)
			if err != nil {
				return fmt.Errorf("%w %s", err, out)
			}
			if strings.TrimSpace(out) != "kept|200000" {
				return fmt.Errorf("the old database holds %q", strings.TrimSpace(out))
			}
			return nil
		}
		if err := within(30*time.Second, wentBack); err != nil {
			db, derr := moved()
			if derr != nil || db == "" {
				l.problem("%s: %v, and there is no new one (%v)", when, err, derr)
			} else if nerr := complete(db); nerr != nil {
				l.problem("%s: neither database is right: %v; the new one: %v", when, err, nerr)
			}
		} else {
			// Back on the old one: the same move works now.
			again := func() error {
				op, err := move(id)()
				if err == nil {
					_, err = l.Follow(op, 2*time.Minute)
				}
				return err
			}
			if err := within(45*time.Second, again); err != nil {
				l.problem("%s: moving it again fails: %v", when, err)
			} else if db, err := moved(); err != nil {
				return err
			} else if err := complete(db); err != nil {
				l.problem("%s, then moved again: %v", when, err)
			}
			l.serves(when+", then moved again", id, 30*time.Second, l.says(host(i+1), "here."))
		}
		if db, err = moved(); err != nil {
			return err
		}
		if err := remove(id, db); err != nil {
			l.problem("%s: it can't be deleted: %v", when, err)
			return nil
		}
	}
	l.say("database move: killed at %d moments", len(ms))
	return l.grown(before, len(ms))
}
