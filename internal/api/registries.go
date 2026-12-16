package api

import (
	"net/http"
	"strings"

	"passify/internal/engine"
)

// Logins for private image registries (see engine/registries.go).

func (s *Server) listRegistries(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.eng.Registries(r.Context())
	if err != nil {
		return err
	}
	if rs == nil {
		rs = []engine.Registry{}
	}
	writeJSON(w, 200, rs)
	return nil
}

// putRegistry saves a login after trying it: PUT {"username","password"}.
func (s *Server) putRegistry(w http.ResponseWriter, r *http.Request) error {
	host := engine.RegistryHost(r.PathValue("host"))
	if host == "" {
		return errf(400, "invalid", "a host like ghcr.io, docker.io or registry.example.com:5000", "%q isn't a registry", r.PathValue("host"))
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Username, req.Password = strings.TrimSpace(req.Username), strings.TrimSpace(req.Password)
	if req.Username == "" || req.Password == "" {
		return errf(400, "bad_request", "for GitHub: your user name and a personal access token (classic) with read:packages", "a user name and a password or token are required")
	}
	if err := s.eng.SaveRegistry(r.Context(), engine.Registry{Host: host, Username: req.Username, Password: req.Password}); err != nil {
		return errf(422, "login_failed", "check the user name and that the token may read packages", "%v", err)
	}
	s.log.Info("registry login saved", "registry", host, "user", req.Username, "by", actor(r))
	return s.listRegistries(w, r)
}

func (s *Server) deleteRegistry(w http.ResponseWriter, r *http.Request) error {
	host := engine.RegistryHost(r.PathValue("host"))
	had, err := s.eng.RemoveRegistry(r.Context(), host)
	if err != nil {
		return err
	}
	if !had {
		return errf(404, "not_found", "", "no login for %s", r.PathValue("host"))
	}
	s.log.Info("registry login removed", "registry", host, "by", actor(r))
	w.WriteHeader(204)
	return nil
}
