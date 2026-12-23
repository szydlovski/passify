package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"passify/scripts/internal/testserver"
)

// These cases fill the disk that Docker and Passify share, as most servers
// have it, once completely and then with a little left, so that the work
// starts and runs out half way.

// fill leaves this many MiB free on a server's disk.
func (l *lab) fill(box string, left int) error {
	out, err := l.Sh(box, fmt.Sprintf(`free=$(df -Pk /data | awk 'NR==2{print $4}'); n=$((free - %d * 1024))
[ $n -le 0 ] || fallocate -l ${n}K /data/filler
[ %d != 0 ] || cat /dev/zero > /data/filler2 2>/dev/null
sync; df -Pk /data | awk 'NR==2{print $4}'`, left, left))
	if err != nil {
		return fmt.Errorf("fill the disk: %w %s", err, out)
	}
	var kb int
	if _, err := fmt.Sscan(out, &kb); err != nil || kb > (left+2)*1024 {
		return fmt.Errorf("the disk has %q KiB left, not %d MiB", strings.TrimSpace(out), left)
	}
	return nil
}

func (l *lab) empty(box string) error {
	_, err := l.Sh(box, "rm -f /data/filler /data/filler2; sync")
	return err
}

// holds checks a database's row. On a full disk Docker can't start the
// command that asks for it; then the database has to accept connections.
func (l *lab) holds(id string) func() error {
	return func() error {
		err := l.rows(id, "kept")()
		if err == nil || !strings.Contains(err.Error(), "no space left") || !strings.Contains(err.Error(), "runc") {
			return err
		}
		out, err := l.Sh("main", `c=$(docker ps -q --filter label=dev.passify.service=`+id+` | head -1); [ -n "$c" ] || { echo "no container runs" >&2; exit 1; }
nc -z -w 3 $(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' $c | cut -d' ' -f1) 5432`)
		if err != nil {
			return fmt.Errorf("the database takes no connections: %w %s", err, out)
		}
		return nil
	}
}

func full(left int) string {
	if left == 0 {
		return "with a full disk"
	}
	return fmt.Sprintf("with %d MB of disk left", left)
}

// failed notes how something ended on a full disk. It may fail, but it has to
// end, and to name the reason.
func (l *lab) failed(what string, err error) {
	if err == nil {
		l.say("%s: it works", what)
		return
	}
	s := strings.ToLower(err.Error())
	l.say("%s: %v", what, err)
	if strings.Contains(s, "still running") || strings.Contains(s, "still queued") || strings.Contains(s, "doesn't end") {
		l.problem("%s: it doesn't end: %v", what, err)
	} else if !strings.Contains(s, "full") && !strings.Contains(s, "space") {
		l.problem("%s: the error doesn't say that the disk is full: %v", what, err)
	}
}

// try starts an operation, follows it, and returns its id.
func (l *lab) try(start func() (string, error), limit time.Duration) (string, error) {
	op, err := start()
	if err == nil {
		_, err = l.Follow(op, limit)
	}
	return op, err
}

// sites is the project of the sites: it follows a passify.json, and the
// rest is made by hand.
const sites = "sites"

// upload deploys a site of one page and some megabytes that don't compress,
// as people do it: with passify up.
func (l *lab) upload(name, server, text string, mb int) error {
	dir, err := os.MkdirTemp("", "site")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	spec := map[string]any{"kind": "static", "build": map[string]any{"builder": "none", "context": "site"},
		"domains": []map[string]any{{"host": name + ".faults.test", "https": false}}}
	if server != "main" {
		spec["server"] = server
	}
	stack, err := json.Marshal(map[string]any{"services": map[string]any{name: spec}})
	if err != nil {
		return err
	}
	blob := make([]byte, mb<<20)
	_, _ = rand.Read(blob)
	if err := os.Mkdir(filepath.Join(dir, "site"), 0o755); err != nil {
		return err
	}
	for f, b := range map[string][]byte{"passify.json": stack, "site/index.html": []byte(text), "site/blob": blob} {
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			return err
		}
	}
	const limit = 4 * time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.cli, "up", dir, "--project", sites, "--env", "production")
	cmd.Env = append(os.Environ(), "HOME="+dir, "PASSIFY_SERVER="+l.URL, "PASSIFY_TOKEN="+l.Token, "NO_PROXY="+l.IP, "no_proxy="+l.IP)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("passify up is still running after %s: %s", limit, testserver.Tail(string(out), 400))
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, testserver.Tail(string(out), 400))
	}
	return nil
}

