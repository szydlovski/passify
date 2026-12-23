package api

import (
	"compress/gzip"
	"io"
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

// The panel's scripts and styles go out compressed: a first visit over a slow
// connection takes a third of the time.
func TestPanelFilesAreCompressed(t *testing.T) {
	s := testServer(t)
	body := strings.Repeat("panel ", 500)
	s.panel = fstest.MapFS{
		"index.html":       {Data: []byte("<html>panel</html>")},
		"assets/app.js":    {Data: []byte(body)},
		"assets/app.css":   {Data: []byte(body)},
		"assets/app.woff2": {Data: []byte(body)},
	}
	h := s.Handler()
	for _, tc := range []struct {
		path, accept, rng string
		packed            bool
	}{
		{"/assets/app.js", "gzip, deflate, br", "", true},
		{"/assets/app.js", "br, gzip;q=0.5", "", true},
		{"/assets/app.css", "gzip", "", true},
		{"/assets/app.js", "", "", false},
		{"/assets/app.js", "gzip;q=0", "", false},
		{"/assets/app.js", "gzip", "bytes=0-9", false},
		{"/assets/app.woff2", "gzip", "", false}, // is compressed already
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Accept-Encoding", tc.accept)
		if tc.rng != "" {
			req.Header.Set("Range", tc.rng)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding") == "gzip"; got != tc.packed {
			t.Errorf("%+v: compressed %v", tc, got)
			continue
		}
		if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("%+v: cached as %q", tc, rec.Header().Get("Cache-Control"))
		}
		if !tc.packed {
			continue
		}
		z, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(z); err != nil || string(got) != body {
			t.Errorf("%+v: %d bytes, %v", tc, len(got), err)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/") || rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%+v: %v", tc, rec.Header())
		}
	}
}
