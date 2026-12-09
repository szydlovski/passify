// Package mcp is Passify's MCP server: a thin client of the HTTP API that
// gives agents a dozen typed tools for everyday deploy work, plus search and
// call over every API route so nothing is out of reach.
package mcp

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

// DefaultActor is what the activity feed and operations show for work done
// through this server.
const DefaultActor = "Claude via MCP"

// Client talks to one Passify daemon.
type Client struct {
	BaseURL string // e.g. http://127.0.0.1:7171
	Token   string // API bearer token
	Actor   string // X-Passify-Actor; DefaultActor when empty
	HTTP    *http.Client
}

// RawBody sends bytes as they are instead of JSON (binary uploads).
type RawBody struct {
	ContentType string
	Data        []byte
}

// Response is a raw API answer.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// APIError is a non-2xx answer in Passify's error shape.
type APIError struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	OpID    string `json:"operationId,omitempty"`
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("passify API %d %s: %s", e.Status, e.Code, e.Message)
	if e.Hint != "" {
		s += " (hint: " + e.Hint + ")"
	}
	if e.OpID != "" {
		s += " [operation " + e.OpID + "]"
	}
	return s
}

// Do sends one request to the API. path is relative to /api/v1 (a leading
// /api/v1 is accepted too). body, when not nil, is sent as JSON.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any) (*Response, error) {
	u, err := c.url(path, query)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case RawBody:
		rd, contentType = bytes.NewReader(b.Data), b.ContentType
	default:
		j, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd, contentType = bytes.NewReader(j), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	actor := c.Actor
	if actor == "" {
		actor = DefaultActor
	}
	req.Header.Set("X-Passify-Actor", actor)
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach Passify at %s: %w", c.BaseURL, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	return &Response{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: b}, nil
}

// JSON sends a request and decodes a 2xx JSON answer into out (when not
// nil). Any other answer becomes an *APIError.
func (c *Client) JSON(ctx context.Context, method, path string, query url.Values, body, out any) error {
	r, err := c.Do(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	if err := r.Err(); err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(r.Body)) == 0 {
		return nil
	}
	return json.Unmarshal(r.Body, out)
}

// Err turns a non-2xx response into an *APIError.
func (r *Response) Err() error {
	if r.Status >= 200 && r.Status < 300 {
		return nil
	}
	var wrapped struct {
		Error *APIError `json:"error"`
	}
	if json.Unmarshal(r.Body, &wrapped) == nil && wrapped.Error != nil {
		wrapped.Error.Status = r.Status
		return wrapped.Error
	}
	msg := strings.TrimSpace(string(r.Body))
	if len(msg) > 500 {
		msg = msg[:500] + "…"
	}
	return &APIError{Status: r.Status, Code: http.StatusText(r.Status), Message: msg}
}

func (c *Client) url(path string, query url.Values) (string, error) {
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = "http://127.0.0.1:7171"
	}
	path = "/" + strings.TrimLeft(path, "/")
	if !strings.HasPrefix(path, "/api/") {
		path = "/api/v1" + path
	}
	if strings.Contains(path, "..") || strings.ContainsAny(path, "?#") {
		return "", fmt.Errorf("path %q: pass query parameters separately and no '..'", path)
	}
	u := base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u, nil
}

// esc makes a service, project or operation reference safe for a path.
func esc(ref string) string { return url.PathEscape(strings.TrimSpace(ref)) }
