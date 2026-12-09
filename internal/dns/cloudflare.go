package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// cloudflare talks to the Cloudflare API with one API token. The token
// needs Zone:Read and DNS:Edit on the zones Passify should manage.
type cloudflare struct {
	token string
	base  string
	http  *http.Client
}

func newCloudflare(token, base string) *cloudflare {
	if base == "" {
		base = "https://api.cloudflare.com/client/v4"
	}
	return &cloudflare{token: token, base: base, http: &http.Client{Timeout: 20 * time.Second}}
}

type cfEnvelope struct {
	Success    bool            `json:"success"`
	Errors     []cfError       `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

type cfError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *cloudflare) do(ctx context.Context, method, path string, body any) (cfEnvelope, error) {
	var env cfEnvelope
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return env, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return env, fmt.Errorf("reach Cloudflare: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err := json.Unmarshal(data, &env); err != nil {
		return env, fmt.Errorf("Cloudflare answered %d", resp.StatusCode)
	}
	if !env.Success || resp.StatusCode >= 300 {
		msgs := []string{}
		for _, e := range env.Errors {
			msgs = append(msgs, fmt.Sprintf("%s (%d)", e.Message, e.Code))
		}
		if len(msgs) == 0 {
			msgs = append(msgs, http.StatusText(resp.StatusCode))
		}
		return env, fmt.Errorf("Cloudflare: %s", strings.Join(msgs, "; "))
	}
	return env, nil
}

func (c *cloudflare) Zones(ctx context.Context) ([]Zone, error) {
	var out []Zone
	for page := 1; page <= 20; page++ {
		env, err := c.do(ctx, "GET", fmt.Sprintf("/zones?per_page=50&page=%d", page), nil)
		if err != nil {
			return nil, err
		}
		var zs []struct {
			ID, Name, Status string
			Account          struct{ ID string } `json:"account"`
		}
		if err := json.Unmarshal(env.Result, &zs); err != nil {
			return nil, err
		}
		for _, z := range zs {
			out = append(out, Zone{ID: z.ID, Name: strings.ToLower(z.Name), Status: z.Status, AccountID: z.Account.ID})
		}
		if env.ResultInfo.TotalPages <= page {
			break
		}
	}
	return out, nil
}

func (c *cloudflare) records(ctx context.Context, zoneID string, q url.Values) ([]Record, error) {
	var out []Record
	q.Set("per_page", "100")
	for page := 1; page <= 50; page++ {
		q.Set("page", fmt.Sprint(page))
		env, err := c.do(ctx, "GET", "/zones/"+zoneID+"/dns_records?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var rs []Record
		if err := json.Unmarshal(env.Result, &rs); err != nil {
			return nil, err
		}
		out = append(out, rs...)
		if env.ResultInfo.TotalPages <= page {
			break
		}
	}
	return out, nil
}

// RecordsNamed returns every record for one exact name.
func (c *cloudflare) RecordsNamed(ctx context.Context, zoneID, name string) ([]Record, error) {
	return c.records(ctx, zoneID, url.Values{"name": {name}})
}

// RecordsTagged returns records whose comment contains tag.
func (c *cloudflare) RecordsTagged(ctx context.Context, zoneID, tag string) ([]Record, error) {
	return c.records(ctx, zoneID, url.Values{"comment.contains": {tag}})
}

func (c *cloudflare) Create(ctx context.Context, zoneID string, r Record) error {
	_, err := c.do(ctx, "POST", "/zones/"+zoneID+"/dns_records", map[string]any{
		"type": r.Type, "name": r.Name, "content": r.Content, "ttl": 1, "proxied": r.Proxied, "comment": r.Comment,
	})
	return err
}

func (c *cloudflare) Update(ctx context.Context, zoneID string, r Record) error {
	_, err := c.do(ctx, "PATCH", "/zones/"+zoneID+"/dns_records/"+r.ID, map[string]any{
		"content": r.Content, "proxied": r.Proxied, "comment": r.Comment,
	})
	return err
}

func (c *cloudflare) Delete(ctx context.Context, zoneID, recordID string) error {
	_, err := c.do(ctx, "DELETE", "/zones/"+zoneID+"/dns_records/"+recordID, nil)
	return err
}
