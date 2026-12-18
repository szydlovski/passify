// Package github connects Passify to GitHub through a GitHub App that
// Passify creates for its owner (the manifest flow): no personal tokens.
//
// The App's private key and webhook secret are stored sealed in the store.
// Git clones and image pulls use short-lived installation tokens, minted per
// repository owner and cached until shortly before they expire.
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"passify/internal/secret"
	"passify/internal/store"
)

const settingKey = "github.app"

// App is what GitHub returns when the manifest is converted. Secrets never
// leave the daemon: the API exposes only Info.
type App struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	Owner         string `json:"owner"`
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhook_secret"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	Webhooks      bool   `json:"webhooks"`
	HookSetAt     string `json:"hook_set_at,omitempty"` // RFC 3339; older deliveries went elsewhere
}

type Installation struct {
	ID        int64  `json:"id"`
	Account   string `json:"account"`
	Type      string `json:"type"` // User or Organization
	AllRepos  bool   `json:"allRepos"`
	ManageURL string `json:"manageUrl"`
	Suspended bool   `json:"suspended"`
	// Permissions are what the owner accepted for this installation.
	Permissions map[string]string `json:"permissions,omitempty"`
}

type Repo struct {
	FullName      string `json:"fullName"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"defaultBranch"`
	PushedAt      string `json:"pushedAt"`
}

type Info struct {
	Connected     bool           `json:"connected"`
	Slug          string         `json:"slug,omitempty"`
	Name          string         `json:"name,omitempty"`
	HTMLURL       string         `json:"htmlUrl,omitempty"`
	Owner         string         `json:"owner,omitempty"`
	InstallURL    string         `json:"installUrl,omitempty"`
	Webhooks      bool           `json:"webhooks"`
	Hook          *Hook          `json:"hook,omitempty"`
	Installations []Installation `json:"installations"`
	Error         string         `json:"error,omitempty"`
}

type Client struct {
	st   *store.Store
	http *http.Client
	api  string // https://api.github.com, overridable in tests

	mu      sync.Mutex
	app     *App
	loaded  bool
	tokens  map[int64]cachedToken // installation id → token
	insts   []Installation
	instsAt time.Time
	states  map[string]time.Time // manifest flow CSRF states
	hook    *Hook
	hookAt  time.Time
}

type cachedToken struct {
	token   string
	expires time.Time
}

func New(st *store.Store) *Client {
	return &Client{st: st, http: &http.Client{Timeout: 20 * time.Second}, api: "https://api.github.com",
		tokens: map[int64]cachedToken{}, states: map[string]time.Time{}}
}

// SetAPIBase points the client at another GitHub API address (tests).
func (c *Client) SetAPIBase(u string) { c.api = strings.TrimRight(u, "/") }

func (c *Client) load(ctx context.Context) (*App, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded {
		return c.app, nil
	}
	raw, err := c.st.Setting(ctx, settingKey)
	if errors.Is(err, store.ErrNotFound) {
		c.loaded = true
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a App
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	c.app, c.loaded = &a, true
	return c.app, nil
}

// WebhookSecret is the App's webhook secret, or "" without an App.
func (c *Client) WebhookSecret(ctx context.Context) string {
	a, _ := c.load(ctx)
	if a == nil {
		return ""
	}
	return a.WebhookSecret
}

// ---- manifest flow ----

type ManifestRequest struct {
	// Origin is where the panel runs; GitHub sends the browser back there.
	Origin string `json:"origin"`
	// PublicURL is where GitHub can reach this daemon for push webhooks.
	// Empty: no webhooks (deploy by hand until it is set).
	PublicURL string `json:"publicUrl"`
	Name      string `json:"name"`
	Org       string `json:"org"`
	// Shared lets accounts other than the App's owner install it, such as
	// an organization when the App belongs to a person. GitHub calls this
	// a public App; it still reads only the repositories an install grants.
	Shared bool `json:"shared"`
}

type ManifestForm struct {
	Action   string `json:"action"`   // POST the form here
	Manifest string `json:"manifest"` // the "manifest" form field
}

func (c *Client) Manifest(r ManifestRequest) (ManifestForm, error) {
	origin, err := url.Parse(strings.TrimRight(r.Origin, "/"))
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		return ManifestForm{}, fmt.Errorf("origin must be the panel's URL, like http://localhost:5173")
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = "Passify " + secret.Token(4)
	}
	m := map[string]any{
		"name":            name,
		"url":             origin.String(),
		"redirect_url":    origin.String() + "/settings/github/callback",
		"setup_url":       origin.String() + "/settings/github?installed=1",
		"setup_on_update": true,
		"public":          r.Shared,
		"default_permissions": map[string]string{"contents": "read", "metadata": "read",
			"pull_requests": PreviewPermissions["pull_requests"], "deployments": PreviewPermissions["deployments"]},
	}
	hook := strings.TrimRight(strings.TrimSpace(r.PublicURL), "/")
	if hook != "" {
		u, err := url.Parse(hook)
		if err != nil || u.Scheme != "https" {
			return ManifestForm{}, fmt.Errorf("the public URL must start with https://")
		}
		m["hook_attributes"] = map[string]any{"url": hook + "/api/v1/hooks/github", "active": true}
		m["default_events"] = append([]string{"push"}, PreviewEvents...)
	} else {
		// GitHub requires hook attributes; an inactive hook sends nothing.
		m["hook_attributes"] = map[string]any{"url": "https://example.invalid/passify", "active": false}
	}
	raw, _ := json.Marshal(m)

	state := secret.Token(16)
	c.mu.Lock()
	for k, t := range c.states {
		if time.Since(t) > time.Hour {
			delete(c.states, k)
		}
	}
	c.states[state] = time.Now()
	c.mu.Unlock()

	action := "https://github.com/settings/apps/new"
	if org := strings.TrimSpace(r.Org); org != "" {
		action = "https://github.com/organizations/" + url.PathEscape(org) + "/settings/apps/new"
	}
	return ManifestForm{Action: action + "?state=" + state, Manifest: string(raw)}, nil
}

