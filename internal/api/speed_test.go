package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/store"
)

// What makes pages slow is asking Docker: listing the containers of a busy
// server takes 0.15 s, and Docker answers such questions one after another.
// These tests count the questions, so they don't depend on the machine.

// pageCalls are the API calls of the pages people open most.
func pageCalls(service, project string) map[string][]string {
	menu := []string{"/services", "/projects", "/servers"}
	page := func(more ...string) []string { return append(slices.Clone(menu), more...) }
	return map[string][]string{
		"overview": page("/operations?limit=20", "/operations?state=failed"),
		"project":  page("/projects/" + project),
		"service":  page("/services/"+service, "/services/"+service+"/deployments", "/operations?service="+service),
	}
}

// open makes calls at once, as a browser does, for several readers.
func (f *full) open(calls []string, readers int) {
	f.t.Helper()
	var wg sync.WaitGroup
	for range readers {
		for _, c := range calls {
			wg.Go(func() {
				if rec := f.raw("GET", "/api/v1"+c, "tok_full", nil, nil); rec.Code != 200 {
					f.t.Errorf("GET %s: %d %s", c, rec.Code, rec.Body)
				}
			})
		}
	}
	wg.Wait()
}

// asked returns what Docker was asked while fn ran, by question.
func (f *full) asked(fn func()) map[string]int {
	f.docker.mu.Lock()
	from := len(f.docker.calls)
	f.docker.mu.Unlock()
	fn()
	f.docker.mu.Lock()
	defer f.docker.mu.Unlock()
	out := map[string]int{}
	for _, c := range f.docker.calls[from:] {
		out[c]++
	}
	return out
}

func total(m map[string]int) (n int) {
	for _, c := range m {
		n += c
	}
	return n
}

// manyServices adds running services, up to n of them, and returns the first.
func (f *full) manyServices(n int) string {
	f.t.Helper()
	have, err := f.st.Services(f.t.Context(), store.ServiceFilter{})
	if err != nil {
		f.t.Fatal(err)
	}
	if len(have) == 0 {
		f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "shop"}, nil)
	}
	for i := len(have); i < n; i++ {
		f.want(201, "POST", "/api/v1/services", map[string]any{"project": "shop", "name": fmt.Sprintf("app-%02d", i),
			"spec": map[string]any{"kind": "app", "image": "nginx:alpine"}}, nil)
	}
	if have, err = f.st.Services(f.t.Context(), store.ServiceFilter{}); err != nil {
		f.t.Fatal(err)
	}
	var ctrs []map[string]any
	for _, s := range have {
		if err := f.st.MarkDeployed(f.t.Context(), s.ID, s.Revision, "nginx:alpine"); err != nil {
			f.t.Fatal(err)
		}
		ctrs = append(ctrs, map[string]any{"Id": "ctr-" + s.ID, "Names": []string{"/" + s.Name}, "State": "running", "Status": "Up 1 minute (healthy)",
			"Labels": map[string]string{engine.LabelManaged: "true", engine.LabelService: s.ID, engine.LabelRevision: strconv.Itoa(s.Revision)}})
	}
	list, _ := json.Marshal(ctrs)
	f.docker.mu.Lock()
	f.docker.answers["GET /containers/json"] = string(list)
	f.docker.mu.Unlock()
	return have[0].ID
}

func TestPagesAskDockerNoMoreWithMoreServices(t *testing.T) {
	f := fullServer(t)
	id := f.manyServices(3)
	few := map[string]map[string]int{}
	for name, calls := range pageCalls(id, "shop") {
		few[name] = f.asked(func() { f.open(calls, 1) })
	}
	f.manyServices(40)
	for name, calls := range pageCalls(id, "shop") {
		many := f.asked(func() { f.open(calls, 1) })
		if total(many) > total(few[name]) {
			t.Errorf("the %s page asks Docker %d times with 3 services and %d times with 40:\n%v\n%v", name, total(few[name]), total(many), few[name], many)
		}
	}
}

func TestReadersShareTheContainerList(t *testing.T) {
	f := fullServer(t)
	id := f.manyServices(3)
	f.docker.mu.Lock()
	f.docker.slow = func(path string) time.Duration {
		if strings.HasSuffix(path, "/containers/json") {
			return 150 * time.Millisecond
		}
		return 0
	}
	f.docker.mu.Unlock()
	for name, calls := range pageCalls(id, "shop") {
		lists := 0
		for c, n := range f.asked(func() { f.open(calls, 20) }) {
			if strings.Contains(c, "/containers/json") {
				lists += n
			}
		}
		t.Logf("%s: %d lists", name, lists)
		// One under way and the next for those who came later, for each of
		// the few kinds of list a page needs.
		if lists > 8 {
			t.Errorf("20 readers of the %s page have Docker list its containers %d times", name, lists)
		}
	}
}
