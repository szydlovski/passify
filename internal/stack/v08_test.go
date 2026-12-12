package stack

import (
	"encoding/json"
	"strings"
	"testing"

	"passify/internal/spec"
)

func TestStackV08Fields(t *testing.T) {
	f, err := Parse([]byte(`{"services":{
		"files":{"bucket":{"quota":5}},
		"worker":{"image":"alpine:3","cron":[{"name":"nightly","schedule":"0 3 * * *","command":"echo"}],"limits":{"memory":128},"preDeploy":"echo migrate"},
		"db":{"database":{"version":"17-alpine"},"ports":[{"port":5432}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := f.Names(); n[0] != "db" || n[1] != "files" {
		t.Errorf("data services first: %v", n)
	}
	cur := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{AccessKey: "GKx", SecretKey: "s"}}
	sp, _, err := Overlay(cur, f.Services["files"], Source{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Kind != spec.KindBucket || sp.Bucket.SecretKey != "s" || sp.Bucket.Quota != 5 {
		t.Errorf("bucket overlay: %+v", sp.Bucket)
	}
	db := &spec.Service{Kind: spec.KindDatabase, Database: &spec.DB{Version: "17-alpine"}, Ports: []spec.Port{{Port: 5432, Public: 21001, Public6: 5432}}}
	sp, _, err = Overlay(db, f.Services["db"], Source{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Ports[0].Public != 21001 || sp.Ports[0].Public6 != 5432 {
		t.Errorf("port numbers not kept: %+v", sp.Ports)
	}
	out, _ := Export("p", []Named{{Name: "files", Spec: cur}, {Name: "db", Spec: db}}, nil)
	b, _ := json.Marshal(out)
	for _, bad := range []string{`"GKx"`, `"secretKey"`, `21001`} {
		if strings.Contains(string(b), bad) {
			t.Errorf("export leaks %s: %s", bad, b)
		}
	}
}
