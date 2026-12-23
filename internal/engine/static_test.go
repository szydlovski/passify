package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"passify/internal/spec"
)

func TestResolveBuilder(t *testing.T) {
	dir := t.TempDir()
	b := &spec.Build{Dockerfile: "Dockerfile", Context: "."}
	if got := resolveBuilder(dir, b); got != spec.BuilderRailpack {
		t.Fatalf("no Dockerfile: %s", got)
	}
	os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	if got := resolveBuilder(dir, b); got != spec.BuilderDockerfile {
		t.Fatalf("with Dockerfile: %s", got)
	}
	b.Builder = spec.BuilderRailpack
	if got := resolveBuilder(dir, b); got != spec.BuilderRailpack {
		t.Fatalf("explicit railpack: %s", got)
	}
}

func TestBuildEnv(t *testing.T) {
	sp := &spec.Service{Env: map[string]string{"A": "1", "PATH": "/x", "MULTI": "a\nb"},
		Build: &spec.Build{Args: map[string]string{"B": "2"}, Secrets: map[string]string{"A": "secret"}}}
	env := buildEnv(sp, map[string]string{"RAILPACK_SPA_OUTPUT_DIR": "dist"})
	if env["A"] != "secret" || env["B"] != "2" || env["RAILPACK_SPA_OUTPUT_DIR"] != "dist" {
		t.Fatalf("env %v", env)
	}
	if _, ok := env["PATH"]; ok {
		t.Fatal("PATH would break the build's tools")
	}
	f := string(envFile(env))
	if !strings.Contains(f, "MULTI=1\n") || strings.Contains(f, "a\nb") || !strings.Contains(f, "A=secret\n") {
		t.Fatalf("env file %q", f)
	}
	if secretsHash(env) == secretsHash(map[string]string{"A": "other"}) {
		t.Fatal("hash must change with values")
	}
}

func TestRailpackInfo(t *testing.T) {
	plain := railpackInfo{DetectedProviders: []string{"staticfile"}, Metadata: map[string]string{"staticOutputDir": "/app"}}
	vite := railpackInfo{DetectedProviders: []string{"node"}, Metadata: map[string]string{"staticOutputDir": "/app/dist"}}
	if !plain.OnlyFiles() || vite.OnlyFiles() || vite.StaticDir() != "/app/dist" {
		t.Fatal("staticfile only needs its files copied; vite needs a build")
	}
}

