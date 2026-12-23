package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/spec"
)

// OAuth grants: only hashes are stored, expired tokens don't open
// anything, a refresh token works once, and revoking either token ends the
// grant.
func TestOAuthGrantLifecycle(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	now := time.Now().UTC()

	c, err := st.CreateOAuthClient(ctx, OAuthClient{Name: "Claude", RedirectURIs: []string{"https://claude.ai/cb"}})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := st.PendingOAuthClients(ctx); n != 1 {
		t.Fatalf("pending = %d, want 1", n)
	}
	got, err := st.OAuthClient(ctx, c.ID)
	if err != nil || got.Name != "Claude" || len(got.RedirectURIs) != 1 {
		t.Fatalf("client = %+v, %v", got, err)
	}
	if _, err := st.OAuthClient(ctx, "app_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing client: %v", err)
	}

	g, err := st.CreateOAuthGrant(ctx, OAuthGrant{ClientID: c.ID, Who: "kamil", CreatedAt: now, LastUsed: now,
		AccessExpires: now.Add(time.Hour), ExpiresAt: now.Add(30 * 24 * time.Hour)}, "acc1", "ref1")
	if err != nil {
		t.Fatal(err)
	}
	if g.Audience != "mcp" {
		t.Fatalf("default audience = %q, want mcp (never the full API by default)", g.Audience)
	}
	if n, _ := st.PendingOAuthClients(ctx); n != 0 {
		t.Fatalf("approved client still pending: %d", n)
	}

	if a, err := st.GrantByAccess(ctx, "acc1", now); err != nil || a.ID != g.ID || a.ClientName != "Claude" {
		t.Fatalf("by access = %+v, %v", a, err)
	}
	if _, err := st.GrantByAccess(ctx, "acc1", now.Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired access token still works: %v", err)
	}
	if _, err := st.GrantByAccess(ctx, "ref1", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("a refresh token works as an access token")
	}
	if _, err := st.GrantByRefresh(ctx, "ref1", now.Add(31*24*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired refresh token still works: %v", err)
	}

	// Two refreshes racing with the same token: exactly one wins.
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = st.RotateOAuthGrant(ctx, g.ID, "ref1", "acc-"+string(rune('a'+i)), now.Add(time.Hour), "ref-"+string(rune('a'+i)), now.Add(24*time.Hour))
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d refreshes won with one token, want 1", wins)
	}
	if _, err := st.GrantByAccess(ctx, "acc1", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("old access token survives rotation")
	}
	if _, err := st.GrantByRefresh(ctx, "ref1", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("old refresh token survives rotation")
	}

	list, err := st.OAuthGrants(ctx, now)
	if err != nil || len(list) != 1 {
		t.Fatalf("grants = %v, %v", list, err)
	}
	cur := list[0]
	if err := st.TouchOAuthGrant(ctx, cur.ID, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Revoking by either token (RFC 7009) ends the grant.
	var refresh string
	if err := st.db.QueryRow(`SELECT refresh_hash FROM oauth_grants WHERE id=?`, g.ID).Scan(&refresh); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOAuthGrantByToken(ctx, refresh); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.OAuthGrants(ctx, now); len(list) != 0 {
		t.Fatalf("revoked grant still listed: %v", list)
	}
	if err := st.DeleteOAuthGrant(ctx, g.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestOAuthExpiredGrantsAndStaleRegistrationsAreDropped(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	now := time.Now().UTC()

	old, _ := st.CreateOAuthClient(ctx, OAuthClient{Name: "old", CreatedAt: now.Add(-48 * time.Hour)})
	kept, _ := st.CreateOAuthClient(ctx, OAuthClient{Name: "approved", CreatedAt: now.Add(-48 * time.Hour)})
	if _, err := st.CreateOAuthGrant(ctx, OAuthGrant{ClientID: kept.ID, ExpiresAt: now.Add(-time.Second), AccessExpires: now}, "a", "r"); err != nil {
		t.Fatal(err)
	}
	// A new registration sweeps unapproved ones older than a day.
	if _, err := st.CreateOAuthClient(ctx, OAuthClient{Name: "new"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OAuthClient(ctx, old.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("unapproved registration older than a day was kept")
	}
	if _, err := st.OAuthClient(ctx, kept.ID); err != nil {
		t.Fatal("approved client was swept")
	}
	if list, _ := st.OAuthGrants(ctx, now); len(list) != 0 {
		t.Fatalf("expired grant listed: %v", list)
	}
}

func TestRemoteServers(t *testing.T) {
	st, dir := open(t)
	ctx := context.Background()

	a, err := st.CreateServer(ctx, "a", "hash-a")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := st.CreateServer(ctx, "b", "hash-b")
	if a.MeshIndex != 1 || b.MeshIndex != 2 {
		t.Fatalf("mesh indexes %d %d, want 1 2 (0 is the main server)", a.MeshIndex, b.MeshIndex)
	}
	if _, err := st.CreateServer(ctx, "a", "hash-x"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := st.CreateServer(ctx, "x", "hash-a"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate token: %v", err)
	}
	// A freed index is reused before new ones.
	if err := st.DeleteServer(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := st.CreateServer(ctx, "c", "hash-c")
	if c.MeshIndex != 1 {
		t.Fatalf("index after delete = %d, want 1", c.MeshIndex)
	}
	if err := st.DeleteServer(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}

	// The control key is sealed at rest and opened on read.
	if err := st.SetServerControlKey(ctx, b.ID, "control-key-plain"); err != nil {
		t.Fatal(err)
	}
	got, err := st.ServerByToken(ctx, "hash-b")
	if err != nil || got.ID != b.ID || got.ControlKey != "control-key-plain" {
		t.Fatalf("by token = %+v, %v", got, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "passify.db"))
	wal, _ := os.ReadFile(filepath.Join(dir, "passify.db-wal"))
	if strings.Contains(string(raw)+string(wal), "control-key-plain") {
		t.Fatal("control key stored in plain text")
	}
	if _, err := st.ServerByToken(ctx, "hash-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}

	m := MeshSettings{ListenPort: 51821, Endpoint4: "203.0.113.5:40000", NoIPv6: true}
	if err := st.SetServerMesh(ctx, b.ID, m); err != nil {
		t.Fatal(err)
	}
	if err := st.SetServerMesh(ctx, "srv_nope", m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mesh of unknown server: %v", err)
	}
	if _, err := st.RenameServer(ctx, b.ID, "c"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto a taken name: %v", err)
	}
	if _, err := st.RenameServer(ctx, b.ID, "bee"); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchServer(ctx, b.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, err = st.ServerByName(ctx, "bee")
	if err != nil || got.Mesh != m || got.LastSeen.IsZero() || string(got.Info) != "{}" {
		t.Fatalf("by name = %+v, %v", got, err)
	}
	all, _ := st.RemoteServers(ctx)
	if len(all) != 2 || all[0].Name != "bee" || all[1].Name != "c" {
		t.Fatalf("servers = %+v", all)
	}
}

func TestMeshAddrs(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if err := st.SetMeshAddr(ctx, MeshAddr{ServiceID: "svc_a", Addr: "10.209.0.10"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeshAddr(ctx, MeshAddr{ServiceID: "svc_b", Addr: "10.209.0.10"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("two services on one address: %v", err)
	}
	// Moving a service replaces its address.
	if err := st.SetMeshAddr(ctx, MeshAddr{ServiceID: "svc_a", Server: "srv_1", Addr: "10.209.1.10", Ports: []int{80, 5432}}); err != nil {
		t.Fatal(err)
	}
	all, _ := st.MeshAddrs(ctx)
	if len(all) != 1 || all[0].Addr != "10.209.1.10" || all[0].Server != "srv_1" || len(all[0].Ports) != 2 {
		t.Fatalf("addrs = %+v", all)
	}
	_ = st.DeleteMeshAddr(ctx, "svc_a")
	if all, _ := st.MeshAddrs(ctx); len(all) != 0 {
		t.Fatalf("addrs after delete = %+v", all)
	}
}

func TestInputsAndPatchedVariables(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	p, envID := project(t, st)

	if err := st.SetInput(ctx, p.ID, "STRIPE_KEY", "Stripe dashboard", "kamil"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetInput(ctx, p.ID, "STRIPE_KEY", "Stripe → API keys", "someone"); err != nil {
		t.Fatal(err)
	}
	in, _ := st.Inputs(ctx, p.ID)
	if len(in) != 1 || in["STRIPE_KEY"].Description != "Stripe → API keys" || in["STRIPE_KEY"].Actor != "kamil" {
		t.Fatalf("inputs = %+v", in)
	}

	if _, err := st.SetEnvVars(ctx, envID, 0, "kamil", map[string]string{"A": "1", "B": "2"}); err != nil {
		t.Fatal(err)
	}
	v, err := st.PatchEnvVars(ctx, envID, "kamil", map[string]string{"C": "3", "A": "one"}, []string{"B"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Revision != 2 || len(v.Vars) != 2 || v.Vars["A"] != "one" || v.Vars["C"] != "3" {
		t.Fatalf("patched = %+v", v)
	}
	// Deleting the declaration leaves values alone.
	_ = st.DeleteInput(ctx, p.ID, "STRIPE_KEY")
	if in, _ := st.Inputs(ctx, p.ID); len(in) != 0 {
		t.Fatalf("inputs after delete = %+v", in)
	}

	h, err := st.EnvVarHistory(ctx, envID, 1)
	if err != nil || len(h) != 1 || h[0].Revision != 2 || h[0].Previous["B"] != "2" {
		t.Fatalf("history = %+v, %v", h, err)
	}
	if h, _ := st.EnvVarHistory(ctx, envID, 10); len(h) != 2 || len(h[1].Previous) != 0 {
		t.Fatalf("full history = %+v", h)
	}
	x1, x2, y := st.Fingerprint("x"), st.Fingerprint("x"), st.Fingerprint("y")
	if x1 != x2 || x1 == y || strings.Contains(st.Fingerprint("secret"), "secret") {
		t.Fatal("fingerprints don't compare values without showing them")
	}
}

func TestEnvironmentStateAndDelete(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	p, envID := project(t, st)

	pr, err := st.CreateEnvironmentFrom(ctx, p.ID, "pr-7", envID, &Preview{Repo: "acme/app", Number: 7, Branch: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPreview(ctx, pr.ID, &Preview{Repo: "acme/app", Number: 7, Branch: "feat", State: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStack(ctx, pr.ID, &Stack{Repo: "acme/app", Path: "passify.json"}); err != nil {
		t.Fatal(err)
	}
	e, err := st.Environment(ctx, pr.ID)
	if err != nil || e.BaseEnvID != envID || e.Preview == nil || e.Preview.State != "ready" || e.Preview.UpdatedAt == "" || e.Stack == nil {
		t.Fatalf("env = %+v, %v", e, err)
	}
	if pv, _ := st.Previews(ctx); len(pv) != 1 || pv[0].ID != pr.ID {
		t.Fatalf("previews = %+v", pv)
	}
	if err := st.SetPreview(ctx, "env_nope", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("preview of unknown env: %v", err)
	}
	if err := st.SetStack(ctx, "env_nope", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stack of unknown env: %v", err)
	}
	if err := st.SetStack(ctx, pr.ID, nil); err != nil {
		t.Fatal(err)
	}
	if e, _ := st.Environment(ctx, pr.ID); e.Stack != nil {
		t.Fatal("stack not unlinked")
	}

	// Deleting an environment takes its services and variables with it.
	if _, err := st.CreateService(ctx, pr.ID, "web", "you", &spec.Service{Kind: spec.KindApp, Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetEnvVars(ctx, pr.ID, 0, "you", map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteEnvironment(ctx, pr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Environment(ctx, pr.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted env: %v", err)
	}
	for _, table := range []string{"services", "env_vars"} {
		var n int
		_ = st.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE env_id=?`, pr.ID).Scan(&n)
		if n != 0 {
			t.Fatalf("%d %s rows left after deleting the environment", n, table)
		}
	}
}

func TestMetricsPerServer(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	t0 := time.Unix(1_700_000_000, 0)
	for i := range 4 {
		_ = st.SaveMetric(ctx, "local", 15, t0.Add(time.Duration(i)*15*time.Second), []byte(`{"i":`+string(rune('0'+i))+`}`))
	}
	_ = st.SaveMetric(ctx, "srv_1", 15, t0, []byte(`{"other":1}`))
	_ = st.SaveMetric(ctx, "local", 300, t0, []byte(`{"avg":1}`))
	// Saving the same instant again replaces the sample.
	_ = st.SaveMetric(ctx, "local", 15, t0, []byte(`{"i":0,"again":true}`))

	got, err := st.Metrics(ctx, "local", 15, t0, t0.Add(30*time.Second))
	if err != nil || len(got) != 3 || !strings.Contains(string(got[0]), "again") || string(got[2]) != `{"i":2}` {
		t.Fatalf("metrics = %s, %v", got, err)
	}
	if err := st.PruneMetrics(ctx, 15, t0.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Metrics(ctx, "local", 15, t0, t0.Add(time.Hour)); len(got) != 2 {
		t.Fatalf("after prune: %s", got)
	}
	if got, _ := st.Metrics(ctx, "local", 300, t0, t0); len(got) != 1 {
		t.Fatal("prune of one resolution touched another")
	}
}

// A v0.3 database (metrics without a server column) opens and keeps its
// samples as the local server's.
func TestMetricsMigrateFromV03(t *testing.T) {
	st, dir := open(t)
	st.Close()
	path := filepath.Join(dir, "passify.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE metrics`,
		`CREATE TABLE metrics (res INTEGER NOT NULL, ts INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(res, ts))`,
		`INSERT INTO metrics VALUES (15, 1700000000, '{"old":true}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	st2, err := Open(path, st.box)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	got, err := st2.Metrics(context.Background(), "local", 15, time.Unix(0, 0), time.Unix(1_800_000_000, 0))
	if err != nil || len(got) != 1 || !json.Valid(got[0]) || !strings.Contains(string(got[0]), "old") {
		t.Fatalf("migrated metrics = %s, %v", got, err)
	}
}

func TestRenameServerKeepsSpecs(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	_, envID := project(t, st)
	srv, err := st.CreateServer(ctx, "node2", "hash-n")
	if err != nil {
		t.Fatal(err)
	}
	web, err := st.CreateService(ctx, envID, "web", "you", &spec.Service{Kind: spec.KindApp, Image: "nginx", Server: "node2", Env: map[string]string{"K": "v"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateSpec(ctx, web.ID, 1, "you", &spec.Service{Kind: spec.KindApp, Image: "nginx:2", Server: "node2"}); err != nil {
		t.Fatal(err)
	}
	other, _ := st.CreateService(ctx, envID, "api", "you", &spec.Service{Kind: spec.KindApp, Image: "nginx", Server: "node22"})
	n, err := st.RenameServer(ctx, srv.ID, "edge")
	if err != nil || n != 1 {
		t.Fatalf("renamed %d, %v", n, err)
	}
	for rev := 1; rev <= 2; rev++ {
		sp, err := st.Spec(ctx, web.ID, rev)
		if err != nil || sp.Server != "edge" {
			t.Fatalf("r%d: %+v %v", rev, sp, err)
		}
	}
	if sp, _ := st.Spec(ctx, web.ID, 1); sp.Env["K"] != "v" {
		t.Error("the rest of the spec changed")
	}
	if sp, _ := st.Spec(ctx, other.ID, 1); sp.Server != "node22" {
		t.Errorf("another server's name changed: %s", sp.Server)
	}
	if _, err := st.RenameServer(ctx, "srv_nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
}

// A service deleted while a list is being put together is left out of it. One
// whose spec is missing though it still exists is an error, not an absence.
func TestWithSpecsLeavesOutTheDeleted(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	p, err := st.CreateProject(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "web"} {
		if _, err := st.CreateService(ctx, p.Environments[0].ID, name, "you", &spec.Service{Kind: spec.KindApp, Image: "nginx"}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.Services(ctx, ServiceFilter{})
	if err != nil || len(list) != 2 {
		t.Fatalf("%d services, %v", len(list), err)
	}
	if err := st.DeleteService(ctx, list[0].ID); err != nil {
		t.Fatal(err)
	}
	latest := func(v Service) int { return v.Revision }
	got, err := st.WithSpecs(ctx, list, latest)
	if err != nil || len(got) != 1 || got[0].Name != "web" || got[0].Spec == nil {
		t.Errorf("got %+v, %v; want web alone", got, err)
	}
	if _, err := st.WithSpecs(ctx, list, func(Service) int { return 7 }); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing spec of a service that exists: %v", err)
	}
}
