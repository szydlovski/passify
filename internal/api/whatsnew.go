package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"passify"
	"passify/internal/changelog"
)

// After an update the panel shows each person once what changed since they
// last looked. The notes are the CHANGELOG.md built into this binary, so they
// are there without internet and for a build installed from a file.

const (
	keyVersion  = "system.version"  // versionRecord
	keyWhatsNew = "system.whatsNew" // person → newest version they read about
	// Someone who never saw any notes gets the last update's, unless it is
	// old news by now.
	whatsNewFor = 30 * 24 * time.Hour
)

// versionRecord is the version that ran last and what it replaced.
type versionRecord struct {
	Version string    `json:"version"`
	From    string    `json:"from,omitempty"` // "" when unknown
	Updated bool      `json:"updated,omitempty"`
	At      time.Time `json:"at"`
}

var (
	whatsNewMu sync.Mutex
	// builtIn is the changelog of this binary (a variable for tests).
	builtIn = func() []changelog.Section { return changelog.Parse(passify.Changelog) }
)

// noteVersion runs at boot and remembers which version this one replaced,
// however it was installed: by the panel, the CLI, or by hand.
func (s *Server) noteVersion(ctx context.Context) {
	var old versionRecord
	if raw, err := s.st.Setting(ctx, keyVersion); err == nil {
		_ = json.Unmarshal(raw, &old)
	}
	if old.Version == s.version {
		return
	}
	now := versionRecord{Version: s.version, At: time.Now().UTC()}
	switch {
	case changelog.Newer(old.Version, s.version):
		// Back to an older version: nothing new.
	case old.Version != "":
		now.From, now.Updated = old.Version, true
		// Two updates before someone looked: show them both. Whoever did
		// look has their own mark.
		if old.Updated && old.From != "" && time.Since(old.At) < whatsNewFor {
			now.From = old.From
		}
	default:
		// The first start of a version that keeps this record. An older one
		// left its own of the update, or was replaced by hand.
		var rec UpdateRecord
		if raw, err := s.st.Setting(ctx, keyUpdate); err == nil && json.Unmarshal(raw, &rec) == nil && rec.To == s.version {
			now.From, now.Updated = rec.From, true
		} else if ps, err := s.st.Projects(ctx); err == nil && len(ps) > 0 {
			now.Updated = true
		}
	}
	b, _ := json.Marshal(now)
	if err := s.st.SetSetting(ctx, keyVersion, b); err != nil {
		s.log.Warn("couldn't remember the running version", "err", err)
	}
}

func (s *Server) whatsNewSeen(ctx context.Context) map[string]string {
	seen := map[string]string{}
	if raw, err := s.st.Setting(ctx, keyWhatsNew); err == nil {
		_ = json.Unmarshal(raw, &seen)
	}
	return seen
}

// whatsNew is what changed since this person last looked; empty when
// nothing did.
func (s *Server) whatsNew(ctx context.Context, who string) []changelog.Section {
	all := builtIn()
	if seen := s.whatsNewSeen(ctx)[who]; seen != "" {
		return changelog.Between(all, seen, "")
	}
	var v versionRecord
	if raw, err := s.st.Setting(ctx, keyVersion); err == nil {
		_ = json.Unmarshal(raw, &v)
	}
	if !v.Updated || time.Since(v.At) > whatsNewFor {
		return []changelog.Section{}
	}
	if _, ok := changelog.Number(v.From); ok {
		return changelog.Between(all, v.From, "")
	}
	return all[:min(1, len(all))]
}

func person(r *http.Request) string {
	id, _ := identityOf(r.Context())
	return id.Who
}

// getChangelog: GET /api/v1/system/changelog?from=&to=
func (s *Server) getChangelog(w http.ResponseWriter, r *http.Request) error {
	from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
	for _, v := range []string{from, to} {
		if _, ok := changelog.Number(v); v != "" && !ok {
			return errf(400, "invalid", "write it as 1.6.4", "%q isn't a version", v)
		}
	}
	if from == "" {
		from = "0.0.0"
	}
	writeJSON(w, 200, map[string]any{"version": s.version, "versions": changelog.Between(builtIn(), from, to)})
	return nil
}

// getWhatsNew: GET /api/v1/system/whats-new
func (s *Server) getWhatsNew(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, map[string]any{"version": s.version, "versions": s.whatsNew(r.Context(), person(r))})
	return nil
}

// seenWhatsNew: POST /api/v1/system/whats-new/seen
func (s *Server) seenWhatsNew(w http.ResponseWriter, r *http.Request) error {
	whatsNewMu.Lock()
	defer whatsNewMu.Unlock()
	seen := s.whatsNewSeen(r.Context())
	seen[person(r)] = changelog.Newest(builtIn())
	b, _ := json.Marshal(seen)
	if err := s.st.SetSetting(r.Context(), keyWhatsNew, b); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
