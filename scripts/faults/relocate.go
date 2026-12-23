package main

import (
	"fmt"
	"strings"
	"time"
)

// killMove moves a database and an app with a volume to the other server
// and back, over and over, and kills passifyd or cuts the link on the way.
// Whatever happens, one server runs the service, with everything that was
// written to it last.
func killMove(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	db, err := l.create("db", postgres())
	if err != nil {
		return err
	}
	spec := web("web.faults.test", "here.")
	spec["volumes"] = []map[string]any{{"name": "data", "target": "/data"}}
	app, err := l.create("web", spec)
	if err != nil {
		return err
	}
	where := func(id string) (string, error) {
		var s struct{ Spec struct{ Server string } }
		err := l.API("GET", "/services/"+id, nil, &s)
		if s.Spec.Server == "" {
			return "main", err
		}
		return s.Spec.Server, err
	}
	in := func(id, cmd string) (string, error) {
		box, err := where(id)
		if err != nil {
			return "", err
		}
		out, err := l.Sh(box, `c=$(docker ps -q --filter label=dev.passify.service=`+id+` | head -1); [ -n "$c" ] || { echo "nothing runs on `+box+`"; exit 1; }; docker exec "$c" sh -c '`+cmd+`' 2>&1`)
		return strings.TrimSpace(out), err
	}
	sql := func(q string) string { return `psql -tA -h 127.0.0.1 -U app -d app -c "` + q + `"` }
	type data struct{ fill, write, read, want string }
	kinds := map[string]data{
		db: {sql("create table t(n int); create table big as select i, md5(i::text) m, repeat(md5(i::text), 8) r from generate_series(1,400000) i"),
			sql("insert into t values (%d)"), sql("select (select max(n) from t), (select count(*) from big)"), "%d|400000"},
		app: {"head -c 100000000 /dev/urandom > /data/big", "echo %d > /data/n", "echo $(cat /data/n) $(wc -c < /data/big)", "%d 100000000"},
	}
	for _, id := range []string{db, app} {
		what, d := map[string]string{db: "database", app: "app"}[id], kinds[id]
		if out, err := in(id, d.fill); err != nil {
			return fmt.Errorf("%w %s", err, out)
		}
		n := 0
		volumes := func() (int, error) {
			all := 0
			for _, box := range []string{"main", "node2"} {
				out, err := l.Sh(box, "docker volume ls -q --filter name="+strings.ToLower(id)+"; docker volume ls -q --filter label=dev.passify.service="+id)
				if err != nil {
					return 0, err
				}
				seen := map[string]bool{}
				for _, v := range strings.Fields(out) {
					seen[v] = true
				}
				all += len(seen)
			}
			return all, nil
		}
		// write puts the newest value in, which only the live copy has.
		write := func() error {
			n++
			return within(30*time.Second, func() error {
				if out, err := in(id, fmt.Sprintf(d.write, n)); err != nil {
					return fmt.Errorf("%w %s", err, out)
				}
				return nil
			})
		}
		move := func() (string, error) {
			from, err := where(id)
			if err != nil {
				return "", err
			}
			to := "node2"
			if from != "main" {
				to = ""
			}
			var op string
			// The clean-up after the last fault may still be busy with it.
			err = within(time.Minute, func() (err error) {
				op, err = l.begin("POST", "/services/"+id+"/move", map[string]any{"server": to, "replace": true})
				return err
			})
			return op, err
		}
		after := func(when string) error {
			whole := func() error {
				out, err := in(id, d.read)
				if err != nil {
					return fmt.Errorf("%w %s", err, out)
				}
				if want := fmt.Sprintf(d.want, n); out != want {
					return fmt.Errorf("it holds %q, not %q", out, want)
				}
				return nil
			}
			l.serves(when, id, 2*time.Minute, whole)
			if err := within(90*time.Second, func() error {
				ran := ""
				for _, box := range []string{"main", "node2"} {
					out, err := l.Sh(box, "docker ps -a --format '{{.Names}}' --filter label=dev.passify.service="+id)
					if err != nil {
						return err
					}
					for range strings.Fields(out) {
						ran += " " + box
					}
				}
				if w, err := where(id); err != nil || ran != " "+w {
					return fmt.Errorf("it belongs on %s, and its containers are on:%s (%v)", w, ran, err)
				}
				return nil
			}); err != nil {
				l.problem("%s: %v", when, err)
			}
			if err := within(time.Minute, func() error { return l.Deploy(id) }); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
			}
			l.serves(when+", then deployed", id, 30*time.Second, whole)
			// The live volume and the old copy that is kept for a week.
			if v, err := volumes(); err != nil || v > 2 {
				l.problem("%s: %d volumes on both servers (%v)", when, v, err)
			}
			return nil
		}

		if err := write(); err != nil {
			return err
		}
		ms, err := l.moments(id, move)
		if err != nil {
			return fmt.Errorf("an undisturbed move of the %s: %w", what, err)
		}
		if err := after("an undisturbed move of the " + what); err != nil {
			return err
		}
		for _, m := range ms {
			when := "move of the " + what + ", killed " + m.String()
			if err := write(); err != nil {
				return fmt.Errorf("before %s: %w", when, err)
			}
			op, err := l.killAt(id, m, move)
			if err != nil {
				return err
			}
			if !l.back(when) {
				return fmt.Errorf("Passify doesn't start again")
			}
			l.ended(when, op)
			if err := after(when); err != nil {
				return err
			}
		}
		for _, delay := range []time.Duration{500 * time.Millisecond, 2500 * time.Millisecond} {
			when := fmt.Sprintf("move of the %s, the link cut for 90 s after %dms", what, delay.Milliseconds())
			if err := write(); err != nil {
				return fmt.Errorf("before %s: %w", when, err)
			}
			op, err := move()
			if err != nil {
				return err
			}
			time.Sleep(delay)
			l.midway(when, op)
			l.kills++
			if _, err := l.Fleet("cut", "all"); err != nil {
				return err
			}
			time.Sleep(90 * time.Second)
			if _, err := l.Fleet("heal"); err != nil {
				return err
			}
			if _, err := l.Fleet("mesh-up", "150"); err != nil {
				l.problem("%s: the servers don't find each other again: %v", when, err)
				return nil
			}
			l.ended(when, op)
			if err := after(when); err != nil {
				return err
			}
		}
		l.say("move of the %s: killed at %d moments, the link cut twice", what, len(ms))
	}
	return nil
}
