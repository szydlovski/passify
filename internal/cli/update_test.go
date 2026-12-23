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
	// Going back to an older version is said on purpose.
	asked := ""
	f.handle("POST /system/update", func(w http.ResponseWriter, r *http.Request) {
		if asked = r.URL.Query().Get("older"); asked != "1" {
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"error":{"code":"older_version","message":"Open to everyone: staff.example.com","hint":"passify update --older"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"from":"2.0.0","to":"1.6.4"}`)
	})
	if _, _, err := cli("update", "1.6.4"); err == nil || !strings.Contains(err.Error(), "staff.example.com") || !strings.Contains(err.Error(), "--older") {
		t.Errorf("older, not asked: %v", err)
	}
	if _, _, err := cli("update", "1.6.4", "--older", "--no-wait"); err != nil || asked != "1" {
		t.Errorf("older, asked: %v %q", err, asked)
	}
	if _, _, err := cli("update", "1.5.1", "--file", bin); err == nil {
		t.Error("version and --file together should be refused")
	}
}

// What an update changes is printed before a release is installed, after a
// binary is, and on its own with --check.
func TestUpdatePrintsNotes(t *testing.T) {
	f := newFakeAPI(t)
	f.on("GET /system", `{"version":"2.0.0","lastUpdate":{"state":"done","to":"2.0.0"}}`)
	f.on("GET /system/release", `{"current":"1.6.4","latest":"2.0.0","available":true,"versions":[
		{"version":"2.0.0","notes":"- Two.\u001b[31m"},{"version":"1.7.0","notes":"- Seven."},{"version":"1.6.5","notes":""}]}`)
	f.on("GET /system/changelog", `{"versions":[{"version":"2.0.0","notes":"- From the build."}]}`)
	installs := 0
	f.handle("POST /system/update", func(w http.ResponseWriter, r *http.Request) {
		installs++
		_, _ = io.WriteString(w, `{"from":"1.6.4","to":"2.0.0"}`)
	})

	out, _, err := cli("update", "--check")
	if err != nil || installs != 0 {
		t.Fatalf("--check: %v, %d installs", err, installs)
	}
	for _, s := range []string{"2.0.0 is out; this server runs 1.6.4", "What's new in 2.0.0\n\n- Two.", "What's new in 1.7.0\n\n- Seven.", "What's new in 1.6.5\n\nNo notes"} {
		contains(t, "--check", out, s)
	}
	if strings.Contains(out, "\x1b") {
		t.Error("a terminal escape from the notes was printed")
	}

	out, _, err = cli("update", "1.7.0")
	if err != nil || installs != 1 {
		t.Fatalf("update: %v, %d installs", err, installs)
	}
	contains(t, "update", out, "What's new in 1.7.0")
	if strings.Contains(out, "in 2.0.0") {
		t.Error("updating to 1.7.0 doesn't bring 2.0.0")
	}

	bin := filepath.Join(t.TempDir(), "passifyd")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.on("GET /system", `{"version":"1.6.4","lastUpdate":{"state":"done","to":"2.0.0"}}`)
	if out, _, err = cli("update", "--file", bin); err != nil {
		t.Fatal(err)
	}
	contains(t, "--file", out, "- From the build.")

	// Notes are never a reason not to update.
	f.handle("GET /system/release", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	if _, _, err := cli("update"); err != nil {
		t.Errorf("update without notes: %v", err)
	}
	if _, _, err := cli("update", "--check"); err == nil {
		t.Error("--check can't say anything without them")
	}
}
