package mesh

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeDocker serves HTTP on a unix socket and records what reached it.
func fakeDocker(t *testing.T) (string, chan *http.Request) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan *http.Request, 16)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r
		_, _ = io.WriteString(w, `{"ok":true}`)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock, got
}

func TestDockerProxyStripsTheControlKey(t *testing.T) {
	sock, got := fakeDocker(t)
	ts := httptest.NewServer(DockerProxy(sock))
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1.47/containers/json?all=1", nil)
	req.Header.Set("Authorization", "Bearer pfc_secret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	r := <-got
	if r.Header.Get("Authorization") != "" {
		t.Error("the control key reached Docker")
	}
	if r.Host != "docker" || r.URL.Path != "/v1.47/containers/json" || r.URL.RawQuery != "all=1" {
		t.Errorf("Docker saw host %q path %q query %q", r.Host, r.URL.Path, r.URL.RawQuery)
	}
}

func TestControlNeedsTheKeyAndServesConcurrently(t *testing.T) {
	sock, got := fakeDocker(t)
	t.Setenv("DOCKER_HOST", "unix://"+sock)
	var applied []string
	c := &Control{Key: func() string { return "pfc_k" }, Apply: func(addrs []string, _ []Relay) error {
		applied = addrs
		if len(addrs) == 0 {
			return errors.New("nothing")
		}
		return nil
	}}
	ts := httptest.NewServer(c)
	defer ts.Close()
	do := func(method, path, key, body string) int {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for _, key := range []string{"", "pfc_wrong"} {
		if code := do("GET", "/v1.47/info", key, ""); code != 401 {
			t.Errorf("key %q: %d, want 401", key, code)
		}
	}
	if code := do("GET", "/passify/ping", "pfc_k", ""); code != 204 {
		t.Errorf("ping: %d", code)
	}
	if code := do("PUT", "/passify/state", "pfc_k", `{"addrs":["10.209.1.5"]}`); code != 204 || len(applied) != 1 {
		t.Errorf("state: %d %v", code, applied)
	}
	if code := do("POST", "/passify/state", "pfc_k", `{}`); code != 400 {
		t.Errorf("state with POST: %d, want 400", code)
	}
	// The Docker proxy is built once, even when the first calls race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code := do("GET", "/v1.47/info", "pfc_k", ""); code != 200 {
				t.Errorf("docker call: %d", code)
			}
		}()
	}
	wg.Wait()
	if len(got) != 8 {
		t.Errorf("%d calls reached Docker, want 8", len(got))
	}
}

func TestRegistryFrontAndForward(t *testing.T) {
	var seen []*http.Request
	var mu sync.Mutex
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"host": r.Host})
	}))
	defer reg.Close()
	old := Registry
	Registry = strings.TrimPrefix(reg.URL, "http://")
	defer func() { Registry = old }()

	front := httptest.NewServer(RegistryFront(func(k string) bool { return k == "pfc_k" }))
	defer front.Close()
	// The agent side: every call carries the key.
	fwd := httptest.NewServer(RegistryForward(strings.TrimPrefix(front.URL, "http://"), func() string { return "pfc_k" }))
	defer fwd.Close()

	res, err := http.Get(fwd.URL + "/v2/passify/app/manifests/latest")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("pull through the forwarder: %d", res.StatusCode)
	}
	mu.Lock()
	last := seen[len(seen)-1]
	mu.Unlock()
	if last.Header.Get("Authorization") != "" {
		t.Error("the control key reached the registry")
	}
	// Pushes are refused at the front, and so is a missing key.
	req, _ := http.NewRequest(http.MethodPut, fwd.URL+"/v2/passify/app/manifests/latest", nil)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 405 {
		t.Fatalf("push: %v %v", res.StatusCode, err)
	}
	if res, err := http.Get(front.URL + "/v2/"); err != nil || res.StatusCode != 401 {
		t.Fatalf("no key: %v %v", res.StatusCode, err)
	}
}
