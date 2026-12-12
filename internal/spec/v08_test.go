package spec

import (
	"strings"
	"testing"
)

func TestValidateV08(t *testing.T) {
	cases := []struct {
		name string
		sp   Service
		want string // "" = valid
	}{
		{"cron ok", Service{Kind: KindApp, Image: "x", Cron: []CronJob{{Name: "nightly", Schedule: "0 3 * * *", Command: "echo"}}}, ""},
		{"cron descriptor", Service{Kind: KindApp, Image: "x", Cron: []CronJob{{Name: "a", Schedule: "@every 10m", Command: "echo"}}}, ""},
		{"cron bad schedule", Service{Kind: KindApp, Image: "x", Cron: []CronJob{{Name: "a", Schedule: "61 * * * *", Command: "echo"}}}, "schedule"},
		{"cron twice", Service{Kind: KindApp, Image: "x", Cron: []CronJob{{Name: "a", Schedule: "@daily", Command: "x"}, {Name: "a", Schedule: "@daily", Command: "y"}}}, "twice"},
		{"cron on db", Service{Kind: KindDatabase, Database: &DB{Version: "17"}, Cron: []CronJob{{Name: "a", Schedule: "@daily", Command: "x"}}}, "only apps"},
		{"predeploy on db", Service{Kind: KindDatabase, Database: &DB{Version: "17"}, PreDeploy: "x"}, "only apps"},
		{"ports ok", Service{Kind: KindDatabase, Database: &DB{Version: "17"}, Ports: []Port{{Port: 5432, Public: 21000, Public6: 5432}}}, ""},
		{"ports compose target", Service{Kind: KindCompose, Compose: &Compose{Inline: "x"}, Ports: []Port{{Port: 25565}}}, "target"},
		{"ports twice", Service{Kind: KindApp, Image: "x", Ports: []Port{{Port: 1, Public: 2}, {Port: 3, Public: 2}}}, "twice"},
		{"limits ok", Service{Kind: KindApp, Image: "x", Limits: &Limits{CPUs: 0.5, Memory: 256}}, ""},
		{"limits tiny", Service{Kind: KindApp, Image: "x", Limits: &Limits{Memory: 2}}, "6 MiB"},
		{"limits compose", Service{Kind: KindCompose, Compose: &Compose{Inline: "x"}, Limits: &Limits{Memory: 64}}, "compose"},
		{"bucket ok", Service{Kind: KindBucket, Domains: []Domain{{Host: "cdn.example.com", Port: BucketWebPort}}}, ""},
		{"bucket bad port", Service{Kind: KindBucket, Domains: []Domain{{Host: "cdn.example.com", Port: 80}}}, "3900"},
		{"bucket with image", Service{Kind: KindBucket, Image: "x"}, "not used"},
	}
	for _, c := range cases {
		sp := c.sp
		sp.Normalize("files")
		err := sp.Validate()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: want error containing %q, got %v", c.name, c.want, err)
		}
	}
}

func TestBucketDefaults(t *testing.T) {
	sp := Service{Kind: KindBucket}
	sp.Normalize("files")
	if sp.Bucket == nil || sp.Bucket.Name != "files" || sp.Bucket.Version != GarageVersion {
		t.Fatalf("defaults: %+v", sp.Bucket)
	}
	if len(sp.Volumes) != 1 || sp.Volumes[0].Target != BucketDataDir || !sp.Stateful() {
		t.Fatalf("volume: %+v", sp.Volumes)
	}
}

func TestDiffEffectV08(t *testing.T) {
	a := &Service{Kind: KindApp, Image: "x"}
	b := &Service{Kind: KindApp, Image: "x", Cron: []CronJob{{Name: "a", Schedule: "@daily", Command: "x"}}, Ports: []Port{{Port: 80, Public: 20000}}}
	if e := Diff(a, b).Effect; e != "routes" {
		t.Errorf("cron + ports: effect %s, want routes", e)
	}
	c := &Service{Kind: KindApp, Image: "x", Limits: &Limits{Memory: 64}}
	if e := Diff(a, c).Effect; e != "redeploy" {
		t.Errorf("limits: effect %s, want redeploy", e)
	}
	d := &Service{Kind: KindBucket, Bucket: &Bucket{SecretKey: "s1"}}
	e := &Service{Kind: KindBucket, Bucket: &Bucket{SecretKey: "s2"}}
	for _, ch := range Diff(d, e).Changes {
		if strings.Contains(ch.From+ch.To, "s1") || strings.Contains(ch.From+ch.To, "s2") {
			t.Errorf("secret key shown in diff: %+v", ch)
		}
	}
}
