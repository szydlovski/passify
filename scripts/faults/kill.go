package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"passify/scripts/internal/testserver"
)

type step struct{ Name, State string }

type event struct {
	Type string
	Op   *struct {
		ID, ServiceID, Kind, State string
		Steps                      []step
	}
}

// pid is passifyd's process id on this machine, so a kill takes no time.
func (l *lab) pid() (int, error) {
	out, err := exec.Command("docker", "top", l.Name+"-main", "-eo", "pid,args").Output()
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == "/opt/passify/passifyd" {
			pid, err := strconv.Atoi(f[0])
			if err != nil {
				return 0, err
			}
			return pid, l.ours(pid)
		}
	}
	return 0, fmt.Errorf("passifyd isn't running")
}

// ours makes sure that a number Docker gave is that process here too: with a
// Docker on another machine it would be someone else's.
func (l *lab) ours(pid int) error {
	box, err := exec.Command("docker", "inspect", "-f", "{{.Id}}", l.Name+"-main").Output()
	if err != nil {
		return err
	}
	cmd, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	group, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if !strings.HasPrefix(string(cmd), "/opt/passify/passifyd") || !strings.Contains(string(group), strings.TrimSpace(string(box))) {
		return fmt.Errorf("process %d isn't passifyd on this machine: run this where Docker runs", pid)
	}
	return nil
}

func (l *lab) kill() error {
	pid, err := l.pid()
	if err != nil {
		return err
	}
	l.kills++
	return syscall.Kill(pid, syscall.SIGKILL)
}

// watch follows a service's operations; the channel closes with ctx.
func (l *lab) watch(ctx context.Context, service string) (<-chan event, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", l.URL+"/api/v1/events?service="+service, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+l.Token)
	res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return nil, err
	}
	out := make(chan event, 256)
	rd := bufio.NewReader(res.Body)
	if _, err := rd.ReadString('\n'); err != nil { // ": connected"
		res.Body.Close()
		return nil, err
	}
	go func() {
		defer res.Body.Close()
		defer close(out)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var e event
				if json.Unmarshal([]byte(data), &e) == nil && e.Op != nil {
					out <- e
				}
			}
		}
	}()
	return out, nil
}

// at is a moment of an operation: a step that has begun, and how long after.
type at struct {
	step  string
	after time.Duration
}

func (a at) String() string {
	if a.after == 0 {
		return fmt.Sprintf("as %q began", a.step)
	}
	return fmt.Sprintf("%dms into %q", a.after.Milliseconds(), a.step)
}

// moments runs an operation undisturbed and returns the moments to kill it
// at: the start and the middle of every step it took, whatever they are.
func (l *lab) moments(service string, start func() (string, error)) ([]at, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	evs, err := l.watch(ctx, service)
	if err != nil {
		return nil, err
	}
	id, err := start()
	if err != nil {
		return nil, err
	}
	began := map[string]time.Time{}
	var order []string
	for e := range evs {
		if e.Op.ID != id {
			continue
		}
		for _, s := range e.Op.Steps {
			if _, ok := began[s.Name]; !ok && s.State == "running" {
				began[s.Name] = time.Now()
				order = append(order, s.Name)
			}
		}
		if e.Op.State != "running" && e.Op.State != "queued" {
			break
		}
	}
	end := time.Now()
	if len(order) == 0 {
		return nil, fmt.Errorf("the operation had no steps")
	}
	var out []at
	for i, s := range order {
		until := end
		if i+1 < len(order) {
			until = began[order[i+1]]
		}
		out = append(out, at{step: s})
		if d := until.Sub(began[s]) / 2; d > 10*time.Millisecond {
			out = append(out, at{step: s, after: d})
		}
	}
	return out, nil
}

// killAt starts an operation and kills passifyd at a moment of it. It
// returns the operation's id.
func (l *lab) killAt(service string, m at, start func() (string, error)) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	evs, err := l.watch(ctx, service)
	if err != nil {
		return "", err
	}
	id, err := start()
	if err != nil {
		return "", err
	}
	var due <-chan time.Time
	for {
		select {
		case <-due:
			return id, l.kill()
		case e, ok := <-evs:
			if !ok {
				return id, fmt.Errorf("the events ended before %s", m)
			}
			if e.Op.ID != id {
				continue
			}
			if e.Op.State != "running" && e.Op.State != "queued" {
				// It was quicker this time: killed now, it proves nothing.
				l.miss(m.String())
				return id, l.kill()
			}
			for _, s := range e.Op.Steps {
				if due == nil && s.Name == m.step && s.State == "running" {
					due = time.After(m.after)
				}
			}
		}
	}
}