func tarOf(t *testing.T, entries map[string]string, links ...string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "dist/", Typeflag: tar.TypeDir, Mode: 0o755})
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(entries[n]))})
		tw.Write([]byte(entries[n]))
	}
	for _, l := range links {
		tw.WriteHeader(&tar.Header{Name: l, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	}
	tw.Close()
	return &buf
}

func TestUntarStrip(t *testing.T) {
	dst := t.TempDir()
	buf := tarOf(t, map[string]string{
		"dist/index.html":        "<h1>hi</h1>",
		"dist/assets/app.js":     "js",
		"dist/../../escape.txt":  "no",
		"other/../../escape.txt": "no",
	}, "dist/passwd")
	if err := untarStrip(buf, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "index.html")); string(b) != "<h1>hi</h1>" {
		t.Fatalf("index.html: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dst, "assets", "app.js")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "passwd")); err == nil {
		t.Fatal("links must not be extracted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dst), "escape.txt")); err == nil {
		t.Fatal("extracted outside the destination")
	}
}

func TestCopyTreeSkipsGit(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(src, ".git", "objects"), 0o755)
	os.WriteFile(filepath.Join(src, ".git", "config"), []byte("token"), 0o644)
	os.MkdirAll(filepath.Join(src, "css"), 0o755)
	os.WriteFile(filepath.Join(src, "index.html"), []byte("hi"), 0o644)
	os.WriteFile(filepath.Join(src, "css", "a.css"), []byte("a"), 0o644)
	os.Symlink("/etc/passwd", filepath.Join(src, "passwd"))
	if err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	n, size := countFiles(dst)
	if n != 2 || size != 3 {
		t.Fatalf("copied %d files, %d bytes", n, size)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); err == nil {
		t.Fatal(".git must not be published")
	}
	if err := copyTree(filepath.Join(src, "dist"), dst); err == nil {
		t.Fatal("a missing output directory must fail")
	}
}

func TestSitesPruneAndRoute(t *testing.T) {
	e, st := testEngine(t, Config{})
	ctx := context.Background()
	p, _ := st.CreateProject(ctx, "acme")
	envs, _ := st.Environments(ctx, p.ID)
	env := envs[0]
	sp := &spec.Service{Kind: spec.KindStatic, Git: &spec.Git{Repo: "acme/site"},
		Static: &spec.Static{Headers: map[string]string{"X-A": "1"}}, Domains: []spec.Domain{{Host: "acme.test"}}}
	sp.Normalize("site")
	if err := sp.Validate(); err != nil {
		t.Fatal(err)
	}
	s, err := st.CreateService(ctx, env.ID, "site", "test", sp)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	for i := 1; i <= 8; i++ {
		b := "r" + string(rune('0'+i)) + "-abc"
		d := e.siteDir(s.ID, b)
		os.MkdirAll(filepath.Join(d, "root"), 0o755)
		os.WriteFile(filepath.Join(d, "site.json"), []byte(`{"spa":true,"assetsDir":"assets"}`), 0o644)
		os.Chtimes(d, base.Add(time.Duration(i)*time.Minute), base.Add(time.Duration(i)*time.Minute))
	}
	e.pruneSites(nil, s.ID, "r1-abc")
	got := e.SiteBuilds(s.ID)
	want := []string{"r8-abc", "r7-abc", "r6-abc", "r5-abc", "r4-abc", "r1-abc"}
	if !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}

	if err := st.MarkDeployed(ctx, s.ID, 1, SitePrefix+"r7-abc"); err != nil {
		t.Fatal(err)
	}
	if !e.SiteExists(s.ID, SitePrefix+"r7-abc") || e.SiteExists(s.ID, SitePrefix+"r2-abc") || e.SiteExists(s.ID, "passify/x:1") {
		t.Fatal("SiteExists")
	}
	routes, err := e.Routes(ctx)
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes %+v %v", routes, err)
	}
	r := routes[0]
	if r.Static == nil || r.Static.Root != SitesMount+"/"+s.ID+"/r7-abc/root" || r.Static.AssetsDir != "assets" || r.Static.Headers["X-A"] != "1" {
		t.Fatalf("static route %+v", r.Static)
	}
	// Railpack detected a single-page app (site.json spa:true), but the
	// fallback is off until the spec asks for it: unknown paths get a 404.
	if r.Static.SPA {
		t.Fatal("SPA fallback must be off by default, whatever Railpack detected")
	}
	for _, c := range []struct {
		spa  *bool
		want bool
	}{{ptr(true), true}, {ptr(false), false}, {nil, false}} {
		sp.Static.SPA = c.spa
		v, err := st.UpdateSpec(ctx, s.ID, 0, "test", sp)
		if err != nil {
			t.Fatal(err)
		}
		st.MarkDeployed(ctx, s.ID, v.Revision, SitePrefix+"r7-abc")
		routes, _ = e.Routes(ctx)
		if routes[0].Static.SPA != c.want {
			t.Fatalf("spa %v: fallback %v, want %v", c.spa, routes[0].Static.SPA, c.want)
		}
	}
}

func TestReuseSteps(t *testing.T) {
	app := &spec.Service{Kind: spec.KindApp, Git: &spec.Git{Repo: "a/b"}}
	if got := ReuseSteps(app); !slices.Equal(got, []string{"Start new container", "Health check", "Switch traffic", "Retire old container"}) {
		t.Fatalf("app %v", got)
	}
	site := &spec.Service{Kind: spec.KindStatic, Git: &spec.Git{Repo: "a/b"}}
	if got := ReuseSteps(site); !slices.Equal(got, []string{"Switch traffic"}) {
		t.Fatalf("static %v", got)
	}
}

func TestHashedEnv(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "x", "VITE_API": "y", "RAILPACK_NODE_VERSION": "22", "TOKEN": "s"}
	app := &spec.Service{Kind: spec.KindApp, Build: &spec.Build{Secrets: map[string]string{"TOKEN": "s"}}}
	h := hashedEnv(app, env)
	if v, ok := h["DATABASE_URL"]; !ok || v != "" || h["VITE_API"] != "y" || h["RAILPACK_NODE_VERSION"] != "22" || h["TOKEN"] != "s" {
		t.Fatalf("app hash covers %v", h)
	}
	if len(hashedEnv(&spec.Service{Kind: spec.KindStatic}, env)) != 4 {
		t.Fatal("a site rebuilds on any variable")
	}
}

func TestSiteServerSpec(t *testing.T) {
	sp := &spec.Service{Kind: spec.KindStatic, Server: "edge", Domains: []spec.Domain{{Host: "a.test", Paths: []string{"/docs"}}}}
	app := siteServerSpec(sp, "passify/x:site-r1")
	if app.Kind != spec.KindApp || app.Server != "edge" || app.Domains[0].Port != SiteServerPort || app.Domains[0].Paths[0] != "/docs" {
		t.Errorf("got %+v", app)
	}
	if sp.Domains[0].Port != 0 {
		t.Error("the site's own spec changed")
	}
}

func ptr[T any](v T) *T { return &v }
