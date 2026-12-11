package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"passify/internal/backup"
	"passify/internal/engine"
	"passify/internal/ops"
	"passify/internal/spec"
)

// Backups: the data directory and every Postgres database, nightly, kept on
// the server and copied to S3-compatible storage. See internal/backup.

type s3View struct {
	Endpoint    string `json:"endpoint"`
	Region      string `json:"region"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix"`
	AccessKeyID string `json:"accessKeyId"`
	HasSecret   bool   `json:"hasSecret"`
}

type backupsView struct {
	Enabled   bool           `json:"enabled"`
	Hour      int            `json:"hour"`
	KeepLocal int            `json:"keepLocal"`
	KeepDays  int            `json:"keepDays"`
	S3        *s3View        `json:"s3,omitempty"`
	Running   string         `json:"running,omitempty"`
	Runs      []backup.Run   `json:"runs"`
	Warning   string         `json:"warning,omitempty"`
	Postgres  []pgBackupInfo `json:"postgres"`
}

type pgBackupInfo struct {
	ServiceID string   `json:"serviceId"`
	Service   string   `json:"service"`
	Databases []string `json:"databases"`
}

func (s *Server) backupsOff() error {
	if s.backups == nil {
		return errf(503, "backups_unavailable", "", "backups are not available on this server")
	}
	return nil
}

func (s *Server) getBackups(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	cfg, err := s.backups.Config(r.Context())
	if err != nil {
		return err
	}
	runs, err := s.backups.Runs(r.Context())
	if err != nil {
		return err
	}
	v := backupsView{Enabled: cfg.Enabled, Hour: cfg.Hour, KeepLocal: cfg.KeepLocal, KeepDays: cfg.KeepDays,
		Running: s.backups.Running(), Runs: runs, Postgres: []pgBackupInfo{}}
	if cfg.S3 != nil {
		v.S3 = &s3View{Endpoint: cfg.S3.Endpoint, Region: cfg.S3.Region, Bucket: cfg.S3.Bucket, Prefix: cfg.S3.Prefix,
			AccessKeyID: cfg.S3.AccessKeyID, HasSecret: cfg.S3.SecretAccessKey != ""}
	}
	switch {
	case !cfg.Enabled:
		v.Warning = "nightly backups are off"
	case cfg.S3 == nil:
		v.Warning = "backups stay on this server only; add an S3 destination so they survive losing it"
	}
	if svcs, err := s.st.AllDeployed(r.Context()); err == nil {
		for _, sv := range svcs {
			if sv.Kind != spec.KindPostgres || sv.Spec == nil || sv.Spec.Postgres == nil {
				continue
			}
			p := pgBackupInfo{ServiceID: sv.ID, Service: target(sv), Databases: []string{sv.Spec.Postgres.Database}}
			for _, d := range sv.Spec.Postgres.Databases {
				p.Databases = append(p.Databases, d.Name)
			}
			v.Postgres = append(v.Postgres, p)
		}
	}
	writeJSON(w, 200, v)
	return nil
}

type backupConfigReq struct {
	Enabled   bool             `json:"enabled"`
	Hour      int              `json:"hour"`
	KeepLocal int              `json:"keepLocal"`
	KeepDays  int              `json:"keepDays"`
	S3        *backup.S3Config `json:"s3"`
}

// putBackupConfig: PUT /api/v1/backups/config. "s3": null removes the
// destination; a blank secretAccessKey keeps the stored one.
func (s *Server) putBackupConfig(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req backupConfigReq
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if req.Hour < 0 || req.Hour > 23 {
		return errf(400, "invalid", "", "hour must be 0–23")
	}
	_, err := s.backups.SetConfig(r.Context(), backup.Config{Enabled: req.Enabled, Hour: req.Hour, KeepLocal: req.KeepLocal, KeepDays: req.KeepDays, S3: req.S3})
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("backup settings saved", "by", actor(r), "offsite", req.S3 != nil)
	return s.getBackups(w, r)
}