// Convert finishes the manifest flow: GitHub hands back a one-time code
// that we trade for the App's id, private key and webhook secret.
func (c *Client) Convert(ctx context.Context, code, state string) (Info, error) {
	c.mu.Lock()
	_, ok := c.states[state]
	delete(c.states, state)
	c.mu.Unlock()
	if !ok {
		return Info{}, fmt.Errorf("this GitHub link expired or was already used; start again from Settings")
	}
	var res struct {
		App
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		Events []string `json:"events"`
	}
	if err := c.do(ctx, "POST", "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &res); err != nil {
		return Info{}, err
	}
	a := res.App
	a.Owner = res.Owner.Login
	// The conversion reports events, not hook state: the App only
	// subscribes to push when a public URL was given.
	for _, ev := range res.Events {
		if ev == "push" {
			a.Webhooks = true
		}
	}
	raw, _ := json.Marshal(a)
	if err := c.st.SetSetting(ctx, settingKey, raw); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	c.app, c.loaded, c.insts, c.instsAt, c.hook = &a, true, nil, time.Time{}, nil
	c.tokens = map[int64]cachedToken{}
	c.mu.Unlock()
	return c.Info(ctx), nil
}

// Disconnect forgets the App. Deleting it on GitHub is up to the owner.
func (c *Client) Disconnect(ctx context.Context) error {
	if err := c.st.SetSetting(ctx, settingKey, nil); err != nil {
		return err
	}
	c.mu.Lock()
	c.app, c.loaded, c.insts, c.instsAt, c.hook = nil, true, nil, time.Time{}, nil
	c.tokens = map[int64]cachedToken{}
	c.mu.Unlock()
	return nil
}

// ---- push webhooks ----

// Hook is the App's webhook as GitHub has it. GitHub's API can set the
// address and secret but not the Active box or the events: those stay steps
// for the owner, so the panel shows them with links.
type Hook struct {
	URL          string    `json:"url"`         // where GitHub sends events; "" when unset
	Push         bool      `json:"push"`        // the App subscribes to push events
	SettingsURL  string    `json:"settingsUrl"` // the App's page on GitHub (the Active box)
	EventsURL    string    `json:"eventsUrl"`   // its "Permissions & events" page
	LastDelivery *Delivery `json:"lastDelivery,omitempty"`
	Error        string    `json:"error,omitempty"`
}

type Delivery struct {
	At         string `json:"at"`
	Event      string `json:"event"`
	StatusCode int    `json:"statusCode"`
	Status     string `json:"status"`
}

// Ready: a real address and push events. Whether Active is ticked shows only
// once GitHub delivers something.
func (h *Hook) Ready() bool {
	return h != nil && h.URL != "" && h.Push
}

const placeholderHook = "example.invalid"

