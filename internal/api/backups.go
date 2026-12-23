package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
//     kept here and in storage locations, once set.
//   - "apps": client apps' databases and volumes, only those a service's
//     policy names, each on its own schedule, here and/or in storage locations.
//
// Storage locations are defined once under /api/v1/storage. Each system
// copies its files to any number of them, and a service may name its own.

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

type targetView struct {
	Storage    storageRef `json:"storage"`
	KeepDays   int        `json:"keepDays"`
	KeepWeeks  int        `json:"keepWeeks"`
	KeepMonths int        `json:"keepMonths"`
	// Status says since when copies fail to arrive, and why.
	Status *backup.TargetStatus `json:"status,omitempty"`
}

type destinationView struct {
	Local     bool         `json:"local"`
	KeepLocal int          `json:"keepLocal"`
	Targets   []targetView `json:"targets"`
	// KeepDays and Storage repeat the first target, as clients from before
	// there could be several expect.
	KeepDays int         `json:"keepDays"`
	Storage  *storageRef `json:"storage,omitempty"`
}

func (s *Server) viewTargets(ctx context.Context, ts []backup.Target) []targetView {
	out := []targetView{}
	status := s.backups.TargetStatuses(ctx)
	for _, t := range ts {
		v := targetView{Storage: storageRef{ID: t.Storage, Name: "(missing)"}, KeepDays: t.KeepDays, KeepWeeks: t.KeepWeeks, KeepMonths: t.KeepMonths}
		if l, err := s.backups.Location(ctx, t.Storage); err == nil {
			v.Storage.Name = l.Name
		}
		if st, ok := status[t.Storage]; ok {
			v.Status = &st
		}
		out = append(out, v)
	}
	return out
}

func (s *Server) viewDest(ctx context.Context, d backup.Destination) destinationView {
	v := destinationView{Local: d.Local, KeepLocal: d.KeepLocal, KeepDays: d.KeepDays, Targets: s.viewTargets(ctx, d.Targets)}
	if len(v.Targets) > 0 {
		v.Storage, v.KeepDays = &v.Targets[0].Storage, v.Targets[0].KeepDays
	}
	return v
}

// failing describes the targets that take no copies, "" when all do.
func failing(ts []targetView) string {
	var out []string
	for _, t := range ts {
		if t.Status != nil && !t.Status.FailingSince.IsZero() {
			out = append(out, fmt.Sprintf("%s has taken no copies since %s: %s", t.Storage.Name, t.Status.FailingSince.Local().Format("2 Jan 15:04"), t.Status.Error))
		}
	}
	return strings.Join(out, "; ")
}

// destinationInput is where backups should go. "storage" and "keepDays"
// alone still work, for clients from before there could be several targets.
type destinationInput struct {
	KeepLocal int              `json:"keepLocal"`
	Targets   *[]backup.Target `json:"targets"`
	Storage   string           `json:"storage"`
	KeepDays  int              `json:"keepDays"`
}

