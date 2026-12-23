package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"passify/internal/store"
)

// signedIn goes through the panel with a secret and returns the host's cookie.
func (f *full) signedIn(id, host, secret string, header map[string]string) []*http.Cookie {
	f.t.Helper()
	rec := f.raw("GET", "/api/v1/previews/signin?host="+host+"&return=/&service="+id, secret, nil, header)
	u, _ := url.Parse(rec.Header().Get("Location"))
	res := f.visit(visit{host: host, path: u.RequestURI()})
	if len(res.Cookies()) != 1 {
		f.t.Fatalf("no cookie: %d %s", rec.Code, u)
	}
	if got := f.check(id, host, res.Cookies()); got != 204 {
		f.t.Fatalf("signed in: %d", got)
	}
	return res.Cookies()
}

// A Passify sign-in on a domain lasts as long as the panel sign-in behind it.
func TestSigninEndsWithThePanelSignin(t *testing.T) {
	f := fullServer(t)
	ctx := context.Background()
	id := protectedApp(t, f, map[string]any{"access": "signin"})
	routesOf(t, f)
	const host = "web.acme.dev"
	session := func(method string, age time.Duration) (string, map[string]string) {
		secret := "pfs_" + randomString(32)
		at := time.Now().Add(-age)
		se, err := f.st.CreateSession(ctx, hashSecret(secret), store.Session{Who: "a", Method: method, Role: store.RoleViewer, TokenFP: f.s.tokenFP(),
			CreatedAt: at, LastSeen: time.Now(), ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return se.ID, map[string]string{"Cookie": sessionCookie + "=" + secret}
	}

	se, cookie := session("token", 0)
	one := f.signedIn(id, host, "", cookie)
	_, cookie2 := session("oidc", 0)
	two := f.signedIn(id, host, "", cookie2)
	f.want(204, "DELETE", "/api/v1/auth/sessions/"+se, nil, nil)
	if f.check(id, host, one) == 204 || f.check(id, host, two) != 204 {
		t.Error("signing out one browser ends its sign-in, and only its own")
	}
	f.want(200, "POST", "/api/v1/auth/sessions/revoke", map[string]any{}, nil)
	if f.check(id, host, two) == 204 {
		t.Error("still in after every browser was signed out")
	}

	var tok struct{ Token string }
	f.want(200, "POST", "/api/v1/auth/viewer-token", nil, &tok)
	viewer := f.signedIn(id, host, tok.Token, nil)
	f.want(200, "DELETE", "/api/v1/auth/viewer-token", nil, nil)
	if f.check(id, host, viewer) == 204 {
		t.Error("still in after the read-only token was removed")
	}

	admin := f.signedIn(id, host, "tok_full", nil)
	f.s.token = "tok_rotated"
	if f.check(id, host, admin) == 204 {
		t.Error("still in after the API token was replaced")
	}
}

// A sign-in code lives a minute and is good for one service only, and the
// sign-in page keeps to the address list too.
func TestSigninCodeLimits(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "signin", "paths": []string{"/a"}})
	other := addApp(t, f, "other", map[string]any{"host": "web.acme.dev", "paths": []string{"/b"}, "access": "signin"})
	listed := addApp(t, f, "listed", map[string]any{"host": "listed.acme.dev", "access": "password", "allow": []string{"203.0.113.0/24"}})
	f.want(200, "PUT", "/api/v1/services/"+listed+"/access", map[string]any{"password": "letmein123"}, nil)
	routesOf(t, f)
	redeem := func(svc string, change func(*gateCode)) *http.Response {
		g, _ := f.s.accessGate("web.acme.dev", id)
		c := gateCode{scope: g.scope, host: "web.acme.dev", signer: "token." + f.s.tokenFP(), exp: time.Now().Add(time.Minute)}
		if change != nil {
			change(&c)
		}
		f.s.previews.mu.Lock()
		f.s.previews.codes["c"] = c
		f.s.previews.mu.Unlock()
		return f.visit(visit{host: "web.acme.dev", path: accessPath + "/" + svc + "/auth?code=c"})
	}
	if res := redeem(id, nil); res.StatusCode != 302 || len(res.Cookies()) != 1 {
		t.Fatalf("a good code: %d", res.StatusCode)
	}
	if res := redeem(id, func(c *gateCode) { c.exp = time.Now().Add(-time.Second) }); res.StatusCode != 401 || len(res.Cookies()) != 0 {
		t.Errorf("an old code: %d", res.StatusCode)
	}
	if res := redeem(other, nil); res.StatusCode != 401 || len(res.Cookies()) != 0 {
		t.Errorf("another service's code: %d", res.StatusCode)
	}
	for ip, want := range map[string]int{"203.0.113.9": 303, "198.51.100.9": 403} {
		res := f.visit(visit{host: "listed.acme.dev", ip: ip, path: accessPath + "/" + listed + "/auth", form: url.Values{"password": {"letmein123"}}})
		if res.StatusCode != want {
			t.Errorf("the sign-in page from %s: %d, want %d", ip, res.StatusCode, want)
		}
	}
}

// A new preview password, or another kind of protection, ends old sign-ins.
func TestPreviewSigninEndsWithThePassword(t *testing.T) {
	f := fullServer(t)
	f.want(201, "POST", "/api/v1/projects", map[string]any{"name": "acme"}, nil)
	p, err := f.st.Project(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	set := func(protection, pw string) {
		f.want(200, "PUT", "/api/v1/projects/acme/previews", map[string]any{"base": "production", "protection": protection, "password": pw}, nil)
		f.s.setPreviewHosts(map[string]previewHost{"pr.apps.test": {envID: "env_pr", projectID: p.ID, protection: protection}})
	}
	set("password", "first-password")
	res := f.visit(visit{host: "pr.apps.test", path: previewPath + "/auth", form: url.Values{"password": {"first-password"}}})
	check := func() int {
		return f.visit(visit{host: "pr.apps.test", path: previewPath + "/check", uri: "/", method: "GET", cookies: res.Cookies()}).StatusCode
	}
	if got := check(); got != 204 {
		t.Fatalf("signed in: %d", got)
	}
	set("password", "second-password")
	if check() == 204 {
		t.Error("the old password's sign-in outlives a new password")
	}
	set("signin", "")
	if check() == 204 {
		t.Error("a password's sign-in counts as a Passify sign-in")
	}
}

// Wrong passwords from one IPv6 network count together.
func TestGuessesFromOneNetwork(t *testing.T) {
	f := fullServer(t)
	id := protectedApp(t, f, map[string]any{"access": "password"})
	hash, _ := bcrypt.GenerateFromPassword([]byte("letmein123"), bcrypt.MinCost)
	if err := f.st.SetSetting(context.Background(), keyAccess+id, []byte(`{"hash":"`+string(hash)+`","version":"1"}`)); err != nil {
		t.Fatal(err)
	}
	routesOf(t, f)
	guess := func(ip string) int {
		return f.visit(visit{host: "web.acme.dev", path: accessPath + "/" + id + "/auth", ip: ip, form: url.Values{"password": {"guess"}}}).StatusCode
	}
	last := 0
	for i := range 12 {
		last = guess(fmt.Sprintf("2001:db8:1:1::%x", i+1))
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("twelve guesses from one network: %d", last)
	}
	if got := guess("2001:db8:1:2::1"); got != 401 {
		t.Errorf("another network: %d", got)
	}
}
