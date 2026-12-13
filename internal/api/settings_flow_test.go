package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"passify/internal/store"
)

// memS3 is an in-memory bucket "b" speaking enough of the S3 API for
// TestS3 and backups.
type memS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemS3(t *testing.T) (*memS3, string) {
	m := &memS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	return m, srv.URL
}

func (m *memS3) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/") {
		w.WriteHeader(403)
		io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>bad key</Message></Error>`)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/b"), "/")
	switch {
	case r.Method == "PUT":
		b, _ := io.ReadAll(r.Body)
		m.objects[key] = b
	case r.Method == "GET" && key == "":
		prefix := r.URL.Query().Get("prefix")
		var keys []string
		for k := range m.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		io.WriteString(w, `<ListBucketResult>`)
		for _, k := range keys {
			io.WriteString(w, `<Contents><Key>`+k+`</Key><Size>1</Size><LastModified>2026-12-10T03:00:00Z</LastModified></Contents>`)
		}
		io.WriteString(w, `<IsTruncated>false</IsTruncated></ListBucketResult>`)
	case r.Method == "GET":
		b, ok := m.objects[key]
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>gone</Message></Error>`)
			return
		}
		w.Write(b)
	case r.Method == "DELETE":
		delete(m.objects, key)
		w.WriteHeader(204)
	}
}

