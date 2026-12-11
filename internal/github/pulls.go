package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Pull requests, deployments and comments: what previews need. All calls
// use the installation token for the repository's owner.

// PreviewPermissions are what the App needs for pull request previews,
// on top of reading code.
var PreviewPermissions = map[string]string{"pull_requests": "write", "deployments": "write"}

// PreviewEvents are the webhook events previews listen to.
var PreviewEvents = []string{"pull_request"}

// PullRequest is the part of a pull request previews use.
type PullRequest struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"` // open, closed
	Merged  bool   `json:"merged"`
	HTMLURL string `json:"html_url"`
	Draft   bool   `json:"draft"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// Fork reports whether the pull request comes from another repository.
// Previews never build a fork's code: it could read the base's secrets.
func (p *PullRequest) Fork() bool {
	return p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, p.Base.Repo.FullName)
}

func (c *Client) repoToken(ctx context.Context, repo string) (string, error) {
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("%q is not owner/name", repo)
	}
	tok := c.TokenFor(ctx, owner)
	if tok == "" {
		return "", fmt.Errorf("the GitHub App is not installed for %s", owner)
	}
	return "token " + tok, nil
}

func repoPath(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// PullRequest fetches one pull request.
func (c *Client) PullRequest(ctx context.Context, repo string, n int) (*PullRequest, error) {
	auth, err := c.repoToken(ctx, repo)
	if err != nil {
		return nil, err
	}
	var pr PullRequest
	if err := c.do(ctx, "GET", fmt.Sprintf("%s/pulls/%d", repoPath(repo), n), auth, nil, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

// PullFiles lists the paths a pull request changes (both names of a
// rename). GitHub returns at most 3000.
func (c *Client) PullFiles(ctx context.Context, repo string, n int) ([]string, error) {
	auth, err := c.repoToken(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out []string
	for page := 1; page <= 30; page++ {
		var files []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		if err := c.do(ctx, "GET", fmt.Sprintf("%s/pulls/%d/files?per_page=100&page=%d", repoPath(repo), n, page), auth, nil, &files); err != nil {
			return nil, err
		}
		for _, f := range files {
			out = append(out, f.Filename)
			if f.PreviousFilename != "" {
				out = append(out, f.PreviousFilename)
			}
		}
		if len(files) < 100 {
			break
		}
	}
	return out, nil
}

// CreateDeployment records a deployment of ref to a transient environment,
// which GitHub shows on the pull request.
func (c *Client) CreateDeployment(ctx context.Context, repo, ref, environment, description string) (int64, error) {
	auth, err := c.repoToken(ctx, repo)
	if err != nil {
		return 0, err
	}
	var res struct {
		ID int64 `json:"id"`
	}
	err = c.do(ctx, "POST", repoPath(repo)+"/deployments", auth, map[string]any{
		"ref": ref, "environment": environment, "description": description,
		"auto_merge": false, "required_contexts": []string{},
		"transient_environment": true, "production_environment": false,
	}, &res)
	return res.ID, err
}

// SetDeploymentStatus moves a deployment to state (in_progress, success,
// failure, error, inactive). envURL is GitHub's "View deployment" link.
func (c *Client) SetDeploymentStatus(ctx context.Context, repo string, id int64, state, envURL, logURL, description string) error {
	auth, err := c.repoToken(ctx, repo)
	if err != nil {
		return err
	}
	body := map[string]any{"state": state, "description": truncate(description, 140), "auto_inactive": true}
	if envURL != "" {
		body["environment_url"] = envURL
	}
	if logURL != "" {
		body["log_url"] = logURL
	}
	return c.do(ctx, "POST", fmt.Sprintf("%s/deployments/%d/statuses", repoPath(repo), id), auth, body, nil)
}

// UpsertComment edits the pull request comment id, or adds one when id is
// 0 or the comment is gone. It returns the comment's id.
func (c *Client) UpsertComment(ctx context.Context, repo string, n int, id int64, body string) (int64, error) {
	auth, err := c.repoToken(ctx, repo)
	if err != nil {
		return 0, err
	}
	var res struct {
		ID int64 `json:"id"`
	}
	if id != 0 {
		err := c.do(ctx, "PATCH", fmt.Sprintf("%s/issues/comments/%d", repoPath(repo), id), auth, map[string]any{"body": body}, &res)
		var ae *APIError
		if err == nil {
			return res.ID, nil
		}
		if !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
			return id, err
		}
	}
	err = c.do(ctx, "POST", fmt.Sprintf("%s/issues/%d/comments", repoPath(repo), n), auth, map[string]any{"body": body}, &res)
	return res.ID, err
}

// PreviewAccess says whether the App can run previews, and what to change
// on GitHub if not.
type PreviewAccess struct {
	Ready bool `json:"ready"`
	// Missing names permissions ("pull_requests: write") and events
	// ("pull_request event") the App lacks.
	Missing []string `json:"missing,omitempty"`
	// SettingsURL is the App's "Permissions & events" page. After saving
	// there, each installation's owner accepts the new permissions.
	SettingsURL string `json:"settingsUrl,omitempty"`
	Error       string `json:"error,omitempty"`
}

var permRank = map[string]int{"read": 1, "write": 2, "admin": 3}

// PreviewAccess checks the App's permissions and events.
func (c *Client) PreviewAccess(ctx context.Context) PreviewAccess {
	a, err := c.load(ctx)
	if err != nil {
		return PreviewAccess{Error: err.Error()}
	}
	if a == nil {
		return PreviewAccess{Error: "GitHub is not connected"}
	}
	out := PreviewAccess{SettingsURL: "https://github.com/settings/apps/" + a.Slug + "/permissions"}
	if insts, err := c.Installations(ctx, false); err == nil {
		for _, in := range insts {
			if in.Account == a.Owner && in.Type == "Organization" {
				out.SettingsURL = "https://github.com/organizations/" + a.Owner + "/settings/apps/" + a.Slug + "/permissions"
			}
		}
	}
	jwt, err := c.jwt(ctx)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	var app struct {
		Permissions map[string]string `json:"permissions"`
		Events      []string          `json:"events"`
	}
	if err := c.do(ctx, "GET", "/app", "Bearer "+jwt, nil, &app); err != nil {
		out.Error = err.Error()
		return out
	}
	for _, k := range []string{"pull_requests", "deployments"} {
		if permRank[app.Permissions[k]] < permRank[PreviewPermissions[k]] {
			out.Missing = append(out.Missing, strings.ReplaceAll(k, "_", " ")+": read and write")
		}
	}
	has := map[string]bool{}
	for _, e := range app.Events {
		has[e] = true
	}
	for _, e := range PreviewEvents {
		if !has[e] {
			out.Missing = append(out.Missing, strings.ReplaceAll(e, "_", " ")+" event")
		}
	}
	if len(out.Missing) == 0 {
		// The App has them; each installation's owner must accept them too.
		if insts, err := c.Installations(ctx, true); err == nil {
			for _, in := range insts {
				if in.Suspended {
					continue
				}
				for k, want := range PreviewPermissions {
					if permRank[in.Permissions[k]] < permRank[want] {
						out.Missing = append(out.Missing, "accept the new permissions for "+in.Account+" ("+in.ManageURL+")")
						break
					}
				}
			}
		}
	}
	out.Ready = len(out.Missing) == 0
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
