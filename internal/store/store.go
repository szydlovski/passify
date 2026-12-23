// Package store keeps Passify's state in one SQLite file.
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"passify/internal/secret"
	"passify/internal/spec"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("already exists")
)

type Store struct {
	db   *sql.DB
	box  *secret.Box
	late *late // what could not be written yet
}

const schema = `
CREATE TABLE IF NOT EXISTS projects (
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS environments (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(project_id, name));
CREATE TABLE IF NOT EXISTS services (
  id TEXT PRIMARY KEY, env_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  name TEXT NOT NULL, kind TEXT NOT NULL,
  revision INTEGER NOT NULL DEFAULT 1, deployed_revision INTEGER NOT NULL DEFAULT 0,
  live_image TEXT NOT NULL DEFAULT '', desired TEXT NOT NULL DEFAULT 'running',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, UNIQUE(env_id, name));
CREATE TABLE IF NOT EXISTS service_specs (
  service_id TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  revision INTEGER NOT NULL, sealed TEXT NOT NULL, actor TEXT NOT NULL, created_at TEXT NOT NULL,
  PRIMARY KEY(service_id, revision));
CREATE TABLE IF NOT EXISTS operations (
  id TEXT PRIMARY KEY, service_id TEXT NOT NULL, kind TEXT NOT NULL, state TEXT NOT NULL,
  steps TEXT NOT NULL DEFAULT '[]', error TEXT NOT NULL DEFAULT '', actor TEXT NOT NULL,
  revision INTEGER NOT NULL DEFAULT 0, idem_key TEXT UNIQUE,
  created_at TEXT NOT NULL, started_at TEXT, finished_at TEXT);
CREATE INDEX IF NOT EXISTS operations_service ON operations(service_id, created_at);
CREATE TABLE IF NOT EXISTS op_logs (
  op_id TEXT NOT NULL, seq INTEGER NOT NULL, ts TEXT NOT NULL, line TEXT NOT NULL,
  PRIMARY KEY(op_id, seq));
CREATE TABLE IF NOT EXISTS env_vars (
  env_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  revision INTEGER NOT NULL, sealed TEXT NOT NULL, actor TEXT NOT NULL, created_at TEXT NOT NULL,
  PRIMARY KEY(env_id, revision));
CREATE TABLE IF NOT EXISTS var_inputs (
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', actor TEXT NOT NULL, created_at TEXT NOT NULL,
  PRIMARY KEY(project_id, name));
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

func Open(path string, box *secret.Box) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer; keeps ordering simple
	copyMetrics, err := migrateMetrics(db)
	if err != nil {
		return nil, fmt.Errorf("migrate metrics: %w", err)
	}
	if _, err := db.Exec(schema + sessionsSchema + oauthSchema + metricsSchema + serversSchema + backupRunsSchema); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := copyMetrics(); err != nil {
		return nil, fmt.Errorf("migrate metrics: %w", err)
	}
	// Additive migrations: ignore "duplicate column" on databases that have them.
	for _, m := range []string{
		`ALTER TABLE operations ADD COLUMN target TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN project_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE oauth_grants ADD COLUMN audience TEXT NOT NULL DEFAULT 'mcp'`,
		`ALTER TABLE environments ADD COLUMN base_env_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE environments ADD COLUMN preview TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE service_specs ADD COLUMN image TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN image TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN output TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN dismissed_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE environments ADD COLUMN stack TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE servers ADD COLUMN mesh_index INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE servers ADD COLUMN control_key TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE servers ADD COLUMN mesh TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE sessions ADD COLUMN role TEXT NOT NULL DEFAULT 'admin'`,
		`ALTER TABLE oauth_grants ADD COLUMN role TEXT NOT NULL DEFAULT 'admin'`,
	} {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	if _, err := db.Exec(meshAddrsSchema); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	// Servers added before the mesh (v0.9) get their mesh index.
	_, _ = db.Exec(`UPDATE servers SET mesh_index = (SELECT COUNT(*) FROM servers s2 WHERE s2.created_at <= servers.created_at)
	                WHERE mesh_index = 0`)
	// Postgres services became databases with engines (v0.3).
	_, _ = db.Exec(`UPDATE services SET kind='database' WHERE kind='postgres'`)
	// Backfill operations recorded before target/project_id existed.
	_, _ = db.Exec(`UPDATE operations SET
		project_id = (SELECT e.project_id FROM services s JOIN environments e ON e.id=s.env_id WHERE s.id=operations.service_id),
		target = (SELECT p.name||'.'||e.name||'.'||s.name FROM services s JOIN environments e ON e.id=s.env_id
		          JOIN projects p ON p.id=e.project_id WHERE s.id=operations.service_id)
		WHERE target='' AND service_id IN (SELECT id FROM services)`)
	// Operations that were running when the daemon died can never finish.
	s := &Store{db: db, box: box, late: newLate()}
	if _, err := db.Exec(`UPDATE operations SET state='failed', error=?, finished_at=?
	                WHERE state IN ('queued','running')`, interrupted, now()); err != nil {
		s.endLater()
	}
	return s, nil
}

// endLater ends the operations that ended with Passify when there is no room
// to write that down yet.
func (s *Store) endLater() {
	ctx := context.Background()
	ids, err := s.db.QueryContext(ctx, `SELECT `+opCols+` FROM operations WHERE state IN ('queued','running')`)
	if err != nil {
		return
	}
	var ops []Operation
	for ids.Next() {
		if o, err := scanOp(ids); err == nil {
			o.State, o.Error, o.FinishedAt = "failed", interrupted, now()
			ops = append(ops, o)
		}
	}
	ids.Close()
	for _, o := range ops {
		_ = s.SaveOp(ctx, o)
	}
}

// interrupted is the error of operations that ended with Passify itself.
const interrupted = "interrupted: daemon restarted"

// InterruptedOps are the last operations of services (not counting cron
// jobs), where Passify ended before they did, or that failed and are of the
// kind retry.
func (s *Store) InterruptedOps(ctx context.Context, retry string) ([]Operation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+opCols+` FROM operations o WHERE (state='failed' AND (error=? OR kind=?) OR id IN (SELECT value FROM json_each(?)))
		AND kind NOT LIKE 'job:%' AND service_id IN (SELECT id FROM services)
		AND NOT EXISTS (SELECT 1 FROM operations n WHERE n.service_id=o.service_id AND n.kind NOT LIKE 'job:%' AND n.created_at>o.created_at)`, interrupted, retry, s.late.opIDs())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Operation
	for rows.Next() {
		o, err := scanOp(rows)
		if err != nil {
			return nil, err
		}
		if o = s.late.op(o); o.State == "failed" && (o.Error == interrupted || o.Kind == retry) {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

func (s *Store) Close() error {
	s.late.close()
	return s.db.Close()
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// NewID returns ids like "svc_k3j9x2m4qa": readable in logs and URLs.
func NewID(prefix string) string {
	const alphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return prefix + "_" + string(b)
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// ---- projects & environments ----

type Project struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	CreatedAt    string        `json:"createdAt"`
	UpdatedAt    string        `json:"updatedAt,omitempty"` // last change, in Projects lists
	Environments []Environment `json:"environments,omitempty"`
}

type Environment struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
	// BaseEnvID is the environment this one was cloned from.
	BaseEnvID string `json:"baseEnvironmentId,omitempty"`
	// Preview is set on a pull request's preview environment.
	Preview *Preview `json:"preview,omitempty"`
	// Stack is set when the environment follows a stack file.
	Stack *Stack `json:"stack,omitempty"`
}

// Stack links an environment to a stack file (passify.json) and records
// the last sync.
type Stack struct {
	// Repo and Branch say where the file lives; Path is its path in the
	// repository (default passify.json). Repo "upload:<id>" is a folder
	// sent with passify up.
	Repo   string `json:"repo"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path,omitempty"`
	// Auto applies the file when a push changes it (default on).
	Auto bool `json:"auto"`
	// The last sync: when, at which commit, and what failed.
	SyncedAt string `json:"syncedAt,omitempty"`
	SHA      string `json:"sha,omitempty"`
	Error    string `json:"error,omitempty"`
	// Managed lists, per service, the fields the file sets: the panel
	// shows them as "from repo".
	Managed map[string][]string `json:"managed,omitempty"`
}

