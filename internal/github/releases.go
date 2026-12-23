package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Release is a published GitHub release, as Passify's updater reads it.
type Release struct {
	Tag         string  `json:"tag"`
	Name        string  `json:"name"`
	URL         string  `json:"url"`
	PublishedAt string  `json:"publishedAt"`
	Notes       string  `json:"notes"`
	Assets      []Asset `json:"assets"`
}

type Asset struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// auth is the App's installation token for the repo's owner, so private
// repositories work; "" reads public ones anonymously.
func (c *Client) repoAuth(ctx context.Context, repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	if tok := c.TokenFor(ctx, owner); tok != "" {
		return "token " + tok
	}
	return ""
}

// LatestRelease is the newest published, non-prerelease release of repo
// ("owner/name").
func (c *Client) LatestRelease(ctx context.Context, repo string) (Release, error) {
	return c.release(ctx, repo, "latest")
}

// ReleaseByTag finds one release by its tag.
func (c *Client) ReleaseByTag(ctx context.Context, repo, tag string) (Release, error) {
	return c.release(ctx, repo, "tags/"+tag)
}

// releasePage is how many releases GitHub returns at once, at most.
const releasePage = 100

// Releases lists one page (from 1) of repo's published, non-prerelease
// releases, newest first. more says whether there may be another page.
func (c *Client) Releases(ctx context.Context, repo string, page int) (out []Release, more bool, err error) {
	var raw []rawRelease
	if err := c.do(ctx, "GET", fmt.Sprintf("/repos/%s/releases?per_page=%d&page=%d", repo, releasePage, page), c.repoAuth(ctx, repo), nil, &raw); err != nil {
		return nil, false, err
	}
	for _, r := range raw {
		if !r.Draft && !r.Prerelease {
			out = append(out, r.release())
		}
	}
	return out, len(raw) == releasePage, nil
}

type rawRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Body        string `json:"body"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

func (raw rawRelease) release() Release {
	r := Release{Tag: raw.TagName, Name: raw.Name, URL: raw.HTMLURL, PublishedAt: raw.PublishedAt, Notes: raw.Body}
	for _, a := range raw.Assets {
		r.Assets = append(r.Assets, Asset{ID: a.ID, Name: a.Name, Size: a.Size})
	}
	return r
}

func (c *Client) release(ctx context.Context, repo, which string) (Release, error) {
	var raw rawRelease
	if err := c.do(ctx, "GET", "/repos/"+repo+"/releases/"+which, c.repoAuth(ctx, repo), nil, &raw); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == 404 {
			return Release{}, fmt.Errorf("%s has no published release (or Passify can't see the repository: install the GitHub App on it)", repo)
		}
		return Release{}, err
	}
	return raw.release(), nil
}

// DownloadAsset streams a release asset. GitHub answers with a redirect to
// signed storage; Go drops the Authorization header when it leaves GitHub.
func (c *Client) DownloadAsset(ctx context.Context, repo string, id int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/repos/%s/releases/assets/%d", c.api, repo, id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", "passify")
	if a := c.repoAuth(ctx, repo); a != "" {
		req.Header.Set("Authorization", a)
	}
	dl := &http.Client{} // no overall timeout: binaries are big; ctx bounds it
	resp, err := dl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download from GitHub: %w", err)
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("download from GitHub: %s", resp.Status)
	}
	return resp.Body, nil
}