func (in destinationInput) dest(local bool, now backup.Destination) backup.Destination {
	d := backup.Destination{Local: local, KeepLocal: in.KeepLocal, KeepDays: in.KeepDays, Storage: in.Storage}
	switch {
	case in.Targets != nil:
		d.Targets = append([]backup.Target{}, *in.Targets...)
	case len(now.Targets) > 0 && in.Storage == now.Targets[0].Storage:
		// It knows neither the others nor weeks and months: leave them.
		d.Targets = slices.Clone(now.Targets)
		if in.KeepDays > 0 {
			d.Targets[0].KeepDays = in.KeepDays
		}
	}
	return d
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
	Bucket    bool           `json:"bucket,omitempty"` // its files can be backed up
	Policy    *backup.Policy `json:"policy,omitempty"`
	// Targets is where its copies go: its own choice, or the usual ones.
	Targets []targetView `json:"targets"`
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
	case len(sys.Targets) == 0:
		v.System.Warning = "Passify's backups stay on this server only; pick a storage location so they survive losing it"
	default:
		v.System.Warning = failing(v.System.Targets)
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
		if b.Nothing() {
			continue
		}
		a := appServiceView{ServiceID: sv.ID, Service: target(sv), Kind: sv.Kind,
			Databases: append([]string{}, b.Databases...), Volumes: b.VolumeNames(), Bucket: b.Bucket}
		for _, p := range apps.Policies {
			if p.ServiceID == sv.ID {
				a.Policy = &p
			}
		}
		if b.Bucket && (a.Policy == nil || len(a.Policy.Volumes) == 0) {
			// Its files are read while it runs; a copy of its volume, which
			// policies made before could only choose, may not be whole.
			a.Volumes = []string{}
		}
		a.Targets = s.viewTargets(ctx, apps.TargetsOf(sv.ID))
		v.Apps.Services = append(v.Apps.Services, a)
	}
	var all []targetView // of the services that are backed up
	seen, here := map[string]bool{}, false
	for _, a := range v.Apps.Services {
		if a.Policy == nil {
			continue
		}
		here = here || len(a.Targets) == 0 && a.Policy.Targets == nil
		for _, t := range a.Targets {
			if !seen[t.Storage.ID] {
				seen[t.Storage.ID], all = true, append(all, t)
			}
		}
	}
	v.Apps.Warning = failing(all)
	if here {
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

// putSystemBackups: PUT /api/v1/backups/system {"enabled","hour",
// "keepLocal","targets":[{"storage","keepDays","keepWeeks","keepMonths"}]};
// storage is a location id, and no targets means this server only.
func (s *Server) putSystemBackups(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Enabled bool `json:"enabled"`
		Hour    int  `json:"hour"`
		destinationInput
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	now, err := s.backups.SystemConfig(r.Context())
	if err != nil {
		return err
	}
	c, err := s.backups.SetSystemConfig(r.Context(), backup.SystemConfig{Enabled: req.Enabled, Hour: req.Hour, Destination: req.dest(true, now.Destination)})
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("Passify backup settings saved", "by", actor(r), "targets", len(c.Targets))
	s.notify("backups")
	return s.getBackups(w, r)
}

// putAppBackups sets where app backups go: PUT /api/v1/backups/apps
// {"local","keepLocal","targets":[{"storage","keepDays","keepWeeks","keepMonths"}]}.
func (s *Server) putAppBackups(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Local bool `json:"local"`
		destinationInput
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	now, err := s.backups.AppConfig(r.Context())
	if err != nil {
		return err
	}
	c, err := s.backups.SetAppDestination(r.Context(), req.dest(req.Local, now.Destination))
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("app backup destination saved", "by", actor(r), "local", c.Local, "targets", len(c.Targets))
	s.notify("backups")
	return s.getBackups(w, r)
}

// listRuns pages through a system's history, further back than GET
// /api/v1/backups goes: GET /api/v1/backups/{kind}/runs?before=RUN&service=ID&limit=N.
func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	k, err := parseKind(r.PathValue("kind"))
	if err != nil {
		return err
	}
	q := r.URL.Query()
	before := q.Get("before")
	if before != "" && !runIDRe.MatchString(before) {
		return errf(400, "invalid", "", "before must be a run id, such as 20261210-030000")
	}
	limit := 60
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 200 {
			return errf(400, "invalid", "", "limit must be 1–200")
		}
	}
	svc := q.Get("service")
	if svc != "" {
		if v, err := s.loadService(r.Context(), svc); err == nil {
			svc = v.ID // a deleted service is only known by its id
		}
	}
	out := []backup.Run{}
	more := true
	for more && len(out) < limit {
		page, err := s.backups.RunsBefore(r.Context(), k, before, 200)
		if err != nil {
			return err
		}
		more = len(page) == 200
		for i, run := range page {
			before = run.ID
			if svc != "" {
				run.Items = slices.DeleteFunc(run.Items, func(it backup.Item) bool { return it.ServiceID != svc })
				if len(run.Items) == 0 {
					continue
				}
			}
			out = append(out, run)
			if len(out) == limit {
				more = more || i < len(page)-1
				break
			}
		}
	}
	writeJSON(w, 200, map[string]any{"runs": out, "more": more})
	return nil
}

