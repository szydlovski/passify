package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// An update asked for by anyone but a person in the panel (an assistant
// over MCP, a script with the API token) waits here until a person
// approves or declines it in the panel. One request at a time; a new one
// replaces the last.

const updateRequestTTL = time.Hour

type updateSource struct {
	URL     string `json:"url,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Release string `json:"release,omitempty"`
}

type UpdateRequest struct {
	ID      string       `json:"id"`
	Source  updateSource `json:"source"`
	Actor   string       `json:"actor"`
	At      time.Time    `json:"at"`
	Expires time.Time    `json:"expiresAt"`
}

type updateRequests struct {
	mu  sync.Mutex
	cur *UpdateRequest
}

func (u *updateRequests) ask(src updateSource, actor string) UpdateRequest {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	now := time.Now().UTC()
	req := &UpdateRequest{ID: "upd_" + hex.EncodeToString(b), Source: src, Actor: actor, At: now, Expires: now.Add(updateRequestTTL)}
	u.mu.Lock()
	u.cur = req
	u.mu.Unlock()
	return *req
}

func (u *updateRequests) get() *UpdateRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cur != nil && time.Now().After(u.cur.Expires) {
		u.cur = nil
	}
	if u.cur == nil {
		return nil
	}
	c := *u.cur
	return &c
}

// take removes the request with id, if it is the current one.
func (u *updateRequests) take(id string) *UpdateRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cur == nil || u.cur.ID != id || time.Now().After(u.cur.Expires) {
		return nil
	}
	c := *u.cur
	u.cur = nil
	return &c
}

// getUpdateRequest: GET /api/v1/system/update/request.
func (s *Server) getUpdateRequest(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, map[string]any{"request": s.updates.get()})
	return nil
}

// approveUpdateRequest: POST /api/v1/system/update/request/{id}/approve.
// People only: an assistant can ask for an update, never approve one.
func (s *Server) approveUpdateRequest(w http.ResponseWriter, r *http.Request) error {
	if !byPerson(r) {
		return errf(403, "people_only", "ask a person to approve it in the panel", "only a person signed in to the panel can approve an update")
	}
	info := s.systemInfo(r.Context())
	if !info.CanUpdate {
		return errf(409, "cannot_update", "", "%s", info.Why)
	}
	if n := s.runner.Running(); n > 0 {
		return errf(409, "busy", "wait for running operations to finish", "%d %s still running", n, map[bool]string{true: "operation is", false: "operations are"}[n == 1])
	}
	req := s.updates.take(r.PathValue("id"))
	if req == nil {
		return errf(404, "not_found", "", "no such update request (it may have expired)")
	}
	s.log.Info("update approved", "requested_by", req.Actor, "approved_by", actor(r))
	return s.installFrom(w, r, req.Source)
}

// declineUpdateRequest: DELETE /api/v1/system/update/request/{id}.
func (s *Server) declineUpdateRequest(w http.ResponseWriter, r *http.Request) error {
	if s.updates.take(r.PathValue("id")) == nil {
		return errf(404, "not_found", "", "no such update request")
	}
	writeJSON(w, 200, map[string]any{"request": nil})
	return nil
}