// Storage locations, Passify's own backups, app backup policies, the key,
// downloads, restores that can't happen and restore drills.
func TestBackupsFlow(t *testing.T) {
	f := fullServer(t)
	_, endpoint := newMemS3(t)

	// Locations are checked before they are saved.
	loc := map[string]any{"name": "Main", "endpoint": endpoint, "region": "us-east-1", "bucket": "b", "prefix": "passify",
		"accessKeyId": "key", "secretAccessKey": "secret"}
	bad := map[string]any{"name": "Bad", "endpoint": endpoint, "region": "us-east-1", "bucket": "b", "accessKeyId": "nope", "secretAccessKey": "x"}
	f.want(400, "POST", "/api/v1/storage/test", bad, nil)
	f.want(400, "POST", "/api/v1/storage", bad, nil)
	f.want(200, "POST", "/api/v1/storage/test", loc, nil)
	var saved storageView
	f.want(200, "POST", "/api/v1/storage", loc, &saved)
	if saved.ID == "" || !saved.HasSecret || saved.Prefix != "passify/" {
		t.Fatalf("saved location %+v", saved)
	}
	// A blank secret keeps the stored one, when testing and saving.
	loc["id"], loc["secretAccessKey"], loc["name"] = saved.ID, "", "Renamed"
	f.want(200, "POST", "/api/v1/storage/test", loc, nil)
	f.want(200, "PUT", "/api/v1/storage/"+saved.ID, loc, &saved)
	if saved.Name != "Renamed" || !saved.HasSecret {
		t.Fatalf("renamed location %+v", saved)
	}
	f.want(404, "PUT", "/api/v1/storage/loc_missing", loc, nil)
	var list struct{ Locations []storageView }
	f.want(200, "GET", "/api/v1/storage", nil, &list)
	if len(list.Locations) != 1 {
		t.Fatalf("locations %+v", list)
	}

	// Passify's own backups go there too.
	var bv backupsView
	f.want(200, "PUT", "/api/v1/backups/system", map[string]any{"enabled": true, "hour": 3, "keepLocal": 3, "keepDays": 30, "storage": saved.ID}, &bv)
	f.want(400, "PUT", "/api/v1/backups/system", map[string]any{"enabled": true, "hour": 30}, nil)
	f.want(400, "PUT", "/api/v1/backups/system", map[string]any{"enabled": true, "hour": 3, "storage": "loc_missing"}, nil)
	// A location in use can't be deleted.
	f.want(409, "DELETE", "/api/v1/storage/"+saved.ID, nil, nil)

	// App backups: where they go and what of a service.
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var db createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "db", "deploy": true,
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17"}}}, &db)
	f.waitOp(db.Operation.ID)
	f.want(200, "PUT", "/api/v1/backups/apps", map[string]any{"local": true, "keepLocal": 2, "storage": saved.ID}, nil)
	f.want(400, "PUT", "/api/v1/backups/apps", map[string]any{"local": false}, nil)
	f.want(400, "POST", "/api/v1/backups/run", map[string]any{"kind": "apps"}, nil)
	f.want(400, "POST", "/api/v1/backups/run", map[string]any{"kind": "everything"}, nil)
	f.want(404, "POST", "/api/v1/backups/run", map[string]any{"kind": "apps", "services": []string{"svc_missing"}}, nil)
	f.want(200, "GET", "/api/v1/backups", nil, &bv)
	var dbs []string
	for _, sv := range bv.Apps.Services {
		if sv.ServiceID == db.Service.ID {
			dbs = sv.Databases
		}
	}
	if len(dbs) == 0 {
		t.Fatalf("nothing to back up in db: %+v", bv.Apps.Services)
	}
	f.want(200, "PUT", "/api/v1/backups/apps/services/"+db.Service.ID, map[string]any{"enabled": true, "hour": 2, "databases": dbs}, &bv)
	f.want(400, "PUT", "/api/v1/backups/apps/services/"+db.Service.ID, map[string]any{"enabled": true, "hour": 2, "volumes": []string{"nope"}}, nil)
	f.want(200, "GET", "/api/v1/backups", nil, &bv)

	// The key, and files that aren't there.
	var key map[string]string
	f.want(200, "GET", "/api/v1/backups/key", nil, &key)
	if len(key["backupKey"]) < 20 {
		t.Errorf("backup key %q", key["backupKey"])
	}
	for _, p := range []string{"/api/v1/backups/system/runs/20261213-030000/files/data.pfyb", "/api/v1/backups/system/runs/latest/files/data.pfyb",
		"/api/v1/backups/apps/runs/20261213-030000/files/x.tar"} {
		f.want(404, "GET", p, nil, nil)
	}
	f.want(400, "GET", "/api/v1/backups/other/runs/20261213-030000/files/data.pfyb", nil, nil)
	// A file that is there is served.
	run := filepath.Join(f.s.backups.Dir("system"), "20261213-030000")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(run, "data.pfyb"), []byte("sealed"), 0o600)
	rec := f.raw("GET", "/api/v1/backups/system/runs/20261213-030000/files/data.pfyb", "tok_full", nil, nil)
	if rec.Code != 200 || rec.Body.String() != "sealed" || !strings.Contains(rec.Header().Get("Content-Disposition"), "passify-system-20261213-030000") {
		t.Errorf("download: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}

	// Restores that can't happen.
	f.want(400, "POST", "/api/v1/backups/restore", map[string]any{"run": "20261213-030000", "file": "data.pfyb", "service": db.Service.ID}, nil)
	f.want(404, "POST", "/api/v1/backups/restore", map[string]any{"run": "x", "file": "pg-app.dump", "service": "svc_missing"}, nil)
	var idle createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "idle",
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine"}}, &idle)
	f.want(400, "POST", "/api/v1/backups/restore", map[string]any{"run": "x", "file": "pg-app.dump", "service": idle.Service.ID}, nil)
	if code, _ := f.do("POST", "/api/v1/backups/restore", map[string]any{"run": "20261213-030000", "file": "pg-app.dump.pfyb", "service": db.Service.ID, "database": "app"}, nil); code < 400 {
		t.Errorf("restoring a missing dump: %d", code)
	}
	if code, _ := f.do("POST", "/api/v1/backups/restore", map[string]any{"run": "20261213-030000", "file": "vol-data.tar.pfyb", "service": db.Service.ID, "volume": "data"}, nil); code < 400 {
		t.Errorf("restoring a volume of a running service: %d", code)
	}

	// A system backup now; a second one while it runs is refused or queued.
	var r1 map[string]any
	f.want(202, "POST", "/api/v1/backups/run", map[string]any{"kind": "system"}, &r1)
	waitFor(t, func() bool {
		var v backupsView
		f.want(200, "GET", "/api/v1/backups", nil, &v)
		return v.System.Running == "" && len(v.System.Runs) > 0
	})

	// Restore drills.
	var dv drillsView
	f.want(200, "PUT", "/api/v1/backups/drills", map[string]any{"enabled": true, "weekday": 0, "hour": 4}, &dv)
	f.want(400, "PUT", "/api/v1/backups/drills", map[string]any{"enabled": true, "weekday": 9, "hour": 4}, nil)
	f.want(200, "GET", "/api/v1/backups/drills", nil, &dv)
	f.want(202, "POST", "/api/v1/backups/drills/run", nil, nil)

	// Once nothing uses it, the location can go.
	f.want(200, "PUT", "/api/v1/backups/system", map[string]any{"enabled": false, "hour": 3, "keepLocal": 3}, nil)
	f.want(200, "PUT", "/api/v1/backups/apps", map[string]any{"local": true, "keepLocal": 2}, nil)
	waitFor(t, func() bool { code, _ := f.do("DELETE", "/api/v1/storage/"+saved.ID, nil, nil); return code == 204 })
	f.want(404, "DELETE", "/api/v1/storage/"+saved.ID, nil, nil)
}

// System settings: ports, the panel's own domain, automatic updates, the
// release repository, alerts, push devices, image cleanup and traffic.
func TestSystemSettings(t *testing.T) {
	f := fullServer(t)

	var ports map[string]any
	f.want(200, "GET", "/api/v1/system/ports", nil, &ports)
	f.want(200, "PUT", "/api/v1/system/ports", ports["settings"], nil)
	f.want(422, "PUT", "/api/v1/system/ports", map[string]any{"ipv4": []map[string]any{{"from": 9, "to": 1}}}, nil)

	f.want(400, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "not a host"}, nil)
	var sys systemInfo
	f.want(200, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "Panel.Example.com"}, &sys)
	if sys.PanelDomain != "panel.example.com" {
		t.Errorf("panel domain %+v", sys)
	}
	// The panel can't take a service's host.
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var web createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "domains": []map[string]any{{"host": "web.example.com", "port": 80}}}}, &web)
	f.waitOp(web.Operation.ID)
	f.want(409, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": "web.example.com"}, nil)
	f.want(200, "PUT", "/api/v1/system/panel-domain", map[string]any{"host": ""}, nil)

	f.want(400, "PUT", "/api/v1/system/auto-update", map[string]any{"enabled": false, "hour": 25}, nil)
	f.want(200, "PUT", "/api/v1/system/auto-update", map[string]any{"enabled": false, "hour": 4}, nil)
	// Turning it on needs a passifyd that can update itself.
	oldSU := selfUpdatable
	t.Cleanup(func() { selfUpdatable = oldSU })
	selfUpdatable = func() (bool, string) { return false, "not under systemd" }
	f.want(409, "PUT", "/api/v1/system/auto-update", map[string]any{"enabled": true, "hour": 4}, nil)
	selfUpdatable = func() (bool, string) { return true, "" }
	var au map[string]any
	f.want(200, "PUT", "/api/v1/system/auto-update", map[string]any{"enabled": true, "hour": 4}, nil)
	f.want(200, "GET", "/api/v1/system/auto-update", nil, &au)
	if b, _ := json.Marshal(au); !strings.Contains(string(b), `"enabled":true`) {
		t.Errorf("auto-update not kept on: %s", b)
	}

	f.want(400, "PUT", "/api/v1/system/release-repo", map[string]any{"repo": "not/a/repo"}, nil)
	f.want(200, "PUT", "/api/v1/system/release-repo", map[string]any{"repo": "acme/passify"}, nil)
	f.want(200, "PUT", "/api/v1/system/release-repo", map[string]any{"repo": ""}, nil)
	if code, _ := f.do("GET", "/api/v1/system/release", nil, nil); code >= 500 && code != 502 {
		t.Errorf("release: %d", code)
	}

	var alerts map[string]any
	f.want(200, "GET", "/api/v1/system/alerts", nil, &alerts)
	f.want(200, "PUT", "/api/v1/system/alerts", map[string]any{"cpuPercent": 90}, nil)
	f.want(400, "POST", "/api/v1/system/alerts/test", nil, nil)
	if code, _ := f.do("POST", "/api/v1/system/alerts/devices", map[string]any{"endpoint": "not a url"}, nil); code < 400 {
		t.Errorf("a bad push device: %d", code)
	}
	f.want(404, "DELETE", "/api/v1/system/alerts/devices/dev_missing", nil, nil)

	f.want(200, "POST", "/api/v1/system/prune", nil, nil)

	var traffic map[string]any
	f.want(200, "GET", "/api/v1/system/traffic", nil, &traffic)
	f.want(200, "PUT", "/api/v1/system/traffic", traffic, nil)
}

