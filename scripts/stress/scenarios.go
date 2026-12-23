package main

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"passify/scripts/internal/testserver"
)

// ---- many services ----

func seedServices(l *lab) error { return l.fill(l.services) }

func runServices(l *lab, r *result) error {
	took, err := l.Restart()
	if err != nil {
		return err
	}
	r.ms("start", took)
	// Let what a start does in the background finish.
	time.Sleep(5 * time.Second)
	idle, err := l.CPUOver(func() { time.Sleep(20 * time.Second) })
	if err != nil {
		return err
	}
	r.set("idle, % of a core", idle)
	l.measurePages(r, 15, 20)
	var ds []time.Duration
	for range 10 {
		began := time.Now()
		_, err := l.fetch("/routes")
		r.check(err)
		ds = append(ds, time.Since(began))
	}
	r.times("route list (search)", ds)
	began := time.Now()
	r.check(l.Deploy(l.ids[0]))
	r.ms("deploy of one", time.Since(began))
	return l.usage(r)
}

// usage adds what passifyd holds now.
func (l *lab) usage(r *result) error {
	p, err := l.Process()
	if err != nil {
		return err
	}
	r.set("memory, MiB", p.Memory)
	r.set("open files", float64(p.Files))
	return nil
}

// ---- parallel deploys ----

const atOnce = 20

func seedDeploys(l *lab) error { return l.fill(atOnce) }

func runDeploys(l *lab, r *result) error {
	began := time.Now()
	r.check(testserver.Parallel(atOnce, atOnce, func(i int) error { return l.Deploy(l.ids[i]) })...)
	r.ms(fmt.Sprintf("%d deploys at once", atOnce), time.Since(began))
	// Many deploys of one service: one runs, the others are told so.
	var busy, ran atomic.Int32
	testserver.Parallel(atOnce, atOnce, func(int) error {
		err := l.Deploy(l.ids[0])
		switch {
		case err == nil:
			ran.Add(1)
		case strings.Contains(err.Error(), ": 409 "):
			busy.Add(1)
		default:
			r.problem("deploying one service %d times at once: %v", atOnce, err)
		}
		return nil
	})
	if ran.Load() < 1 || ran.Load()+busy.Load() != atOnce {
		r.problem("of %d deploys of one service at once, %d ran and %d were refused as busy", atOnce, ran.Load(), busy.Load())
	}
	l.settled(r)
	return l.usage(r)
}

// settled checks that every seeded service runs in exactly one container,
// answers through the proxy, and has nothing in progress.
func (l *lab) settled(r *result) {
	var svcs []struct {
		ID, Name, Desired string
		ActiveOperationID string
		PendingChanges    bool
		Status            struct {
			State          string
			Running, Total int
		}
	}
	if err := l.API("GET", "/services", nil, &svcs); err != nil {
		r.check(err)
		return
	}
	for _, s := range svcs {
		if s.ActiveOperationID != "" || s.PendingChanges || s.Status.State != "running" {
			r.problem("%s is %s (operation %q, pending changes %v)", s.Name, s.Status.State, s.ActiveOperationID, s.PendingChanges)
		}
	}
	out, err := l.Sh("main", `docker ps -a --filter label=dev.passify.service --format '{{.Label "dev.passify.service"}}' | sort | uniq -c | awk '$1 != 1'`)
	if err != nil {
		r.check(err)
	} else if out = strings.TrimSpace(out); out != "" {
		r.problem("services with more than one container left: %s", strings.Join(strings.Fields(out), " "))
	}
	r.check(testserver.Parallel(len(l.ids), 10, func(i int) error {
		host := fmt.Sprintf("app-%03d.stress.test", i)
		if code, err := l.proxied(host); err != nil || code != 200 {
			return fmt.Errorf("%s answers %d (%v)", host, code, err)
		}
		return nil
	})...)
}

// ---- traffic during deploys ----

const stackHost = "stack.stress.test"

func seedTraffic(l *lab) error {
	if err := l.fill(5); err != nil {
		return err
	}
	_, op, err := l.create(l.projects[0], "stack", map[string]any{"kind": "compose",
		"compose": map[string]any{"inline": "services:\n  front:\n    image: " + appImage + "\n  side:\n    image: " + appImage + "\n"},
		"domains": []map[string]any{{"host": stackHost, "port": 80, "target": "front", "https": false}}}, true)
	if err == nil {
		_, err = l.Follow(op, 2*time.Minute)
	}
	return err
}

