package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"passify/internal/spec"
)

// An older version ignores protection it doesn't know. It is only installed
// after the person has read which domains that opens.
func TestOlderVersionIsRefused(t *testing.T) {
	f := fullServer(t)
	s := f.s
	s.version = "2.0.0"
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	for name, sp := range map[string]*spec.Service{
		"shop": {Kind: spec.KindApp, Image: "nginx", Domains: []spec.Domain{
			{Host: "staff.example.com", Port: 80, DomainOptions: spec.DomainOptions{Access: spec.AccessPassword}},
			{Host: "office.example.com", Port: 80, DomainOptions: spec.DomainOptions{Allow: []string{"203.0.113.7"}}},
			{Host: "www.example.com", DomainOptions: spec.DomainOptions{Redirect: &spec.Redirect{To: "example.com"}}},
			{Host: "example.com", Port: 80, DomainOptions: spec.DomainOptions{Access: spec.AccessPublic}},
		}},
		"files": {Kind: spec.KindBucket, Bucket: &spec.Bucket{Shared: true}},
	} {
		f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "environment": "production", "name": name, "spec": sp}, nil)
	}

	err := s.refuseOlder(t.Context(), "1.6.4")
	if !isCode(err, "older_version") {
		t.Fatalf("1.6.4 over 2.0.0: %v", err)
	}
	msg := err.Error()
	at := -1
	for _, want := range []string{"1.6.4 is older than 2.0.0", "Open to everyone", "staff.example.com, office.example.com", "No longer redirected: www.example.com", "acme.production.files"} {
		i := strings.Index(msg, want)
		if i <= at {
			t.Errorf("%q is missing or out of order in %q", want, msg)
		}
		at = i
	}
	if strings.Contains(msg, ", example.com") {
		t.Errorf("a public domain is named: %q", msg)
	}

	// What the older version knows too is no loss.
	if err := s.refuseOlder(t.Context(), "1.9.0"); err == nil || !strings.Contains(err.Error(), "staff.example.com") {
		t.Errorf("1.9.0: %v", err)
	}
	s.version = "2.1.0"
	if err := s.refuseOlder(t.Context(), "2.0.3"); !isCode(err, "older_version") || strings.Contains(err.Error(), "staff.example.com") {
		t.Errorf("2.0.3 over 2.1.0: %v", err)
	}
	for _, ver := range []string{"2.1.0", "2.1.0-try.ab12", "2.2.0", "10.0.0", "dev"} {
		if err := s.refuseOlder(t.Context(), ver); err != nil {
			t.Errorf("%s over 2.1.0: %v", ver, err)
		}
	}
}

func TestInstallOlderOnlyWhenAsked(t *testing.T) {
	bin := fakeBin("/dev/null") // 9.9.9
	s, exe := installServer(t)
	s.version = "10.0.0"
	if _, err := s.installBinary(t.Context(), exe, bytes.NewReader(bin), "upload", "", "t", time.Second, false); !isCode(err, "older_version") {
		t.Fatalf("not asked: %v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old" {
		t.Error("it is installed")
	}
	nothingLeft(t, exe)
	if rec, err := s.installBinary(t.Context(), exe, bytes.NewReader(bin), "upload", "", "t", time.Second, true); err != nil || rec.To != "9.9.9" {
		t.Errorf("asked: %+v %v", rec, err)
	}
}

// The request itself carries the yes.
func TestUpdateAsksBeforeOlder(t *testing.T) {
	defer func(old func() (bool, string)) { selfUpdatable = old }(selfUpdatable)
	selfUpdatable = func() (bool, string) { return true, "" }
	s, _ := installServer(t)
	s.version = "10.0.0"
	r := httptest.NewRequest("POST", "/api/v1/system/update", bytes.NewReader(fakeBin("/dev/null")))
	r.Header.Set("Content-Type", "application/octet-stream")
	if err := s.update(httptest.NewRecorder(), r); !isCode(err, "older_version") {
		t.Errorf("%v", err)
	}
}

// Once a version is up, a later failure must not bring the old one back.
func TestStartedVersionIsProven(t *testing.T) {
	s, _ := installServer(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(exe + ".pending")
	if err := os.WriteFile(exe+".pending", []byte("2.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.version = "2.0.0"
	rec, _ := json.Marshal(UpdateRecord{From: "1.6.4", To: "2.0.0", State: "restarting"})
	if err := s.st.SetSetting(t.Context(), keyUpdate, rec); err != nil {
		t.Fatal(err)
	}
	s.FinishUpdate(t.Context())
	if _, err := os.Stat(exe + ".pending"); err == nil {
		t.Error("it still counts as unproven")
	}
	var got UpdateRecord
	raw, _ := s.st.Setting(t.Context(), keyUpdate)
	if _ = json.Unmarshal(raw, &got); got.State != "done" {
		t.Errorf("state %q", got.State)
	}
}
