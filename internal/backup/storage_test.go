package backup

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// S3 settings saved inside both backup systems before v0.4 become one
// shared location; different settings become two.
func TestStorageMigration(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	old := func(k Kind, c *S3Config) {
		b, _ := json.Marshal(map[string]any{"enabled": true, "hour": 4, "keepLocal": 2, "keepDays": 9, "s3": c})
		if err := e.st.SetSetting(ctx, k.configKey(), b); err != nil {
			t.Fatal(err)
		}
	}
	r2 := &S3Config{Endpoint: "https://acct.r2.cloudflarestorage.com", Region: "auto", Bucket: "bk", Prefix: "passify/", AccessKeyID: "k", SecretAccessKey: "s"}
	old(System, r2)
	old(Apps, r2)
	e.reopen(t)
	sys, err := e.m.SystemConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	apps, _ := e.m.AppConfig(ctx)
	ls, _ := e.m.Locations(ctx)
	if len(ls) != 1 || sys.Storage != ls[0].ID || apps.Storage != ls[0].ID || ls[0].Name != "R2 bk" || sys.Hour != 4 || apps.KeepDays != 9 {
		t.Fatalf("locations %+v, system %+v, apps %+v", ls, sys.Destination, apps.Destination)
	}
	d, err := e.m.destination(ctx, Apps)
	if err != nil || len(d.Targets) != 1 || d.Targets[0] != (Target{Storage: ls[0].ID, KeepDays: 9}) || ls[0].SecretAccessKey != "s" {
		t.Fatalf("targets %+v %v", d.Targets, err)
	}
	raw, _ := e.st.Setting(ctx, System.configKey())
	if strings.Contains(string(raw), `"s3"`) {
		t.Errorf("S3 settings left in the config: %s", raw)
	}
}

func TestStorageLocations(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	c := S3Config{Endpoint: "https://s3.example.com", Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s"}
	l, err := e.m.SaveLocation(ctx, Location{Name: "Main", S3Config: c})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.SaveLocation(ctx, Location{Name: "main", S3Config: c}); err == nil {
		t.Error("accepted a second location with the same name")
	}
	// A blank secret keeps the stored one.
	l.SecretAccessKey, l.Bucket = "", "b2"
	if l, err = e.m.SaveLocation(ctx, l); err != nil || l.SecretAccessKey != "s" || l.Bucket != "b2" {
		t.Fatalf("edit: %+v %v", l, err)
	}
	cfg := DefaultSystemConfig()
	cfg.Storage = l.ID
	if _, err := e.m.SetSystemConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Storage = "st_nope"
	if _, err := e.m.SetSystemConfig(ctx, cfg); err == nil {
		t.Error("accepted an unknown location")
	}
	if err := e.m.DeleteLocation(ctx, l.ID); err == nil || !strings.Contains(err.Error(), "Passify's backups") {
		t.Errorf("deleted a location in use: %v", err)
	}
	cfg.Storage = ""
	e.m.SetSystemConfig(ctx, cfg)
	if err := e.m.DeleteLocation(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if ls, _ := e.m.Locations(ctx); len(ls) != 0 {
		t.Errorf("left %+v", ls)
	}
}
