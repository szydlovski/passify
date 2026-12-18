package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

func newKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	return k, string(p)
}

// checkJWT verifies an App JWT the way GitHub does.
func checkJWT(t *testing.T, tok string, pub *rsa.PublicKey, appID string) {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", tok)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("bad signature: %v", err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss      string
		Iat, Exp int64
	}
	_ = json.Unmarshal(raw, &c)
	now := time.Now().Unix()
	if c.Iss != appID || c.Iat > now || c.Exp <= now || c.Exp-c.Iat > 600 {
		t.Fatalf("bad claims %+v", c)
	}
}

func TestManifestFlowTokensAndRepos(t *testing.T) {
	key, pemKey := newKey(t)
	minted := 0
	hookURL, hookSecret := "https://example.invalid/passify", ""
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.Method == "POST" && r.URL.Path == "/app-manifests/code123/conversions":
			json.NewEncoder(w).Encode(map[string]any{
				"id": 42, "slug": "passify-test", "name": "Passify test", "html_url": "https://github.com/apps/passify-test",
				"owner": map[string]any{"login": "szydlovski"}, "pem": pemKey, "webhook_secret": "whsec",
				"client_id": "Iv1", "client_secret": "cs", "events": []string{"push"},
			})
		case r.URL.Path == "/app/installations":
			checkJWT(t, strings.TrimPrefix(auth, "Bearer "), &key.PublicKey, "42")
			json.NewEncoder(w).Encode([]map[string]any{
				{"id": 7, "account": map[string]any{"login": "Szydlovski", "type": "User"}, "repository_selection": "selected", "html_url": "https://github.com/settings/installations/7"},
			})
		case r.Method == "GET" && r.URL.Path == "/app/hook/config":
			json.NewEncoder(w).Encode(map[string]any{"url": hookURL, "content_type": "json"})
		case r.Method == "PATCH" && r.URL.Path == "/app/hook/config":
			checkJWT(t, strings.TrimPrefix(auth, "Bearer "), &key.PublicKey, "42")
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			hookURL, hookSecret = b["url"], b["secret"]
			w.Write([]byte("{}"))
		case r.Method == "GET" && r.URL.Path == "/app":
			json.NewEncoder(w).Encode(map[string]any{"events": []string{"push"}})
		case r.URL.Path == "/app/hook/deliveries":
			w.Write([]byte("[]"))
		case r.Method == "POST" && r.URL.Path == "/app/installations/7/access_tokens":
			checkJWT(t, strings.TrimPrefix(auth, "Bearer "), &key.PublicKey, "42")
			minted++
			json.NewEncoder(w).Encode(map[string]any{"token": "ghs_inst7", "expires_at": time.Now().Add(time.Hour)})
		case r.URL.Path == "/installation/repositories":
			if auth != "token ghs_inst7" {
				t.Errorf("repos auth %q", auth)
			}
			json.NewEncoder(w).Encode(map[string]any{"repositories": []map[string]any{
				{"full_name": "szydlovski/passify-demo-private", "private": true, "default_branch": "main", "pushed_at": "2026-12-09T03:00:00Z"},
				{"full_name": "szydlovski/passify-demo-public", "private": false, "default_branch": "main", "pushed_at": "2026-12-09T04:00:00Z"},
			}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()

	dir := t.TempDir()
	box, _ := secret.Open(filepath.Join(dir, "key"))
	st, err := store.Open(filepath.Join(dir, "db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := New(st)
	c.api = gh.URL
	ctx := context.Background()

	if c.Info(ctx).Connected {
		t.Fatal("connected before setup")
	}
	form, err := c.Manifest(ManifestRequest{Origin: "http://localhost:5173"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(form.Manifest), &m); err != nil {
		t.Fatal(err)
	}
	if m["redirect_url"] != "http://localhost:5173/settings/github/callback" || m["public"] != false {
		t.Fatalf("manifest %v", m)
	}
	if hook := m["hook_attributes"].(map[string]any); hook["active"] != false {
		t.Fatal("no public URL must mean an inactive hook")
	}
	shared, err := c.Manifest(ManifestRequest{Origin: "http://localhost:5173", Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shared.Manifest, `"public":true`) {
		t.Fatalf("a shared App must be public: %s", shared.Manifest)
	}
	state := strings.TrimPrefix(form.Action[strings.Index(form.Action, "?"):], "?state=")

	if _, err := c.Convert(ctx, "code123", "forged"); err == nil {
		t.Fatal("unknown state must be refused")
	}
	info, err := c.Convert(ctx, "code123", state)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Connected || info.Slug != "passify-test" || info.Webhooks || len(info.Installations) != 1 {
		t.Fatalf("info %+v (a placeholder hook address is not webhooks)", info)
	}
	if _, err := c.SetWebhook(ctx, "http://p.example.com"); err == nil {
		t.Fatal("a plain-http public URL must be refused")
	}
	info, err = c.SetWebhook(ctx, "https://p.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if hookURL != "https://p.example.com/api/v1/hooks/github" || hookSecret != "whsec" || !info.Webhooks || info.Hook.EventsURL != "https://github.com/settings/apps/passify-test/permissions" {
		t.Fatalf("webhook %q secret set %v, info %+v hook %+v", hookURL, hookSecret != "", info, info.Hook)
	}
	if _, err := c.Convert(ctx, "code123", state); err == nil {
		t.Fatal("a state works once")
	}

	// Owner match is case-insensitive; the token is cached.
	if tok := c.TokenFor(ctx, "szydlovski"); tok != "ghs_inst7" {
		t.Fatalf("token %q", tok)
	}
	c.TokenFor(ctx, "szydlovski")
	if minted != 1 {
		t.Fatalf("minted %d tokens, want 1 (cached)", minted)
	}
	if tok := c.TokenFor(ctx, "someone-else"); tok != "" {
		t.Fatalf("no installation for that owner, got %q", tok)
	}
	repos, err := c.Repos(ctx)
	if err != nil || len(repos) != 2 || repos[0].FullName != "szydlovski/passify-demo-public" {
		t.Fatalf("repos %+v %v", repos, err)
	}

	// The App survives a restart: it is stored sealed.
	c2 := New(st)
	c2.api = gh.URL
	if c2.WebhookSecret(ctx) != "whsec" {
		t.Fatal("app not persisted")
	}
	if err := c2.Disconnect(ctx); err != nil || New(st).Info(ctx).Connected {
		t.Fatal("disconnect")
	}
}