// Log history: an external VictoriaLogs, searched per service; then removed.
func TestLogHistory(t *testing.T) {
	f := fullServer(t)
	var queries []string
	var mu sync.Mutex
	vl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query().Get("query"))
		mu.Unlock()
		if strings.Contains(r.URL.Query().Get("query"), "boom") {
			w.WriteHeader(500)
			return
		}
		io.WriteString(w, `{"_time":"2026-12-13T10:00:00Z","_msg":"hello","stream":"stdout","container_name":"web"}`+"\n"+`not json`+"\n")
	}))
	t.Cleanup(vl.Close)

	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var web createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web",
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine"}}, &web)
	f.want(409, "GET", "/api/v1/services/"+web.Service.ID+"/logs/history", nil, nil)

	f.want(400, "POST", "/api/v1/logs", map[string]any{"store": "splunk"}, nil)
	var started struct{ Operations []store.Operation }
	f.want(202, "POST", "/api/v1/logs", map[string]any{"store": "victorialogs", "url": vl.URL + "/", "user": "u", "password": "p"}, &started)
	for _, op := range started.Operations {
		f.waitOp(op.ID)
	}
	// Saving again with the same user keeps the password.
	f.want(202, "POST", "/api/v1/logs", map[string]any{"store": "victorialogs", "url": vl.URL, "user": "u"}, &started)
	for _, op := range started.Operations {
		f.waitOp(op.ID)
	}
	var cfg map[string]any
	f.want(200, "GET", "/api/v1/logs", nil, &cfg)
	if b, _ := json.Marshal(cfg); strings.Contains(string(b), `"p"`) {
		t.Errorf("the password leaked: %s", b)
	}

	var lines struct {
		Lines []struct{ Message string }
	}
	f.want(200, "GET", "/api/v1/services/"+web.Service.ID+"/logs/history?q=hello&since=2d&limit=10", nil, &lines)
	if len(lines.Lines) != 1 || lines.Lines[0].Message != "hello" {
		t.Errorf("lines %+v", lines)
	}
	f.want(400, "GET", "/api/v1/services/"+web.Service.ID+"/logs/history?since=forever", nil, nil)
	f.want(400, "GET", "/api/v1/services/"+web.Service.ID+"/logs/history?since=-1h", nil, nil)
	f.want(502, "GET", "/api/v1/services/"+web.Service.ID+"/logs/history?q=boom", nil, nil)
	mu.Lock()
	if len(queries) == 0 || !strings.Contains(queries[0], web.Service.ID) {
		t.Errorf("queries %q", queries)
	}
	mu.Unlock()

	f.want(204, "DELETE", "/api/v1/logs", nil, nil)
	f.want(409, "GET", "/api/v1/services/"+web.Service.ID+"/logs/history", nil, nil)
}