// Preview describes the pull request a preview environment follows.
type Preview struct {
	Repo   string `json:"repo"` // owner/name
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	Branch string `json:"branch"`
	SHA    string `json:"sha,omitempty"`
	URL    string `json:"url,omitempty"` // the pull request on GitHub
	Author string `json:"author,omitempty"`
	// State: deploying, ready, failed, sleeping, waking, removing.
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// MainURL is the address GitHub's "View deployment" opens.
	MainURL      string `json:"mainUrl,omitempty"`
	CommentID    int64  `json:"commentId,omitempty"`
	DeploymentID int64  `json:"deploymentId,omitempty"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
	ExpiresAt    string `json:"expiresAt,omitempty"`
	// Built lists the services built from the pull request's branch; the
	// rest run the base environment's images.
	Built []string `json:"built,omitempty"`
}

const envCols = `id,project_id,name,created_at,base_env_id,preview,stack`

func scanEnv(r interface{ Scan(...any) error }) (Environment, error) {
	var e Environment
	var pv, st string
	if err := r.Scan(&e.ID, &e.ProjectID, &e.Name, &e.CreatedAt, &e.BaseEnvID, &pv, &st); err != nil {
		return e, err
	}
	if st != "" {
		e.Stack = &Stack{}
		if err := json.Unmarshal([]byte(st), e.Stack); err != nil {
			return e, err
		}
	}
	if pv != "" {
		e.Preview = &Preview{}
		if err := json.Unmarshal([]byte(pv), e.Preview); err != nil {
			return e, err
		}
	}
	return e, nil
}

func (s *Store) CreateProject(ctx context.Context, name string) (Project, error) {
	p := Project{ID: NewID("prj"), Name: name, CreatedAt: now()}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO projects(id,name,created_at) VALUES(?,?,?)`, p.ID, p.Name, p.CreatedAt); err != nil {
		if isUnique(err) {
			return p, ErrConflict
		}
		return p, err
	}
	env := Environment{ID: NewID("env"), ProjectID: p.ID, Name: "production", CreatedAt: p.CreatedAt}
	if _, err := tx.Exec(`INSERT INTO environments(id,project_id,name,created_at) VALUES(?,?,?,?)`,
		env.ID, env.ProjectID, env.Name, env.CreatedAt); err != nil {
		return p, err
	}
	p.Environments = []Environment{env}
	return p, tx.Commit()
}

