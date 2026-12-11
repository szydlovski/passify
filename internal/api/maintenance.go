package api

import (
	"net/http"

	"passify/internal/alert"
)

type alertsView struct {
	NtfyURL          string       `json:"ntfyUrl"`
	HasNtfyToken     bool         `json:"hasNtfyToken"`
	WebhookURL       string       `json:"webhookUrl"`
	FailedOperations bool         `json:"failedOperations"`
	DiskFreePercent  int          `json:"diskFreePercent"`
	Configured       bool         `json:"configured"`
	Recent           []alert.Sent `json:"recent"`
}

func (s *Server) alertsOff() error {
	if s.alerts == nil {
		return errf(503, "alerts_unavailable", "", "alerts are not available on this server")
	}
	return nil
}

func (s *Server) alertsView(c alert.Config) alertsView {
	recent := s.alerts.Recent()
	if recent == nil {
		recent = []alert.Sent{}
	}
	return alertsView{NtfyURL: c.NtfyURL, HasNtfyToken: c.NtfyToken != "", WebhookURL: c.WebhookURL,
		FailedOperations: c.FailedOperations, DiskFreePercent: c.DiskFreePercent, Configured: c.Configured(), Recent: recent}
}

// getAlerts: GET /api/v1/system/alerts
func (s *Server) getAlerts(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	c, err := s.alerts.Config(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.alertsView(c))
	return nil
}

// putAlerts: PUT /api/v1/system/alerts. A blank ntfyToken keeps the stored one.
func (s *Server) putAlerts(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	var req alert.Config
	if err := readJSON(r, &req); err != nil {
		return err
	}
	c, err := s.alerts.SetConfig(r.Context(), req)
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	s.log.Info("alert settings saved", "by", actor(r))
	writeJSON(w, 200, s.alertsView(c))
	return nil
}

// testAlert sends a test alert with the saved settings:
// POST /api/v1/system/alerts/test
func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) error {
	if err := s.alertsOff(); err != nil {
		return err
	}
	c, err := s.alerts.Config(r.Context())
	if err != nil {
		return err
	}
	if err := s.alerts.Test(r.Context(), c); err != nil {
		return errf(502, "alert_failed", "check the topic or webhook URL", "%s", err)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	return nil
}

// pruneImages removes old built images and stale build cache:
// POST /api/v1/system/prune
func (s *Server) pruneImages(w http.ResponseWriter, r *http.Request) error {
	rep, err := s.eng.PruneImages(r.Context(), KeepImages)
	if err != nil {
		return err
	}
	s.log.Info("image cleanup", "by", actor(r), "removed", len(rep.ImagesRemoved))
	writeJSON(w, 200, rep)
	return nil
}

// KeepImages is how many recent built images per service cleanup keeps
// besides the one running.
const KeepImages = 2
