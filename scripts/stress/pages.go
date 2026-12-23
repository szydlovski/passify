package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"passify/scripts/internal/testserver"
)

const (
	appImage = "nginx:alpine"
	dbImage  = "postgres:17-alpine"
)

// app is a small web app on host.
func app(host string) map[string]any {
	return map[string]any{"kind": "app", "image": appImage, "health": map[string]any{"path": "/"},
		"env":     map[string]string{"NGINX_WORKER_PROCESSES": "1", "DATABASE_URL": "postgres://user:secret@db/app", "LOG_LEVEL": "info"},
		"domains": []map[string]any{{"host": host, "port": 80, "https": false}}}
}

// create makes a service and returns its id and, when it deploys, the operation.
func (l *lab) create(project, name string, spec map[string]any, deploy bool) (id, op string, err error) {
	var a testserver.Started
	err = l.API("POST", "/services", map[string]any{"project": project, "name": name, "spec": spec, "deploy": deploy}, &a)
	return a.Service.ID, a.Op(), err
}

// fill makes n deployed apps, five to a project.
func (l *lab) fill(n int) error {
	for p := range (n + 4) / 5 {
		name := fmt.Sprintf("project-%02d", p)
		if err := l.API("POST", "/projects", map[string]string{"name": name}, nil); err != nil {
			return err
		}
		l.projects = append(l.projects, name)
	}
	l.ids = make([]string, n)
	width := 8
	if l.Nodes > 1 {
		width = 1 // up to 1.6.4 two first deploys at once could take the same mesh address
	}
	errs := testserver.Parallel(n, width, func(i int) error {
		name := fmt.Sprintf("app-%03d", i)
		id, op, err := l.create(l.projects[i/5], name, app(name+".stress.test"), true)
		if err != nil {
			return err
		}
		l.ids[i] = id
		_, err = l.Follow(op, 5*time.Minute)
		return err
	})
	if len(errs) > 0 {
		return fmt.Errorf("%d of %d services failed, first: %w", len(errs), n, errs[0])
	}
	return nil
}

// page is what the panel asks for when someone opens one.
type page struct {
	name  string
	calls []string
}

func (l *lab) pages() []page {
	id, project := l.ids[0], l.projects[0]
	// Every page has the menu and the search, which need the first three.
	return []page{
		{"overview", []string{"/services", "/projects", "/servers", "/operations?limit=20", "/operations?state=failed", "/servers/local/metrics?range=1h"}},
		{"project page", []string{"/services", "/projects", "/servers", "/projects/" + project}},
		{"service page", []string{"/services", "/projects", "/servers", "/services/" + id, "/services/" + id + "/deployments", "/operations?service=" + id}},
		{"activity page", []string{"/services", "/projects", "/servers", "/operations?limit=50"}},
	}
}

// open makes a page's calls at once, as a browser does, and returns how long
// the slowest took and how much came back.
func (l *lab) open(p page) (time.Duration, int64, error) {
	var mu sync.Mutex
	var size int64
	var first error
	var wg sync.WaitGroup
	began := time.Now()
	for _, c := range p.calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := l.fetch(c)
			mu.Lock()
			defer mu.Unlock()
			size += n
			if err != nil && first == nil {
				first = err
			}
		}()
	}
	wg.Wait()
	return time.Since(began), size, first
}

func (l *lab) fetch(path string) (int64, error) {
	req, err := http.NewRequest("GET", l.URL+"/api/v1"+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+l.Token)
	res, err := l.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	n, err := io.Copy(io.Discard, res.Body)
	if err == nil && res.StatusCode >= 400 {
		err = fmt.Errorf("GET %s: %d", path, res.StatusCode)
	}
	return n, err
}

// measurePages opens every page often, alone and then with readers at once.
func (l *lab) measurePages(r *result, times, readers int) {
	for _, p := range l.pages() {
		var ds []time.Duration
		for range times {
			d, _, err := l.open(p)
			r.check(err)
			ds = append(ds, d)
		}
		r.times(p.name, ds)
	}
	if readers < 2 {
		return
	}
	all := l.pages()
	var mu sync.Mutex
	var ds []time.Duration
	r.check(testserver.Parallel(readers*8, readers, func(i int) error {
		d, _, err := l.open(all[i%len(all)])
		mu.Lock()
		ds = append(ds, d)
		mu.Unlock()
		return err
	})...)
	r.times(fmt.Sprintf("any page, %d readers", readers), ds)
}

// proxied asks the proxy for a host's page.
func (l *lab) proxied(host string) (int, error) {
	req, _ := http.NewRequest("GET", "http://"+l.IP+"/", nil)
	req.Host = host
	res, err := l.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	_, err = io.Copy(io.Discard, res.Body)
	return res.StatusCode, err
}

//go:embed panel.mjs
var panelScript []byte

// runPanel opens the panel in a browser (Playwright and Chromium).
func runPanel(l *lab, r *result) error {
	script := filepath.Join(os.TempDir(), l.Name+"-panel.mjs")
	if err := os.WriteFile(script, panelScript, 0o600); err != nil {
		return err
	}
	defer os.Remove(script)
	cmd := exec.Command("node", script, l.projects[0], "app-000", "3")
	cmd.Env = append(os.Environ(), "PASSIFY_SERVER="+l.URL, "PASSIFY_TOKEN="+l.Token)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("%w: %s", err, testserver.Tail(string(ee.Stderr), 800))
		}
		return err
	}
	var all []struct {
		Name string
		Ms   float64
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return err
	}
	var names []string
	by := map[string][]float64{}
	for _, m := range all {
		if by[m.Name] == nil {
			names = append(names, m.Name)
		}
		by[m.Name] = append(by[m.Name], m.Ms)
	}
	for _, n := range names {
		r.set(n+", ms", middle(by[n]))
	}
	return nil
}
