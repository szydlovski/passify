package api

import "testing"

func TestWatched(t *testing.T) {
	cases := []struct {
		pats    []string
		file    string
		matches bool
	}{
		{nil, "anything.go", true},
		{[]string{"apps/crm-api"}, "apps/crm-api/src/main.ts", true},
		{[]string{"apps/crm-api/"}, "apps/crm-api-old/x", false},
		{[]string{"apps/**"}, "apps/a/b/c.ts", true},
		{[]string{"packages/**/package.json"}, "packages/package.json", true},
		{[]string{"packages/**/package.json"}, "packages/ui/package.json", true},
		{[]string{"*.lock"}, "pnpm.lock", true},
		{[]string{"*.lock"}, "sub/pnpm.lock", false},
		{[]string{"docker/rustfs.compose.yml"}, "docker/rustfs.compose.yml", true},
		{[]string{"./docker/spa.Dockerfile"}, "docker/spa.Dockerfile", true},
	}
	for _, c := range cases {
		if got := watched(c.pats, []string{c.file}); got != c.matches {
			t.Errorf("watched(%v, %s) = %v, want %v", c.pats, c.file, got, c.matches)
		}
	}
}

func TestSameRepo(t *testing.T) {
	for _, r := range []string{"szy/pipeville-suite", "https://github.com/szy/pipeville-suite.git", "git@github.com:szy/pipeville-suite.git"} {
		if !sameRepo(r, "szy/Pipeville-Suite") {
			t.Errorf("%s should match", r)
		}
	}
	if sameRepo("szy/pipeville-suite-2", "szy/pipeville-suite") {
		t.Error("prefix must not match")
	}
}
