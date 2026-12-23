package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/spec"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(filepath.Join(dir, "passify.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, dir
}

func project(t *testing.T, st *Store) (Project, string) {
	t.Helper()
	p, err := st.CreateProject(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	return p, p.Environments[0].ID
}

func TestProjectsAndEnvironments(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	p, _ := project(t, st)
	if len(p.Environments) != 1 || p.Environments[0].Name != "production" {
		t.Fatalf("new project %+v", p)
	}
	if _, err := st.CreateProject(ctx, "acme"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate project: %v", err)
	}
	if _, err := st.CreateEnvironment(ctx, p.ID, "staging"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateEnvironment(ctx, p.ID, "staging"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate environment: %v", err)
	}
	byName, err := st.Project(ctx, "acme")
	if err != nil || byName.ID != p.ID || len(byName.Environments) != 2 {
		t.Fatalf("by name %+v %v", byName, err)
	}
	if _, err := st.Project(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := st.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if envs, _ := st.Environments(ctx, p.ID); len(envs) != 0 {
		t.Fatal("environments outlived their project")
	}
}

func TestServiceRevisionsAndSealedSpecs(t *testing.T) {
	st, dir := open(t)
	ctx := context.Background()
	_, envID := project(t, st)
	sp := &spec.Service{Kind: spec.KindApp, Image: "nginx", Env: map[string]string{"API_KEY": "super-secret-value"}}
	s, err := st.CreateService(ctx, envID, "web", "you", sp)
	if err != nil {
		t.Fatal(err)
	}
	if s.Revision != 1 || s.DeployedRevision != 0 || s.Spec.Env["API_KEY"] != "super-secret-value" || s.Project != "acme" {
		t.Fatalf("created %+v", s)
	}
	if _, err := st.CreateService(ctx, envID, "web", "you", sp); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate service: %v", err)
	}

	// Specs are sealed at rest: the raw database never holds the value.
	raw, _ := sql.Open("sqlite", "file:"+filepath.Join(dir, "passify.db")+"?mode=ro")
	defer raw.Close()
	var sealed string
	if err := raw.QueryRow(`SELECT sealed FROM service_specs WHERE service_id=?`, s.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "super-secret") || !strings.HasPrefix(sealed, "pfy1:") {
		t.Fatalf("spec stored in the clear: %s", sealed)
	}

	sp2 := *sp
	sp2.Image = "nginx:1.27"
	s2, err := st.UpdateSpec(ctx, s.ID, 1, "Claude via MCP", &sp2)
	if err != nil || s2.Revision != 2 || s2.Spec.Image != "nginx:1.27" {
		t.Fatalf("update %+v %v", s2, err)
	}
	// Someone editing revision 1 now is told it moved on.
	if _, err := st.UpdateSpec(ctx, s.ID, 1, "you", &sp2); !errors.Is(err, ErrStale) {
		t.Fatalf("stale edit: %v", err)
	}
	if old, err := st.Spec(ctx, s.ID, 1); err != nil || old.Image != "nginx" {
		t.Fatalf("revision 1: %+v %v", old, err)
	}
	revs, _ := st.Revisions(ctx, s.ID)
	if len(revs) != 2 || revs[0].Revision != 2 || revs[0].Actor != "Claude via MCP" {
		t.Fatalf("revisions %+v", revs)
	}

	if all, _ := st.AllDeployed(ctx); len(all) != 0 {
		t.Fatal("undeployed service listed as deployed")
	}
	if err := st.MarkDeployed(ctx, s.ID, 1, "nginx"); err != nil {
		t.Fatal(err)
	}
	if img := st.RevisionImage(ctx, s.ID, 1); img != "nginx" {
		t.Fatalf("revision 1 ran %q", img)
	}
	if revs, _ := st.Revisions(ctx, s.ID); revs[1].Image != "nginx" || revs[0].Image != "" {
		t.Fatalf("revision images %+v", revs)
	}
	all, _ := st.AllDeployed(ctx)
	// Routes follow the deployed revision, not the unapplied edit.
	if len(all) != 1 || all[0].Spec.Image != "nginx" || all[0].LiveImage != "nginx" {
		t.Fatalf("deployed %+v", all)
	}
	if byPath, err := st.ServiceByPath(ctx, "acme", "production", "web"); err != nil || byPath.ID != s.ID {
		t.Fatalf("by path: %v", err)
	}
	if err := st.RenameService(ctx, s.ID, "site"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ServiceByPath(ctx, "acme", "production", "web"); !errors.Is(err, ErrNotFound) {
		t.Fatal("old name still resolves")
	}
	if err := st.DeleteService(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Service(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleted service still there")
	}
}

func TestOperationsIdempotencyAndLogs(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	op := Operation{ID: NewID("op"), ServiceID: "svc_1", Kind: "deploy", State: "running", Actor: "you",
		Steps: []Step{{Name: "Build", State: "running"}}, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	got, created, err := st.InsertOp(ctx, op, "key-1")
	if err != nil || !created {
		t.Fatalf("insert %v %v", created, err)
	}
	// A retry with the same key gets the first operation back.
	retry := op
	retry.ID = NewID("op")
	got, created, err = st.InsertOp(ctx, retry, "key-1")
	if err != nil || created || got.ID != op.ID {
		t.Fatalf("retry %+v %v %v", got, created, err)
	}
	op.State, op.Error, op.FinishedAt = "failed", "boom", time.Now().UTC().Format(time.RFC3339Nano)
	op.Steps[0].State = "failed"
	if err := st.SaveOp(ctx, op); err != nil {
		t.Fatal(err)
	}
	back, err := st.Op(ctx, op.ID)
	if err != nil || back.State != "failed" || back.Steps[0].State != "failed" || back.Error != "boom" {
		t.Fatalf("saved %+v %v", back, err)
	}
	for i := 1; i <= 3; i++ {
		st.AppendLog(ctx, op.ID, i, "line")
	}
	if logs, _ := st.Logs(ctx, op.ID, 1); len(logs) != 2 || logs[0].Seq != 2 {
		t.Fatalf("logs after 1: %+v", logs)
	}
	if ops, _ := st.Ops(ctx, OpFilter{ServiceID: "svc_1"}, 0); len(ops) != 1 {
		t.Fatalf("ops %+v", ops)
	}
	// A failed container's last lines and a dismissal are kept on it.
	if err := st.SetOpOutput(ctx, op.ID, []string{"Invalid environment configuration:", "- PORT: required"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DismissOp(ctx, op.ID, "2026-12-19T03:00:00Z"); err != nil {
		t.Fatal(err)
	}
	back, _ = st.Op(ctx, op.ID)
	if len(back.Output) != 2 || back.Output[1] != "- PORT: required" || back.DismissedAt != "2026-12-19T03:00:00Z" {
		t.Fatalf("output/dismissed %+v", back)
	}
}

func TestInterruptedOperationsFailOnOpen(t *testing.T) {
	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "k"))
	st, err := Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: "op_1", ServiceID: "svc_1", Kind: "deploy", State: "running", Actor: "you", CreatedAt: "2026-12-10T00:00:00Z"}
	st.InsertOp(context.Background(), op, "")
	st.Close()
	st, err = Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	back, _ := st.Op(context.Background(), "op_1")
	if back.State != "failed" || !strings.Contains(back.Error, "daemon restarted") {
		t.Fatalf("after restart %+v", back)
	}
}

func TestEnvVars(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	_, envID := project(t, st)
	ev, err := st.EnvVars(ctx, envID)
	if err != nil || ev.Revision != 0 || len(ev.Vars) != 0 {
		t.Fatalf("empty %+v %v", ev, err)
	}
	if ev, err = st.SetEnvVars(ctx, envID, 0, "you", map[string]string{"A": "1"}); err != nil || ev.Revision != 1 {
		t.Fatalf("set %+v %v", ev, err)
	}
	if _, err := st.SetEnvVars(ctx, envID, 0, "you", map[string]string{"A": "2"}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale set: %v", err)
	}
	if ev, err = st.SetEnvVars(ctx, envID, 1, "you", map[string]string{"A": "2", "B": "3"}); err != nil || ev.Vars["B"] != "3" {
		t.Fatalf("second set %+v %v", ev, err)
	}
}

func TestSettingsSealedAndDeleted(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if _, err := st.Setting(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	st.SetSetting(ctx, "x", []byte("v1"))
	// Long enough that random ciphertext can't contain it by chance (a
	// two-letter value did, about once in a hundred runs).
	st.SetSetting(ctx, "x", []byte("second-value"))
	if v, err := st.Setting(ctx, "x"); err != nil || string(v) != "second-value" {
		t.Fatalf("%q %v", v, err)
	}
	var raw string
	st.db.QueryRow(`SELECT value FROM settings WHERE key='x'`).Scan(&raw)
	if raw == "" || strings.Contains(raw, "second-value") {
		t.Fatal("setting stored in the clear")
	}
	st.SetSetting(ctx, "x", nil)
	if _, err := st.Setting(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatal("nil did not delete")
	}
}

func TestSessions(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	now := time.Now()
	mk := func(hash, who string, exp time.Time) Session {
		s, err := st.CreateSession(ctx, hash, Session{Who: who, Method: "password", TokenFP: "fp", CreatedAt: now, LastSeen: now, ExpiresAt: exp})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a := mk("h1", "a", now.Add(time.Hour))
	b := mk("h2", "b", now.Add(time.Hour))
	mk("h3", "old", now.Add(-time.Minute))
	if got, err := st.SessionByHash(ctx, "h1", now); err != nil || got.ID != a.ID || got.Who != "a" || got.TokenFP != "fp" {
		t.Fatalf("by hash %+v %v", got, err)
	}
	if _, err := st.SessionByHash(ctx, "h3", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired session found")
	}
	later := now.Add(10 * time.Minute)
	st.TouchSession(ctx, b.ID, later)
	list, _ := st.Sessions(ctx, now)
	if len(list) != 2 || list[0].ID != b.ID || !list[0].LastSeen.Equal(later.UTC()) {
		t.Fatalf("list %+v", list)
	}
	if err := st.DeleteSession(ctx, "ses_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if n, _ := st.DeleteSessions(ctx, a.ID); n != 1 {
		t.Fatalf("deleted %d", n)
	}
	if _, err := st.SessionByHash(ctx, "h1", now); err != nil {
		t.Fatal("kept session gone")
	}
}

func TestSnapshotIsConsistentCopy(t *testing.T) {
	st, dir := open(t)
	ctx := context.Background()
	project(t, st)
	snap := filepath.Join(dir, "snap.db")
	if err := st.Snapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if err := st.Snapshot(ctx, snap); err == nil {
		t.Fatal("snapshot overwrote an existing file")
	}
	box, _ := secret.Open(filepath.Join(dir, "master.key"))
	cp, err := Open(snap, box)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	if ps, _ := cp.Projects(ctx); len(ps) != 1 {
		t.Fatalf("snapshot has %d projects", len(ps))
	}
	if err := CheckFile(ctx, filepath.Join(dir, "missing.db")); err == nil {
		t.Fatal("checked a missing file")
	}
}

func TestNewID(t *testing.T) {
	id := NewID("svc")
	if !strings.HasPrefix(id, "svc_") || len(id) != 14 || strings.ContainsAny(id, "01lo") {
		t.Fatalf("id %q", id)
	}
}

func TestProjectsMostRecentFirst(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	a, _ := s.CreateProject(ctx, "alpha")
	time.Sleep(2 * time.Millisecond)
	if _, err := s.CreateProject(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	names := func() string {
		ps, err := s.Projects(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, p := range ps {
			n = append(n, p.Name)
		}
		return strings.Join(n, ",")
	}
	if got := names(); got != "beta,alpha" {
		t.Fatalf("new project first: %s", got)
	}
	time.Sleep(2 * time.Millisecond)
	a, _ = s.Project(ctx, a.ID)
	if _, err := s.CreateService(ctx, a.Environments[0].ID, "web", "t", &spec.Service{Kind: spec.KindApp, Image: "nginx"}); err != nil {
		t.Fatal(err)
	}
	if got := names(); got != "alpha,beta" {
		t.Fatalf("changed project first: %s", got)
	}
}

// A deploy is recorded whole or not at all.
func TestMarkDeployedIsOneStep(t *testing.T) {
	st, _ := open(t)
	_, env := project(t, st)
	s, err := st.CreateService(t.Context(), env, "web", "test", &spec.Service{Kind: spec.KindApp, Image: "nginx"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`CREATE TRIGGER full BEFORE UPDATE OF image ON service_specs BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDeployed(t.Context(), s.ID, 1, "nginx"); err == nil {
		t.Error("no error")
	}
	if s, _ = st.Service(t.Context(), s.ID); s.DeployedRevision != 0 || s.LiveImage != "" {
		t.Errorf("deployed r%d %s", s.DeployedRevision, s.LiveImage)
	}
}