// miss notes a fault that came after what it was meant to interrupt. A case
// most of whose faults missed doesn't pass.
func (l *lab) miss(when string) {
	l.missed++
	l.say("too late: it had ended already (%s)", when)
}

// midway checks that an operation is still under way as a fault begins.
func (l *lab) midway(when, id string) {
	var op testserver.Operation
	if err := l.API("GET", "/operations/"+id, nil, &op); err != nil || op.State != "running" && op.State != "queued" {
		l.miss(when)
	}
}

// back waits for passifyd after a fault and checks that the panel opens.
func (l *lab) back(when string) bool {
	time.Sleep(100 * time.Millisecond)
	if _, err := l.Ready(90 * time.Second); err != nil {
		l.problem("%s: %v", when, err)
		return false
	}
	res, err := l.HTTP.Get(l.URL + "/")
	if err != nil {
		l.problem("%s: the panel doesn't open: %v", when, err)
		return false
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(b), "<html") {
		l.problem("%s: the panel answers %d", when, res.StatusCode)
	}
	return true
}

// ended checks that an interrupted operation doesn't stay "running".
func (l *lab) ended(when, id string) {
	var op testserver.Operation
	if err := l.API("GET", "/operations/"+id, nil, &op); err != nil {
		l.problem("%s: its operation is gone: %v", when, err)
		return
	}
	if op.State == "running" || op.State == "queued" {
		// Some are picked up again and finish.
		if _, err := l.Follow(id, 90*time.Second); err != nil && strings.Contains(err.Error(), "still") {
			l.problem("%s: %v", when, err)
		}
	}
}

// stuff is what a server holds that must not pile up.
type stuff struct{ containers, volumes, networks, files []string }

func (l *lab) stuff() (stuff, error) {
	// The database, its journal, and what the proxy and backups keep on
	// purpose are left out.
	out, err := l.Sh("main", `docker ps -a --format '{{.Names}}'; echo ==; docker volume ls -q; echo ==; docker network ls --format '{{.Name}}'; echo ==;
cd /data && find . -mindepth 1 -maxdepth 4 \( -name 'passify.db*' -o -path './caddy-admin*' -o -path './backups/*' \) -prune -o ! -path ./compose -print; find ./backups -name '.snap-*' 2>/dev/null; ls -d /tmp/* 2>/dev/null; true`)
	if err != nil {
		return stuff{}, err
	}
	parts := strings.Split(out, "==\n")
	if len(parts) != 4 {
		return stuff{}, fmt.Errorf("unexpected answer %q", testserver.Tail(out, 200))
	}
	return stuff{strings.Fields(parts[0]), strings.Fields(parts[1]), strings.Fields(parts[2]), strings.Fields(parts[3])}, nil
}

// grown compares with an earlier count, for what is made on every deploy.
func (l *lab) grown(before stuff, faults int) error {
	after, err := l.stuff()
	if err != nil {
		return err
	}
	for _, x := range []struct {
		what      string
		old, new_ []string
	}{{"containers", before.containers, after.containers}, {"volumes", before.volumes, after.volumes},
		{"networks", before.networks, after.networks}, {"files", before.files, after.files}} {
		if len(x.new_) <= len(x.old) {
			continue
		}
		had := map[string]bool{}
		for _, n := range x.old {
			had[n] = true
		}
		var extra []string
		for _, n := range x.new_ {
			if !had[n] {
				extra = append(extra, n)
			}
		}
		l.problem("%d %s before, %d after %d faults and a good run: %s", len(x.old), x.what, len(x.new_), faults, testserver.Tail(strings.Join(extra, " "), 300))
	}
	return nil
}

// within tries fn until it is content or the time is up.
func within(limit time.Duration, fn func() error) error {
	end := time.Now().Add(limit)
	for {
		err := fn()
		if err == nil || time.Now().After(end) {
			return err
		}
		time.Sleep(300 * time.Millisecond)
	}
}
