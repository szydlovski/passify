package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"passify/scripts/internal/testserver"
)

const (
	appImage   = "nginx:alpine"
	dbImage    = "postgres:16-alpine"
	newDBImage = "postgres:17-alpine"
	project    = "faults"
)

// ---- helpers ----

func (l *lab) create(name string, spec map[string]any) (string, error) {
	var a testserver.Started
	if err := l.API("POST", "/services", map[string]any{"project": project, "name": name, "spec": spec, "deploy": true}, &a); err != nil {
		return "", err
	}
	_, err := l.Follow(a.Op(), 3*time.Minute)
	return a.Service.ID, err
}

func (l *lab) project() error {
	return l.API("POST", "/projects", map[string]string{"name": project}, nil)
}

// started is the id of the operation a call begins.
func (l *lab) begin(method, path string, body any) (string, error) {
	var a testserver.Started
	err := l.API(method, path, body, &a)
	return a.Op(), err
}

func (l *lab) deployOp(id string) func() (string, error) {
	return func() (string, error) { return l.begin("POST", "/services/"+id+"/deploy", map[string]any{}) }
}

// save stores a new spec, as an edit in the panel does.
func (l *lab) save(id string, spec map[string]any) error {
	return l.API("PUT", "/services/"+id+"/spec", map[string]any{"spec": spec}, nil)
}

type status struct {
	Kind, Desired string
	Status        struct {
		State, Health  string
		Running, Total int
	}
}

func (l *lab) status(id string) (status, error) {
	var s status
	err := l.API("GET", "/services/"+id, nil, &s)
	return s, err
}

func (l *lab) page(host string) (int, string, error) {
	req, _ := http.NewRequest("GET", "http://"+l.IP+"/", nil)
	req.Host = host
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // slower isn't an answer
	defer cancel()
	res, err := l.HTTP.Do(req.WithContext(ctx))
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, string(b), err
}

// says checks that host answers 200 with one of the texts.
func (l *lab) says(host string, texts ...string) func() error {
	return func() error {
		code, body, err := l.page(host)
		if err != nil {
			return err
		}
		if code != 200 {
			return fmt.Errorf("%s answers %d", host, code)
		}
		for _, t := range texts {
			if strings.Contains(body, t) {
				return nil
			}
		}
		return fmt.Errorf("%s answers with something else: %s", host, testserver.Tail(body, 100))
	}
}

// serves waits for ok. When it stays wrong, a service that Passify calls
// running is a lie; one it calls down is an outage.
func (l *lab) serves(when, id string, limit time.Duration, ok func() error) bool {
	err := within(limit, ok)
	if err == nil {
		return true
	}
	s, serr := l.status(id)
	switch {
	case serr != nil:
		l.problem("%s: %v, and its status can't be read: %v", when, err, serr)
	case s.Status.State == "running":
		l.problem("%s: Passify shows it as running, but %v", when, err)
	default:
		l.outage("%s: it stays down (shown as %s): %v", when, s.Status.State, err)
	}
	return false
}

// one checks that a service has a single container left.
func (l *lab) one(when, id string) {
	out, err := l.Sh("main", "docker ps -a --filter label=dev.passify.service="+id+" --format '{{.Names}} ({{.State}})'")
	if err != nil {
		l.problem("%s: %v", when, err)
	} else if n := len(strings.Split(strings.TrimSpace(out), "\n")); n != 1 || strings.TrimSpace(out) == "" {
		l.problem("%s: %d containers after a good deploy: %s", when, n, strings.Join(strings.Fields(out), " "))
	}
}

// web is an app that answers with text.
func web(host, text string) map[string]any {
	return map[string]any{"kind": "app", "image": appImage, "health": map[string]any{"path": "/", "timeout": 20},
		"env":     map[string]string{"TEXT": text},
		"command": []string{"sh", "-c", `echo "$TEXT" > /usr/share/nginx/html/index.html; exec nginx -g 'daemon off;'`},
		"domains": []map[string]any{{"host": host, "port": 80, "https": false}}}
}

func postgres() map[string]any {
	return map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "16-alpine", "user": "app", "database": "app", "password": "not-a-secret"}}
}

// psql runs SQL in a database's live container.
func (l *lab) psql(id, sql string) (string, error) {
	out, err := l.Sh("main", `c=$(docker ps -q --filter label=dev.passify.service=`+id+` | head -1); [ -n "$c" ] || { echo "no container runs" >&2; exit 1; }
docker exec "$c" psql -tA -h 127.0.0.1 -U app -d app -c "`+sql+`" 2>&1`)
	return strings.TrimSpace(out), err
}

