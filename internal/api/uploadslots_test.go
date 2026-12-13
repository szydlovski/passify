package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
	"passify/internal/store"
)

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestUploadURLDeploysFolder(t *testing.T) {
	s, p := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	s.runner = ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	prod := p.Environments[0]
	for _, e := range p.Environments {
		if e.Name == "production" {
			prod = e
		}
	}
	site, err := s.st.CreateService(ctx, prod.ID, "site", "t", &spec.Service{Kind: spec.KindStatic, AutoDeploy: true,
		Git:    &spec.Git{Repo: "acme/web", Branch: "dev", WatchPaths: []string{"site/**"}},
		Build:  &spec.Build{Builder: "railpack", Context: "site"},
		Static: &spec.Static{Output: "dist"}, Domains: []spec.Domain{{Host: "www.example.com", Port: 80}}})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)

	post := func(path, auth, body string) (int, map[string]any) {
		req, _ := http.NewRequest("POST", hs.URL+path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	put := func(u string, body []byte) (int, map[string]any) {
		req, _ := http.NewRequest("PUT", u, bytes.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	// Asking for a URL needs the API token.
	if code, _ := post("/api/v1/services/shop.production.site/upload-url", "", `{}`); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	// Databases and images have nothing to upload.
	if code, _ := post("/api/v1/services/shop.production.web/upload-url", "tok_123", `{"output":"."}`); code != 422 {
		t.Fatalf("output on an app: %d", code)
	}
	code, slot := post("/api/v1/services/shop.production.site/upload-url", "tok_123", `{"output":"."}`)
	if code != 201 {
		t.Fatalf("upload-url: %d %v", code, slot)
	}
	u := slot["url"].(string)
	if !strings.HasPrefix(u, hs.URL+"/api/v1/uploads/up_") || !strings.Contains(slot["command"].(string), "curl -fsS -T - '"+u+"'") {
		t.Fatalf("slot %v", slot)
	}

	// A broken archive doesn't use the URL up.
	if code, out := put(u, []byte("not a tarball")); code != 400 {
		t.Fatalf("bad archive: %d %v", code, out)
	}
	code, out := put(u, tarGz(t, map[string]string{"index.html": "<h1>hi</h1>", "docs/index.html": "docs"}))
	if code != 202 || out["operation"] == "" {
		t.Fatalf("upload: %d %v", code, out)
	}
	v, _ := s.loadService(ctx, site.ID)
	id, ok := engine.UploadID(v.Spec.Git.Repo)
	if !ok || id != out["upload"] || v.Spec.AutoDeploy || len(v.Spec.Git.WatchPaths) > 0 || (v.Spec.Build.Context != "" && v.Spec.Build.Context != ".") ||
		v.Spec.Static.Output != "." || v.Spec.Domains[0].Host != "www.example.com" || v.Spec.Build.Builder != "railpack" {
		t.Fatalf("spec after upload %+v %+v %+v", v.Spec, v.Spec.Git, v.Spec.Build)
	}
	op, err := s.st.Op(ctx, out["operation"].(string))
	if err != nil || op.ServiceID != site.ID || op.Actor == "" {
		t.Fatalf("op %+v %v", op, err)
	}

	// Single use.
	if code, _ := put(u, tarGz(t, map[string]string{"index.html": "again"})); code != 404 {
		t.Fatalf("second upload: %d", code)
	}
	// Let the deploy (which fails here: no Docker) finish before cleanup.
	for i := 0; i < 100; i++ {
		if op, _ = s.st.Op(ctx, op.ID); op.State != "queued" && op.State != "running" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A service created with upload has no source until the folder arrives.
func TestCreateServiceForUpload(t *testing.T) {
	s, _ := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	s.runner = ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	code, out := call(t, s, func(s *Server) handler { return s.createService }, "POST", "/",
		`{"project":"shop","name":"hello","spec":{"kind":"static","domains":[{"host":"hello.example.com"}]},"deploy":true,"upload":{"output":"."}}`, nil)
	if code != 201 || out["operation"] != nil {
		t.Fatalf("create: %d %v", code, out)
	}
	up, _ := out["upload"].(map[string]any)
	if up == nil || !strings.Contains(up["url"].(string), "/api/v1/uploads/up_") {
		t.Fatalf("upload %v", out["upload"])
	}
	v, _ := s.loadService(ctx, "shop.production.hello")
	if v.Spec.Git == nil || v.Spec.Git.Repo != engine.UploadWaiting {
		t.Fatalf("source %+v", v.Spec.Git)
	}
	req := httptest.NewRequest("POST", "/", nil)
	if _, err := s.startDeploy(req, v, v.Revision, "deploy"); err == nil || !strings.Contains(err.Error(), "waits for an upload") {
		t.Fatalf("deploy before upload: %v", err)
	}
	// An image app with upload keeps its image; upload only fills a missing source.
	code, out = call(t, s, func(s *Server) handler { return s.createService }, "POST", "/",
		`{"project":"shop","name":"img","spec":{"kind":"app","image":"nginx:1"},"upload":true}`, nil)
	if code != 201 {
		t.Fatalf("image app: %d %v", code, out)
	}
	if v, _ := s.loadService(ctx, "shop.production.img"); v.Spec.Git != nil || v.Spec.Image != "nginx:1" {
		t.Fatalf("image app spec %+v", v.Spec)
	}
}

func TestUploadSlotExpires(t *testing.T) {
	var ss slotStore
	tok := ss.add(&uploadSlot{ServiceID: "svc_1", Expires: time.Now().Add(-time.Second)})
	if _, _, err := ss.take(tok); err == nil {
		t.Fatal("expired slot taken")
	}
	tok = ss.add(&uploadSlot{ServiceID: "svc_1", Expires: time.Now().Add(time.Minute)})
	_, done, err := ss.take(tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ss.take(tok); err == nil {
		t.Fatal("busy slot taken twice")
	}
	done(false)
	if _, done, err = ss.take(tok); err != nil {
		t.Fatal("freed slot not usable again")
	}
	done(true)
	if _, _, err := ss.take(tok); err == nil {
		t.Fatal("used slot taken again")
	}
}

// TestUploadURLChecksTheFileLockOnArrival: a URL made before the
// environment followed a passify.json can't change the service after: the
// lock is checked when the archive arrives too, within the 15 minutes.
func TestUploadURLChecksTheFileLockOnArrival(t *testing.T) {
	s, _ := varsServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng = eng
	s.runner = ops.NewRunner(s.st, s.hub, log)
	ctx := context.Background()
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	req, _ := http.NewRequest("POST", hs.URL+"/api/v1/services/shop.production.web/upload-url", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer tok_123")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var slot map[string]any
	_ = json.NewDecoder(res.Body).Decode(&slot)
	res.Body.Close()
	if res.StatusCode != 201 {
		t.Fatalf("upload-url: %d %v", res.StatusCode, slot)
	}
	// The environment starts following a file.
	_, env, _ := s.environment(ctx, "shop", "production")
	if _, err := s.st.PatchEnvVars(ctx, env.ID, "t", map[string]string{"STRIPE_KEY": "sk_test"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetStack(ctx, env.ID, &store.Stack{Repo: "acme/shop", Branch: "main", Auto: true,
		SyncedAt: "2026-12-13T08:00:00Z", Managed: map[string][]string{"web": {"image"}}}); err != nil {
		t.Fatal(err)
	}
	put, _ := http.NewRequest("PUT", slot["url"].(string), bytes.NewReader(tarGz(t, map[string]string{"Dockerfile": "FROM busybox"})))
	res, err = http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("an upload URL from before the file changed a file-managed service: %d %s", res.StatusCode, body)
	}
	v, _ := s.loadService(ctx, "shop.production.web")
	if v.Spec.Git != nil || v.Spec.Image != "nginx" {
		t.Fatalf("spec changed: %+v", v.Spec)
	}
	for i := 0; i < 100 && s.runner.Busy(v.ID) != ""; i++ {
		time.Sleep(50 * time.Millisecond)
	}
}
