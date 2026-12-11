package github

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
)

// ErrNoFile is FileAt's answer for a path the repository doesn't have.
var ErrNoFile = errors.New("no such file in the repository")

// FileAt reads one file of a repository at a branch, tag or commit, and
// returns it with the blob's sha. Public repositories work without the
// GitHub App.
func (c *Client) FileAt(ctx context.Context, repo, ref, path string) ([]byte, string, error) {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, "", errors.New(repo + " is not owner/name")
	}
	auth := ""
	if tok := c.TokenFor(ctx, owner); tok != "" {
		auth = "token " + tok
	}
	var f struct {
		Type     string `json:"type"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		SHA      string `json:"sha"`
	}
	p := repoPath(repo) + "/contents/" + strings.TrimPrefix(path, "/")
	if ref != "" {
		p += "?ref=" + url.QueryEscape(ref)
	}
	if err := c.do(ctx, "GET", p, auth, nil, &f); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == 404 {
			return nil, "", ErrNoFile
		}
		return nil, "", err
	}
	if f.Type != "file" || f.Encoding != "base64" {
		return nil, "", ErrNoFile
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	return b, f.SHA, err
}
