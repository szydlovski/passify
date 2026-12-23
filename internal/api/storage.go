package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"passify/internal/backup"
)

// Storage locations: buckets, mounted folders and SFTP servers, defined once
// and picked by Passify's own backups and by app backups. Secrets never leave
// the server.

type sftpView struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	Path        string `json:"path"`
	HostKey     string `json:"hostKey"`
	Fingerprint string `json:"fingerprint"`
	HasPassword bool   `json:"hasPassword"`
	HasKey      bool   `json:"hasKey"`
}

type storageView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // s3, folder, sftp
	s3View
	Folder *backup.FolderConfig `json:"folder,omitempty"`
	SFTP   *sftpView            `json:"sftp,omitempty"`
	UsedBy []backup.Kind        `json:"usedBy"`
	Status *backup.TargetStatus `json:"status,omitempty"`
}

func (s *Server) viewStorage(r *http.Request, l backup.Location) storageView {
	used := s.backups.UsedBy(r.Context(), l.ID)
	if used == nil {
		used = []backup.Kind{}
	}
	v := storageView{ID: l.ID, Name: l.Name, Type: l.Kind(), s3View: *viewS3(&l.S3Config), Folder: l.Folder, UsedBy: used}
	if c := l.SFTP; c != nil {
		v.SFTP = &sftpView{Host: c.Host, Port: c.Port, User: c.User, Path: c.Path, HostKey: c.HostKey, Fingerprint: c.Fingerprint(),
			HasPassword: c.Password != "", HasKey: c.PrivateKey != ""}
	}
	if st, ok := s.backups.TargetStatuses(r.Context())[l.ID]; ok {
		v.Status = &st
	}
	return v
}

func (s *Server) listStorage(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	ls, err := s.backups.Locations(r.Context())
	if err != nil {
		return err
	}
	out := []storageView{}
	for _, l := range ls {
		out = append(out, s.viewStorage(r, l))
	}
	writeJSON(w, 200, map[string]any{"locations": out})
	return nil
}

// saveStorage: POST /api/v1/storage or PUT /api/v1/storage/{id} with
// {"name","type"} and the settings of that type:
//
//	s3 (default): "endpoint","region","bucket","prefix","accessKeyId","secretAccessKey"
//	folder:       "folder":{"path","sameDisk"}
//	sftp:         "sftp":{"host","port","user","password"|"privateKey","path","hostKey"}
//
// The location is checked (write, list, read back, delete) before it is
// saved; blank secrets keep the stored ones.
func (s *Server) saveStorage(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var l backup.Location
	if err := readJSON(r, &l); err != nil {
		return err
	}
	l.ID = r.PathValue("id")
	l, err := s.checkLocation(r, l)
	if err != nil {
		return err
	}
	saved, err := s.backups.SaveLocation(r.Context(), l)
	if errors.Is(err, backup.ErrNoLocation) {
		return errf(404, "not_found", "", "no storage location %s", l.ID)
	}
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	// What was wrong may be right now: send copies that wait for it.
	if err := s.backups.RetryCopies(r.Context(), saved.ID); err != nil {
		s.log.Warn("send waiting backups", "err", err)
	}
	s.log.Info("storage location saved", "id", saved.ID, "name", saved.Name, "type", saved.Kind(), "by", actor(r))
	s.notify("backups")
	writeJSON(w, 200, s.viewStorage(r, saved))
	return nil
}

// testStorage checks settings without saving them: POST /api/v1/storage/test
// {"id"?, ...settings}; with id, blank secrets use that location's.
func (s *Server) testStorage(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var l backup.Location
	if err := readJSON(r, &l); err != nil {
		return err
	}
	if _, err := s.checkLocation(r, l); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	return nil
}

// scanHostKey shows an SFTP server's identity for a person to confirm:
// POST /api/v1/storage/hostkey {"host","port"}. It doesn't sign in.
func (s *Server) scanHostKey(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	k, err := backup.ScanHostKey(r.Context(), req.Host, req.Port)
	if err != nil {
		return errf(400, "storage_failed", "check the host and port, and that SFTP or SSH is on there", "%s", err)
	}
	writeJSON(w, 200, k)
	return nil
}

// checkLocation fills in and tries out a location's settings.
func (s *Server) checkLocation(r *http.Request, l backup.Location) (backup.Location, error) {
	l, err := s.backups.Prepare(r.Context(), l)
	if errors.Is(err, backup.ErrNoLocation) {
		return l, errf(404, "not_found", "", "no storage location %s", l.ID)
	}
	if err != nil {
		return l, errf(400, "invalid", "", "%s", err)
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if l.Kind() == backup.TypeSFTP && l.SFTP.HostKey == "" {
		k, err := backup.ScanHostKey(ctx, l.SFTP.Host, l.SFTP.Port)
		if err != nil {
			return l, errf(400, "storage_failed", "check the host and port, and that SFTP or SSH is on there", "%s", err)
		}
		return l, errf(409, "host_key_unconfirmed", `compare it with the server's own, then send it as sftp.hostKey: `+k.Key,
			"confirm that %s is the right server: its host key is %s", l.SFTP.Host, k.Fingerprint)
	}
	err = s.backups.TestLocation(ctx, l)
	if err == nil {
		return l, nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return l, errf(400, "storage_failed", "", "no answer within a minute")
	}
	code, hint := "storage_failed", ""
	switch backup.ErrorCode(err) {
	case "not_mounted":
		hint = `mount the share first. To use this server's own disk on purpose, allow it (folder.sameDisk); those copies are lost together with the server`
		if l.Kind() == backup.TypeSFTP {
			hint = "check the folder"
		}
	case "denied":
		hint = "check that this user or key may write, list, read and delete there"
	}
	if l.Kind() == backup.TypeS3 {
		code, hint = "s3_failed", "check the endpoint, bucket, region and that the key may write, list, read and delete in the bucket"
	}
	return l, errf(400, code, hint, "%s", err)
}

// retryCopies sends missing copies now: POST /api/v1/backups/copies/retry
// {"storage"?}.
func (s *Server) retryCopies(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var req struct {
		Storage string `json:"storage"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	err := s.backups.RetryCopies(r.Context(), req.Storage)
	if errors.Is(err, backup.ErrNoLocation) {
		return errf(404, "not_found", "", "no storage location %s", req.Storage)
	}
	if err != nil {
		return err
	}
	s.notify("backups")
	writeJSON(w, 202, map[string]any{"ok": true})
	return nil
}

func (s *Server) deleteStorage(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	err := s.backups.DeleteLocation(r.Context(), r.PathValue("id"))
	if errors.Is(err, backup.ErrNoLocation) {
		return errf(404, "not_found", "", "no storage location %s", r.PathValue("id"))
	}
	if err != nil {
		return errf(409, "in_use", "", "%s", err)
	}
	s.log.Info("storage location deleted", "id", r.PathValue("id"), "by", actor(r))
	s.notify("backups")
	w.WriteHeader(204)
	return nil
}