func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	// Most recently changed first: a new project, a service created or
	// edited, or an operation (deploy, restart…) on one of its services.
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.name, p.created_at, MAX(p.created_at,
	  COALESCE((SELECT MAX(sv.updated_at) FROM services sv JOIN environments e ON e.id=sv.env_id WHERE e.project_id=p.id), ''),
	  COALESCE((SELECT MAX(o.created_at) FROM operations o JOIN services sv ON sv.id=o.service_id JOIN environments e ON e.id=sv.env_id WHERE e.project_id=p.id), '')) AS updated
	  FROM projects p ORDER BY updated DESC, p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Environments, err = s.Environments(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Project looks a project up by id or by name.
func (s *Store) Project(ctx context.Context, ref string) (Project, error) {
	var p Project
	err := s.db.QueryRowContext(ctx, `SELECT id,name,created_at FROM projects WHERE id=? OR name=?`, ref, ref).
		Scan(&p.ID, &p.Name, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Environments, err = s.Environments(ctx, p.ID)
	return p, err
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM projects WHERE id=?`, id)
	return err
}

func (s *Store) Environments(ctx context.Context, projectID string) ([]Environment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+envCols+` FROM environments WHERE project_id=? ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Environment
	for rows.Next() {
		e, err := scanEnv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) CreateEnvironment(ctx context.Context, projectID, name string) (Environment, error) {
	return s.CreateEnvironmentFrom(ctx, projectID, name, "", nil)
}

// CreateEnvironmentFrom adds an environment cloned from base, or a preview.
func (s *Store) CreateEnvironmentFrom(ctx context.Context, projectID, name, baseID string, pv *Preview) (Environment, error) {
	e := Environment{ID: NewID("env"), ProjectID: projectID, Name: name, CreatedAt: now(), BaseEnvID: baseID, Preview: pv}
	raw := ""
	if pv != nil {
		b, _ := json.Marshal(pv)
		raw = string(b)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO environments(id,project_id,name,created_at,base_env_id,preview) VALUES(?,?,?,?,?,?)`,
		e.ID, e.ProjectID, e.Name, e.CreatedAt, baseID, raw)
	if isUnique(err) {
		return e, ErrConflict
	}
	return e, err
}

// SetPreview saves a preview environment's pull request state.
func (s *Store) SetPreview(ctx context.Context, envID string, pv *Preview) error {
	raw := ""
	if pv != nil {
		pv.UpdatedAt = now()
		b, _ := json.Marshal(pv)
		raw = string(b)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE environments SET preview=? WHERE id=?`, raw, envID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetStack links an environment to a stack file, records a sync, or
// (nil) unlinks it.
func (s *Store) SetStack(ctx context.Context, envID string, st *Stack) error {
	raw := ""
	if st != nil {
		b, _ := json.Marshal(st)
		raw = string(b)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE environments SET stack=? WHERE id=?`, raw, envID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteEnvironment removes an environment with its services' records and
// shared variables. Containers and volumes are the engine's to remove first.
func (s *Store) DeleteEnvironment(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM environments WHERE id=?`, id)
	return err
}

// Previews lists every preview environment, across projects.
func (s *Store) Previews(ctx context.Context) ([]Environment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+envCols+` FROM environments WHERE preview<>'' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Environment
	for rows.Next() {
		e, err := scanEnv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- services ----

type Service struct {
	ID               string        `json:"id"`
	EnvID            string        `json:"environmentId"`
	ProjectID        string        `json:"projectId"`
	Project          string        `json:"project"`
	Environment      string        `json:"environment"`
	Name             string        `json:"name"`
	Kind             spec.Kind     `json:"kind"`
	Revision         int           `json:"revision"`
	DeployedRevision int           `json:"deployedRevision"`
	LiveImage        string        `json:"liveImage,omitempty"`
	Desired          string        `json:"desired"` // running | stopped
	CreatedAt        string        `json:"createdAt"`
	UpdatedAt        string        `json:"updatedAt"`
	Spec             *spec.Service `json:"spec,omitempty"`
}

const serviceCols = `s.id,s.env_id,e.project_id,p.name,e.name,s.name,s.kind,s.revision,s.deployed_revision,
	s.live_image,s.desired,s.created_at,s.updated_at`
const serviceFrom = ` FROM services s JOIN environments e ON e.id=s.env_id JOIN projects p ON p.id=e.project_id`

func scanService(r interface{ Scan(...any) error }) (Service, error) {
	var v Service
	err := r.Scan(&v.ID, &v.EnvID, &v.ProjectID, &v.Project, &v.Environment, &v.Name, &v.Kind, &v.Revision,
		&v.DeployedRevision, &v.LiveImage, &v.Desired, &v.CreatedAt, &v.UpdatedAt)
	return v, err
}

func (s *Store) CreateService(ctx context.Context, envID, name, actor string, sp *spec.Service) (Service, error) {
	ts := now()
	id := NewID("svc")
	if sp.IsShared() {
		// A shared database's name and login are unique on the shared
		// server, whatever the spec was copied from.
		cp := *sp
		db := *sp.Database
		db.Database = spec.SharedName(name, id)
		db.User = db.Database
		cp.Database = &db
		sp = &cp
	}
	if sp.IsSharedBucket() {
		// So are a shared bucket's name and key.
		cp, b := *sp, *sp.Bucket
		b.Name = spec.SharedBucketName(name, id)
		b.AccessKey, b.SecretKey = "GK"+secret.Hex(12), secret.Hex(32)
		cp.Bucket, sp = &b, &cp
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Service{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO services(id,env_id,name,kind,created_at,updated_at) VALUES(?,?,?,?,?,?)`,
		id, envID, name, sp.Kind, ts, ts); err != nil {
		if isUnique(err) {
			return Service{}, ErrConflict
		}
		return Service{}, err
	}
	if err := s.putSpec(tx, id, 1, actor, sp); err != nil {
		return Service{}, err
	}
	if err := tx.Commit(); err != nil {
		return Service{}, err
	}
	return s.Service(ctx, id)
}

func (s *Store) putSpec(tx *sql.Tx, id string, rev int, actor string, sp *spec.Service) error {
	raw, err := json.Marshal(sp)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO service_specs(service_id,revision,sealed,actor,created_at) VALUES(?,?,?,?,?)`,
		id, rev, s.box.Seal(raw), actor, now())
	return err
}

// UpdateSpec stores sp as a new revision, unless it equals the current one.
// expectRev guards against overwriting someone else's edit (0 = don't check).
func (s *Store) UpdateSpec(ctx context.Context, id string, expectRev int, actor string, sp *spec.Service) (Service, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Service{}, err
	}
	defer tx.Rollback()
	var rev int
	if err := tx.QueryRow(`SELECT revision FROM services WHERE id=?`, id).Scan(&rev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Service{}, ErrNotFound
		}
		return Service{}, err
	}
	if expectRev != 0 && expectRev != rev {
		return Service{}, fmt.Errorf("%w: spec is at revision %d, you edited %d", ErrStale, rev, expectRev)
	}
	if err := s.putSpec(tx, id, rev+1, actor, sp); err != nil {
		return Service{}, err
	}
	if _, err := tx.Exec(`UPDATE services SET revision=?, updated_at=? WHERE id=?`, rev+1, now(), id); err != nil {
		return Service{}, err
	}
	if err := tx.Commit(); err != nil {
		return Service{}, err
	}
	return s.Service(ctx, id)
}

var ErrStale = errors.New("stale revision")

// EditSpec saves what edit makes of a service's newest spec. When somebody
// saves another one meanwhile, edit gets that one, so neither is lost. edit
// must not change the service it is given.
func (s *Store) EditSpec(ctx context.Context, id, actor string, edit func(Service) (*spec.Service, error)) (Service, error) {
	for try := 0; ; try++ {
		cur, err := s.Service(ctx, id)
		if err != nil {
			return cur, err
		}
		sp, err := edit(cur)
		if err != nil {
			return cur, err
		}
		v, err := s.UpdateSpec(ctx, id, cur.Revision, actor, sp)
		if !errors.Is(err, ErrStale) || try == 20 {
			return v, err
		}
	}
}

type planned struct{}

// WithPlanned makes OtherServices answer as if these services were saved
// already: a file that changes several is checked as a whole. One without an
// entry in the database has an ID of the caller's.
func WithPlanned(ctx context.Context, list []Service) context.Context {
	return context.WithValue(ctx, planned{}, list)
}

// OtherServices lists every service with its newest spec but selfID.
func (s *Store) OtherServices(ctx context.Context, selfID string) ([]Service, error) {
	all, err := s.Services(ctx, ServiceFilter{})
	if err != nil {
		return nil, err
	}
	all, err = s.WithSpecs(ctx, all, func(v Service) int { return v.Revision })
	if err != nil {
		return nil, err
	}
	plan, _ := ctx.Value(planned{}).([]Service)
	for _, p := range plan {
		if i := slices.IndexFunc(all, func(v Service) bool { return v.ID == p.ID }); i >= 0 {
			all[i].Spec = p.Spec
		} else {
			all = append(all, p)
		}
	}
	return slices.DeleteFunc(all, func(v Service) bool { return v.ID == selfID || v.Spec == nil }), nil
}

// Service returns a service with its current spec.
// RenameService changes a service's name; ErrConflict when its environment
// has one by that name already.
func (s *Store) RenameService(ctx context.Context, id, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE services SET name=?, updated_at=? WHERE id=?`, name, now(), id)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *Store) Service(ctx context.Context, id string) (Service, error) {
	v, err := scanService(s.db.QueryRowContext(ctx, `SELECT `+serviceCols+serviceFrom+` WHERE s.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	v.Spec, err = s.Spec(ctx, id, v.Revision)
	return v, err
}

// ServiceByPath resolves "project/env/name".
func (s *Store) ServiceByPath(ctx context.Context, project, env, name string) (Service, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT s.id`+serviceFrom+` WHERE p.name=? AND e.name=? AND s.name=?`,
		project, env, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Service{}, ErrNotFound
	}
	if err != nil {
		return Service{}, err
	}
	return s.Service(ctx, id)
}

func (s *Store) Spec(ctx context.Context, id string, rev int) (*spec.Service, error) {
	var sealed string
	err := s.db.QueryRowContext(ctx, `SELECT sealed FROM service_specs WHERE service_id=? AND revision=?`, id, rev).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	raw, err := s.box.Unseal(sealed)
	if err != nil {
		return nil, fmt.Errorf("unseal spec %s@%d: %w", id, rev, err)
	}
	var sp spec.Service
	if err := json.Unmarshal(raw, &sp); err != nil {
		return nil, err
	}
	sp.Upgrade()
	return &sp, nil
}

type Revision struct {
	Revision  int    `json:"revision"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"createdAt"`
	// Image is what the revision ran when it was deployed: a built image,
	// or site:<build> for a static site. Empty if never deployed.
	Image string `json:"image,omitempty"`
	// Instant: the build is still on the server, so rolling back to this
	// revision skips fetching and building. Filled in by the API.
	Instant bool `json:"instant,omitempty"`
}

// RevisionImage is what revision rev ran when deployed, or "".
func (s *Store) RevisionImage(ctx context.Context, id string, rev int) string {
	var img string
	_ = s.db.QueryRowContext(ctx, `SELECT image FROM service_specs WHERE service_id=? AND revision=?`, id, rev).Scan(&img)
	return img
}

func (s *Store) Revisions(ctx context.Context, id string) ([]Revision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT revision,actor,created_at,image FROM service_specs WHERE service_id=? ORDER BY revision DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		if err := rows.Scan(&r.Revision, &r.Actor, &r.CreatedAt, &r.Image); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ServiceFilter narrows Services; empty fields match everything.
type ServiceFilter struct{ ProjectID, EnvID string }

// Services lists services without their specs; use Service for one spec.
func (s *Store) Services(ctx context.Context, f ServiceFilter) ([]Service, error) {
	q := `SELECT ` + serviceCols + serviceFrom + ` WHERE (?='' OR e.project_id=?) AND (?='' OR s.env_id=?) ORDER BY p.name, e.name, s.name`
	rows, err := s.db.QueryContext(ctx, q, f.ProjectID, f.ProjectID, f.EnvID, f.EnvID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		v, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// WithSpecs loads the spec of the revision rev picks for each service of a
// list. A service deleted since the list was read is left out: one that goes
// must not fail what is asked about the others.
func (s *Store) WithSpecs(ctx context.Context, list []Service, rev func(Service) int) ([]Service, error) {
	out := make([]Service, 0, len(list))
	for _, v := range list {
		sp, err := s.Spec(ctx, v.ID, rev(v))
		if errors.Is(err, ErrNotFound) {
			if _, gone := s.Service(ctx, v.ID); errors.Is(gone, ErrNotFound) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		v.Spec = sp
		out = append(out, v)
	}
	return out, nil
}

// AllDeployed returns every service with its deployed spec, which is what
// the proxy routes must reflect (not unapplied edits).
func (s *Store) AllDeployed(ctx context.Context) ([]Service, error) {
	all, err := s.Services(ctx, ServiceFilter{})
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(v Service) bool { return v.DeployedRevision == 0 })
	return s.WithSpecs(ctx, all, func(v Service) int { return v.DeployedRevision })
}

func (s *Store) MarkDeployed(ctx context.Context, id string, rev int, image string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE services SET deployed_revision=?, live_image=?, desired='running', updated_at=? WHERE id=?`,
		rev, image, now(), id); err != nil {
		return err
	}
	if image != "" {
		// Remember what each revision ran, for instant rollbacks.
		if _, err := tx.ExecContext(ctx, `UPDATE service_specs SET image=? WHERE service_id=? AND revision=?`, image, id, rev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) SetDesired(ctx context.Context, id, desired string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE services SET desired=?, updated_at=? WHERE id=?`, desired, now(), id)
	return err
}

func (s *Store) DeleteService(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM services WHERE id=?`, id)
	return err
}

// ---- operations ----

type Step struct {
	Name     string `json:"name"`
	State    string `json:"state"` // pending, running, done, failed, skipped
	Started  string `json:"startedAt,omitempty"`
	Finished string `json:"finishedAt,omitempty"`
}

type Operation struct {
	ID        string `json:"id"`
	ServiceID string `json:"serviceId"`
	ProjectID string `json:"projectId"`
	Target    string `json:"target"` // "project.environment.service", kept after deletes
	Kind      string `json:"kind"`
	State     string `json:"state"` // queued, running, succeeded, failed
	Steps     []Step `json:"steps"`
	Error     string `json:"error,omitempty"`
	Actor     string `json:"actor"`
	Revision  int    `json:"revision,omitempty"`
	// Image is what a successful deploy put live: a built image, a pulled
	// one, or site:<build> for a static site.
	Image string `json:"image,omitempty"`
	// Output is the last lines a failed deploy's new container printed
	// before Passify removed it: usually why it didn't start.
	Output []string `json:"output,omitempty"`
	// DismissedAt is set when someone has seen the failure, so it stops
	// asking for attention.
	DismissedAt string `json:"dismissedAt,omitempty"`
	CreatedAt   string `json:"createdAt"`
	StartedAt   string `json:"startedAt,omitempty"`
	FinishedAt  string `json:"finishedAt,omitempty"`
}

const opCols = `id,service_id,project_id,target,kind,state,steps,error,actor,revision,image,output,dismissed_at,created_at,COALESCE(started_at,''),COALESCE(finished_at,'')`

func scanOp(r interface{ Scan(...any) error }) (Operation, error) {
	var o Operation
	var steps, output string
	err := r.Scan(&o.ID, &o.ServiceID, &o.ProjectID, &o.Target, &o.Kind, &o.State, &steps, &o.Error, &o.Actor, &o.Revision, &o.Image, &output, &o.DismissedAt, &o.CreatedAt, &o.StartedAt, &o.FinishedAt)
	if err == nil {
		err = json.Unmarshal([]byte(steps), &o.Steps)
	}
	if err == nil && output != "" {
		_ = json.Unmarshal([]byte(output), &o.Output)
	}
	return o, err
}

// InsertOp records a new operation. If idemKey was used before, the earlier
// operation is returned instead, so retried requests never act twice.
func (s *Store) InsertOp(ctx context.Context, o Operation, idemKey string) (Operation, bool, error) {
	if idemKey != "" {
		prev, err := scanOp(s.db.QueryRowContext(ctx, `SELECT `+opCols+` FROM operations WHERE idem_key=?`, idemKey))
		if err == nil {
			return s.late.op(prev), false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return o, false, err
		}
	}
	steps, _ := json.Marshal(o.Steps)
	var key any
	if idemKey != "" {
		key = idemKey
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO operations(id,service_id,project_id,target,kind,state,steps,actor,revision,idem_key,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, o.ID, o.ServiceID, o.ProjectID, o.Target, o.Kind, o.State, string(steps), o.Actor, o.Revision, key, o.CreatedAt)
	return o, true, err
}

// SaveOp writes how far an operation is. That it ended is kept, and written
// later, when it can't be written now.
func (s *Store) SaveOp(ctx context.Context, o Operation) error {
	steps, _ := json.Marshal(o.Steps)
	var keep func()
	if o.FinishedAt != "" {
		o.Steps = append([]Step(nil), o.Steps...)
		keep = func() { s.late.ops[o.ID] = o }
	}
	return s.late.save(ctx, opKey(o.ID), func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, `UPDATE operations SET state=?, steps=?, error=?, started_at=NULLIF(?,''), finished_at=NULLIF(?,'') WHERE id=?`,
			o.State, string(steps), o.Error, o.StartedAt, o.FinishedAt, o.ID)
		return err
	}, keep)
}

// SetOpImage records what a deploy put live.
func (s *Store) SetOpImage(ctx context.Context, id, image string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE operations SET image=? WHERE id=?`, image, id)
	return err
}

// SetOpOutput keeps what a failed container printed on its operation.
func (s *Store) SetOpOutput(ctx context.Context, id string, lines []string) error {
	b, _ := json.Marshal(lines)
	_, err := s.db.ExecContext(ctx, `UPDATE operations SET output=? WHERE id=?`, string(b), id)
	return err
}

// DismissOp marks a finished operation as seen.
func (s *Store) DismissOp(ctx context.Context, id, at string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE operations SET dismissed_at=? WHERE id=?`, at, id)
	return err
}

// Deployments are a service's successful deploys, newest first, with
// what each put live: the history a rollback picks from.
func (s *Store) Deployments(ctx context.Context, serviceID string, limit int) ([]Operation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+opCols+` FROM operations
		WHERE service_id=? AND (state='succeeded' OR id IN (SELECT value FROM json_each(?))) AND image<>'' ORDER BY created_at DESC LIMIT ?`, serviceID, s.late.opIDs(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Operation{}
	for rows.Next() {
		o, err := scanOp(rows)
		if err != nil {
			return nil, err
		}
		if o = s.late.op(o); o.State == "succeeded" {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

func (s *Store) OpByIdemKey(ctx context.Context, key string) (Operation, error) {
	o, err := scanOp(s.db.QueryRowContext(ctx, `SELECT `+opCols+` FROM operations WHERE idem_key=?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	return s.late.op(o), err
}

func (s *Store) Op(ctx context.Context, id string) (Operation, error) {
	o, err := scanOp(s.db.QueryRowContext(ctx, `SELECT `+opCols+` FROM operations WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	return s.late.op(o), err
}

// OpFilter narrows Ops; empty fields match everything.
// OpFilter narrows Ops; Offset skips that many of the newest matches (paging).
type OpFilter struct {
	ServiceID, ProjectID string
	Offset               int
	// Job lists one cron job's runs ("*" for every job's). Without it,
	// job runs are left out: they would bury everything else.
	Job string
	// State keeps only operations in that state ("failed", "running", …).
	State string
}

// PruneJobRuns keeps the newest keep runs of a cron job and their logs.
func (s *Store) PruneJobRuns(ctx context.Context, serviceID, job string, keep int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM op_logs WHERE op_id IN (
		SELECT id FROM operations WHERE service_id=? AND kind=? AND state NOT IN ('queued','running')
		ORDER BY created_at DESC LIMIT -1 OFFSET ?)`, serviceID, "job:"+job, keep)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM operations WHERE id IN (
		SELECT id FROM operations WHERE service_id=? AND kind=? AND state NOT IN ('queued','running')
		ORDER BY created_at DESC LIMIT -1 OFFSET ?)`, serviceID, "job:"+job, keep)
	return err
}

func (s *Store) Ops(ctx context.Context, f OpFilter, limit int) ([]Operation, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+opCols+` FROM operations
		WHERE (?='' OR service_id=?) AND (?='' OR project_id=?)
		AND (CASE ? WHEN '' THEN kind NOT LIKE 'job:%' WHEN '*' THEN kind LIKE 'job:%' ELSE kind=? END)
		AND (?='' OR state=? OR id IN (SELECT value FROM json_each(?)))
		ORDER BY created_at DESC LIMIT ? OFFSET ?`,
		f.ServiceID, f.ServiceID, f.ProjectID, f.ProjectID, f.Job, "job:"+f.Job, f.State, f.State, s.late.opIDs(), limit, max(f.Offset, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Operation{}
	for rows.Next() {
		o, err := scanOp(rows)
		if err != nil {
			return nil, err
		}
		if o = s.late.op(o); f.State == "" || o.State == f.State {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

type LogLine struct {
	Seq  int    `json:"seq"`
	TS   string `json:"ts"`
	Line string `json:"line"`
}

func (s *Store) AppendLog(ctx context.Context, opID string, seq int, line string) (LogLine, error) {
	l := LogLine{Seq: seq, TS: now(), Line: line}
	_, err := s.db.ExecContext(ctx, `INSERT INTO op_logs(op_id,seq,ts,line) VALUES(?,?,?,?)`, opID, seq, l.TS, line)
	return l, err
}

func (s *Store) Logs(ctx context.Context, opID string, after int) ([]LogLine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq,ts,line FROM op_logs WHERE op_id=? AND seq>? ORDER BY seq`, opID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogLine{}
	for rows.Next() {
		var l LogLine
		if err := rows.Scan(&l.Seq, &l.TS, &l.Line); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Secret settings, sealed like specs (GitHub App keys and the like).

func (s *Store) Setting(ctx context.Context, key string) ([]byte, error) {
	s.late.mu.Lock()
	kept, ok := s.late.settings[key]
	s.late.mu.Unlock()
	if ok {
		return bytes.Clone(kept), nil
	}
	var sealed string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.box.Unseal(sealed)
}

func (s *Store) SetSetting(ctx context.Context, key string, value []byte) error {
	return s.late.save(ctx, settingKey(key), func(ctx context.Context) error { return s.setSetting(ctx, key, value) }, nil)
}

func (s *Store) setSetting(ctx context.Context, key string, value []byte) error {
	if value == nil {
		_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, key)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, s.box.Seal(value))
	return err
}

// Snapshot writes a consistent copy of the database to path (which must
// not exist) while the daemon keeps running, and checks the copy opens.
func (s *Store) Snapshot(ctx context.Context, path string) error {
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	return CheckFile(ctx, path)
}

// CheckFile runs SQLite's integrity check on the database at path.
func CheckFile(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return fmt.Errorf("check %s: %w", path, err)
	}
	if res != "ok" {
		return fmt.Errorf("check %s: %s", path, res)
	}
	return nil
}

// DB is the database handle, for packages that keep tables of their own
// (traffic analytics).
func (s *Store) DB() *sql.DB { return s.db }
