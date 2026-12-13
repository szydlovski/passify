package stack

import (
	"regexp"
	"strings"
	"testing"
)

func TestGeneratedInputFormats(t *testing.T) {
	f, err := Parse([]byte(`{"inputs":{"KEY":{"generate":true,"format":"hex","length":64},"PLAIN":"from the dashboard"},
		"services":{"web":{"image":"nginx"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.Inputs["KEY"].Value()
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(v) {
		t.Fatalf("%q %v", v, err)
	}
	for _, bad := range []string{
		`{"inputs":{"KEY":{"format":"hex"}},"services":{"web":{"image":"nginx"}}}`,
		`{"inputs":{"KEY":{"generate":true,"format":"emoji"}},"services":{"web":{"image":"nginx"}}}`,
		`{"inputs":{"KEY":{"generate":true,"length":3}},"services":{"web":{"image":"nginx"}}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "inputs.KEY") {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}
