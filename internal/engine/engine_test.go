package engine

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"passify/internal/mesh"
	"passify/internal/proxy"
	"passify/internal/secret"
	"passify/internal/spec"
	"passify/internal/store"
)

// testEngine is an engine without Docker: enough for everything that only
// touches the store and the data directory.
func testEngine(t *testing.T, cfg Config) (*Engine, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if cfg.DataDir == "" {
		cfg.DataDir = dir
	}
	e := &Engine{cfg: cfg, st: st, caddy: proxy.New(proxy.Config{}), log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		shared: &shared{live: map[string]string{}, placed: map[string]string{}, views: map[string]*Engine{}, stacks: map[string]map[string]string{}}}
	e.main = e
	return e, st
}

func TestPanelReachable(t *testing.T) {
	cases := []struct {
		listen, proxyListen string
		ok                  bool
		port                string
	}{
		{"127.0.0.1:7171", "", false, "7171"},
		{"localhost:7171", "", false, "7171"},
		{"[::1]:7171", "", false, "7171"},
		{"127.0.0.1:7171", "172.17.0.1:7171", true, "7171"},
		{"127.0.0.1:7171", "172.17.0.1:7272", true, "7272"},
		{"0.0.0.0:7171", "", true, "7171"},
		{"10.0.0.5:7171", "", true, "7171"},
		{"nonsense", "", false, ""},
	}
	for _, c := range cases {
		e := &Engine{cfg: Config{Listen: c.listen, ProxyListen: c.proxyListen}}
		if err := e.PanelReachable(); (err == nil) != c.ok {
			t.Errorf("%s + %q: reachable=%v (%v)", c.listen, c.proxyListen, err == nil, err)
		}
		if c.ok && e.proxyUpstreamPort() != c.port {
			t.Errorf("%s + %q: upstream port %s, want %s", c.listen, c.proxyListen, e.proxyUpstreamPort(), c.port)
		}
	}
}

func TestPanelRouteUsesProxyListener(t *testing.T) {
	e, st := testEngine(t, Config{Listen: "127.0.0.1:7171", ProxyListen: "172.17.0.1:7171"})
	ctx := context.Background()
	if _, ok := e.panelRoute(ctx); ok {
		t.Fatal("route without a panel domain")
	}
	if err := st.SetSetting(ctx, keyPanelHost, []byte("panel.example.com")); err != nil {
		t.Fatal(err)
	}
	r, ok := e.panelRoute(ctx)
	if !ok || r.Upstream != "host.docker.internal:7171" || !r.TLS || r.Host != "panel.example.com" {
		t.Fatalf("route %+v %v", r, ok)
	}
	// Without the proxy listener a loopback-only panel has no route.
	e.cfg.ProxyListen = ""
	if _, ok := e.panelRoute(ctx); ok {
		t.Fatal("route to an unreachable panel")
	}
}

func TestImagesToRemove(t *testing.T) {
	im := func(tag string, created int64) builtImage {
		repo, _, _ := strings.Cut(tag, ":")
		return builtImage{Tag: tag, Repo: repo, Created: created}
	}
	images := []builtImage{
		im("passify/a:r1", 1), im("passify/a:r2", 2), im("passify/a:r3", 3), im("passify/a:r4", 4), im("passify/a:r5", 5),
		im("passify/gone:r1", 1), im("passify/gone:r2", 2),
		im("passify/b:r1", 1),
	}
	inUse := map[string]bool{"passify/a:r1": true, "passify/gone:r2": true}
	owned := map[string]bool{"passify/a": true, "passify/b": true}
	var got []string
	for _, r := range imagesToRemove(images, inUse, owned, 2) {
		got = append(got, r.Tag)
	}
	// a: keeps r5, r4 (newest) and r1 (running); gone: keeps only what runs.
	want := "passify/a:r2,passify/a:r3,passify/gone:r1"
	if strings.Join(got, ",") != want {
		t.Fatalf("removing %v, want %s", got, want)
	}
}

// An image shipped to another server has two names here: they count as one
// and go together.
func TestImagesToRemoveShipped(t *testing.T) {
	var images []builtImage
	for r := 1; r <= 5; r++ {
		tag := fmt.Sprintf("passify/a:r%d", r)
		images = append(images, builtImage{Tag: tag, Repo: "passify/a", Created: int64(r)},
			builtImage{Tag: mesh.Registry + "/" + tag, Repo: "passify/a", Created: int64(r)})
	}
	var got []string
	for _, r := range imagesToRemove(images, map[string]bool{mesh.Registry + "/passify/a:r5": true}, map[string]bool{"passify/a": true}, 2) {
		got = append(got, strings.TrimPrefix(r.Tag, mesh.Registry+"/"))
	}
	sort.Strings(got)
	if want := "passify/a:r1,passify/a:r1,passify/a:r2,passify/a:r2"; strings.Join(got, ",") != want {
		t.Errorf("removing %v, want %s", got, want)
	}
}

func TestTagsToForget(t *testing.T) {
	got := tagsToForget(map[string][]string{"passify/a": {"r1", "r2"}, "passify/gone": {"r1"}, "other/x": {"v1"}},
		map[string]bool{"passify/a:r2": true})
	if want := "passify/a/_manifests/tags/r1,passify/gone/_manifests/tags/r1"; strings.Join(got, ",") != want {
		t.Errorf("forgetting %v, want %s", got, want)
	}
}