func (l *lab) rows(id string, want string) func() error {
	return func() error {
		got, err := l.psql(id, "select string_agg(v, ',' order by v) from t")
		if err != nil {
			return fmt.Errorf("%w %s", err, got)
		}
		if got != want {
			return fmt.Errorf("the table holds %q, not %q", got, want)
		}
		return nil
	}
}

// killEverywhere kills passifyd at every moment of an operation and calls
// after for each, then once more all is well checks what piled up.
func (l *lab) killEverywhere(what, service string, prepare func(i int) error, start func() (string, error), after func(when string) error) error {
	if err := prepare(0); err != nil {
		return err
	}
	ms, err := l.moments(service, start)
	if err != nil {
		return fmt.Errorf("%s, undisturbed: %w", what, err)
	}
	if err := after(what + ", undisturbed"); err != nil {
		return err
	}
	before, err := l.stuff()
	if err != nil {
		return err
	}
	for i, m := range ms {
		if err := prepare(i + 1); err != nil {
			return err
		}
		when := what + ", killed " + m.String()
		id, err := l.killAt(service, m, start)
		if err != nil {
			return fmt.Errorf("%s: %w", when, err)
		}
		if !l.back(when) {
			return fmt.Errorf("Passify doesn't start again")
		}
		l.ended(when, id)
		if err := after(when); err != nil {
			return err
		}
	}
	l.say("%s: killed at %d moments", what, len(ms))
	return l.grown(before, len(ms))
}

// ---- cases ----

func killApp(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	text := func(i int) string { return fmt.Sprintf("version-%d.", i) }
	id, err := l.create("web", web("web.faults.test", text(0)))
	if err != nil {
		return err
	}
	now := 0
	return l.killEverywhere("deploy", id,
		func(i int) error { now = i + 1; return l.save(id, web("web.faults.test", text(now))) },
		l.deployOp(id),
		func(when string) error {
			l.serves(when, id, 15*time.Second, l.says("web.faults.test", text(now-1), text(now)))
			if err := l.Deploy(id); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
				return nil
			}
			l.serves(when+", then deployed again", id, 15*time.Second, l.says("web.faults.test", text(now)))
			l.one(when, id)
			return nil
		})
}

func killBroken(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	good := web("web.faults.test", "good.")
	id, err := l.create("web", good)
	if err != nil {
		return err
	}
	bad := web("web.faults.test", "bad.")
	bad["command"] = []string{"sleep", "1000"} // runs, but answers nothing
	bad["init"] = true
	for _, wait := range []time.Duration{time.Second, 4 * time.Second} {
		if err := l.save(id, bad); err != nil {
			return err
		}
		when := fmt.Sprintf("broken version, killed %s into its health check", wait)
		op, err := l.killAt(id, at{"Health check", wait}, l.deployOp(id))
		if err != nil {
			return err
		}
		if !l.back(when) {
			return fmt.Errorf("Passify doesn't start again")
		}
		l.ended(when, op)
		l.serves(when, id, 15*time.Second, l.says("web.faults.test", "good."))
		if err := l.save(id, good); err != nil {
			return err
		}
		if err := l.Deploy(id); err != nil {
			l.problem("%s: the next deploy fails: %v", when, err)
		}
		l.serves(when+", then the good version deployed", id, 15*time.Second, l.says("web.faults.test", "good."))
		l.one(when, id)
	}
	return nil
}

func killDatabase(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	id, err := l.create("db", postgres())
	if err != nil {
		return err
	}
	if out, err := l.psql(id, "create table t(v text); insert into t values ('kept')"); err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	return l.killEverywhere("database deploy", id, func(int) error { return nil }, l.deployOp(id),
		func(when string) error {
			l.serves(when, id, 45*time.Second, l.rows(id, "kept"))
			if err := l.Deploy(id); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
				return nil
			}
			if err := within(20*time.Second, l.rows(id, "kept")); err != nil {
				l.problem("%s, then deployed again: %v", when, err)
			}
			l.one(when, id)
			return nil
		})
}