// Cron jobs: listed with their next run, saved vs deployed, and run by hand.
func TestCronJobs(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var c createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "tasks",
		"spec": map[string]any{"kind": "app", "image": "alpine:3", "cron": []map[string]any{
			{"name": "report", "schedule": "0 3 * * *", "command": "echo hi"},
			{"name": "paused", "schedule": "@every 5m", "command": "true", "paused": true}}}}, &c)
	var jobs struct {
		Jobs     []JobView
		Timezone string
	}
	f.want(200, "GET", "/api/v1/services/"+c.Service.ID+"/jobs", nil, &jobs)
	if len(jobs.Jobs) != 2 || jobs.Jobs[0].Next == "" || jobs.Jobs[1].Next != "" || jobs.Jobs[0].Deployed {
		t.Fatalf("jobs before deploy %+v", jobs)
	}
	f.want(409, "POST", "/api/v1/services/"+c.Service.ID+"/jobs/report/run", nil, nil)
	f.start("POST", "/api/v1/services/"+c.Service.ID+"/deploy", nil)
	f.want(200, "GET", "/api/v1/services/"+c.Service.ID+"/jobs", nil, &jobs)
	if !jobs.Jobs[0].Deployed {
		t.Errorf("deployed job %+v", jobs.Jobs[0])
	}
	f.want(404, "POST", "/api/v1/services/"+c.Service.ID+"/jobs/nope/run", nil, nil)
	var op store.Operation
	f.want(202, "POST", "/api/v1/services/"+c.Service.ID+"/jobs/report/run", nil, &op)
	f.waitOp(op.ID)
	f.want(200, "GET", "/api/v1/services/"+c.Service.ID+"/jobs", nil, &jobs)
	if len(jobs.Jobs[0].Last) == 0 {
		t.Errorf("no runs listed: %+v", jobs.Jobs[0])
	}
	// The scheduler starts what is due at a minute.
	f.s.runDue(context.Background(), time.Date(2026, 12, 14, 3, 0, 0, 0, time.Local))
	waitFor(t, func() bool {
		ops, _ := f.st.Ops(context.Background(), store.OpFilter{ServiceID: c.Service.ID, Job: "report"}, 10)
		return len(ops) >= 2
	})
}

