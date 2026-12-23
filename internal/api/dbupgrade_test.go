package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"passify/internal/engine"
	"passify/internal/store"
)

// A new major version is refused as a plain change, wherever it comes
// from, and points to the upgrade; the upgrade itself refuses what can't
// work before anything stops.
func TestDatabaseVersionChange(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	var out struct {
		Service store.Service `json:"service"`
	}
	f.want(201, "POST", "/api/v1/services", map[string]any{"project": "acme", "name": "db",
		"spec": map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "16-alpine"}}}, &out)
	id := out.Service.ID
	if err := f.st.MarkDeployed(t.Context(), id, out.Service.Revision, "postgres:16-alpine"); err != nil {
		t.Fatal(err)
	}
	next := map[string]any{"kind": "database", "database": map[string]any{"engine": "postgres", "version": "17-alpine"}}
	for _, c := range [][2]string{{"POST", "/plan"}, {"PUT", "/spec"}} {
		body := map[string]any{"spec": next}
		if c[0] == "PUT" {
			body["revision"] = out.Service.Revision
		}
		e := f.want(422, c[0], "/api/v1/services/"+id+c[1], body, nil)
		if !strings.Contains(e, `"other_data_version"`) || !strings.Contains(strings.ToLower(e), "upgrade") {
			t.Errorf("%s: %s", c[1], e)
		}
	}
	// The same major version is an ordinary change.
	next["database"].(map[string]any)["version"] = "16.4-alpine"
	f.want(200, "POST", "/api/v1/services/"+id+"/plan", map[string]any{"spec": next}, nil)

	for _, v := range []string{"", "15", "16", "latest"} {
		f.want(422, "POST", "/api/v1/services/"+id+"/database/upgrade", map[string]any{"version": v}, nil)
	}
	var list []engine.Kept
	f.want(200, "GET", "/api/v1/services/"+id+"/kept", nil, &list)
	if list == nil || len(list) != 0 {
		raw, _ := json.Marshal(list)
		t.Errorf("kept %s", raw)
	}
	f.want(http.StatusNotFound, "DELETE", "/api/v1/services/"+id+"/kept/none", nil, nil)
	f.want(http.StatusNotFound, "POST", "/api/v1/services/"+id+"/kept/none/restore", nil, nil)
}
