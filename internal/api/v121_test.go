package api

import (
	"context"
	"regexp"
	"testing"

	"passify/internal/spec"
)

func TestGenerateVariables(t *testing.T) {
	s, p := varsServer(t)
	ctx := context.Background()
	ref := map[string]string{"ref": p.Name}
	put := func(body string) (int, map[string]any) {
		return call(t, s, func(s *Server) handler { return s.putProjectVars }, "PUT", "/", body, ref)
	}
	if code, out := put(`{"values":{"production":{"KEPT":"old"}},"generate":{"production":{"IMGPROXY_KEY":"hex:64","SESSION":"","KEPT":"hex"},"development":{"IMGPROXY_KEY":"alphanumeric:20"}}}`); code != 200 {
		t.Fatalf("generate: %d %v", code, out)
	}
	vals := func(env string) map[string]string {
		for _, e := range p.Environments {
			if e.Name == env {
				ev, err := s.st.EnvVars(ctx, e.ID)
				if err != nil {
					t.Fatal(err)
				}
				return ev.Vars
			}
		}
		t.Fatalf("no env %s", env)
		return nil
	}
	prod, dev := vals("production"), vals("development")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(prod["IMGPROXY_KEY"]) {
		t.Fatalf("hex: %q", prod["IMGPROXY_KEY"])
	}
	if len(prod["SESSION"]) != 32 || prod["KEPT"] != "old" {
		t.Fatalf("token/kept: %q %q", prod["SESSION"], prod["KEPT"])
	}
	if !regexp.MustCompile(`^[A-Za-z0-9]{20}$`).MatchString(dev["IMGPROXY_KEY"]) {
		t.Fatalf("alphanumeric: %q", dev["IMGPROXY_KEY"])
	}
	// A second call keeps what is there.
	before := prod["IMGPROXY_KEY"]
	put(`{"generate":{"production":{"IMGPROXY_KEY":"hex:64"}}}`)
	if vals("production")["IMGPROXY_KEY"] != before {
		t.Fatal("generate replaced a value")
	}
	if code, _ := put(`{"generate":{"production":{"NEW":"emoji"}}}`); code != 422 {
		t.Fatalf("bad format: %d", code)
	}
	if code, _ := put(`{"generate":{"staging":{"NEW":"hex"}}}`); code != 404 {
		t.Fatalf("unknown env: %d", code)
	}
}

func TestBucketRegion(t *testing.T) {
	fresh := &spec.Service{Kind: spec.KindBucket}
	keepSecrets(nil, fresh)
	if fresh.Bucket.Region != spec.BucketRegion || fresh.Bucket.RegionName() != "us-east-1" {
		t.Fatalf("new bucket region: %+v", fresh.Bucket)
	}
	// Made before 1.2.1: no region stored, keeps answering as "garage".
	legacy := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{AccessKey: "GK1", SecretKey: "s"}}
	next := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{Quota: 5}}
	keepSecrets(legacy, next)
	if next.Bucket.Region != "" || next.Bucket.RegionName() != "garage" {
		t.Fatalf("legacy bucket region: %+v", next.Bucket)
	}
	// Switching is a spec change.
	next2 := &spec.Service{Kind: spec.KindBucket, Bucket: &spec.Bucket{Region: "us-east-1"}}
	keepSecrets(legacy, next2)
	if next2.Bucket.RegionName() != "us-east-1" {
		t.Fatalf("switched: %+v", next2.Bucket)
	}
}
