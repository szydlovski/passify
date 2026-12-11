package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"passify/internal/mcp"
)

// actor is what the activity feed shows for work done with the API token;
// with a login the server records "Passify CLI for <you>" itself.
const actor = "Passify CLI"

func getJSON(ctx context.Context, hc *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answered %s", u, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func postJSON(ctx context.Context, hc *http.Client, u string, body, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error_description"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%s: %s", resp.Status, e.Error)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// client returns an API client for the chosen server with a fresh token.
func (a *app) client(ctx context.Context) (*mcp.Client, error) {
	if t := strings.TrimSpace(a.env("PASSIFY_TOKEN")); t != "" {
		base := normalizeURL(firstOf(a.server, a.env("PASSIFY_SERVER")))
		if base == "" {
			return nil, fmt.Errorf("PASSIFY_TOKEN needs PASSIFY_SERVER or --server")
		}
		return &mcp.Client{BaseURL: base, Token: t, Actor: actor, HTTP: a.hc}, nil
	}
	base := normalizeURL(firstOf(a.server, a.env("PASSIFY_SERVER"), a.cfg.Current))
	s := a.cfg.Servers[base]
	if s == nil {
		if base == "" {
			return nil, fmt.Errorf("not signed in: run passify login <server>")
		}
		return nil, fmt.Errorf("not signed in to %s: run passify login %s", base, base)
	}
	if err := a.fresh(ctx, s); err != nil {
		return nil, err
	}
	tok := firstOf(s.Token, s.Access)
	return &mcp.Client{BaseURL: base, Token: tok, Actor: actor, HTTP: a.hc}, nil
}

// stream copies a streaming answer (logs -f) to w.
func (a *app) stream(ctx context.Context, c *mcp.Client, path string, q url.Values, w io.Writer) error {
	u := strings.TrimRight(c.BaseURL, "/") + "/api/v1" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := (&http.Client{Transport: a.hc.Transport}).Do(req) // no timeout: it follows
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return (&mcp.Response{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: b}).Err()
	}
	_, err = io.Copy(w, resp.Body)
	if ctx.Err() != nil {
		return nil
	}
	return err
}