// runTraffic asks the app that is deployed, and a compose stack that isn't:
// neither may lose a request.
func runTraffic(l *lab, r *result) error {
	const perSecond = 100
	hosts := []string{"app-000.stress.test", stackHost}
	var mu sync.Mutex
	var ds []time.Duration
	failed := map[string]int{}
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(time.Second / perSecond)
		defer t.Stop()
		for i := 0; ; i++ {
			host := hosts[i%len(hosts)]
			select {
			case <-done:
				return
			case <-t.C:
				wg.Add(1)
				go func() {
					defer wg.Done()
					began := time.Now()
					code, err := l.proxied(host)
					mu.Lock()
					defer mu.Unlock()
					ds = append(ds, time.Since(began))
					if err != nil {
						failed[host+": "+err.Error()]++
					} else if code != 200 {
						failed[fmt.Sprintf("%s: status %d", host, code)]++
					}
				}()
			}
		}
	}()
	began := time.Now()
	const deploys = 20
	for range deploys {
		r.check(l.Deploy(l.ids[0]))
	}
	r.ms("one deploy under traffic", time.Since(began)/deploys)
	close(done)
	wg.Wait()
	r.times("request during deploys", ds)
	stalled := 0
	for _, d := range ds {
		if d > time.Second {
			stalled++
		}
	}
	if stalled > 0 {
		r.problem("%d of %d requests took over a second during %d deploys", stalled, len(ds), deploys)
	}
	for why, n := range failed {
		r.problem("%d of %d requests failed during %d deploys: %s", n, len(ds), deploys, why)
	}
	return nil
}

// ---- long history ----

func seedHistory(l *lab) error {
	if err := l.fill(20); err != nil {
		return err
	}
	// Written straight into the database: making it with real deploys
	// would take days.
	if _, err := l.Fleet("stop", "main"); err != nil {
		return err
	}
	if err := l.writeHistory(10_000); err != nil {
		return err
	}
	_, err := l.Fleet("start", "main")
	return err
}

func runHistory(l *lab, r *result) error {
	took, err := l.Restart()
	if err != nil {
		return err
	}
	r.ms("start", took)
	time.Sleep(3 * time.Second)
	l.measurePages(r, 15, 20)
	for _, c := range []struct{ name, path string }{
		{"activity, page 100", "/operations?limit=50&offset=5000"},
		{"activity of a project", "/operations?limit=50&project=" + l.projects[0]},
		{"server metrics, 24 h", "/servers/local/metrics?range=24h"},
		{"server metrics, 30 days", "/servers/local/metrics?range=30d"},
		{"traffic of a service, 30 days", "/services/" + l.ids[0] + "/traffic?range=30d"},
		{"traffic of a project, 30 days", "/projects/" + l.projects[0] + "/traffic?range=30d"},
	} {
		var ds []time.Duration
		for range 7 {
			began := time.Now()
			_, err := l.fetch(c.path)
			r.check(err)
			ds = append(ds, time.Since(began))
		}
		r.times(c.name, ds)
	}
	// One slow read holds up everyone, because the database has one
	// connection: what a small call takes meanwhile.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = l.fetch("/servers/local/metrics?range=30d")
				}
			}
		}()
	}
	var ds []time.Duration
	for range 20 {
		began := time.Now()
		_, err := l.fetch("/projects")
		r.check(err)
		ds = append(ds, time.Since(began))
	}
	close(stop)
	wg.Wait()
	r.times("project list while three people read 30 days", ds)
	return l.usage(r)
}

// ---- a flood of logs ----

func seedLogs(l *lab) error {
	if err := l.fill(5); err != nil {
		return err
	}
	id, op, err := l.create(l.projects[0], "loud", map[string]any{"kind": "app", "image": appImage,
		// About 10,000 lines a second of 100 bytes.
		"command": []string{"sh", "-c", `line=$(head -c 99 /dev/zero | tr '\0' x); while :; do i=0; while [ $i -lt 1000 ]; do echo "$line"; i=$((i+1)); done; sleep 0.08; done`}}, true)
	if err != nil {
		return err
	}
	l.loud = id
	_, err = l.Follow(op, time.Minute)
	return err
}

