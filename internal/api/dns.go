package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"passify/internal/dns"
	"passify/internal/store"
)

func (s *Server) dnsOverview(ctx context.Context) (map[string]any, error) {
	conns, err := s.dns.Connections(ctx)
	if err != nil {
		return nil, err
	}
	addr, err := s.dns.Address(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"connections": conns, "address": addr, "hosts": s.dns.Status()}, nil
}

func (s *Server) getDNS(w http.ResponseWriter, r *http.Request) error {
	out, err := s.dnsOverview(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

// resync applies a DNS settings change right away and answers with the
// new state. Provider errors land in the host statuses, not in the reply.
func (s *Server) resync(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if _, err := s.eng.SyncDNS(ctx); err != nil {
		s.log.Warn("dns sync failed", "err", err)
	}
	return s.getDNS(w, r)
}

func (s *Server) addDNSConnection(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Provider string `json:"provider"`
		Name     string `json:"name"`
		Token    string `json:"token"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if req.Provider == "" {
		req.Provider = "cloudflare"
	}
	if _, err := s.dns.AddConnection(r.Context(), req.Provider, req.Name, req.Token); err != nil {
		return errf(400, "dns_connection", "create a Cloudflare API token with Zone · Read and DNS · Edit", "%s", err)
	}
	return s.resync(w, r)
}

func (s *Server) removeDNSConnection(w http.ResponseWriter, r *http.Request) error {
	if err := s.dns.RemoveConnection(r.Context(), r.PathValue("id")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errf(404, "not_found", "", "no such DNS connection")
		}
		return err
	}
	return s.resync(w, r)
}

func (s *Server) setDNSAddress(w http.ResponseWriter, r *http.Request) error {
	var a dns.Address
	if err := readJSON(r, &a); err != nil {
		return err
	}
	if err := s.dns.SetAddress(r.Context(), a); err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	return s.resync(w, r)
}

func (s *Server) detectDNSAddress(w http.ResponseWriter, r *http.Request) error {
	ip, err := dns.DetectIPv4(r.Context())
	if err != nil {
		return errf(502, "detect_failed", "enter the address yourself", "could not detect the public address: %s", err)
	}
	writeJSON(w, 200, map[string]string{"ipv4": ip})
	return nil
}

func (s *Server) syncDNS(w http.ResponseWriter, r *http.Request) error { return s.resync(w, r) }

func (s *Server) takeOverDNS(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Host string `json:"host"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if req.Host == "" {
		return errf(400, "invalid", "", "host is required")
	}
	if err := s.dns.TakeOver(r.Context(), req.Host); err != nil {
		return err
	}
	return s.resync(w, r)
}