func TestResolveEnvReferences(t *testing.T) {
	e, st := testEngine(t, Config{})
	ctx := context.Background()
	p, err := st.CreateProject(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := st.Environments(ctx, p.ID)
	envID := envs[0].ID
	db := &spec.Service{Kind: spec.KindPostgres, Postgres: &spec.DB{Version: "17", Password: "p@ss/word",
		Databases: []spec.Database{{Name: "crm", User: "crm", Password: "c"}}}}
	db.Normalize("db")
	if _, err := st.CreateService(ctx, envID, "db", "test", db); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateService(ctx, envID, "web", "test", &spec.Service{Kind: spec.KindApp, Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetEnvVars(ctx, envID, 0, "test", map[string]string{"ISSUER": "https://id.example", "DB": "${{db.url}}"}); err != nil {
		t.Fatal(err)
	}
	out, err := e.ResolveEnv(ctx, envID, map[string]string{
		"DATABASE_URL": "${{db.url}}",
		"CRM_URL":      "${{ db.crm.url }}",
		"CRM_USER":     "${{db.crm.user}}",
		"WEB":          "http://${{web.host}}:80",
		"ISSUER":       "${{env.ISSUER}}/oidc",
		"VIA_SHARED":   "${{env.DB}}",
		"PLAIN":        "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"DATABASE_URL": "postgres://postgres:p%40ss%2Fword@db:5432/db",
		"CRM_URL":      "postgres://crm:c@db:5432/crm",
		"CRM_USER":     "crm",
		"WEB":          "http://web:80",
		"ISSUER":       "https://id.example/oidc",
		"VIA_SHARED":   "postgres://postgres:p%40ss%2Fword@db:5432/db",
		"PLAIN":        "x",
	}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %q, want %q", k, out[k], v)
		}
	}
	// Every broken reference is reported at once.
	_, err = e.ResolveEnv(ctx, envID, map[string]string{"A": "${{nope.url}}", "B": "${{web.url}}", "C": "${{env.MISSING}}", "D": "${{db.other.url}}"})
	if err == nil {
		t.Fatal("broken references resolved")
	}
	for _, k := range []string{"A:", "B:", "C:", "D:"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("error does not mention %s: %v", k, err)
		}
	}
	refs, err := e.Refs(ctx, envID, map[string]string{"X": "${{db.password}} ${{nope.host}}"})
	if err != nil || len(refs) != 2 || !refs[0].OK || refs[1].OK {
		t.Fatalf("refs %+v %v", refs, err)
	}
	for _, r := range refs {
		if strings.Contains(r.Err, "p@ss") {
			t.Fatal("ref listing leaks a value")
		}
	}
}

func TestWriteAndPruneFiles(t *testing.T) {
	e, _ := testEngine(t, Config{})
	s := store.Service{ID: "svc_1"}
	for rev := 1; rev <= 4; rev++ {
		files, err := e.writeFiles(s, &spec.Service{Files: []spec.File{
			{Target: "/etc/app/app.conf", Content: "rev"},
			{Target: "/run/secret", Content: "s", Mode: "0400"},
		}}, rev)
		if err != nil || len(files) != 2 {
			t.Fatalf("rev %d: %v", rev, err)
		}
		if b, _ := os.ReadFile(files[0].host); string(b) != "rev" || filepath.Base(files[0].host) != "00-app.conf" {
			t.Fatalf("file %s", files[0].host)
		}
		if st, _ := os.Stat(files[1].host); st.Mode().Perm() != 0o400 {
			t.Fatalf("mode %v", st.Mode())
		}
	}
	if _, err := e.writeFiles(s, &spec.Service{Files: []spec.File{{Target: "/x", Content: "", Mode: "rw"}}}, 9); err == nil {
		t.Fatal("bad mode accepted")
	}
	e.pruneFiles("svc_1", 4)
	ents, _ := os.ReadDir(filepath.Join(e.cfg.DataDir, "files", "svc_1"))
	var names []string
	for _, d := range ents {
		names = append(names, d.Name())
	}
	// The deployed revision and the one before stay, for a quick hand-back.
	if strings.Join(names, ",") != "r3,r4,r9" {
		t.Fatalf("left %v", names)
	}
	e.removeFiles("svc_1")
	if _, err := os.Stat(filepath.Join(e.cfg.DataDir, "files", "svc_1")); err == nil {
		t.Fatal("files survived removal")
	}
}

func TestSmallHelpers(t *testing.T) {
	s := store.Service{Project: "Pipe Ville", Environment: "dev", Name: "crm_api"}
	if got := imageRepo(s); got != "passify/pipe-ville-dev-crm-api" {
		t.Errorf("imageRepo %q", got)
	}
	for _, ok := range []string{"app", "crm_db", "A1", "x-y"} {
		if !ValidPGName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "1abc", "a b", "a;drop", `a"b`, strings.Repeat("a", 64)} {
		if ValidPGName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if !pgNotReady("psql: error: the database system is starting up") || pgNotReady("permission denied") {
		t.Error("pgNotReady")
	}
	if !hasHostGateway(&container.HostConfig{ExtraHosts: []string{"host.docker.internal:host-gateway"}}) || hasHostGateway(nil) {
		t.Error("hasHostGateway")
	}
	if isLoopback("0.0.0.0:1") || !isLoopback("127.0.0.2:1") {
		t.Error("isLoopback")
	}
}