// putBackupPolicy chooses what of one service is backed up, and when:
// PUT /api/v1/backups/apps/services/{id} {"enabled","hour","databases",
// "volumes","sqlite","bucket","targets"}. Naming nothing removes the policy. Targets
// are this service's own storage locations: null for the usual ones, [] for
// this server only; left out, they stay as they are.
func (s *Server) putBackupPolicy(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	var in struct {
		backup.Policy
		Targets json.RawMessage `json:"targets"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	req := in.Policy
	req.ServiceID = v.ID
	if len(in.Targets) > 0 {
		if err := json.Unmarshal(in.Targets, &req.Targets); err != nil {
			return errf(400, "invalid", `targets look like [{"storage":"<location id>","keepDays":14}]`, "unreadable targets: %s", err)
		}
	} else if now, err := s.backups.AppConfig(r.Context()); err != nil {
		return err
	} else {
		for _, p := range now.Policies {
			if p.ServiceID == v.ID {
				req.Targets = p.Targets
			}
		}
	}
	if _, err := s.backups.SetPolicy(r.Context(), req); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("app backup policy saved", "service", target(v), "by", actor(r),
		"databases", len(req.Databases), "volumes", len(req.Volumes), "sqlite", len(req.SQLite), "bucket", req.Bucket, "enabled", req.Enabled)
	s.notify("backups")
	return s.getBackups(w, r)
}

// listSQLite finds the SQLite databases in a service's volumes, named as a
// backup policy names them: GET /api/v1/backups/apps/services/{id}/sqlite.
func (s *Server) listSQLite(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	b, err := s.backups.BackupableOf(r.Context(), v)
	if err != nil {
		return err
	}
	type file struct {
		Name string `json:"name"` // <volume>/<path>
		Size int64  `json:"size"`
	}
	out := []file{}
	if v.DeployedRevision > 0 { // before that the volumes may not exist, and looking would create them
		for _, name := range b.VolumeNames() {
			found, err := s.eng.FindSQLite(r.Context(), v.ID, b.Volumes[name])
			if err != nil {
				return errf(502, "volume_unreadable", "", "look for SQLite databases in %s: %s", name, err)
			}
			for _, f := range found {
				out = append(out, file{name + "/" + f.Path, f.Size})
			}
		}
	}
	writeJSON(w, 200, map[string]any{"files": out})
	return nil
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
		return errf(404, "not_found", "a storage location may still have it", "%s/%s is not on this server", run, file)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="passify-`+string(k)+`-`+run+`-`+file+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, p)
	return nil
}

// restoreBackup loads an app backup into a service, as an operation on it:
// POST /api/v1/backups/restore {"run","file","service", "from"? (which copy:
// "local" or a storage location's id; default the first good one), and either
// "database","newDatabase" (a Postgres dump), "volume" (a volume archive),
// nothing (a bucket's files) or
// "database" as "<volume>/<path>" (a SQLite file, default: where it came from)}.
// With newDatabase the dump goes into a database that must not exist yet
// (a trial restore next to the real one); without it, "database" is
// overwritten. A volume is replaced wholesale, a SQLite file on its own; the
// service must be stopped for either. Passify's own backups are restored with `passifyd backup restore-data`.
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
		From        string `json:"from"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if req.From != "" && req.From != "local" {
		if _, err := s.backups.Location(r.Context(), req.From); err != nil {
			return errf(400, "invalid", `"from" is "local" or a storage location's id`, "no storage location %s", req.From)
		}
	}
	v, err := s.loadService(r.Context(), req.Service)
	if err != nil {
		return err
	}
	src := backupFile{req.Run, req.File, req.From}
	if v.DeployedRevision == 0 {
		return errf(400, "invalid", "", "%s is not deployed", target(v))
	}
	sp, err := s.st.Spec(r.Context(), v.ID, v.DeployedRevision)
	if err != nil {
		return err
	}
	switch {
	case spec.DumpFamily(req.File) != "":
		return s.restoreDatabase(w, r, v, sp, src, req.Database, req.NewDatabase)
	case strings.HasPrefix(req.File, "vol-"):
		return s.restoreVolume(w, r, v, sp, src, req.Volume)
	case strings.HasPrefix(req.File, "bk-"):
		return s.restoreBucket(w, r, v, sp, src)
	case strings.HasPrefix(req.File, "sq-"):
		return s.restoreSQLite(w, r, v, sp, src, req.Database)
	}
	return errf(400, "invalid", "pick a database dump (pg-…, my-…, mg-… or sq-…), a volume archive (vol-…) or a bucket's files (bk-…) from an app backup; Passify's own backup is restored with `passifyd backup restore-data`",
		"%s can't be restored here", req.File)
}

// backupFile names a file of an app backup, and optionally which copy.
type backupFile struct{ run, file, from string }

func (s *Server) openBackup(ctx context.Context, f backupFile, rep *ops.Reporter) (io.ReadCloser, error) {
	rep.Logf("%s/%s", f.run, f.file)
	rc, src, err := s.backups.OpenFrom(ctx, backup.Apps, f.run, f.file, f.from)
	if err != nil {
		return nil, err
	}
	rep.Logf("reading the copy from %s", src)
	return rc, nil
}