func runLogs(l *lab, r *result) error {
	// Someone watches the log meanwhile.
	watch := make(chan error, 1)
	go func() {
		_, err := l.Sh("main", "timeout 20 wget -q -O /dev/null --header 'Authorization: Bearer "+l.Token+"' 'http://127.0.0.1:7171/api/v1/services/"+l.loud+"/logs?follow=1&tail=100' || true")
		watch <- err
	}()
	cpu, err := l.CPUOver(func() { l.measurePages(r, 15, 1); r.check(<-watch) })
	if err != nil {
		return err
	}
	r.set("passifyd while a log is watched, % of a core", cpu)
	began := time.Now()
	_, err = l.fetch("/services/" + l.loud + "/logs?tail=500")
	r.check(err)
	r.ms("last 500 lines", time.Since(began))
	out, err := l.Sh("main", `docker inspect -f '{{.LogPath}}' $(docker ps -q --filter label=dev.passify.service=`+l.loud+`) | xargs dirname | xargs -I{} sh -c 'cat {}/*-json.log* | wc -c'`)
	if err != nil {
		return err
	}
	var size float64
	fmt.Sscan(out, &size)
	size /= 1 << 20
	r.set("log on disk, MiB", size)
	if size > 40 {
		r.problem("the log takes %.0f MiB; Passify keeps three files of 10 MB", size)
	}
	return l.usage(r)
}

// ---- idle databases ----

const databases = 8

func seedDatabases(l *lab) error {
	if err := l.fill(1); err != nil {
		return err
	}
	errs := testserver.Parallel(databases, 4, func(i int) error {
		_, op, err := l.create(l.projects[0], fmt.Sprintf("db-%d", i), map[string]any{"kind": "database",
			"database": map[string]any{"engine": "postgres", "version": "17-alpine"}}, true)
		if err != nil {
			return err
		}
		_, err = l.Follow(op, 3*time.Minute)
		return err
	})
	if len(errs) > 0 {
		return errs[0]
	}
	time.Sleep(20 * time.Second) // their first checkpoints
	return nil
}

func runDatabases(l *lab, r *result) error {
	// Existing containers keep the health check they were made with, so
	// each build deploys them again.
	var svcs []struct{ ID, Kind string }
	if err := l.API("GET", "/services", nil, &svcs); err != nil {
		return err
	}
	for _, s := range svcs {
		if s.Kind == "database" {
			r.check(l.Deploy(s.ID))
		}
	}
	time.Sleep(15 * time.Second)
	// cgroup counters: what runs inside the containers, health checks included.
	read := func() (inside, whole float64, err error) {
		out, err := l.Sh("main", `for c in $(docker ps -q --no-trunc --filter label=dev.passify.kind=database); do
  cat /sys/fs/cgroup/cpuacct/docker/$c/cpuacct.usage 2>/dev/null || awk '/usage_usec/{print $2*1000}' /sys/fs/cgroup/docker/$c/cpu.stat; done | awk '{s+=$1} END {print s}'
awk '/^cpu /{print ($2+$3+$4+$7+$8)*10000000}' /proc/stat`)
		if err != nil {
			return 0, 0, err
		}
		_, err = fmt.Sscan(out, &inside, &whole)
		return inside, whole, err
	}
	a, wa, err := read()
	if err != nil {
		return err
	}
	began := time.Now()
	time.Sleep(40 * time.Second)
	b, wb, err := read()
	if err != nil {
		return err
	}
	ns := float64(time.Since(began))
	r.set("one idle database, inside its container, % of a core", (b-a)/ns*100/databases)
	r.set(fmt.Sprintf("the whole machine with %d idle databases, %% of a core", databases), (wb-wa)/ns*100)
	return nil
}

// ---- an unreachable server ----

func seedUnreachable(l *lab) error {
	if err := l.fill(20); err != nil {
		return err
	}
	spec := app("away.stress.test")
	spec["server"] = "node2"
	id, op, err := l.create(l.projects[0], "away", spec, true)
	if err != nil {
		return err
	}
	l.away = id
	_, err = l.Follow(op, 3*time.Minute)
	return err
}

func runUnreachable(l *lab, r *result) error {
	if _, err := l.Fleet("mesh-up", "120"); err != nil {
		return err
	}
	l.measurePages(r, 5, 1)
	if _, err := l.Fleet("cut", "mesh"); err != nil {
		return err
	}
	defer func() { _, _ = l.Fleet("heal") }()
	for _, when := range []string{"just cut off", "cut off for a while"} {
		for _, p := range l.pages() {
			d, _, err := l.open(p)
			r.check(err)
			r.ms(p.name+", server "+when, d)
			if d > 2*time.Second {
				r.problem("the %s takes %.1f s with a server %s", p.name, d.Seconds(), when)
			}
		}
		if when == "just cut off" {
			time.Sleep(30 * time.Second)
		}
	}
	began := time.Now()
	r.check(l.Deploy(l.ids[1]))
	r.ms("deploy on the main server meanwhile", time.Since(began))
	return nil
}

