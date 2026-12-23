package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// login signs in to a server through its OAuth flow: the CLI registers as
// an app, opens the panel's consent page in a browser, and receives the
// code on a one-off listener on 127.0.0.1.
func (a *app) login(ctx context.Context, base string, readOnly bool) error {
	var meta struct {
		Authorize string `json:"authorization_endpoint"`
		Token     string `json:"token_endpoint"`
		Register  string `json:"registration_endpoint"`
	}
	if err := getJSON(ctx, a.hc, base+"/.well-known/oauth-authorization-server", &meta); err != nil {
		return fmt.Errorf("%s doesn't look like Passify 0.3 or newer: %w", base, err)
	}
	srv := a.cfg.Servers[base]
	if srv == nil {
		srv = &Server{URL: base}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	if srv.ClientID == "" {
		var reg struct {
			ClientID string `json:"client_id"`
		}
		body := map[string]any{"client_name": "Passify CLI", "redirect_uris": []string{"http://127.0.0.1/callback"},
			"token_endpoint_auth_method": "none"}
		if err := postJSON(ctx, a.hc, meta.Register, body, &reg); err != nil {
			return fmt.Errorf("register the CLI: %w", err)
		}
		srv.ClientID = reg.ClientID
	}

	verifier, state := random(48), random(16)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {srv.ClientID},
		"redirect_uri":          {redirect},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"resource":              {base + "/api"},
	}
	if readOnly {
		q.Set("read_only", "1") // the consent page starts with read-only ticked
	}
	link := meta.Authorize + "?" + q.Encode()
	fmt.Fprintf(a.err, "Opening the browser to approve the CLI. If it doesn't open, visit:\n\n  %s\n\n", link)
	a.open(link)

	type result struct {
		code string
		err  error
	}
	got := make(chan result, 1)
	hs := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		v := r.URL.Query()
		res := result{code: v.Get("code")}
		switch {
		case v.Get("state") != state:
			res.err = errors.New("the answer doesn't match this sign-in; try again")
		case v.Get("error") != "":
			res.err = fmt.Errorf("not approved: %s", firstOf(v.Get("error_description"), v.Get("error")))
		case res.code == "":
			res.err = errors.New("no code in the answer")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if res.err != nil {
			fmt.Fprintf(w, "<p>Sign-in failed: %s</p>", htmlEscape(res.err.Error()))
		} else {
			fmt.Fprint(w, "<p>Signed in. You can close this tab.</p>")
		}
		select {
		case got <- res:
		default:
		}
	})}
	go func() { _ = hs.Serve(ln) }()
	defer func() {
		// The browser may still be reading its answer.
		end, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if hs.Shutdown(end) != nil {
			_ = hs.Close()
		}
	}()

	var res result
	select {
	case res = <-got:
	case <-time.After(10 * time.Minute):
		return errors.New("no answer from the browser in 10 minutes")
	case <-ctx.Done():
		return ctx.Err()
	}
	if res.err != nil {
		return res.err
	}
	toks, err := tokenRequest(ctx, a.hc, meta.Token, url.Values{"grant_type": {"authorization_code"}, "code": {res.code},
		"client_id": {srv.ClientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if err != nil {
		return err
	}
	srv.setTokens(toks)
	srv.TokenURL, srv.Token = meta.Token, ""
	a.cfg.Servers[base] = srv
	a.cfg.Current = base
	return a.cfg.save()
}

type tokens struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	ExpiresIn int    `json:"expires_in"`
	Error     string `json:"error"`
	Desc      string `json:"error_description"`
}

func (s *Server) setTokens(t tokens) {
	s.Access, s.Refresh = t.Access, t.Refresh
	s.Expires = time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
}

func tokenRequest(ctx context.Context, hc *http.Client, endpoint string, form url.Values) (tokens, error) {
	var t tokens
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return t, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(resp.Body).Decode(&t)
	if resp.StatusCode != 200 || t.Access == "" {
		return t, fmt.Errorf("sign-in refused: %s", firstOf(t.Desc, t.Error, resp.Status))
	}
	return t, nil
}

// fresh refreshes the access token when it is about to expire.
func (a *app) fresh(ctx context.Context, s *Server) error {
	if s.Token != "" || s.Refresh == "" || time.Until(s.Expires) > time.Minute {
		return nil
	}
	t, err := tokenRequest(ctx, a.hc, s.TokenURL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.Refresh}, "client_id": {s.ClientID}})
	if err != nil {
		return fmt.Errorf("%w; run passify login %s", err, s.URL)
	}
	s.setTokens(t)
	return a.cfg.save()
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
