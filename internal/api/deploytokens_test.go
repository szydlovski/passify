package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"passify/internal/spec"
	"passify/internal/store"
)

func appService(t *testing.T, st *store.Store, name, image string) store.Service {
	t.Helper()
	ctx := t.Context()
	p, err := st.CreateProject(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	v, err := st.CreateService(ctx, p.Environments[0].ID, "api", "test", &spec.Service{Kind: spec.KindApp, Image: image})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestDeployTokenOnlyDeploys walks every authenticated route: a deploy
// token may deploy its own services and follow them, and nothing else.
func TestDeployTokenOnlyDeploys(t *testing.T) {
	st := testStore(t)
	s := New(st, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), "tok_123", "").With(Options{})
	h := s.Handler()
	do := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	mine, other := appService(t, st, "mine", "ghcr.io/acme/api:1"), appService(t, st, "other", "ghcr.io/acme/web:1")

	rec := do("POST", "/api/v1/deploy-tokens", "tok_123", `{"name":"CI","services":["mine.production.api"]}`)
	var made struct{ ID, Token string }
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &made) != nil || !strings.HasPrefix(made.Token, deployTokenPrefix) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := do("GET", "/api/v1/deploy-tokens", "tok_123", ""); !strings.Contains(rec.Body.String(), "mine.production.api") ||
		strings.Contains(rec.Body.String(), made.Token) || strings.Contains(rec.Body.String(), "hash") {
		t.Fatalf("list: %s", rec.Body)
	}

	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	param, checked := regexp.MustCompile(`\{[^}]+\}`), 0
	for _, m := range regexp.MustCompile(`(?m)^\s*h\("([A-Z]+) ([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		// Every route, about a service the token doesn't have; then, for
		// those it may not use at all, about the one it has.
		for _, id := range []string{other.ID, mine.ID} {
			if id == mine.ID && deployTokenRoutes[m[1]+" "+m[2]] != "" {
				continue
			}
			checked++
			if rec := do(m[1], param.ReplaceAllString(m[2], id), made.Token, "{}"); rec.Code != 403 {
				t.Errorf("%s %s with a deploy token: %d, want 403", m[1], m[2], rec.Code)
			}
		}
	}
	if checked < 200 {
		t.Fatalf("only %d requests checked", checked)
	}

	// Nor does it sign in anywhere else.
	req := httptest.NewRequest("POST", "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+made.Token)
	mcpRec := httptest.NewRecorder()
	s.mcpAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a deploy token reaches the MCP server") })).ServeHTTP(mcpRec, req)
	if mcpRec.Code != 401 {
		t.Errorf("/mcp: %d, want 401", mcpRec.Code)
	}
	if _, ok := s.identify(req, true); ok {
		t.Error("identify accepts a deploy token")
	}

	// Another image of the service is refused, another tag isn't.
	asToken := func(image string) error {
		var got error
		hh := s.auth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			v, _ := st.Service(r.Context(), mine.ID)
			_, got = s.setImage(r, v, image)
		}))
		mux := http.NewServeMux()
		mux.Handle("POST /api/v1/services/{id}/deploy", hh)
		req := httptest.NewRequest("POST", "/api/v1/services/"+mine.ID+"/deploy", nil)
		req.Header.Set("Authorization", "Bearer "+made.Token)
		mux.ServeHTTP(httptest.NewRecorder(), req)
		return got
	}
	if err := asToken("ghcr.io/evil/api:1"); err == nil || !strings.Contains(err.Error(), "another image") {
		t.Errorf("another image: %v", err)
	}
	if err := asToken("ghcr.io/acme/api:2"); err != nil {
		t.Errorf("another tag: %v", err)
	}
	if v, _ := st.Service(t.Context(), mine.ID); v.Spec.Image != "ghcr.io/acme/api:2" || v.Revision != mine.Revision+1 {
		t.Errorf("after the deploy: %s r%d", v.Spec.Image, v.Revision)
	}

	if rec := do("DELETE", "/api/v1/deploy-tokens/"+made.ID, "tok_123", ""); rec.Code != 204 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/api/v1/services/"+mine.ID+"/deploy", made.Token, ""); rec.Code != 401 {
		t.Errorf("a removed token: %d, want 401", rec.Code)
	}
}
