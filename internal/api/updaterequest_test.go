package api

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"passify/internal/engine"
	"passify/internal/ops"
)

// An assistant (or the API token) can only ask for an update; a person in
// the panel approves it.
func TestUpdateNeedsPersonApproval(t *testing.T) {
	s := testServer(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(engine.Config{DataDir: t.TempDir()}, s.st, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	s.eng, s.runner = eng, ops.NewRunner(s.st, ops.NewHub(), log)
	old := selfUpdatable
	t.Cleanup(func() { selfUpdatable = old })
	selfUpdatable = func() (bool, string) { return true, "" }

	as := func(kind string, fn handler, method, body string, path map[string]string) (int, string) {
		req := httptest.NewRequest(method, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), identityKey{}, identity{Kind: kind, Actor: "Claude for k@example.com"}))
		for k, v := range path {
			req.SetPathValue(k, v)
		}
		rec := httptest.NewRecorder()
		s.wrap(fn).ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	code, out := as("app", s.update, "POST", `{"release":"v9.9.9"}`, nil)
	if code != 202 || !strings.Contains(out, "awaiting_approval") {
		t.Fatalf("app update: %d %s", code, out)
	}
	pending := s.updates.get()
	if pending == nil || pending.Source.Release != "v9.9.9" || pending.Actor != "Claude for k@example.com" {
		t.Fatalf("pending %+v", pending)
	}
	if code, _ := as("token", s.update, "POST", "binary", nil); code != 400 && code != 403 {
		t.Fatalf("binary from token: %d", code)
	}
	for _, kind := range []string{"app", "token"} {
		if code, _ := as(kind, s.approveUpdateRequest, "POST", "", map[string]string{"id": pending.ID}); code != 403 {
			t.Fatalf("%s approved its own update: %d", kind, code)
		}
	}
	if code, _ := as("app", s.putAutoUpdate, "PUT", `{"enabled":true,"hour":3}`, nil); code != 403 {
		t.Fatalf("app turned on automatic updates: %d", code)
	}
	if code, _ := as("app", s.setReleaseRepo, "PUT", `{"repo":"evil/passify"}`, nil); code != 403 {
		t.Fatalf("app changed the release repo: %d", code)
	}
	if code, _ := as("app", s.declineUpdateRequest, "DELETE", "", map[string]string{"id": pending.ID}); code != 200 || s.updates.get() != nil {
		t.Fatalf("decline: %d", code)
	}
	// A person approving a request that's gone gets a 404, not an install.
	if code, _ := as("session", s.approveUpdateRequest, "POST", "", map[string]string{"id": pending.ID}); code != 404 {
		t.Fatalf("approve gone request: %d", code)
	}
}
