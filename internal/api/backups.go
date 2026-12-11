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
	"passify/internal/store"
)

// Backups come in two separate systems (see internal/backup):
//
//   - "system": Passify itself (its data directory), nightly by default,
//     kept here and, once set, in a storage location.
//   - "apps": client apps' databases and volumes, only those a service's
//     policy names, each on its own schedule, here and/or in a location.
//
// Storage locations (S3 buckets) are defined once under /api/v1/storage.

type s3View struct {
	Endpoint    string `json:"endpoint"`
	Region      string `json:"region"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix"`
	AccessKeyID string `json:"accessKeyId"`
	HasSecret   bool   `json:"hasSecret"`
}

func viewS3(c *backup.S3Config) *s3View {
	if c == nil {
		return nil
	}
	return &s3View{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix,
		AccessKeyID: c.AccessKeyID, HasSecret: c.SecretAccessKey != ""}
}

type storageRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type destinationView struct {
	Local     bool        `json:"local"`
	KeepLocal int         `json:"keepLocal"`
	KeepDays  int         `json:"keepDays"`
	Storage   *storageRef `json:"storage,omitempty"`
}

func (s *Server) viewDest(ctx context.Context, d backup.Destination) destinationView {
	v := destinationView{Local: d.Local, KeepLocal: d.KeepLocal, KeepDays: d.KeepDays}
	if d.Storage != "" {
		v.Storage = &storageRef{ID: d.Storage, Name: "(missing)"}
		if l, err := s.backups.Location(ctx, d.Storage); err == nil {
			v.Storage.Name = l.Name
		}
	}
	return v
}

type systemBackupsView struct {
	Enabled bool `json:"enabled"`
	Hour    int  `json:"hour"`
	destinationView
	Running string       `json:"running,omitempty"`
	Runs    []backup.Run `json:"runs"`
	Warning string       `json:"warning,omitempty"`
}

// appServiceView is one service that has something to back up.
type appServiceView struct {
	ServiceID string         `json:"serviceId"`
	Service   string         `json:"service"`
	Kind      spec.Kind      `json:"kind"`
	Databases []string       `json:"databases"`
	Volumes   []string       `json:"volumes"`
	Policy    *backup.Policy `json:"policy,omitempty"`
}

type appBackupsView struct {
	destinationView
	Services []appServiceView `json:"services"`
	Running  string           `json:"running,omitempty"`
	Runs     []backup.Run     `json:"runs"`
	Warning  string           `json:"warning,omitempty"`
}

type backupsView struct {
	System systemBackupsView `json:"system"`
	Apps   appBackupsView    `json:"apps"`
}

func (s *Server) backupsOff() error {
	if s.backups == nil {
		return errf(503, "backups_unavailable", "", "backups are not available on this server")
	}
	return nil
}

func parseKind(k string) (backup.Kind, error) {
	switch backup.Kind(k) {
	case backup.System, backup.Apps:
		return backup.Kind(k), nil
	}
	return "", errf(400, "invalid", `use "system" (Passify itself) or "apps" (client apps)`, "%q is not a backup kind", k)
}

func (s *Server) backupsState(ctx context.Context) (backupsView, error) {
	var v backupsView
	sys, err := s.backups.SystemConfig(ctx)
	if err != nil {
		return v, err
	}
	sysRuns, err := s.backups.Runs(ctx, backup.System)
	if err != nil {
		return v, err
	}
	v.System = systemBackupsView{Enabled: sys.Enabled, Hour: sys.Hour, destinationView: s.viewDest(ctx, sys.Destination),
		Running: s.backups.Running(backup.System), Runs: sysRuns}
	switch {
	case !sys.Enabled:
		v.System.Warning = "nightly backups of Passify are off"
	case sys.Storage == "":
		v.System.Warning = "Passify's backups stay on this server only; pick a storage location so they survive losing it"
	}

	apps, err := s.backups.AppConfig(ctx)
	if err != nil {
		return v, err
	}
	appRuns, err := s.backups.Runs(ctx, backup.Apps)
	if err != nil {
		return v, err
	}
	v.Apps = appBackupsView{destinationView: s.viewDest(ctx, apps.Destination), Services: []appServiceView{},
		Running: s.backups.Running(backup.Apps), Runs: appRuns}
	svcs, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return v, err
	}
	for _, sv := range svcs {
		if sv.Spec, err = s.st.Spec(ctx, sv.ID, sv.Revision); err != nil {
			continue
		}
		b, err := s.backups.BackupableOf(ctx, sv)
		if err != nil {
			s.log.Warn("list volumes for backups", "service", target(sv), "err", err)
		}
		if len(b.Databases)+len(b.Volumes) == 0 {
			continue
		}
		a := appServiceView{ServiceID: sv.ID, Service: target(sv), Kind: sv.Kind,
			Databases: append([]string{}, b.Databases...), Volumes: b.VolumeNames()}
		for _, p := range apps.Policies {
			if p.ServiceID == sv.ID {
				a.Policy = &p
			}
		}
		v.Apps.Services = append(v.Apps.Services, a)
	}
	if len(apps.Policies) > 0 && apps.Storage == "" {
		v.Apps.Warning = "app backups stay on this server only; pick a storage location so they survive losing it"
	}
	return v, nil
}