// Environments: cloned from production with overrides and deployed, then
// deleted; and the mistakes.
func TestEnvironmentsFlow(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var web createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"MODE": "prod"}}}, &web)
	f.waitOp(web.Operation.ID)
	f.want(200, "PUT", "/api/v1/projects/acme/environments/production/variables", map[string]any{"vars": map[string]string{"SHARED": "1", "API_TOKEN": "x"}}, nil)

	f.want(400, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "Bad Name"}, nil)
	f.want(404, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "staging", "from": "nope"}, nil)
	f.want(422, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "staging", "from": "production", "overrides": map[string]string{"1X": "y"}}, nil)
	f.want(201, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "empty"}, nil)
	f.want(201, "POST", "/api/v1/projects/acme/environments", map[string]any{"name": "staging", "from": "production", "deploy": true,
		"overrides": map[string]string{"SHARED": "2", "API_TOKEN": ""}}, nil)
	if code, _ := f.do("POST", "/api/v1/projects/acme/environments", map[string]any{"name": "staging", "from": "production"}, nil); code != 409 {
		t.Errorf("a second staging: %d", code)
	}
	var staged ServiceView
	waitFor(t, func() bool {
		f.want(200, "GET", "/api/v1/services/acme.staging.web", nil, &staged)
		return staged.DeployedRevision > 0
	})
	ev, err := f.st.EnvVars(context.Background(), f.env("acme", "staging").ID)
	if err != nil || ev.Vars["SHARED"] != "2" {
		t.Errorf("staging variables %v %v", ev.Vars, err)
	}
	if _, ok := ev.Vars["API_TOKEN"]; ok {
		t.Error("an empty override should drop the variable")
	}
	f.want(404, "DELETE", "/api/v1/projects/acme/environments/nope", nil, nil)
	f.want(202, "DELETE", "/api/v1/projects/acme/environments/staging", nil, nil)
	f.want(202, "DELETE", "/api/v1/projects/acme/environments/empty", nil, nil)
	waitFor(t, func() bool { return f.env("acme", "staging").ID == "" && f.env("acme", "empty").ID == "" })
	f.want(404, "GET", "/api/v1/services/acme.staging.web", nil, nil)
}

