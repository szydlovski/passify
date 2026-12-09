package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"passify/internal/secret"
	"passify/internal/store"
)

// A release is read anonymously when no App can see the repo, and an asset
// download follows GitHub's redirect to storage.
func TestLatestReleaseAndAsset(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credentials must not follow the redirect to storage")
		}
		w.Write([]byte("BINARY"))
	}))
	defer storage.Close()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/passify/releases/latest":
			json.NewEncoder(w).Encode(map[string]any{"tag_name": "v0.2.0", "name": "0.2.0", "html_url": "https://github.com/o/passify/releases/v0.2.0",
				"assets": []map[string]any{{"id": 9, "name": "passifyd-linux-amd64", "size": 6}}})
		case "/repos/o/passify/releases/assets/9":
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Errorf("accept %q", r.Header.Get("Accept"))
			}
			http.Redirect(w, r, storage.URL+"/blob", http.StatusFound)
		case "/repos/o/missing/releases/latest":
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"Not Found"}`))
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()
	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "key"))
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := New(st)
	c.api = gh.URL
	ctx := context.Background()

	r, err := c.LatestRelease(ctx, "o/passify")
	if err != nil || r.Tag != "v0.2.0" || len(r.Assets) != 1 {
		t.Fatalf("release %+v %v", r, err)
	}
	rc, err := c.DownloadAsset(ctx, "o/passify", 9)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "BINARY" {
		t.Fatalf("asset %q", b)
	}
	if _, err := c.LatestRelease(ctx, "o/missing"); err == nil {
		t.Fatal("a repo without releases must be an error")
	}
}