// addSite uploads the first version of a site and returns its service.
func (l *lab) addSite(name, server, text string, mb int) (string, error) {
	if err := l.API("POST", "/projects", map[string]string{"name": sites}, nil); err != nil {
		return "", err
	}
	if err := l.upload(name, server, text, mb); err != nil {
		return "", err
	}
	var all []struct{ ID, Name string }
	if err := l.API("GET", "/services", nil, &all); err != nil {
		return "", err
	}
	for _, s := range all {
		if s.Name == name {
			return s.ID, nil
		}
	}
	return "", fmt.Errorf("passify up made no service %s", name)
}

// settled checks, once there is space again, that nothing is shown as running
// for ever.
func (l *lab) settled(when string) {
	stuck := ""
	if err := within(30*time.Second, func() error {
		var ops []testserver.Operation
		if err := l.API("GET", "/operations?limit=50", nil, &ops); err != nil {
			return err
		}
		for _, op := range ops {
			if (op.State == "running" || op.State == "queued") && !l.stuck[op.ID] {
				stuck = op.ID
				return fmt.Errorf("%s of %s (%s) is still shown as %s", op.Kind, op.Target, op.ID, op.State)
			}
		}
		return nil
	}); err != nil {
		l.problem("%s: %v", when, err)
		if l.stuck == nil {
			l.stuck = map[string]bool{}
		}
		l.stuck[stuck] = true // said once
	}
}

func (l *lab) restarts() (string, error) { return l.Sh("main", "cat /opt/passify/pid") }

func fullDeploy(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	near, err := l.create("web", web("web.faults.test", "here."))
	if err != nil {
		return err
	}
	db, err := l.create("db", postgres())
	if err != nil {
		return err
	}
	if out, err := l.psql(db, "create table t(v text); insert into t values ('kept')"); err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	stack, err := l.create("stack", map[string]any{"kind": "compose", "compose": map[string]any{"inline": `services:
  front:
    image: nginx:alpine
    command: ["sh", "-c", "echo stack. > /usr/share/nginx/html/index.html; exec nginx -g 'daemon off;'"]
`}, "domains": []map[string]any{{"host": "stack.faults.test", "port": 80, "target": "front", "https": false}}})
	if err != nil {
		return err
	}
	was, next := "site-0.", "site-0."
	st, err := l.addSite("site", "main", was, 20)
	if err != nil {
		return err
	}
	up := func(when string, limit time.Duration) {
		l.serves(when+" (app)", near, limit, l.says("web.faults.test", "here."))
		l.serves(when+" (database)", db, limit, l.holds(db))
		l.serves(when+" (stack)", stack, limit, l.says("stack.faults.test", "stack."))
		l.serves(when+" (site)", st, limit, l.says("site.faults.test", was, next))
	}
	up("before", 20*time.Second)
	pid, err := l.restarts()
	if err != nil {
		return err
	}
	for i, left := range []int{0, 5, 30, 60} {
		when := full(left)
		l.kills++
		if err := l.fill("main", left); err != nil {
			return err
		}
		for _, p := range []string{"/system", "/projects/" + project, "/services", "/services/" + near} {
			if err := l.API("GET", p, nil, nil); err != nil {
				l.problem("%s: GET %s: %v", when, p, err)
			}
		}
		for _, s := range []struct{ name, id string }{{"app", near}, {"database", db}, {"stack", stack}} {
			_, err := l.try(l.deployOp(s.id), 3*time.Minute)
			l.failed("a deploy of the "+s.name+" "+when, err)
			up(when+", after a deploy of the "+s.name, 20*time.Second)
		}
		next = fmt.Sprintf("site-%d.", i+1)
		l.failed("an upload of a 20 MB site "+when, l.upload("site", "main", next, 20))
		up(when+", after an upload of the site", 20*time.Second)
		if now, err := l.restarts(); err != nil || now != pid {
			l.problem("%s: Passify itself went down (%v)", when, err)
			pid = now
		}
		if err := l.empty("main"); err != nil {
			return err
		}
		when = "space again after " + when[5:]
		up(when, 60*time.Second)
		l.settled(when)
		for _, id := range []string{near, db, stack} {
			if err := within(20*time.Second, func() error { return l.Deploy(id) }); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
			}
			l.one(when, id)
		}
		if err := l.upload("site", "main", next, 20); err != nil {
			l.problem("%s: the next upload fails: %v", when, err)
		}
		was = next
		up(when+", deployed", 20*time.Second)
	}
	return nil
}

