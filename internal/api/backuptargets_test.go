package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/backup"
)

// Folder and SFTP locations through the API: checked before they are saved,
// and their secrets never come back.
func TestStorageTypes(t *testing.T) {
	f := fullServer(t)
	dir := t.TempDir()
	folder := map[string]any{"name": "NAS", "type": "folder", "folder": map[string]any{"path": dir}}
	var e struct{ Error apiError }
	fail := func(path string, body any) {
		t.Helper()
		e.Error = apiError{}
		if err := json.Unmarshal([]byte(f.want(400, "POST", path, body, nil)), &e); err != nil {
			t.Fatal(err)
		}
	}
	fail("/api/v1/storage", folder)
	if e.Error.Code != "storage_failed" || !strings.Contains(e.Error.Message, "own disk") || !strings.Contains(e.Error.Hint, "mount the share") {
		t.Errorf("a folder on this disk: %+v", e.Error)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("wrote into it anyway: %v", ents)
	}
	folder["folder"] = map[string]any{"path": dir, "sameDisk": true}
	var nas storageView
	f.want(200, "POST", "/api/v1/storage", folder, &nas)
	if nas.Type != "folder" || nas.Folder == nil || nas.Folder.Path != dir || nas.SFTP != nil {
		t.Fatalf("%+v", nas)
	}
	f.want(400, "POST", "/api/v1/storage/test", map[string]any{"name": "x", "type": "ftp"}, nil)
	fail("/api/v1/storage/hostkey", map[string]any{"host": "127.0.0.1", "port": 1})
	if e.Error.Code != "storage_failed" {
		t.Errorf("%+v", e.Error)
	}

	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	l, err := f.s.backups.SaveLocation(context.Background(), backup.Location{Name: "Other", Type: "sftp",
		SFTP: &backup.SFTPConfig{Host: "127.0.0.1", Port: 1, User: "u", Password: "canary-password", Path: "p", HostKey: key}})
	if err != nil {
		t.Fatal(err)
	}
	raw := f.raw("GET", "/api/v1/storage", "tok_full", nil, nil).Body.String()
	if strings.Contains(raw, "canary") || !strings.Contains(raw, `"hasPassword":true`) && !strings.Contains(raw, `"hasPassword": true`) || !strings.Contains(raw, "SHA256:") {
		t.Errorf("storage list: %s", raw)
	}
	// Unreachable, and the answer to a failed save has no secret either.
	raw = f.want(400, "PUT", "/api/v1/storage/"+l.ID, map[string]any{"name": "Other", "type": "sftp",
		"sftp": map[string]any{"host": "127.0.0.1", "port": 1, "user": "u", "path": "p", "hostKey": key}}, nil)
	if strings.Contains(raw, "canary") || !strings.Contains(raw, "can't reach") {
		t.Error(raw)
	}
}

// Several targets, per service too; the request shape of 1.6.4 still works
// and changes nothing it doesn't know about.
func TestBackupTargetsAPI(t *testing.T) {
	f := fullServer(t)
	loc := func(name string) string {
		var v storageView
		f.want(200, "POST", "/api/v1/storage", map[string]any{"name": name, "type": "folder", "folder": map[string]any{"path": t.TempDir(), "sameDisk": true}}, &v)
		return v.ID
	}
	nas, cloud := loc("NAS"), loc("Cloud")
	var v backupsView
	f.want(200, "PUT", "/api/v1/backups/system", map[string]any{"enabled": true, "hour": 3, "keepLocal": 3,
		"targets": []any{map[string]any{"storage": nas, "keepDays": 7, "keepWeeks": 4, "keepMonths": 6}, map[string]any{"storage": cloud, "keepDays": 30}}}, &v)
	ts := v.System.Targets
	if len(ts) != 2 || ts[0].Storage.Name != "NAS" || ts[0].KeepMonths != 6 || ts[1].KeepDays != 30 || v.System.Storage == nil {
		t.Fatalf("%+v", v.System)
	}
	f.want(400, "PUT", "/api/v1/backups/system", map[string]any{"enabled": true, "hour": 3, "targets": []any{map[string]any{"storage": "st_missing"}}}, nil)
	f.want(409, "DELETE", "/api/v1/storage/"+cloud, nil, nil)

	if err := os.WriteFile(filepath.Join(f.s.backups.Dir("system"), "..", "..", "master.key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.want(202, "POST", "/api/v1/backups/run", map[string]any{"kind": "system"}, nil)
	var runs struct{ Runs []backup.Run }
	for range 200 {
		f.want(200, "GET", "/api/v1/backups/system/runs?limit=5", nil, &runs)
		if len(runs.Runs) == 1 && runs.Runs[0].State != "running" && runs.Runs[0].State != "copying" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	r := runs.Runs[0]
	if r.State != "succeeded" || len(r.Items[0].Copies) != 2 {
		t.Fatalf("%+v", r)
	}
	for i, id := range []string{nas, cloud} {
		if c := r.Items[0].Copies[i]; c.Storage != id || !c.OK || c.Size != r.Items[0].Size {
			t.Errorf("copy %d: %+v", i, c)
		}
	}
	f.want(200, "GET", "/api/v1/backups/system/runs?before="+r.ID, nil, &runs)
	if len(runs.Runs) != 0 {
		t.Errorf("before the first: %+v", runs)
	}
	f.want(400, "GET", "/api/v1/backups/system/runs?before=x", nil, nil)
	f.want(202, "POST", "/api/v1/backups/copies/retry", map[string]any{"storage": nas}, nil)
	f.want(404, "POST", "/api/v1/backups/copies/retry", map[string]any{"storage": "st_missing"}, nil)

	// The way 1.6.4 asked: one location.
	f.want(200, "PUT", "/api/v1/backups/system", map[string]any{"enabled": true, "hour": 4, "keepLocal": 3, "keepDays": 12, "storage": cloud}, &v)
	if ts := v.System.Targets; len(ts) == 0 || findView(ts, cloud) == nil || findView(ts, cloud).KeepDays != 12 {
		t.Errorf("one location the old way: %+v", ts)
	}
}

func findView(ts []targetView, id string) *targetView {
	for i := range ts {
		if ts[i].Storage.ID == id {
			return &ts[i]
		}
	}
	return nil
}
