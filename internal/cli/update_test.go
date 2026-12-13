package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestUpdateUploadsAndWaits(t *testing.T) {
	f := newFakeAPI(t)
	var mu sync.Mutex
	gets := 0
	f.handle("GET /system", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gets++
		switch {
		case gets == 1:
			_, _ = io.WriteString(w, `{"version":"1.4.0"}`)
		case gets == 2: // restarting: not answering yet
			w.WriteHeader(502)
		default:
			_, _ = io.WriteString(w, `{"version":"1.5.0","lastUpdate":{"state":"done","to":"1.5.0"}}`)
		}
	})
	var gotType string
	var gotLen int
	f.handle("POST /system/update", func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		gotLen = len(f.bodies["POST /system/update"])
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"from":"1.4.0","to":"1.5.0","state":"restarting"}`)
	})
	bin := filepath.Join(t.TempDir(), "passifyd")
	if err := os.WriteFile(bin, []byte(strings.Repeat("x", 4096)), 0o755); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := cli("update", "--file", bin)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if gotType != "application/octet-stream" || gotLen != 4096 {
		t.Errorf("upload sent %q, %d bytes", gotType, gotLen)
	}
	contains(t, "stderr", stderr, "Installing Passify 1.5.0 (was 1.4.0)")
	contains(t, "stdout", out, "Passify 1.5.0 is running.")

	// A release by version, and a rollback is an error.
	mu.Lock()
	gets = 0
	mu.Unlock()
	f.handle("GET /system", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":"1.4.0","lastUpdate":{"state":"rolled_back","message":"1.5.1 didn't start; back on 1.4.0"}}`)
	})
	f.on("POST /system/update", `{"from":"1.4.0","to":"1.5.1"}`)
	_, _, err = cli("update", "v1.5.1")
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Errorf("rollback: %v", err)
	}
	var body map[string]string
	_ = json.Unmarshal([]byte(f.bodies["POST /system/update"]), &body)
	if body["release"] != "1.5.1" {
		t.Errorf("release body %v", body)
	}
	if _, _, err := cli("update", "1.5.1", "--file", bin); err == nil {
		t.Error("version and --file together should be refused")
	}
}