func killCompose(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	stack := func(text string) map[string]any {
		return map[string]any{"kind": "compose", "compose": map[string]any{"inline": fmt.Sprintf(`services:
  front:
    image: nginx:alpine
    command: ["sh", "-c", "echo %s > /usr/share/nginx/html/index.html; exec nginx -g 'daemon off;'"]
    volumes: ["kept:/kept"]
  side:
    image: nginx:alpine
volumes:
  kept: {}
`, text)}, "domains": []map[string]any{{"host": "stack.faults.test", "port": 80, "target": "front", "https": false}}}
	}
	text := func(i int) string { return fmt.Sprintf("version-%d.", i) }
	id, err := l.create("stack", stack(text(0)))
	if err != nil {
		return err
	}
	front := `docker exec $(docker ps -q --filter label=dev.passify.service=` + id + ` --filter label=com.docker.compose.service=front | head -1) `
	if _, err := l.Sh("main", front+"sh -c 'echo kept > /kept/file'"); err != nil {
		return err
	}
	now := 0
	return l.killEverywhere("compose deploy", id,
		func(i int) error { now = i + 1; return l.save(id, stack(text(now))) }, l.deployOp(id),
		func(when string) error {
			l.serves(when, id, 30*time.Second, l.says("stack.faults.test", text(now-1), text(now)))
			if err := l.Deploy(id); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
				return nil
			}
			l.serves(when+", then deployed again", id, 15*time.Second, l.says("stack.faults.test", text(now)))
			if out, err := l.Sh("main", front+"cat /kept/file"); err != nil || strings.TrimSpace(out) != "kept" {
				l.problem("%s: the volume lost its file (%v %s)", when, err, out)
			}
			return nil
		})
}

func killLifecycle(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	id, err := l.create("web", web("web.faults.test", "here."))
	if err != nil {
		return err
	}
	op := func(what string) func() (string, error) {
		return func() (string, error) { return l.begin("POST", "/services/"+id+"/"+what, map[string]any{}) }
	}
	do := func(what string) error {
		o, err := op(what)()
		if err != nil {
			return err
		}
		_, err = l.Follow(o, time.Minute)
		return err
	}
	for _, what := range []string{"stop", "start", "restart"} {
		err := l.killEverywhere(what, id,
			func(int) error {
				if what == "start" {
					return do("stop")
				}
				return nil
			}, op(what),
			func(when string) error {
				// A stop that was cut short may have stopped it or not, but
				// what Passify says must be so.
				s, err := l.status(id)
				if err != nil {
					return err
				}
				code, _, _ := l.page("web.faults.test")
				if up := s.Status.State == "running"; up != (code == 200) {
					err := within(10*time.Second, func() error {
						s, _ = l.status(id)
						code, _, _ = l.page("web.faults.test")
						if (s.Status.State == "running") != (code == 200) {
							return fmt.Errorf("differs")
						}
						return nil
					})
					if err != nil {
						l.problem("%s: Passify shows it as %s, and it answers %d", when, s.Status.State, code)
					}
				}
				if s.Status.State != "running" {
					if what == "restart" {
						l.outage("%s: it stays %s", when, s.Status.State)
					}
					if err := do("start"); err != nil {
						l.problem("%s: starting it fails: %v", when, err)
						if err := l.Deploy(id); err != nil {
							return err
						}
					}
				}
				l.serves(when+", then started", id, 15*time.Second, l.says("web.faults.test", "here."))
				return nil
			})
		if err != nil {
			return err
		}
	}
	return nil
}

func killDelete(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	// The project's network stays for its next service.
	if _, err := l.create("stays", web("stays.faults.test", "here.")); err != nil {
		return err
	}
	before, err := l.stuff()
	if err != nil {
		return err
	}
	spec := web("gone.faults.test", "here.")
	spec["volumes"] = []map[string]any{{"name": "data", "target": "/data"}}
	id, err := l.create("gone", spec)
	if err != nil {
		return err
	}
	del := func(id string) func() (string, error) {
		return func() (string, error) { return l.begin("DELETE", "/services/"+id+"?purge=1", nil) }
	}
	ms, err := l.moments(id, del(id))
	if err != nil {
		return err
	}
	for _, m := range ms {
		when := "delete, killed " + m.String()
		if id, err = l.create("gone", spec); err != nil {
			l.problem("%s: a new service by the same name can't be made afterwards: %v", when, err)
			return nil
		}
		op, err := l.killAt(id, m, del(id))
		if err != nil {
			return err
		}
		if !l.back(when) {
			return fmt.Errorf("Passify doesn't start again")
		}
		l.ended(when, op)
		if _, err := l.status(id); err != nil && strings.Contains(err.Error(), ": 404") {
			continue // it went through
		} else if err != nil {
			l.problem("%s: %v", when, err)
			continue
		}
		// Still there: deleting it again must work.
		o, err := del(id)()
		if err == nil {
			_, err = l.Follow(o, time.Minute)
		}
		if err != nil {
			l.problem("%s: it can't be deleted any more: %v", when, err)
			return nil
		}
	}
	l.say("delete: killed at %d moments", len(ms))
	return l.grown(before, len(ms))
}