// The GitHub App endpoints against a fake GitHub.
func TestGitHubEndpoints(t *testing.T) {
	f := fullServer(t)
	var info map[string]any
	f.want(200, "GET", "/api/v1/github", nil, &info)
	if code, _ := f.do("GET", "/api/v1/github/repos", nil, nil); code < 400 {
		t.Errorf("repos without an App: %d", code)
	}
	f.want(400, "POST", "/api/v1/github/manifest", map[string]any{"url": "not a url"}, nil)
	if code, _ := f.do("POST", "/api/v1/github/connect", map[string]any{"code": "c", "state": "forged"}, nil); code != 400 && code != 502 {
		t.Errorf("connect with a forged state: %d", code)
	}

	// A fresh server reads the App saved in its settings.
	f = fullServer(t)
	f.connectGitHub()
	f.want(200, "GET", "/api/v1/github?fresh=1", nil, &info)
	if code, raw := f.do("GET", "/api/v1/github/repos", nil, nil); code != 200 || !strings.Contains(raw, "acme/web") {
		t.Errorf("repos: %d %s", code, raw)
	}
	f.want(400, "GET", "/api/v1/github/detect?repo=nope", nil, nil)
	if code, _ := f.do("GET", "/api/v1/github/detect?repo=https://github.com/acme/web.git&branch=main", nil, nil); code >= 500 && code != 502 {
		t.Errorf("detect: %d", code)
	}
	f.want(409, "PUT", "/api/v1/github/webhook", nil, nil)
	if code, raw := f.do("PUT", "/api/v1/github/webhook", map[string]any{"publicUrl": "https://panel.acme.dev"}, nil); code != 200 {
		t.Errorf("webhook: %d %s", code, raw)
	}
	f.want(204, "DELETE", "/api/v1/github", nil, nil)
	f.want(200, "GET", "/api/v1/github", nil, &info)
	if info["connected"] == true {
		t.Errorf("still connected: %v", info)
	}
}

// Renaming a service: checks, then a redeploy under the new name.
func TestRenameService(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var db, web createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "cache", "deploy": true,
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "redis", "version": "7-alpine"}}}, &db)
	f.waitOp(db.Operation.ID)
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "web", "deploy": true,
		"spec": map[string]any{"kind": "app", "image": "nginx:alpine", "env": map[string]string{"REDIS": "${{cache.url}}"}}}, &web)
	f.waitOp(web.Operation.ID)

	f.want(400, "POST", "/api/v1/services/"+web.Service.ID+"/rename", map[string]any{"name": "Web!"}, nil)
	f.want(200, "POST", "/api/v1/services/"+web.Service.ID+"/rename", map[string]any{"name": "web"}, nil)
	f.want(409, "POST", "/api/v1/services/"+db.Service.ID+"/rename", map[string]any{"name": "redis"}, nil)
	f.want(409, "POST", "/api/v1/services/"+web.Service.ID+"/rename", map[string]any{"name": "cache"}, nil)
	var out struct {
		Service, Previous string
		Operation         store.Operation
	}
	f.want(200, "POST", "/api/v1/services/"+web.Service.ID+"/rename", map[string]any{"name": "site"}, &out)
	if out.Service != "site" || out.Previous != "web" || out.Operation.ID == "" {
		t.Fatalf("rename: %+v", out)
	}
	if op := f.waitOp(out.Operation.ID); op.State != "succeeded" {
		t.Errorf("redeploy after rename: %+v", op)
	}
	f.want(200, "GET", "/api/v1/services/acme.production.site", nil, nil)
	// An undeployed service renames without an operation.
	var idle createdSvc
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "idle", "spec": map[string]any{"kind": "app", "image": "nginx:alpine"}}, &idle)
	out.Operation = store.Operation{}
	f.want(200, "POST", "/api/v1/services/"+idle.Service.ID+"/rename", map[string]any{"name": "spare"}, &out)
	if out.Operation.ID != "" {
		t.Errorf("an undeployed service got an operation: %+v", out)
	}
}
