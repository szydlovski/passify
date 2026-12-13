package secret

import (
	"encoding/base64"
	"regexp"
	"strconv"
	"testing"
)

func TestGenerate(t *testing.T) {
	cases := []struct {
		format string
		length int
		re     string
	}{
		{"", 0, `^[A-Za-z0-9_-]{32}$`},
		{"hex", 64, `^[0-9a-f]{64}$`},
		{"hex", 33, `^[0-9a-f]{33}$`},
		{"alphanumeric", 20, `^[A-Za-z0-9]{20}$`},
	}
	for _, c := range cases {
		v, err := Generate(c.format, c.length)
		if err != nil || !regexp.MustCompile(c.re).MatchString(v) {
			t.Fatalf("%s/%d: %q %v", c.format, c.length, v, err)
		}
	}
	v, err := Generate("base64", 32)
	if b, derr := base64.StdEncoding.DecodeString(v); err != nil || derr != nil || len(b) != 32 {
		t.Fatalf("base64: %q %v %v", v, err, derr)
	}
	if _, err := Generate("emoji", 0); err == nil {
		t.Fatal("unknown format accepted")
	}
	if _, err := Generate("hex", 4); err == nil {
		t.Fatal("too short accepted")
	}
	for in, want := range map[string]string{"hex:64": "hex/64", "hex": "hex/0", "48": "token/48", "": "token/0", "Alphanumeric:12": "alphanumeric/12"} {
		f, n, err := ParseRecipe(in)
		if err != nil || f+"/"+itoa(n) != want {
			t.Fatalf("ParseRecipe(%q) = %s %d %v", in, f, n, err)
		}
	}
	if _, _, err := ParseRecipe("hex:x"); err == nil {
		t.Fatal("bad length accepted")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
