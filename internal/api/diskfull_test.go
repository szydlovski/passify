package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A request that fails because the disk is full says so, but only to someone
// signed in.
func TestDiskFullError(t *testing.T) {
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.wrap(func(http.ResponseWriter, *http.Request) error {
		return errors.New("insert: database or disk is full (13)")
	})
	req := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 500 || strings.Contains(w.Body.String(), "full") {
		t.Errorf("signed out: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), identityKey{}, identity{})))
	if w.Code != 507 || !strings.Contains(w.Body.String(), "the server's disk is full") {
		t.Errorf("signed in: %d %s", w.Code, w.Body)
	}
}
