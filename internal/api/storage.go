package api

import (
	"errors"
	"net/http"
	"strings"

	"passify/internal/backup"
)

// Storage locations: S3 buckets defined once and picked by Passify's own
// backups and by app backups. Secrets never leave the server.

type storageView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	s3View
	UsedBy []backup.Kind `json:"usedBy"`
}

func (s *Server) viewStorage(r *http.Request, l backup.Location) storageView {
	used := s.backups.UsedBy(r.Context(), l.ID)
	if used == nil {
		used = []backup.Kind{}
	}
	return storageView{ID: l.ID, Name: l.Name, s3View: *viewS3(&l.S3Config), UsedBy: used}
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

// saveStorage: POST /api/v1/storage or PUT /api/v1/storage/{id}
// {"name","endpoint","region","bucket","prefix","accessKeyId","secretAccessKey"}.
// The location is checked (upload, list, delete) before it is saved; a
// blank secret keeps the stored one.
func (s *Server) saveStorage(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var l backup.Location
	if err := readJSON(r, &l); err != nil {
		return err
	}
	l.ID = r.PathValue("id")
	if l.ID != "" {
		old, err := s.backups.Location(r.Context(), l.ID)
		if err != nil {
			return errf(404, "not_found", "", "no storage location %s", l.ID)
		}
		if l.SecretAccessKey == "" && old.AccessKeyID == strings.TrimSpace(l.AccessKeyID) {
			l.SecretAccessKey = old.SecretAccessKey
		}
	}
	if err := s.testS3(r, l.S3Config); err != nil {
		return err
	}
	saved, err := s.backups.SaveLocation(r.Context(), l)
	if errors.Is(err, backup.ErrNoLocation) {
		return errf(404, "not_found", "", "no storage location %s", l.ID)
	}
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("storage location saved", "id", saved.ID, "name", saved.Name, "by", actor(r))
	s.notify("backups")
	writeJSON(w, 200, s.viewStorage(r, saved))
	return nil
}

// testStorage checks settings without saving them: POST /api/v1/storage/test
// {"id"?, ...settings}; with id, a blank secret uses that location's.
func (s *Server) testStorage(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var l backup.Location
	if err := readJSON(r, &l); err != nil {
		return err
	}
	if l.ID != "" && l.SecretAccessKey == "" {
		if old, err := s.backups.Location(r.Context(), l.ID); err == nil && old.AccessKeyID == strings.TrimSpace(l.AccessKeyID) {
			l.SecretAccessKey = old.SecretAccessKey
		}
	}
	if err := s.testS3(r, l.S3Config); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (s *Server) testS3(r *http.Request, c backup.S3Config) error {
	c.Endpoint = strings.TrimSuffix(strings.TrimSpace(c.Endpoint), "/")
	c.Prefix = strings.TrimLeft(strings.TrimSpace(c.Prefix), "/")
	if c.Prefix != "" && !strings.HasSuffix(c.Prefix, "/") {
		c.Prefix += "/"
	}
	if err := s.backups.TestS3(r.Context(), c); err != nil {
		return errf(400, "s3_failed", "check the endpoint, bucket, region and that the key may write to the bucket", "%s", err)
	}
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
