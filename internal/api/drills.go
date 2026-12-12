package api

import (
	"errors"
	"net/http"

	"passify/internal/backup"
)

// Restore drills (see internal/backup/drill.go).

type drillsView struct {
	Config  backup.DrillConfig `json:"config"`
	Drills  []backup.Drill     `json:"drills"`
	Running string             `json:"running,omitempty"`
	// Gate: whether automatic updates may go ahead, and why not.
	Gate struct {
		OK  bool   `json:"ok"`
		Why string `json:"why,omitempty"`
	} `json:"gate"`
}

func (s *Server) drillsState(r *http.Request) (drillsView, error) {
	var v drillsView
	cfg, err := s.backups.DrillConfig(r.Context())
	if err != nil {
		return v, err
	}
	drills, err := s.backups.Drills(r.Context())
	if err != nil {
		return v, err
	}
	v.Config, v.Drills, v.Running = cfg, drills, s.backups.Drilling()
	v.Gate.OK, v.Gate.Why = s.backups.DrillGate(r.Context())
	return v, nil
}

// getDrills: GET /api/v1/backups/drills
func (s *Server) getDrills(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	v, err := s.drillsState(r)
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// putDrills: PUT /api/v1/backups/drills {"enabled","weekday","hour"}
func (s *Server) putDrills(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	var c backup.DrillConfig
	if err := readJSON(r, &c); err != nil {
		return err
	}
	if _, err := s.backups.SetDrillConfig(r.Context(), c); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.notify("backups")
	v, err := s.drillsState(r)
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

// runDrill: POST /api/v1/backups/drills/run starts a drill now.
func (s *Server) runDrill(w http.ResponseWriter, r *http.Request) error {
	if err := s.backupsOff(); err != nil {
		return err
	}
	d, err := s.backups.StartDrill(actor(r))
	if errors.Is(err, backup.ErrDrillBusy) {
		return errf(409, "busy", "wait for it to finish", "a restore drill is already running")
	}
	if err != nil {
		return err
	}
	s.notify("backups")
	writeJSON(w, 202, d)
	return nil
}