func (c *Client) hookStatus(ctx context.Context, a *App, insts []Installation) *Hook {
	c.mu.Lock()
	if c.hook != nil && time.Since(c.hookAt) < 30*time.Second {
		h := *c.hook
		c.mu.Unlock()
		return &h
	}
	c.mu.Unlock()
	base := "https://github.com/settings/apps/" + a.Slug
	for _, in := range insts {
		if in.Account == a.Owner && in.Type == "Organization" {
			base = "https://github.com/organizations/" + a.Owner + "/settings/apps/" + a.Slug
		}
	}
	h := &Hook{SettingsURL: base, EventsURL: base + "/permissions"}
	jwt, err := c.jwt(ctx)
	if err != nil {
		h.Error = err.Error()
		return h
	}
	var cfg struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, "GET", "/app/hook/config", "Bearer "+jwt, nil, &cfg); err != nil {
		h.Error = err.Error()
		return h
	}
	if !strings.Contains(cfg.URL, placeholderHook) {
		h.URL = cfg.URL
	}
	var app struct {
		Events []string `json:"events"`
	}
	if err := c.do(ctx, "GET", "/app", "Bearer "+jwt, nil, &app); err == nil {
		for _, ev := range app.Events {
			if ev == "push" {
				h.Push = true
			}
		}
	}
	var ds []struct {
		DeliveredAt string `json:"delivered_at"`
		Event       string `json:"event"`
		Status      string `json:"status"`
		StatusCode  int    `json:"status_code"`
	}
	if err := c.do(ctx, "GET", "/app/hook/deliveries?per_page=1", "Bearer "+jwt, nil, &ds); err == nil && len(ds) > 0 && newer(ds[0].DeliveredAt, a.HookSetAt) {
		h.LastDelivery = &Delivery{At: ds[0].DeliveredAt, Event: ds[0].Event, Status: ds[0].Status, StatusCode: ds[0].StatusCode}
	}
	c.mu.Lock()
	c.hook, c.hookAt = h, time.Now()
	c.mu.Unlock()
	cp := *h
	return &cp
}

// ForgetHook drops the cached webhook status, so the next Info asks GitHub.
func (c *Client) ForgetHook() {
	c.mu.Lock()
	c.hook = nil
	c.mu.Unlock()
}

// newer: at is after since (both RFC 3339), or since is unknown.
func newer(at, since string) bool {
	s, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return true
	}
	t, err := time.Parse(time.RFC3339, at)
	return err == nil && t.After(s)
}

// SetWebhook points the App's webhook at publicURL (https) and gives it this
// Passify's secret, making one if the App has none.
func (c *Client) SetWebhook(ctx context.Context, publicURL string) (Info, error) {
	a, err := c.load(ctx)
	if err != nil {
		return Info{}, err
	}
	if a == nil {
		return Info{}, fmt.Errorf("GitHub is not connected")
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(publicURL), "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Info{}, fmt.Errorf("the public URL must start with https://")
	}
	hook := u.String() + "/api/v1/hooks/github"
	next := *a
	if next.WebhookSecret == "" {
		next.WebhookSecret = secret.Token(32)
	}
	jwt, err := c.jwt(ctx)
	if err != nil {
		return Info{}, err
	}
	body := map[string]any{"url": hook, "content_type": "json", "insecure_ssl": "0", "secret": next.WebhookSecret}
	if err := c.do(ctx, "PATCH", "/app/hook/config", "Bearer "+jwt, body, nil); err != nil {
		return Info{}, err
	}
	next.Webhooks = true
	next.HookSetAt = time.Now().UTC().Format(time.RFC3339)
	raw, _ := json.Marshal(next)
	if err := c.st.SetSetting(ctx, settingKey, raw); err != nil {
		return Info{}, err
	}
	c.mu.Lock()
	c.app, c.hook = &next, nil
	c.mu.Unlock()
	return c.Info(ctx), nil
}

// ---- status ----

func (c *Client) Info(ctx context.Context) Info {
	a, err := c.load(ctx)
	if err != nil {
		return Info{Error: err.Error()}
	}
	if a == nil {
		return Info{Installations: []Installation{}}
	}
	inf := Info{Connected: true, Slug: a.Slug, Name: a.Name, HTMLURL: a.HTMLURL, Owner: a.Owner, Webhooks: a.Webhooks,
		InstallURL: "https://github.com/apps/" + a.Slug + "/installations/new"}
	insts, err := c.Installations(ctx, false)
	if err != nil {
		inf.Error = err.Error()
	}
	inf.Installations = insts
	inf.Hook = c.hookStatus(ctx, a, insts)
	inf.Webhooks = inf.Hook.Ready()
	return inf
}

