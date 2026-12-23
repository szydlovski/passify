package main

import (
	"fmt"
	"strings"
	"time"
)

// lostServer takes the second server away for a while (--lost) while a service is
// deployed to it: the link cut, the server frozen, its agent killed. The main server's services never notice.
func lostServer(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	near, err := l.create("near", web("near.faults.test", "near."))
	if err != nil {
		return err
	}
	now := 0
	text := func(i int) string { return fmt.Sprintf("version-%d.", i) }
	spec := func(i int) map[string]any {
		s := web("far.faults.test", text(i))
		s["server"] = "node2"
		return s
	}
	far, err := l.create("far", spec(0))
	if err != nil {
		return err
	}
	l.serves("before any fault", far, 20*time.Second, l.says("far.faults.test", text(0)))

	fleet := func(args ...string) func() error {
		return func() error { _, err := l.Fleet(args...); return err }
	}
	faults := []struct {
		name string
		do   func() error
		undo func() error // nil: it mends itself
	}{
		{"the link to it is cut", fleet("cut", "all"), fleet("heal")},
		{"it hangs", fleet("freeze", "node2"), fleet("thaw", "node2")},
		{"its agent is killed", l.killAgent, nil},
	}
	delays := []time.Duration{0, 1500 * time.Millisecond}
	if l.lost > 5*time.Minute { // the short ones have had their turn
		faults, delays = faults[:1], delays[1:]
	}
	for _, f := range faults {
		for _, delay := range delays {
			when := fmt.Sprintf("%dms into a deploy to node2 %s", delay.Milliseconds(), f.name)
			now++
			if err := l.save(far, spec(now)); err != nil {
				l.problem("before %s: %v", when, err)
				now--
				continue
			}
			op, err := l.deployOp(far)()
			if err != nil {
				return fmt.Errorf("%s: %w", when, err)
			}
			time.Sleep(delay)
			l.midway(when, op)
			l.kills++
			if err := f.do(); err != nil {
				return err
			}
			if f.undo != nil {
				l.meanwhile(when, near)
				if err := f.undo(); err != nil {
					return err
				}
			}
			if _, err := l.Fleet("mesh-up", "150"); err != nil {
				l.problem("%s: the servers don't find each other again: %v", when, err)
				return nil
			}
			// The deploy may fail, but it ends, and says so.
			began := time.Now()
			if _, err := l.Follow(op, 6*time.Minute); err != nil && !strings.Contains(err.Error(), "fail") && !strings.Contains(err.Error(), "error") {
				l.say("%s: the deploy ends with: %v", when, err)
			}
			if d := time.Since(began); d > time.Minute {
				l.problem("%s: the deploy went on for %.0f s after the server was back", when, d.Seconds())
			}
			l.serves(when, far, 40*time.Second, l.says("far.faults.test", text(now-1), text(now)))
			if err := within(time.Minute, func() error { return l.Deploy(far) }); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
				continue
			}
			l.serves(when+", then deployed again", far, 20*time.Second, l.says("far.faults.test", text(now)))
			if out, err := l.Sh("node2", "docker ps -aq --filter label=dev.passify.service="+far); err != nil || len(strings.Fields(out)) != 1 {
				l.problem("%s: %d containers on node2 after a good deploy (%v)", when, len(strings.Fields(out)), err)
			}
		}
	}
	return nil
}

// meanwhile: with the second server gone, everything about the
// main server works, at once.
func (l *lab) meanwhile(when, near string) {
	end := time.Now().Add(l.lost)
	slowest, at := time.Duration(0), ""
	for time.Now().Before(end) {
		for _, path := range []string{"/services", "/projects/faults", "/services/" + near, "/servers"} {
			began := time.Now()
			if err := l.API("GET", path, nil, nil); err != nil {
				l.problem("%s: %v", when, err)
				return
			}
			if d := time.Since(began); d > slowest {
				slowest, at = d, path
			}
		}
		if err := l.says("near.faults.test", "near.")(); err != nil {
			l.problem("%s: a service on the main server: %v", when, err)
			return
		}
		time.Sleep(time.Second)
	}
	if slowest > 3*time.Second {
		l.problem("%s: GET %s took %.1f s", when, at, slowest.Seconds())
	}
	if err := l.Deploy(near); err != nil {
		l.problem("%s: a deploy on the main server fails: %v", when, err)
	}
}

// killAgent kills passifyd on the second server and waits for it to be back.
func (l *lab) killAgent() error {
	const pid = "cat /opt/passify/pid"
	was, err := l.Sh("node2", pid)
	if err != nil {
		return err
	}
	if _, err := l.Fleet("kill", "node2"); err != nil {
		return err
	}
	return within(15*time.Second, func() error {
		if now, err := l.Sh("node2", pid); err != nil || now == was {
			return fmt.Errorf("the agent wasn't killed (%v)", err)
		}
		return nil
	})
}