func fullBackup(l *lab) error {
	db, app, err := l.fillData()
	if err != nil {
		return err
	}
	for _, left := range []int{0, 40, 100} {
		for _, kind := range []string{"apps", "system"} {
			if kind == "system" && left > 0 {
				continue // it is small, and would simply work
			}
			when := full(left)
			what := fmt.Sprintf("the %s backup %s", kind, when)
			l.kills++
			if err := l.fill("main", left); err != nil {
				return err
			}
			last, err := l.startBackup(kind)
			var run backupRun
			if err == nil {
				run, err = l.finishBackup(kind, last)
			}
			l.failed(what, err)
			if run.State == "succeeded" { // 100 MB that don't compress can't have fitted
				l.problem("%s counts as good", what)
			}
			l.serves(what+" (app)", app, 20*time.Second, l.says("web.faults.test", "here."))
			l.serves(what+" (database)", db, 20*time.Second, l.holds(db))
			if err := l.empty("main"); err != nil {
				return err
			}
			when = "space again after " + when[5:]
			l.serves(when+" (app)", app, 60*time.Second, l.says("web.faults.test", "here."))
			l.serves(when+" (database)", db, 60*time.Second, l.holds(db))
			rs, err := l.runs(kind)
			if err != nil {
				return err
			}
			for _, r := range rs {
				if r.State == "running" {
					l.problem("%s: the %s run %s is shown as running for ever", when, kind, r.ID)
				}
			}
			if last, err = l.startBackup(kind); err == nil {
				_, err = l.finishBackup(kind, last)
			}
			if err != nil {
				l.problem("%s: the next %s backup fails: %v", when, kind, err)
			}
			if out, err := l.Sh("main", `cd /data/backups 2>/dev/null && find . \( -name '*.tmp' -o -name '*.part*' -o -name '*partial*' -o -name '.snap-*' \) | head; ls -d /tmp/passify-* 2>/dev/null; true`); err == nil && strings.TrimSpace(out) != "" {
				l.problem("%s: unfinished files stay: %s", when, strings.Join(strings.Fields(out), " "))
			}
		}
	}
	return nil
}

