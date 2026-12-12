package catalog

import (
	"os"
	"regexp"
	"testing"
)

func TestSearch(t *testing.T) {
	rs := Search("rollback revision")
	if len(rs) == 0 || rs[0].Path != "/api/v1/services/{id}/rollback" {
		t.Errorf("rollback should rank first, got %+v", rs)
	}
	if len(Search("")) != len(Routes) {
		t.Error("empty query should list every route")
	}
}

func TestOperationNames(t *testing.T) {
	re := regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)
	seen := map[string]bool{}
	for _, r := range Routes {
		if !re.MatchString(r.Name) || seen[r.Name] {
			t.Errorf("bad or repeated operation name %q", r.Name)
		}
		seen[r.Name] = true
	}
}

// TestRoutesMatchAPI keeps the search catalog in step with internal/api.
func TestRoutesMatchAPI(t *testing.T) {
	src, err := os.ReadFile("../api/api.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:h|m\.Handle|m\.HandleFunc)\("((?:GET|POST|PUT|DELETE|PATCH) /api/v1/[^"]*)"`)
	skip := map[string]bool{ // not for agents: webhooks and cookie sign-in
		"POST /api/v1/hooks/github": true, "POST /api/v1/auth/login": true, "POST /api/v1/auth/logout": true,
		"GET /api/v1/auth/oidc/start": true, "GET /api/v1/auth/oidc/callback": true,
		"GET /api/v1/oauth/authorize": true, "POST /api/v1/oauth/authorize": true, // consent: people only
		"GET /api/v1/previews/signin":                     true,                                       // a browser hop between the panel and a preview
		"POST /api/v1/system/update/request/{id}/approve": true,                                       // people only, in the panel
		"PUT /api/v1/uploads/{token}":                     true, "POST /api/v1/uploads/{token}": true, // curl from a shell, with an upload URL
	}
	api := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		if !skip[m[1]] {
			api[m[1]] = true
		}
	}
	ours := map[string]bool{}
	for _, r := range Routes {
		k := r.Method + " " + r.Path
		ours[k] = true
		if !api[k] {
			t.Errorf("catalog lists %s, which the API does not serve", k)
		}
	}
	for k := range api {
		if !ours[k] {
			t.Errorf("API route %s is missing from the search catalog", k)
		}
	}
}

func TestFill(t *testing.T) {
	r, _ := ByName("environments.variables.get")
	p, rest, missing := r.Fill(map[string]string{"ref": "acme", "env": "dev/x", "tail": "5"})
	if p != "/projects/acme/environments/dev%2Fx/variables" || rest["tail"] != "5" || len(missing) != 0 {
		t.Errorf("Fill = %q %v %v", p, rest, missing)
	}
	if _, _, missing := r.Fill(nil); len(missing) != 2 {
		t.Errorf("missing = %v", missing)
	}
}
