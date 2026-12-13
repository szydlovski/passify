package cli

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeployFolderAndGenerate(t *testing.T) {
	var files []string
	var generate map[string]map[string]string
	var hs *httptest.Server
	hs = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/services/shop.production.site/upload-url":
			json.NewEncoder(w).Encode(map[string]string{"url": hs.URL + "/api/v1/uploads/up_1"})
		case r.Method == "PUT" && r.URL.Path == "/api/v1/uploads/up_1":
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				w.WriteHeader(400)
				return
			}
			tr := tar.NewReader(gz)
			for {
				h, err := tr.Next()
				if err != nil {
					break
				}
				files = append(files, h.Name)
			}
			w.WriteHeader(202)
			json.NewEncoder(w).Encode(map[string]string{"operation": "op_1"})
		case r.URL.Path == "/api/v1/operations/op_1":
			json.NewEncoder(w).Encode(map[string]string{"id": "op_1", "kind": "deploy", "target": "shop.production.site", "state": "queued"})
		case r.Method == "PUT" && r.URL.Path == "/api/v1/projects/shop/variables":
			var body struct {
				Generate map[string]map[string]string `json:"generate"`
			}
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &body)
			generate = body.Generate
			json.NewEncoder(w).Encode(map[string]any{"redeploy": []string{}})
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"not_found","message":"not found"}}`)
		}
	}))
	t.Cleanup(hs.Close)
	t.Setenv("PASSIFY_CONFIG", filepath.Join(t.TempDir(), "cli.json"))
	t.Setenv("PASSIFY_SERVER", hs.URL)
	t.Setenv("PASSIFY_TOKEN", "tok_123")

	folder := t.TempDir()
	os.WriteFile(filepath.Join(folder, "index.html"), []byte("<h1>hi</h1>"), 0o644)
	out := run(t, newApp(nil), "deploy", "shop.production.site", "--dir", folder, "--no-wait")
	if !strings.Contains(out, "deploy shop.production.site started: op_1") || len(files) != 1 || !strings.HasSuffix(files[0], "index.html") {
		t.Fatalf("deploy --dir: %s %v", out, files)
	}
	if err := newApp(nil).main(t.Context(), []string{"deploy", "shop.production.site", "--dir", filepath.Join(folder, "missing")}); err == nil {
		t.Fatal("missing folder accepted")
	}

	run(t, newApp(nil), "vars", "generate", "shop", "production", "KEY=hex:64", "SESSION")
	if g := generate["production"]; g["KEY"] != "hex:64" || g["SESSION"] != "" || len(g) != 2 {
		t.Fatalf("generate body: %v", generate)
	}
}
