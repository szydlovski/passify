package api

import (
	"errors"
	"net/http"
	"strings"

	"passify/internal/github"
)

func (s *Server) githubInfo(w http.ResponseWriter, r *http.Request) error {
	if r.URL.Query().Get("fresh") != "" {
		s.gh.ForgetHook()
	}
	writeJSON(w, 200, s.gh.Info(r.Context()))
	return nil
}

func (s *Server) githubManifest(w http.ResponseWriter, r *http.Request) error {
	var req github.ManifestRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	form, err := s.gh.Manifest(req)
	if err != nil {
		return errf(400, "invalid", "", "%s", err)
	}
	writeJSON(w, 200, form)
	return nil
}

func (s *Server) githubConnect(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	info, err := s.gh.Convert(r.Context(), req.Code, req.State)
	if err != nil {
		return githubErr(err)
	}
	writeJSON(w, 200, info)
	return nil
}

func (s *Server) githubRepos(w http.ResponseWriter, r *http.Request) error {
	repos, err := s.gh.Repos(r.Context())
	if err != nil {
		return githubErr(err)
	}
	writeJSON(w, 200, repos)
	return nil
}

func (s *Server) githubDisconnect(w http.ResponseWriter, r *http.Request) error {
	if err := s.gh.Disconnect(r.Context()); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func githubErr(err error) error {
	var ae *github.APIError
	if errors.As(err, &ae) {
		return errf(502, "github", "check the GitHub App in Settings", "%s", ae)
	}
	return errf(400, "github", "", "%s", err)
}

func (s *Server) githubDetect(w http.ResponseWriter, r *http.Request) error {
	repo := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(r.URL.Query().Get("repo"), "https://github.com/"), "github.com/"), ".git")
	if strings.Count(repo, "/") != 1 {
		return errf(400, "bad_repo", "use owner/name", "%q is not a GitHub repository", repo)
	}
	d, err := s.gh.Detect(r.Context(), repo, r.URL.Query().Get("branch"))
	if err != nil {
		return githubErr(err)
	}
	writeJSON(w, 200, d)
	return nil
}

// githubWebhook points the GitHub App's push webhook at this Passify: the
// given public URL, or the panel domain.
func (s *Server) githubWebhook(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		PublicURL string `json:"publicUrl"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			return err
		}
	}
	pub := strings.TrimSpace(req.PublicURL)
	if pub == "" {
		host := s.eng.PanelHost(r.Context())
		if host == "" {
			return errf(409, "no_public_url", "set a panel domain in Settings first, or pass publicUrl", "GitHub needs a public address to send pushes to")
		}
		pub = "https://" + host
	}
	inf, err := s.gh.SetWebhook(r.Context(), pub)
	if err != nil {
		return errf(400, "github", "", "%s", err)
	}
	writeJSON(w, 200, inf)
	return nil
}
