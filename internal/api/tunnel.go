package api

import (
	"context"
	"net/http"
	"os"
	"time"
)

func (s *Server) getTunnel(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, s.dns.TunnelStatus(r.Context()))
	return nil
}

// enableTunnel creates a Cloudflare Tunnel for one DNS connection, starts
// cloudflared and moves that account's domains onto it.
func (s *Server) enableTunnel(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ConnectionID string `json:"connectionId"`
		Name         string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if req.ConnectionID == "" {
		return errf(400, "invalid", "pass connectionId from GET /api/v1/dns", "connectionId is required: the Cloudflare connection that will own the tunnel")
	}
	if req.Name == "" {
		host, _ := os.Hostname()
		req.Name = "passify-" + host
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if _, err := s.dns.EnableTunnel(ctx, req.ConnectionID, req.Name, s.eng.TunnelOrigin()); err != nil {
		return errf(400, "tunnel", "", "%s", err)
	}
	if err := s.eng.SyncTunnelAgent(ctx); err != nil {
		return errf(500, "tunnel_agent", "the tunnel exists in Cloudflare; retry with POST /api/v1/dns/tunnel/agent", "start cloudflared: %s", err)
	}
	if err := s.eng.SyncRoutes(ctx); err != nil {
		s.log.Warn("routes after tunnel", "err", err)
	}
	if _, err := s.eng.SyncDNS(ctx); err != nil {
		s.log.Warn("dns after tunnel", "err", err)
	}
	s.notify("dns")
	writeJSON(w, 200, s.dns.TunnelStatus(ctx))
	return nil
}

func (s *Server) restartTunnelAgent(w http.ResponseWriter, r *http.Request) error {
	if err := s.eng.SyncTunnelAgent(r.Context()); err != nil {
		return err
	}
	writeJSON(w, 200, s.dns.TunnelStatus(r.Context()))
	return nil
}

// disableTunnel stops cloudflared, deletes the tunnel and moves domains
// back to A records (which needs this server's public IP).
func (s *Server) disableTunnel(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	tok, err := s.dns.TunnelToken(ctx)
	if err != nil {
		return err
	}
	if tok == "" {
		return errf(404, "not_found", "", "no tunnel is set up")
	}
	if err := s.dns.DisableTunnel(ctx); err != nil {
		return errf(400, "tunnel", "", "%s", err)
	}
	if err := s.eng.SyncTunnelAgent(ctx); err != nil {
		s.log.Warn("remove cloudflared", "err", err)
	}
	_ = s.eng.SyncRoutes(ctx)
	_, _ = s.eng.SyncDNS(ctx)
	s.notify("dns")
	writeJSON(w, 200, s.dns.TunnelStatus(ctx))
	return nil
}

func (s *Server) zoneRecords(w http.ResponseWriter, r *http.Request) error {
	recs, err := s.dns.ZoneRecords(r.Context(), r.PathValue("zone"))
	if err != nil {
		return errf(400, "dns", "", "%s", err)
	}
	writeJSON(w, 200, recs)
	return nil
}

func (s *Server) deleteZoneRecord(w http.ResponseWriter, r *http.Request) error {
	rec, err := s.dns.DeleteRecord(r.Context(), r.PathValue("zone"), r.PathValue("id"))
	if err != nil {
		return errf(400, "dns", "", "%s", err)
	}
	s.log.Info("dns record deleted", "type", rec.Type, "name", rec.Name, "by", actor(r))
	s.notify("dns")
	writeJSON(w, 200, rec)
	return nil
}
