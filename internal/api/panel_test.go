package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// A page opened before an update asks for files the new version no longer
// has. It must get a 404, not the panel's page dressed up as a script.
func TestMissingPanelFileIsNotFound(t *testing.T) {
	s := testServer(t)
	s.panel = fstest.MapFS{
		"index.html":    {Data: []byte("<html>panel</html>")},
		"assets/new.js": {Data: []byte("new")},
	}
	h := s.Handler()
	for path, want := range map[string]int{"/assets/new.js": 200, "/assets/old.js": 404, "/p/shop/production": 200} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
		if want == 404 && (strings.Contains(rec.Body.String(), "panel") || strings.Contains(rec.Header().Get("Cache-Control"), "immutable")) {
			t.Errorf("%s: %q cached as %q", path, rec.Body, rec.Header().Get("Cache-Control"))
		}
	}
}