func fullUpgrade(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	// Too little space is noticed before the upgrade begins, so in the later
	// rounds the disk only fills up while it is under way.
	for i, round := range []struct {
		left  int
		after time.Duration
	}{{0, 0}, {150, 0}, {0, 500 * time.Millisecond}, {0, 1500 * time.Millisecond}, {0, 3 * time.Second}, {15, 2 * time.Second}, {0, 5 * time.Second}} {
		id, err := l.create(fmt.Sprintf("db-%d", i), postgres())
		if err != nil {
			return err
		}
		if out, err := l.psql(id, "create table t(v text); insert into t values ('kept'); create table big as select i, md5(i::text) m from generate_series(1,400000) i"); err != nil {
			return fmt.Errorf("%w %s", err, out)
		}
		upgrade := func() (string, error) {
			return l.begin("POST", "/services/"+id+"/database/upgrade", map[string]string{"version": "17-alpine"})
		}
		l.kills++
		var op string
		when := "an upgrade " + full(round.left)
		if round.after == 0 {
			if err := l.fill("main", round.left); err != nil {
				return err
			}
			_, err = l.try(upgrade, 4*time.Minute)
		} else {
			when += fmt.Sprintf(" from %.1f s on", round.after.Seconds())
			if op, err = upgrade(); err != nil {
				return err
			}
			time.Sleep(round.after)
			l.midway(when, op)
			if err := l.fill("main", round.left); err != nil {
				return err
			}
			_, err = l.Follow(op, 4*time.Minute)
		}
		l.failed(when, err)
		l.serves(when, id, 60*time.Second, l.holds(id))
		if err := l.empty("main"); err != nil {
			return err
		}
		l.serves(when+", then space again", id, 90*time.Second, l.holds(id))
		l.settled(when + ", then space again")
		v, _ := l.psql(id, "show server_version")
		if strings.HasPrefix(v, "16") {
			if err := within(30*time.Second, func() error { _, err := l.try(upgrade, 4*time.Minute); return err }); err != nil {
				l.problem("%s, then space again: upgrading again fails: %v", when, err)
			}
		}
		if v, err := l.psql(id, "show server_version"); err != nil || !strings.HasPrefix(v, "17") {
			l.problem("%s, then space again and upgraded: version %q (%v)", when, v, err)
		}
		if n, err := l.psql(id, "select count(*) from big"); err != nil || n != "400000" {
			l.problem("%s: %s rows of 400000 (%v)", when, n, err)
		}
		l.one(when, id)
	}
	return nil
}

func fullShip(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	near, err := l.create("near", web("near.faults.test", "near."))
	if err != nil {
		return err
	}
	const mb = 40
	was := "far-0."
	far, err := l.addSite("far", "node2", was, mb)
	if err != nil {
		return err
	}
	l.serves("before", far, 20*time.Second, l.says("far.faults.test", was))
	rounds := []struct {
		box  string
		left int
		step string // the disk fills up when this begins; "": it was full before
	}{
		{"main", 0, ""}, {"main", 60, ""}, {"main", 100, ""}, {"main", 140, ""}, {"main", 180, ""},
		{"main", 0, "Ship image"}, {"main", 10, "Ship image"}, {"main", 35, "Ship image"},
		{"node2", 0, ""}, {"node2", 20, ""}, {"node2", 60, ""}, {"node2", 0, "Start new container"},
	}
	for i, round := range rounds {
		next := fmt.Sprintf("far-%d.", i+1)
		when := fmt.Sprintf("an upload of a %d MB site for node2, %s on %s", mb, full(round.left), round.box)
		l.kills++
		if round.step == "" {
			if err := l.fill(round.box, round.left); err != nil {
				return err
			}
			l.failed(when, l.upload("far", "node2", next, mb))
		} else {
			when += fmt.Sprintf(" as %q began", round.step)
			filled := make(chan error, 1)
			go func() { filled <- l.fillAt(far, round.step, round.box, round.left) }()
			time.Sleep(500 * time.Millisecond) // it listens
			err := l.upload("far", "node2", next, mb)
			if ferr := <-filled; ferr != nil {
				return ferr
			}
			l.failed(when, err)
		}
		l.serves(when, far, 20*time.Second, l.says("far.faults.test", was, next))
		l.serves(when+" (app on main)", near, 20*time.Second, l.says("near.faults.test", "near."))
		if err := l.empty(round.box); err != nil {
			return err
		}
		l.settled(when + ", then space again")
		if err := within(60*time.Second, func() error { return l.upload("far", "node2", next, mb) }); err != nil {
			l.problem("%s, then space again: the next upload fails: %v", when, err)
			continue
		}
		l.serves(when+", then space again and uploaded", far, 30*time.Second, l.says("far.faults.test", next))
		was = next
	}
	return nil
}

// fillAt fills a disk as soon as a step of a service's next operation begins.
func (l *lab) fillAt(service, step, box string, left int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	evs, err := l.watch(ctx, service)
	if err != nil {
		return err
	}
	for e := range evs {
		for _, s := range e.Op.Steps {
			if s.Name == step && s.State == "running" {
				return l.fill(box, left)
			}
		}
	}
	return fmt.Errorf("the step %q never began", step)
}
