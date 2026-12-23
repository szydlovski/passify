package main

import (
	"fmt"
	"strings"
	"time"
)

// dockerDown makes the Docker inside the main server hang for a while.
func (l *lab) dockerDown(down time.Duration) error {
	l.kills++
	_, err := l.Sh("main", fmt.Sprintf(`kill -STOP $(pidof dockerd); sleep %d; kill -CONT $(pidof dockerd)`, int(down.Seconds())))
	return err
}

func dockerGone(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	id, err := l.create("web", web("web.faults.test", "here."))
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
	before, err := l.stuff()
	if err != nil {
		return err
	}
	check := func(when string) {
		if !l.back(when) {
			return
		}
		l.serves(when, id, 60*time.Second, l.says("web.faults.test", "here."))
		l.serves(when+" (database)", db, 60*time.Second, l.rows(db, "kept"))
		if err := within(30*time.Second, func() error { return l.Deploy(id) }); err != nil {
			l.problem("%s: the next deploy fails: %v", when, err)
		}
		l.one(when, id)
	}

	// Docker hangs for half a minute. The panel must keep answering.
	hung := make(chan error, 1)
	go func() { hung <- l.dockerDown(30 * time.Second) }()
	time.Sleep(2 * time.Second)
	for _, p := range []string{"/system", "/projects", "/services", "/projects/" + project} {
		began := time.Now()
		err := l.API("GET", p, nil, nil)
		if d := time.Since(began); d > 10*time.Second || err != nil {
			l.problem("Docker hangs: GET %s took %.0fs (%v)", p, d.Seconds(), err)
		}
	}
	if err := <-hung; err != nil {
		return err
	}
	check("after Docker hung for 30 s")

	// The whole server goes down in the middle of a deploy, and comes back.
	op, err := l.deployOp(id)()
	if err != nil {
		return err
	}
	time.Sleep(1500 * time.Millisecond)
	l.midway("a power cut during a deploy", op)
	if err := l.reboot(); err != nil {
		return err
	}
	check("after a power cut during a deploy")
	l.ended("after a power cut during a deploy", op)
	if op, err = l.deployOp(db)(); err != nil {
		return err
	}
	time.Sleep(800 * time.Millisecond)
	l.midway("a power cut during a database deploy", op)
	if err := l.reboot(); err != nil {
		return err
	}
	check("after a power cut during a database deploy")
	l.ended("after a power cut during a database deploy", op)
	if err := within(60*time.Second, func() error { return l.Deploy(db) }); err != nil {
		l.problem("the database's next deploy fails: %v", err)
	}
	return l.grown(before, 3)
}

// reboot cuts the power of the main server: everything in it dies at once,
// and starts again as a server does.
func (l *lab) reboot() error {
	l.kills++
	if err := l.Power(); err != nil {
		return err
	}
	return l.Connect()
}

func diskFull(l *lab) error {
	// Passify's data moves to a small file system of its own.
	if _, err := l.Fleet("stop", "main"); err != nil {
		return err
	}
	if _, err := l.Sh("main", `mv /data /data.was && mkdir /data && mount -t tmpfs -o size=60m tmpfs /data && cp -a /data.was/. /data/ && docker rm -f passify-caddy`); err != nil {
		return err
	}
	if _, err := l.Fleet("start", "main"); err != nil {
		return err
	}
	if err := l.project(); err != nil {
		return err
	}
	id, err := l.create("web", web("web.faults.test", "here."))
	if err != nil {
		return err
	}
	fill := func() error {
		_, err := l.Sh("main", "cat /dev/zero > /data/filler 2>/dev/null; sync; df /data | tail -1")
		return err
	}
	empty := func() error { _, err := l.Sh("main", "rm -f /data/filler"); return err }
	l.kills++
	if err := fill(); err != nil {
		return err
	}
	when := "with a full disk"
	for _, p := range []string{"/system", "/projects", "/services", "/services/" + id} {
		if err := l.API("GET", p, nil, nil); err != nil {
			l.problem("%s: GET %s: %v", when, p, err)
		}
	}
	l.serves(when, id, 5*time.Second, l.says("web.faults.test", "here."))
	// A deploy may fail, but it must say why and leave the app alone.
	if err := l.Deploy(id); err != nil {
		l.say("a deploy %s: %v", when, err)
		if s := strings.ToLower(err.Error()); !strings.Contains(s, "full") && !strings.Contains(s, "space") {
			l.problem("%s: the failed deploy doesn't say that the disk is full: %v", when, err)
		}
	}
	l.serves(when+", after a deploy", id, 10*time.Second, l.says("web.faults.test", "here."))
	// Restarted while the disk is still full: the way people try to fix it.
	if err := l.kill(); err != nil {
		return err
	}
	began := time.Now()
	if _, err := l.Ready(30 * time.Second); err != nil {
		l.say("%s, Passify doesn't start, which is allowed: %v", when, err)
	} else {
		l.say("it starts with a full disk in %.1fs", time.Since(began).Seconds())
	}
	l.serves(when+" and Passify restarted", id, 10*time.Second, l.says("web.faults.test", "here."))
	if err := empty(); err != nil {
		return err
	}
	when = "once there is space again"
	if !l.back(when) {
		return fmt.Errorf("Passify doesn't start again")
	}
	if err := within(20*time.Second, func() error { return l.Deploy(id) }); err != nil {
		l.problem("%s: the next deploy fails: %v", when, err)
	}
	l.serves(when, id, 15*time.Second, l.says("web.faults.test", "here."))
	l.one(when, id)
	if out, err := l.Sh("main", "ls /data"); err == nil && !strings.Contains(out, "passify.db") {
		l.problem("%s: the database is gone: %s", when, out)
	}
	return nil
}

func proxyRemoved(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	id, err := l.create("web", web("web.faults.test", "here."))
	if err != nil {
		return err
	}
	remove := func() error { l.kills++; _, err := l.Sh("main", "docker rm -f passify-caddy"); return err }
	if err := remove(); err != nil {
		return err
	}
	// Routes are pushed every minute; that is when it can notice.
	began := time.Now()
	if err := within(90*time.Second, l.says("web.faults.test", "here.")); err != nil {
		l.problem("the proxy was removed: no site answers after 90 s, until Passify restarts: %v", err)
	} else {
		l.say("sites answered again %.0fs after the proxy was removed", time.Since(began).Seconds())
	}
	if err := remove(); err != nil {
		l.say("%v", err)
	}
	if err := l.kill(); err != nil {
		return err
	}
	if !l.back("the proxy removed and Passify restarted") {
		return fmt.Errorf("Passify doesn't start again")
	}
	l.serves("the proxy removed and Passify restarted", id, 30*time.Second, l.says("web.faults.test", "here."))
	if err := remove(); err != nil {
		return err
	}
	if err := l.Deploy(id); err != nil {
		l.problem("a deploy without the proxy: %v", err)
	}
	if err := within(75*time.Second, l.says("web.faults.test", "here.")); err != nil {
		l.problem("a deploy after the proxy was removed doesn't bring it back: %v", err)
	}
	return nil
}