func (s *Server) getBackups(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	v, err := s.backupsState(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// putSystemBackups: PUT /api/v1/backups/system
// {"enabled","hour","keepLocal","keepDays","storage"}; storage is a
// location id, "" for this server only.
func (s *Server) putSystemBackups(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Enabled   bool   `json:"enabled"`
		Hour      int    `json:"hour"`
		KeepLocal int    `json:"keepLocal"`
		KeepDays  int    `json:"keepDays"`
		Storage   string `json:"storage"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	_, err := s.backups.SetSystemConfig(r.Context(), backup.SystemConfig{Enabled: req.Enabled, Hour: req.Hour,
		Destination: backup.Destination{Local: true, KeepLocal: req.KeepLocal, KeepDays: req.KeepDays, Storage: req.Storage}})
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("Passify backup settings saved", "by", actor(r), "storage", req.Storage)
	s.notify("backups")
	return s.getBackups(w, r)
}

// putAppBackups sets where app backups go: PUT /api/v1/backups/apps
// {"local","keepLocal","keepDays","storage"}.
func (s *Server) putAppBackups(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req backup.Destination
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if _, err := s.backups.SetAppDestination(r.Context(), req); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("app backup destination saved", "by", actor(r), "local", req.Local, "storage", req.Storage)
	s.notify("backups")
	return s.getBackups(w, r)
}

// putBackupPolicy chooses what of one service is backed up, and when:
// PUT /api/v1/backups/apps/services/{id} {"enabled","hour","databases","volumes"}.
// Naming nothing removes the policy.
func (s *Server) putBackupPolicy(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var req backup.Policy
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.ServiceID = v.ID
	if _, err := s.backups.SetPolicy(r.Context(), req); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("app backup policy saved", "service", target(v), "by", actor(r),
		"databases", len(req.Databases), "volumes", len(req.Volumes), "enabled", req.Enabled)
	s.notify("backups")
	return s.getBackups(w, r)
}

// runBackup starts a backup now: POST /api/v1/backups/run
// {"kind":"system"} or {"kind":"apps","services":[ids]} (no services: every
// service with an enabled policy).
func (s *Server) runBackup(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Kind     string   `json:"kind"`
		Services []string `json:"services"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	k, err := parseKind(req.Kind)
	if err != nil {
		return err
	}
	var only []string
	for _, id := range req.Services {
		v, err := s.loadService(r.Context(), id)
		if err != nil {
			return err
		}
		only = append(only, v.ID)
	}
	if k == backup.Apps {
		cfg, err := s.backups.AppConfig(r.Context())
		if err != nil {
			return err
		}
		has := false
		for _, p := range cfg.Policies {
			if (len(only) == 0 && p.Enabled) || slices.Contains(only, p.ServiceID) {
				has = true
			}
		}
		if !has {
			return errf(400, "nothing_to_back_up", "choose a service's databases or volumes first", "no service has a backup policy")
		}
	}
	run, err := s.backups.Start(k, actor(r), only)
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
// GET /api/v1/backups/{kind}/runs/{run}/files/{file}
func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	k, err := parseKind(r.PathValue("kind"))
	if err != nil {
		return err
	}
	run, file := r.PathValue("run"), r.PathValue("file")
	if !runIDRe.MatchString(run) || file != filepath.Base(file) || !strings.HasSuffix(file, ".pfyb") {
		return errf(404, "not_found", "", "no such backup file")
	}
	p := filepath.Join(s.backups.Dir(k), run, file)
	if _, err := os.Stat(p); err != nil {
		return errf(404, "not_found", "it may only be in S3 now", "%s/%s is not on this server", run, file)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="passify-`+string(k)+`-`+run+`-`+file+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, p)
	return nil
}

// restoreBackup loads an app backup into a service, as an operation on it:
// POST /api/v1/backups/restore {"run","file","service", and either
// "database","newDatabase" (a Postgres dump) or "volume" (a volume archive)}.
// With newDatabase the dump goes into a database that must not exist yet
// (a trial restore next to the real one); without it, "database" is
// overwritten. A volume is replaced wholesale and the service must be
// stopped. Passify's own backups are restored with `passifyd backup restore-data`.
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
		Volume      string `json:"volume"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	v, err := s.loadService(r.Context(), req.Service)
	if err != nil {
		return err
	}
	if v.DeployedRevision == 0 {
		return errf(400, "invalid", "", "%s is not deployed", target(v))
	}
	sp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision)
	if err != nil {
		return err
	}
	switch {
	case spec.DumpFamily(req.File) != "":
		return s.restoreDatabase(w, r, v, sp, req.Run, req.File, req.Database, req.NewDatabase)
	case strings.HasPrefix(req.File, "vol-"):
		return s.restoreVolume(w, r, v, sp, req.Run, req.File, req.Volume)
	}
	return errf(400, "invalid", "pick a database dump (pg-…, my-… or mg-…) or a volume archive (vol-…) from an app backup; Passify's own backup is restored with `passifyd backup restore-data`",
		"%s can't be restored here", req.File)
}

// restoreDatabase restores a dump into a database service, or into a
// database adopted from a compose stack (database "<compose service>/<db>").
func (s *Server) restoreDatabase(w http.ResponseWriter, r *http.Request, v store.Service, sp *spec.Service, run, file, db string, newDB bool) error {
	where, part, inStack := "", "", false
	if sp.Kind == spec.KindCompose {
		part, db, inStack = strings.Cut(db, "/")
		if !inStack {
			return errf(400, "invalid", "name it <compose service>/<database>, e.g. db/app", "%s is a compose stack", target(v))
		}
	}
	if !engine.ValidPGName(db) {
		return errf(400, "invalid", "letters, digits and underscores", "%q is not a database name", db)
	}
	var dbs *spec.DB
	var known []string
	switch {
	case inStack:
		v.Spec = sp
		if !slices.Contains(s.eng.Adopted(r.Context(), v.ID), part) {
			return errf(400, "invalid", "adopt it on the service's Backups tab first", "%s of %s is not adopted as a database", part, target(v))
		}
		found, err := s.eng.ComposeDatabases(r.Context(), v)
		if err != nil {
			return err
		}
		for _, d := range found {
			if d.Service == part {
				known = d.Databases
			}
		}
		if where, dbs, err = s.eng.ComposeDatabase(r.Context(), v, part); err != nil {
			return errf(409, "unavailable", "", "%s", err)
		}
	case sp.Kind == spec.KindDatabase && sp.Database != nil && sp.Database.HasDatabases():
		where, dbs = v.ID, sp.Database
		known = []string{sp.Database.Database}
		for _, d := range sp.Database.Databases {
			known = append(known, d.Name)
		}
	default:
		return errf(400, "invalid", "", "%s is not a database service with databases", target(v))
	}
	if f := spec.DumpFamily(file); f != dbs.Family() {
		return errf(400, "invalid", "", "%s is a %s dump; %s runs %s", file, f, target(v), dbs.Engine)
	}
	if newDB == slices.Contains(known, db) {
		if newDB {
			return errf(409, "exists", "pick a new name, e.g. "+db+"_restored", "%s already exists on %s", db, target(v))
		}
		return errf(400, "invalid", "to restore next to it, set newDatabase", "%s is not a database of %s", db, target(v))
	}
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "restore", Actor: actor(r),
		Steps: []string{"Fetch backup", "Restore database"}, IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		rep.Step("Fetch backup")
		rc, err := s.backups.Open(ctx, backup.Apps, run, file)
		if err != nil {
			return err
		}
		defer rc.Close()
		rep.Logf("%s/%s", run, file)
		rep.Step("Restore database")
		mode := "replacing its contents"
		if newDB {
			mode = "into a new database"
		}
		rep.Logf("restoring into %s (%s)", db, mode)
		lw := rep.Writer()
		defer lw.Flush()
		return s.eng.RestoreDatabase(ctx, where, dbs, db, newDB, rc, lw)
	})
	if err != nil {
		return err
	}
	s.log.Info("database restore started", "service", target(v), "database", db, "from", run+"/"+file, "by", actor(r))
	writeJSON(w, 202, op)
	return nil
}

func (s *Server) restoreVolume(w http.ResponseWriter, r *http.Request, v store.Service, sp *spec.Service, run, file, vol string) error {
	v.Spec = sp
	b, err := s.backups.BackupableOf(r.Context(), v)
	if err != nil {
		return err
	}
	dv, ok := b.Volumes[vol]
	if !ok {
		return errf(400, "invalid", "", "%s has no volume %q", target(v), vol)
	}
	if v.Desired != "stopped" {
		return errf(409, "running", "stop the service, restore, then start it again", "%s is running; a volume can only be restored while it is stopped", target(v))
	}
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "restore", Actor: actor(r),
		Steps: []string{"Fetch backup", "Restore volume"}, IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		rep.Step("Fetch backup")
		rc, err := s.backups.Open(ctx, backup.Apps, run, file)
		if err != nil {
			return err
		}
		defer rc.Close()
		rep.Logf("%s/%s", run, file)
		rep.Step("Restore volume")
		rep.Logf("replacing the contents of %s", vol)
		return s.eng.RestoreVolume(ctx, dv, rc)
	})
	if err != nil {
		return err
	}
	s.log.Info("volume restore started", "service", target(v), "volume", vol, "from", run+"/"+file, "by", actor(r))
	writeJSON(w, 202, op)
	return nil
}
