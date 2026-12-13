package engine

import (
	"strings"
	"testing"

	"passify/internal/spec"
)

func TestGarageRegion(t *testing.T) {
	if c := garageConfig(&spec.Bucket{SecretKey: "s", Region: "us-east-1"}); !strings.Contains(c, `s3_region = "us-east-1"`) {
		t.Fatal(c)
	}
	if c := garageConfig(&spec.Bucket{SecretKey: "s"}); !strings.Contains(c, `s3_region = "garage"`) {
		t.Fatal(c)
	}
}
