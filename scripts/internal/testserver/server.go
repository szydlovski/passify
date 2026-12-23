// Package testserver drives a throwaway Passify started by
// scripts/e2e-fleet/fleet.sh, for the load and fault tests.
package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Server is a Passify started by fleet.sh, and a client of its API.
type Server struct {
	script string // fleet.sh
	Name   string // FLEET
	Nodes  int
	Disk   int // MiB each server has for Docker and Passify; 0: no limit

	URL, Token, IP string
	HTTP           *http.Client
}

// New prepares a server that fleet.sh starts on Up; what names its containers.
func New(script, what string, nodes int) *Server {
	return &Server{script: script, Name: fmt.Sprintf("passify-%s-%d", what, os.Getpid()), Nodes: nodes,
		// No proxy: the server is on this machine.
		HTTP: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 200}}}
}

// Fleet runs a fleet.sh command and returns what it printed.
func (s *Server) Fleet(args ...string) (string, error) {
	cmd := exec.Command(s.script, args...)
	cmd.Env = append(os.Environ(), "FLEET="+s.Name, fmt.Sprintf("FLEET_NODES=%d", s.Nodes))
	if s.Disk > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("FLEET_DISK=%d", s.Disk))
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("fleet.sh %s: %w: %s", args[0], err, Tail(errOut.String(), 600))
	}
	return out.String(), nil
}

// Sh runs a shell command on one of the servers.
func (s *Server) Sh(box, script string) (string, error) {
	return s.Fleet("exec", box, "sh", "-c", script)
}

var envLine = regexp.MustCompile(`(PASSIFY_SERVER|PASSIFY_TOKEN|MAIN_IP)=(\S+)`)

func (s *Server) Up(bin string, images ...string) error {
	if _, err := s.Fleet(append([]string{"up", bin}, images...)...); err != nil {
		return err
	}
	return s.Connect()
}

func (s *Server) Connect() error {
	out, err := s.Fleet("env")
	if err != nil {
		return err
	}
	for _, m := range envLine.FindAllStringSubmatch(out, -1) {
		switch m[1] {
		case "PASSIFY_SERVER":
			s.URL = m[2]
		case "PASSIFY_TOKEN":
			s.Token = m[2]
		case "MAIN_IP":
			s.IP = m[2]
		}
	}
	return nil
}

// API calls the server and decodes the answer into out (nil: ignored).
func (s *Server) API(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.URL+"/api/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := s.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if res.StatusCode >= 400 {
		return fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, Tail(string(b), 300))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

type Operation struct {
	ID, Kind, State, Error, Target string
}

// Follow waits for an operation to end.
func (s *Server) Follow(id string, limit time.Duration) (Operation, error) {
	var op Operation
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if err := s.API("GET", "/operations/"+id, nil, &op); err != nil {
			return op, err
		}
		if op.State != "running" && op.State != "queued" {
			if op.State != "succeeded" {
				return op, fmt.Errorf("%s of %s %s: %s", op.Kind, op.Target, op.State, op.Error)
			}
			return op, nil
		}
	}
	return op, fmt.Errorf("%s of %s still %s after %s", op.Kind, op.Target, op.State, limit)
}

// Started is an answer that began an operation, in either shape the API has.
type Started struct {
	ID        string
	Operation *Operation
	Service   struct{ ID string }
}

func (a Started) Op() string {
	if a.Operation != nil {
		return a.Operation.ID
	}
	return a.ID
}

func (s *Server) Deploy(id string) error {
	var a Started
	if err := s.API("POST", "/services/"+id+"/deploy", map[string]any{}, &a); err != nil {
		return err
	}
	_, err := s.Follow(a.Op(), 5*time.Minute)
	return err
}

// Ready waits for the API and says how long that took.
func (s *Server) Ready(limit time.Duration) (time.Duration, error) {
	began := time.Now()
	for time.Since(began) < limit {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "GET", s.URL+"/api/v1/system", nil)
		req.Header.Set("Authorization", "Bearer "+s.Token)
		res, err := s.HTTP.Do(req)
		cancel()
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return time.Since(began), nil
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0, fmt.Errorf("Passify didn't answer within %s", limit)
}

// Restart stops passifyd, starts it again and says how long it took to answer.
func (s *Server) Restart() (time.Duration, error) {
	if _, err := s.Fleet("stop", "main"); err != nil {
		return 0, err
	}
	if _, err := s.Sh("main", "rm -f /opt/passify/stopped"); err != nil {
		return 0, err
	}
	return s.Ready(2 * time.Minute)
}

// Process is what passifyd uses, from /proc.
type Process struct {
	CPU    time.Duration // since it started
	Memory float64       // resident, MiB
	Files  int
}

func (s *Server) Process() (Process, error) {
	out, err := s.Sh("main", `p=$(cat /opt/passify/pid); cut -d')' -f2 /proc/$p/stat; grep VmRSS /proc/$p/status; ls /proc/$p/fd | wc -l`)
	if err != nil {
		return Process{}, err
	}
	l := strings.Split(strings.TrimSpace(out), "\n")
	if len(l) != 3 {
		return Process{}, fmt.Errorf("unexpected /proc answer %q", out)
	}
	f, m := strings.Fields(l[0]), strings.Fields(l[1])
	if len(f) < 13 || len(m) < 2 {
		return Process{}, fmt.Errorf("unexpected /proc answer %q", out)
	}
	u, _ := strconv.ParseInt(f[11], 10, 64) // utime and stime, in 1/100 s
	k, _ := strconv.ParseInt(f[12], 10, 64)
	kb, _ := strconv.ParseFloat(m[1], 64)
	n, _ := strconv.Atoi(strings.TrimSpace(l[2]))
	return Process{CPU: time.Duration(u+k) * 10 * time.Millisecond, Memory: kb / 1024, Files: n}, nil
}

// CPUOver is the share of one core that passifyd uses while fn runs.
func (s *Server) CPUOver(fn func()) (float64, error) {
	a, err := s.Process()
	if err != nil {
		return 0, err
	}
	began := time.Now()
	fn()
	b, err := s.Process()
	if err != nil {
		return 0, err
	}
	return float64(b.CPU-a.CPU) / float64(time.Since(began)) * 100, nil
}

// Parallel runs fn for 0…n-1, at most width at once, and returns every error.
func Parallel(n, width int, fn func(i int) error) []error {
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	slots := make(chan struct{}, width)
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			if err := fn(i); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errs
}

// Run runs a program here and returns what it printed.
func Run(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// Limit gives the main server this many cores.
func (s *Server) Limit(cpus float64) error {
	_, err := Run("docker", "update", "--cpus", strconv.FormatFloat(cpus, 'f', -1, 64), s.Name+"-main")
	return err
}

// Tail is the end of s, at most n bytes.
func Tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// Power cuts the main server's power and turns it on again: every process
// in it dies at once, Docker comes back, and then passifyd.
func (s *Server) Power() error {
	box := s.Name + "-main"
	if _, err := Run("docker", "kill", "-s", "KILL", box); err != nil {
		return err
	}
	if _, err := Run("docker", "start", box); err != nil {
		return err
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(500 * time.Millisecond) {
		if _, err := s.Sh("main", "docker info"); err == nil {
			break
		} else if time.Now().After(end) {
			return fmt.Errorf("Docker doesn't start again: %w", err)
		}
	}
	_, err := Run("docker", "exec", "-d", box, "/opt/passify/supervise")
	return err
}
