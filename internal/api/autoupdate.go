package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"passify/internal/alert"
	"passify/internal/backup"
)

// Automatic updates: once a day, in the hour you pick, Passify installs a
// newer release by itself, but only when it is safe to:
//   - no operation, backup or restore drill is running;
//   - the last restore drill passed (backups demonstrably come back);
//   - a fresh backup of Passify itself succeeds right before.
// Otherwise it waits for the next day and says why (and alerts once per
// version). Development builds never update themselves. A new version that
// doesn't start is rolled back by passify-rollback.service, as for manual
// updates.

const (
	keyAutoUpdate       = "system.autoUpdate"
	keyAutoUpdateStatus = "system.autoUpdate.status"
)

// AutoUpdate is the setting.
type AutoUpdate struct {
	Enabled bool `json:"enabled"`
	Hour    int  `json:"hour"` // local hour, 0–23
}

// AutoUpdateStatus is the last daily check.
type AutoUpdateStatus struct {
	Day     string    `json:"day,omitempty"` // local date of the last decision
	At      time.Time `json:"at,omitzero"`
	Version string    `json:"version,omitempty"` // the release it was about
	State   string    `json:"state,omitempty"`   // current, installing, waiting, failed
	Message string    `json:"message,omitempty"`
	// Alerted is the version whose wait was already alerted.
	Alerted string `json:"alerted,omitempty"`
}

func (s *Server) autoUpdate(ctx context.Context) (AutoUpdate, AutoUpdateStatus) {
	c := AutoUpdate{Hour: 4}
	if b, err := s.st.Setting(ctx, keyAutoUpdate); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	var st AutoUpdateStatus
	if b, err := s.st.Setting(ctx, keyAutoUpdateStatus); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return c, st
}

func (s *Server) saveAutoUpdateStatus(ctx context.Context, st AutoUpdateStatus) {
	b, _ := json.Marshal(st)
	_ = s.st.SetSetting(ctx, keyAutoUpdateStatus, b)
}

type autoUpdateView struct {
	AutoUpdate
	Status AutoUpdateStatus `json:"status"`
	// Gate: whether the restore drill would let an update through now.
	Gate struct {
		OK  bool   `json:"ok"`
		Why string `json:"why,omitempty"`
	} `json:"gate"`
}

func (s *Server) autoUpdateView(ctx context.Context) autoUpdateView {
	c, st := s.autoUpdate(ctx)
	v := autoUpdateView{AutoUpdate: c, Status: st}
	v.Gate.OK = true
	if s.backups != nil {
		v.Gate.OK, v.Gate.Why = s.backups.DrillGate(ctx)
	}
	return v
}

// getAutoUpdate: GET /api/v1/system/auto-update
func (s *Server) getAutoUpdate(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, s.autoUpdateView(r.Context()))
	return nil
}

// putAutoUpdate: PUT /api/v1/system/auto-update {"enabled","hour"}
func (s *Server) putAutoUpdate(w http.ResponseWriter, r *http.Request) error {
	var c AutoUpdate
	if err := readJSON(r, &c); err != nil {
		return err
	}
	if c.Hour < 0 || c.Hour > 23 {
		return errf(400, "invalid", "", "hour must be 0–23")
	}
	if cur, _ := s.autoUpdate(r.Context()); c.Enabled && !cur.Enabled && !byPerson(r) {
		return errf(403, "people_only", "ask a person to turn them on in the panel (Update Passify)", "only a person signed in to the panel can turn on automatic updates")
	}
	if c.Enabled {
		if ok, why := selfUpdatable(); !ok {
			return errf(409, "cannot_update", "", "%s", why)
		}
	}
	b, _ := json.Marshal(c)
	if err := s.st.SetSetting(r.Context(), keyAutoUpdate, b); err != nil {
		return err
	}
	s.log.Info("automatic updates", "enabled", c.Enabled, "hour", c.Hour, "by", actor(r))
	writeJSON(w, 200, s.autoUpdateView(r.Context()))
	return nil
}

// AutoUpdateLoop checks every few minutes whether it is the update hour.
func (s *Server) AutoUpdateLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.autoUpdateTick(ctx, now)
		}
	}
}

// autoUpdateTick decides once per day, in the configured hour. Running
// operations only postpone the decision to the next tick.
func (s *Server) autoUpdateTick(ctx context.Context, now time.Time) {
	c, st := s.autoUpdate(ctx)
	day := now.Format("2006-01-02")
	if !c.Enabled || now.Hour() != c.Hour || st.Day == day {
		return
	}
	decide := func(state, version, msg string) {
		st.Day, st.At, st.State, st.Version, st.Message = day, now.UTC(), state, version, msg
		s.saveAutoUpdateStatus(ctx, st)
	}
	wait := func(version, why string) {
		decide("waiting", version, why)
		s.log.Warn("automatic update waits", "version", version, "why", why)
		if st.Alerted != version && s.alerts != nil {
			st.Alerted = version
			s.saveAutoUpdateStatus(ctx, st)
			_ = s.alerts.Send(ctx, alert.Alert{Kind: "update_waiting", Severity: "warning",
				Title:   "Update to Passify " + version + " is on hold",
				Message: why + ". Automatic updates try again tomorrow; you can also update by hand under Server → Passify.",
			}, "", 0)
		}
	}
	if ok, why := selfUpdatable(); !ok {
		decide("failed", "", why)
		return
	}
	rel := checkRelease(s, ctx)
	switch {
	case rel.Error != "":
		decide("failed", "", "couldn't check for a release: "+rel.Error)
		return
	case rel.DevBuild:
		decide("current", rel.Latest, "development builds don't update themselves")
		return
	case !rel.Available:
		decide("current", rel.Latest, s.version+" is the latest release")
		return
	}
	if (s.runner != nil && s.runner.Running() > 0) || (s.backups != nil && (s.backups.Running(backup.System) != "" || s.backups.Running(backup.Apps) != "" || s.backups.Drilling() != "")) {
		return // busy: try again at the next tick
	}
	if s.backups != nil {
		if ok, why := s.backups.DrillGate(ctx); !ok {
			wait(rel.Latest, why)
			return
		}
		bctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		_, err := s.backups.RunNow(bctx, backup.System, "before update to "+rel.Latest, nil)
		cancel()
		if err != nil {
			wait(rel.Latest, "the backup taken before updating failed: "+err.Error())
			return
		}
	}
	if err := s.installRelease(ctx, rel.Latest, "automatic update"); err != nil {
		decide("failed", rel.Latest, err.Error())
		if s.alerts != nil {
			_ = s.alerts.Send(ctx, alert.Alert{Kind: "update_failed", Severity: "warning",
				Title: "Automatic update to " + rel.Latest + " failed", Message: err.Error()}, "", 0)
		}
		return
	}
	decide("installing", rel.Latest, "installed; restarting")
	go func() {
		time.Sleep(time.Second)
		os.Exit(0) // systemd starts the new binary
	}()
}

// checkRelease asks for the latest release (a variable for tests).
var checkRelease = func(s *Server, ctx context.Context) ReleaseInfo { return s.checkRelease(ctx, true) }

// installRelease downloads, checks and swaps in a release (no restart).
func (s *Server) installRelease(ctx context.Context, version, who string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	dctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	rc, url, sum, err := s.releaseSource(dctx, version)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer rc.Close()
	_, err = s.installBinary(dctx, exe, rc, url, sum, who)
	return err
}