func (c *Client) Installations(ctx context.Context, fresh bool) ([]Installation, error) {
	c.mu.Lock()
	if !fresh && c.insts != nil && time.Since(c.instsAt) < 30*time.Second {
		out := c.insts
		c.mu.Unlock()
		return out, nil
	}
	c.mu.Unlock()
	jwt, err := c.jwt(ctx)
	if err != nil {
		return []Installation{}, err
	}
	var raw []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
		RepositorySelection string            `json:"repository_selection"`
		HTMLURL             string            `json:"html_url"`
		SuspendedAt         *string           `json:"suspended_at"`
		Permissions         map[string]string `json:"permissions"`
	}
	if err := c.do(ctx, "GET", "/app/installations?per_page=100", "Bearer "+jwt, nil, &raw); err != nil {
		return []Installation{}, err
	}
	out := make([]Installation, 0, len(raw))
	for _, r := range raw {
		out = append(out, Installation{ID: r.ID, Account: r.Account.Login, Type: r.Account.Type,
			AllRepos: r.RepositorySelection == "all", ManageURL: r.HTMLURL, Suspended: r.SuspendedAt != nil, Permissions: r.Permissions})
	}
	c.mu.Lock()
	c.insts, c.instsAt = out, time.Now()
	c.mu.Unlock()
	return out, nil
}

// Repos lists every repository the App can read, across installations.
func (c *Client) Repos(ctx context.Context) ([]Repo, error) {
	insts, err := c.Installations(ctx, true)
	if err != nil {
		return nil, err
	}
	out := []Repo{}
	for _, in := range insts {
		if in.Suspended {
			continue
		}
		tok, err := c.installationToken(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		for page := 1; page <= 10; page++ {
			var res struct {
				Repositories []struct {
					FullName      string `json:"full_name"`
					Private       bool   `json:"private"`
					DefaultBranch string `json:"default_branch"`
					PushedAt      string `json:"pushed_at"`
				} `json:"repositories"`
			}
			if err := c.do(ctx, "GET", fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), "token "+tok, nil, &res); err != nil {
				return nil, err
			}
			for _, r := range res.Repositories {
				out = append(out, Repo{FullName: r.FullName, Private: r.Private, DefaultBranch: r.DefaultBranch, PushedAt: r.PushedAt})
			}
			if len(res.Repositories) < 100 {
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PushedAt > out[j].PushedAt })
	return out, nil
}

// TokenFor returns an installation token that can read owner's
// repositories, or "" when the App is not installed there.
func (c *Client) TokenFor(ctx context.Context, owner string) string {
	a, _ := c.load(ctx)
	if a == nil || owner == "" {
		return ""
	}
	insts, err := c.Installations(ctx, false)
	if err != nil {
		return ""
	}
	for _, in := range insts {
		if strings.EqualFold(in.Account, owner) && !in.Suspended {
			tok, err := c.installationToken(ctx, in.ID)
			if err != nil {
				return ""
			}
			return tok
		}
	}
	return ""
}

func (c *Client) installationToken(ctx context.Context, id int64) (string, error) {
	c.mu.Lock()
	if t, ok := c.tokens[id]; ok && time.Until(t.expires) > 5*time.Minute {
		c.mu.Unlock()
		return t.token, nil
	}
	c.mu.Unlock()
	jwt, err := c.jwt(ctx)
	if err != nil {
		return "", err
	}
	var res struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := c.do(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", id), "Bearer "+jwt, nil, &res); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.tokens[id] = cachedToken{res.Token, res.ExpiresAt}
	c.mu.Unlock()
	return res.Token, nil
}

// jwt signs the short-lived token that authenticates as the App itself.
func (c *Client) jwt(ctx context.Context) (string, error) {
	a, err := c.load(ctx)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "", fmt.Errorf("GitHub is not connected")
	}
	return signJWT(a.ID, a.PEM, time.Now())
}

func signJWT(appID int64, pemKey string, now time.Time) (string, error) {
	block, _ := pem.Decode([]byte(pemKey))
	if block == nil {
		return "", fmt.Errorf("the GitHub App key is not PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if k8, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k8.(*rsa.PrivateKey)
		if !ok {
			return "", fmt.Errorf("the GitHub App key is not RSA")
		}
		key = rk
	} else {
		return "", fmt.Errorf("parse GitHub App key: %w", err)
	}
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(), // allow for clock drift
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": fmt.Sprint(appID),
	})
	unsigned := head + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + enc.EncodeToString(sig), nil
}

// ---- HTTP ----

type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message) }

func (c *Client) do(ctx context.Context, method, path, auth string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "passify")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("reach GitHub: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if resp.StatusCode >= 300 {
		var m struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &m)
		if m.Message == "" {
			m.Message = http.StatusText(resp.StatusCode)
		}
		return &APIError{resp.StatusCode, m.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