// testBackupS3 uploads, lists and deletes a small file:
// POST /api/v1/backups/test-s3 {s3 config}; a blank secret uses the stored one.
func (s *Server) testBackupS3(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var c backup.S3Config
	if err := readJSON(r, &c); err != nil {
		return err
	}
	if c.SecretAccessKey == "" {
		if cfg, err := s.backups.Config(r.Context()); err == nil && cfg.S3 != nil && cfg.S3.AccessKeyID == strings.TrimSpace(c.AccessKeyID) {
			c.SecretAccessKey = cfg.S3.SecretAccessKey
		}
	}
	c.Prefix = strings.TrimLeft(strings.TrimSpace(c.Prefix), "/")
	if c.Prefix != "" && !strings.HasSuffix(c.Prefix, "/") {
		c.Prefix += "/"
	}
	if err := s.backups.TestS3(r.Context(), c); err != nil {
		return errf(400, "s3_failed", "check the endpoint, bucket, region and that the key may write to the bucket", "%s", err)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	return nil
}

// runBackup starts a backup now: POST /api/v1/backups/run
func (s *Server) runBackup(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	run, err := s.backups.Start(actor(r))
	if errors.Is(err, backup.ErrBusy) {
		return errf(409, "busy", "wait for it to finish", "a backup is already running")
	}
	if err != nil {
		return err
	}
	s.notify("backups")
	writeJSON(w, 202, run)
	return nil
}

// backupKey shows the key backups are encrypted with:
// GET /api/v1/backups/key. Without it, backups can't be read.
func (s *Server) backupKey(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	s.log.Info("backup key viewed", "by", actor(r), "ip", s.clientIP(r))
	writeJSON(w, 200, map[string]string{"backupKey": s.backups.Key()})
	return nil
}

var runIDRe = regexp.MustCompile(`^\d{8}-\d{6}$`)

// downloadBackup serves one encrypted backup file from this server:
// GET /api/v1/backups/runs/{run}/files/{file}
func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	run, file := r.PathValue("run"), r.PathValue("file")
	if !runIDRe.MatchString(run) || file != filepath.Base(file) || !strings.HasSuffix(file, ".pfyb") {
		return errf(404, "not_found", "", "no such backup file")
	}
	p := filepath.Join(s.backups.Dir(), run, file)
	if _, err := os.Stat(p); err != nil {
		return errf(404, "not_found", "it may only be in S3 now", "%s/%s is not on this server", run, file)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="passify-`+run+`-`+file+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, p)
	return nil
}

// restoreBackup loads a database dump into a Postgres service, as an
// operation on it: POST /api/v1/backups/restore
// {"run","file","service","database","newDatabase"}. With newDatabase the
// dump goes into a database that must not exist yet (a trial restore next
// to the real one); without it, "database" is overwritten.
func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Run         string `json:"run"`
		File        string `json:"file"`
		Service     string `json:"service"`
		Database    string `json:"database"`
		NewDatabase bool   `json:"newDatabase"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if !strings.HasPrefix(req.File, "pg-") {
		return errf(400, "invalid", "pick a database dump (pg-…); the data archive is restored with `passifyd backup restore-data`", "%s is not a database dump", req.File)
	}
	if !engine.ValidPGName(req.Database) {
		return errf(400, "invalid", "letters, digits and underscores", "%q is not a database name", req.Database)
	}
	v, err := s.loadService(r.Context(), req.Service)
	if err != nil {
		return err
	}
	if v.Kind != spec.KindPostgres || v.DeployedRevision == 0 {
		return errf(400, "invalid", "", "%s is not a deployed Postgres service", target(v))
	}
	sp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision)
	if err != nil {
		return err
	}
	known := []string{sp.Postgres.Database}
	for _, d := range sp.Postgres.Databases {
		known = append(known, d.Name)
	}
	if req.NewDatabase == slices.Contains(known, req.Database) {
		if req.NewDatabase {
			return errf(409, "exists", "pick a new name, e.g. "+req.Database+"_restored", "%s already exists on %s", req.Database, target(v))
		}
		return errf(400, "invalid", "to restore next to it, set newDatabase", "%s is not a database of %s", req.Database, target(v))
	}
	admin := sp.Postgres.User
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "restore", Actor: actor(r),
		Steps: []string{"Fetch backup", "Restore database"}, IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		rep.Step("Fetch backup")
		rc, err := s.backups.Open(ctx, req.Run, req.File)
		if err != nil {
			return err
		}
		defer rc.Close()
		rep.Logf("%s/%s", req.Run, req.File)
		rep.Step("Restore database")
		mode := "replacing its contents"
		if req.NewDatabase {
			mode = "into a new database"
		}
		rep.Logf("restoring into %s (%s)", req.Database, mode)
		lw := rep.Writer()
		defer lw.Flush()
		return s.eng.RestorePostgres(ctx, v.ID, admin, req.Database, req.NewDatabase, rc, lw)
	})
	if err != nil {
		return err
	}
	s.log.Info("database restore started", "service", target(v), "database", req.Database, "from", req.Run+"/"+req.File, "by", actor(r))
	writeJSON(w, 202, op)
	return nil
}
