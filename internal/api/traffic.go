package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"passify/internal/proxy"
	"passify/internal/store"
)

// Traffic analytics (see internal/traffic): per service, from the proxy's
// access log. On by default; the setting turns collection off.

const keyTraffic = "traffic.enabled"

// TrafficEnabled reads the setting (default on).
func TrafficEnabled(ctx context.Context, st *store.Store) bool {
	b, err := st.Setting(ctx, keyTraffic)
	if err != nil || len(b) == 0 {
		return true
	}
	var on bool
	if json.Unmarshal(b, &on) != nil {
		return true
	}
	return on
}

// routeHook adjusts routes before the proxy loads them: previews,
// protected domains, then
// access logs for traffic analytics.
func (s *Server) routeHook(ctx context.Context, routes []proxy.Route) []proxy.Route {
	routes = s.accessRoutes(ctx, s.previewRoutes(ctx, routes))
	if s.traffic != nil && s.traffic.Enabled() {
		for i := range routes {
			if routes[i].ServiceID != "" && routes[i].Redirect == nil {
				routes[i].AccessLog = true
			}
		}
	}
	return routes
}

func trafficRange(r *http.Request) string {
	if v := r.URL.Query().Get("range"); v != "" {
		return v
	}
	return "24h"
}

// serviceTraffic: GET /api/v1/services/{id}/traffic?range=1h|24h|7d|30d
func (s *Server) serviceTraffic(w http.ResponseWriter, r *http.Request) error {
	if s.traffic == nil {
		return errf(503, "traffic_unavailable", "", "traffic analytics are not collected here")
	}
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	rep, err := s.traffic.Report(r.Context(), []string{v.ID}, trafficRange(r), time.Now())
	if err != nil {
		return errf(400, "bad_range", "", "%s", err)
	}
	writeJSON(w, 200, rep)
	return nil
}

// projectTraffic: GET /api/v1/projects/{ref}/traffic?range=&environment=
// the project's (or one environment's) traffic added up, plus each
// service's totals and sparkline.
func (s *Server) projectTraffic(w http.ResponseWriter, r *http.Request) error {
	if s.traffic == nil {
		return errf(503, "traffic_unavailable", "", "traffic analytics are not collected here")
	}
	p, err := s.st.Project(r.Context(), r.PathValue("ref"))
	if err != nil {
		return err
	}
	svcs, err := s.st.Services(r.Context(), store.ServiceFilter{ProjectID: p.ID})
	if err != nil {
		return err
	}
	env := r.URL.Query().Get("environment")
	var ids []string
	for _, v := range svcs {
		if env == "" || v.Environment == env || v.EnvID == env {
			ids = append(ids, v.ID)
		}
	}
	rng := trafficRange(r)
	rep, err := s.traffic.Report(r.Context(), ids, rng, time.Now())
	if err != nil {
		return errf(400, "bad_range", "", "%s", err)
	}
	per, err := s.traffic.Overviews(r.Context(), ids, rng, time.Now())
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"report": rep, "services": per})
	return nil
}

// getTrafficSettings: GET /api/v1/system/traffic
func (s *Server) getTrafficSettings(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, map[string]bool{"enabled": s.traffic != nil && s.traffic.Enabled()})
	return nil
}

// putTrafficSettings: PUT /api/v1/system/traffic {"enabled"}
func (s *Server) putTrafficSettings(w http.ResponseWriter, r *http.Request) error {
	if s.traffic == nil {
		return errf(503, "traffic_unavailable", "", "traffic analytics are not collected here")
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	b, _ := json.Marshal(req.Enabled)
	if err := s.st.SetSetting(r.Context(), keyTraffic, b); err != nil {
		return err
	}
	s.traffic.SetEnabled(req.Enabled)
	// The proxy logs requests only while analytics (or previews) ask.
	if err := s.eng.SyncRoutes(r.Context()); err != nil {
		s.log.Warn("traffic: reload routes", "err", err)
	}
	s.log.Info("traffic analytics", "enabled", req.Enabled, "by", actor(r))
	writeJSON(w, 200, map[string]bool{"enabled": req.Enabled})
	return nil
}