// ---- the long run ----

func seedLoop(l *lab) error { return l.fill(10) }

func runLoop(l *lab, r *result) error {
	op := func(id, what string) error {
		var a testserver.Started
		if err := l.API("POST", "/services/"+id+"/"+what, map[string]any{}, &a); err != nil {
			return err
		}
		_, err := l.Follow(a.Op(), 2*time.Minute)
		return err
	}
	var mem, files, disk []float64
	sample := func() error {
		p, err := l.Process()
		if err != nil {
			return err
		}
		out, err := l.Sh("main", "du -sm /data | cut -f1")
		if err != nil {
			return err
		}
		var mb float64
		fmt.Sscan(out, &mb)
		mem, files, disk = append(mem, p.Memory), append(files, float64(p.Files)), append(disk, mb)
		fmt.Printf("  %.0f min: memory %.0f MiB, %d files, %.0f MB of data\n", float64(len(mem)-1)*l.minutes/10, p.Memory, p.Files, mb)
		return nil
	}
	if err := sample(); err != nil {
		return err
	}
	rounds := 0
	for range 10 {
		for end := time.Now().Add(time.Duration(l.minutes * float64(time.Minute) / 10)); time.Now().Before(end); rounds++ {
			r.check(testserver.Parallel(len(l.ids), 3, func(i int) error {
				if i%3 == rounds%3 {
					if err := op(l.ids[i], "stop"); err != nil {
						return err
					}
					if err := op(l.ids[i], "start"); err != nil {
						return err
					}
				}
				return l.Deploy(l.ids[i])
			})...)
			r.check(testserver.Parallel(40, 8, func(i int) error { _, _, err := l.open(l.pages()[i%4]); return err })...)
			if len(r.Problems) > 20 {
				return fmt.Errorf("too many failures, the last: %s", r.Problems[len(r.Problems)-1])
			}
		}
		if err := sample(); err != nil {
			return err
		}
	}
	l.settled(r)
	r.set("one round, seconds", l.minutes*60/float64(max(rounds, 1)))
	// The first fifth is warming up. After it, the second half may not sit
	// clearly above the first.
	for _, g := range []struct {
		name  string
		v     []float64
		allow float64
	}{{"memory, MiB", mem, 15}, {"open files", files, 10}} {
		r.set(g.name, g.v[len(g.v)-1])
		a, b := middle(g.v[2:6]), middle(g.v[7:])
		if b > a*1.1 && b-a > g.allow {
			r.problem("%s keeps growing: %.0f in the first half, %.0f in the second", g.name, a, b)
		}
	}
	r.set("data written, MB an hour", math.Max(0, disk[len(disk)-1]-disk[2])/(l.minutes*0.8)*60)

	// The product has no debug endpoint, but SIGQUIT makes any Go program
	// list its goroutines as it ends: once after all this work, and once
	// again after a fresh start.
	l.HTTP.CloseIdleConnections() // the readers', which stay open otherwise
	time.Sleep(15 * time.Second)
	worked, err := l.goroutines()
	if err != nil {
		return err
	}
	time.Sleep(15 * time.Second)
	fresh, err := l.goroutines()
	if err != nil {
		return err
	}
	r.set("goroutines after the work", float64(worked))
	r.set("goroutines after a fresh start", float64(fresh))
	if worked > fresh+20 {
		r.problem("%d goroutines after %d rounds, %d after a fresh start", worked, rounds, fresh)
	}
	return nil
}

// goroutines ends passifyd with SIGQUIT and counts what it lists; it is up
// again when this returns.
func (l *lab) goroutines() (int, error) {
	out, err := l.Sh("main", `cd /opt/passify; from=$(wc -l < log); kill -QUIT $(cat pid); sleep 2; tail -n +$((from+1)) log`)
	if err != nil {
		return 0, err
	}
	n := strings.Count(out, "\ngoroutine ")
	if n == 0 {
		return 0, errors.New("passifyd listed no goroutines on SIGQUIT")
	}
	_, err = l.Ready(time.Minute)
	return n, err
}