// restoreDatabase restores a dump into a database service, or into a
// database adopted from a compose stack (database "<compose service>/<db>").
func (s *Server) restoreDatabase(w http.ResponseWriter, r *http.Request, v store.Service, sp *spec.Service, src backupFile, db string, newDB bool) error {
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
	if f := spec.DumpFamily(src.file); f != dbs.Family() {
		return errf(400, "invalid", "", "%s is a %s dump; %s runs %s", src.file, f, target(v), dbs.Engine)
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
		rc, err := s.openBackup(ctx, src, rep)
		if err != nil {
			return err
		}
		defer rc.Close()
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
	s.log.Info("database restore started", "service", target(v), "database", db, "from", src.run+"/"+src.file, "by", actor(r))
	writeJSON(w, 202, op)
	return nil
}

func (s *Server) restoreVolume(w http.ResponseWriter, r *http.Request, v store.Service, sp *spec.Service, src backupFile, vol string) error {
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
	return s.restoreFile(w, r, v, src, "volume", "replacing the contents of "+vol,
		func(ctx context.Context, rc io.Reader, _ io.Writer) error {
			return s.eng.RestoreVolume(ctx, v.ID, dv, rc)
		})
}

// restoreBucket writes a backup's files into a bucket service: the one they
// came from or another. Files that aren't in the backup stay.
func (s *Server) restoreBucket(w http.ResponseWriter, r *http.Request, v store.Service, sp *spec.Service, src backupFile) error {
	if sp.Kind != spec.KindBucket || sp.Bucket == nil {
		return errf(400, "invalid", "name a bucket service", "%s is not a bucket", target(v))
	}
	if v.Desired == "stopped" {
		return errf(409, "stopped", "start it, then restore", "%s is stopped; files are written into a running bucket", target(v))
	}
	return s.restoreFile(w, r, v, src, "files", "writing them into "+sp.Bucket.Name+"; other files there stay", func(ctx context.Context, rc io.Reader, log io.Writer) error {
		return s.eng.RestoreBucket(ctx, v.ID, sp.Bucket, rc, log)
	})
}

// restoreSQLite puts one SQLite file back; the volume's other files stay.
func (s *Server) restoreSQLite(w http.ResponseWriter, r *http.Request, v store.Service, sp *spec.Service, src backupFile, name string) error {
	v.Spec = sp
	b, err := s.backups.BackupableOf(r.Context(), v)
	if err != nil {
		return err
	}
	dv, path, err := b.SQLite(name)
	if err != nil {
		return errf(400, "invalid", `"database" says where it goes, e.g. data/app.db`, "%s: %s", target(v), err)
	}
	if v.Desired != "stopped" {
		return errf(409, "running", "stop the service, restore, then start it again", "%s is running; a SQLite database can only be restored while it is stopped", target(v))
	}
	return s.restoreFile(w, r, v, src, "SQLite database", "replacing "+name,
		func(ctx context.Context, rc io.Reader, _ io.Writer) error {
			return s.eng.RestoreSQLite(ctx, v.ID, dv, path, rc)
		})
}

// restoreFile runs a restore from a backup file as an operation.
func (s *Server) restoreFile(w http.ResponseWriter, r *http.Request, v store.Service, src backupFile, what, doing string, restore func(ctx context.Context, r io.Reader, log io.Writer) error) error {
	op, err := s.runner.Start(r.Context(), ops.Request{
		ServiceID: v.ID, ProjectID: v.ProjectID, Target: target(v), Kind: "restore", Actor: actor(r),
		Steps: []string{"Fetch backup", "Restore " + what}, IdemKey: r.Header.Get("Idempotency-Key"),
	}, func(ctx context.Context, rep *ops.Reporter) error {
		rep.Step("Fetch backup")
		rc, err := s.openBackup(ctx, src, rep)
		if err != nil {
			return err
		}
		defer rc.Close()
		rep.Step("Restore " + what)
		rep.Logf("%s", doing)
		lw := rep.Writer()
		defer lw.Flush()
		return restore(ctx, rc, lw)
	})
	if err != nil {
		return err
	}
	s.log.Info("restore started", "service", target(v), "what", what, "from", src.run+"/"+src.file, "by", actor(r))
	writeJSON(w, 202, op)
	return nil
}
