package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

// Deploy tokens let a CI job deploy, and nothing else: each names the
// services it may deploy. A token can start a deploy of those (also of
// another tag or digest of the image they run) and follow it. It reads no
// settings, variables or logs of a running service.

const (
	settingDeployTokens = "deploy-tokens"
	deployTokenPrefix   = "pfd_"
)

type deployToken struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Hash      string    `json:"hash,omitempty"`
	Services  []string  `json:"services"` // ids
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	LastUsed  time.Time `json:"lastUsed,omitzero"`
}

// deployTokenRoutes are the requests a deploy token may make, and whether
// {id} is a service or an operation.
var deployTokenRoutes = map[string]string{
	"POST /api/v1/services/{id}/deploy": "service",
	"GET /api/v1/operations/{id}":       "operation",
	"GET /api/v1/operations/{id}/logs":  "operation",
}

// deployTokenAllowed refuses everything outside a deploy token's services.
func (s *Server) deployTokenAllowed(r *http.Request, id identity) *apiError {
	what, ok := deployTokenRoutes[r.Pattern]
	if !ok {
		return errf(403, "deploy_only", "a deploy token can start and follow deploys of its services; use the API token for the rest", "a deploy token can't do this")
	}
	var serviceID string
	switch what {
	case "service":
		if v, err := s.loadService(r.Context(), r.PathValue("id")); err == nil {
			serviceID = v.ID
		}
	case "operation":
		if op, err := s.st.Op(r.Context(), r.PathValue("id")); err == nil {
			serviceID = op.ServiceID
		}
	}
	if serviceID == "" || !slices.Contains(id.Services, serviceID) {
		// The same answer for "not yours" and "not there".
		return errf(403, "not_allowed", "add the service to a deploy token under Settings → Access", "this deploy token has no access to %s", r.PathValue("id"))
	}
	return nil
}

var deployTokenMu sync.Mutex // serializes changes to the stored list

func (s *Server) deployTokens(ctx context.Context) ([]deployToken, error) {
	if s.st == nil {
		return nil, nil
	}
	b, err := s.st.Setting(ctx, settingDeployTokens)
	if errors.Is(err, store.ErrNotFound) || len(b) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ts []deployToken
	return ts, json.Unmarshal(b, &ts)
}

func (s *Server) changeDeployTokens(ctx context.Context, change func([]deployToken) []deployToken) error {
	deployTokenMu.Lock()
	defer deployTokenMu.Unlock()
	ts, err := s.deployTokens(ctx)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(change(ts))
	return s.st.SetSetting(ctx, settingDeployTokens, b)
}

func (s *Server) deployTokenIdentity(ctx context.Context, got string) (identity, bool) {
	if !strings.HasPrefix(got, deployTokenPrefix) {
		return identity{}, false
	}
	ts, err := s.deployTokens(ctx)
	if err != nil {
		return identity{}, false
	}
	hash := []byte(hashSecret(got))
	for _, t := range ts {
		if subtle.ConstantTimeCompare(hash, []byte(t.Hash)) != 1 {
			continue
		}
		if now := time.Now().UTC(); now.Sub(t.LastUsed) > 5*time.Minute {
			_ = s.changeDeployTokens(ctx, func(ts []deployToken) []deployToken {
				for i := range ts {
					if ts[i].ID == t.ID {
						ts[i].LastUsed = now
					}
				}
				return ts
			})
		}
		return identity{Kind: "deploy-token", Who: "deploy token", Actor: t.Name + " (deploy token)", Services: append([]string{}, t.Services...)}, true
	}
	return identity{}, false
}

type deployTokenView struct {
	deployToken
	// Names are the services as project.environment.name; one that was
	// deleted is left out.
	Names []string `json:"names"`
}

func (s *Server) viewDeployToken(ctx context.Context, t deployToken) deployTokenView {
	t.Hash = ""
	v := deployTokenView{deployToken: t, Names: []string{}}
	for _, id := range t.Services {
		if sv, err := s.st.Service(ctx, id); err == nil {
			v.Names = append(v.Names, target(sv))
		}
	}
	return v
}

func (s *Server) listDeployTokens(w http.ResponseWriter, r *http.Request) error {
	ts, err := s.deployTokens(r.Context())
	if err != nil {
		return err
	}
	out := []deployTokenView{}
	for _, t := range ts {
		out = append(out, s.viewDeployToken(r.Context(), t))
	}
	writeJSON(w, 200, out)
	return nil
}

// createDeployToken makes a token for the named services: POST
// {"name":"GitHub Actions","services":["acme.production.api"]}. The answer
// shows it once.
func (s *Server) createDeployToken(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name     string   `json:"name"`
		Services []string `json:"services"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 60 {
		return errf(400, "bad_request", `say what uses it, e.g. "GitHub Actions"`, "the token needs a name of at most 60 characters")
	}
	if len(req.Services) == 0 {
		return errf(400, "bad_request", "name them as project.environment.name", "a deploy token needs at least one service")
	}
	t := deployToken{ID: store.NewID("dtk"), Name: req.Name, CreatedAt: time.Now().UTC(), CreatedBy: actor(r)}
	for _, ref := range req.Services {
		v, err := s.loadService(r.Context(), ref)
		if errors.Is(err, store.ErrNotFound) {
			return errf(404, "not_found", "name services as project.environment.name", "no service %s", ref)
		}
		if err != nil {
			return err
		}
		if !slices.Contains(t.Services, v.ID) {
			t.Services = append(t.Services, v.ID)
		}
	}
	tok := deployTokenPrefix + randomString(32)
	t.Hash = hashSecret(tok)
	if err := s.changeDeployTokens(r.Context(), func(ts []deployToken) []deployToken { return append(ts, t) }); err != nil {
		return err
	}
	s.log.Info("deploy token created", "name", t.Name, "services", len(t.Services), "by", actor(r), "ip", s.clientIP(r))
	writeJSON(w, 201, struct {
		deployTokenView
		Token string `json:"token"`
	}{s.viewDeployToken(r.Context(), t), tok})
	return nil
}

func (s *Server) deleteDeployToken(w http.ResponseWriter, r *http.Request) error {
	id, found := r.PathValue("id"), false
	err := s.changeDeployTokens(r.Context(), func(ts []deployToken) []deployToken {
		return slices.DeleteFunc(ts, func(t deployToken) bool {
			found = found || t.ID == id
			return t.ID == id
		})
	})
	if err != nil {
		return err
	}
	if !found {
		return errf(404, "not_found", "", "no deploy token %s", id)
	}
	s.log.Info("deploy token removed", "id", id, "by", actor(r))
	w.WriteHeader(204)
	return nil
}
