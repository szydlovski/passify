package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"passify/internal/github"
)

// Passify updates from GitHub releases: each release carries
// passifyd-linux-<arch> and passifyd-linux-<arch>.sha256 (see
// .github/workflows/release.yml). The repository is a setting, so a fork
// can publish its own; a private one is read with the GitHub App's token.

const (
	keyReleaseRepo     = "system.releaseRepo"
	defaultReleaseRepo = "szydlovski/passify"
)

// ReleaseInfo answers "is there a newer Passify?".
type ReleaseInfo struct {
	Repo      string `json:"repo"`
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"` // version, without the v
	Name      string `json:"name,omitempty"`
	URL       string `json:"url,omitempty"`
	Published string `json:"publishedAt,omitempty"`
	Notes     string `json:"notes,omitempty"`
	// Available: Latest is newer than Current, or Current is a development
	// build (anything not x.y.z), which any release replaces.
	Available bool   `json:"available"`
	DevBuild  bool   `json:"devBuild,omitempty"`
	Asset     string `json:"asset,omitempty"` // the binary for this machine
	CheckedAt string `json:"checkedAt"`
	Error     string `json:"error,omitempty"`
}

type releaseCache struct {
	mu   sync.Mutex
	info *ReleaseInfo
	at   time.Time
}

func (s *Server) releaseRepo(ctx context.Context) string {
	if b, err := s.st.Setting(ctx, keyReleaseRepo); err == nil && len(b) > 0 {
		var r string
		if json.Unmarshal(b, &r) == nil && r != "" {
			return r
		}
	}
	return defaultReleaseRepo
}

func assetName() string { return "passifyd-linux-" + runtime.GOARCH }

// checkRelease asks GitHub at most every 10 minutes unless fresh.
func (s *Server) checkRelease(ctx context.Context, fresh bool) ReleaseInfo {
	s.rel.mu.Lock()
	if !fresh && s.rel.info != nil && time.Since(s.rel.at) < 10*time.Minute {
		out := *s.rel.info
		s.rel.mu.Unlock()
		return out
	}
	s.rel.mu.Unlock()
	repo := s.releaseRepo(ctx)
	info := ReleaseInfo{Repo: repo, Current: s.version, CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	_, isRelease := semver(s.version)
	info.DevBuild = !isRelease
	r, err := s.gh.LatestRelease(ctx, repo)
	if err != nil {
		info.Error = err.Error()
	} else {
		info.Latest, info.Name, info.URL, info.Published = strings.TrimPrefix(r.Tag, "v"), r.Name, r.URL, r.PublishedAt
		info.Notes = r.Notes
		if len(info.Notes) > 4000 {
			info.Notes = info.Notes[:4000] + "…"
		}
		for _, a := range r.Assets {
			if a.Name == assetName() {
				info.Asset = a.Name
			}
		}
		if info.Asset == "" {
			info.Error = fmt.Sprintf("release %s has no %s", r.Tag, assetName())
		} else {
			info.Available = newerVersion(info.Latest, s.version)
		}
	}
	s.rel.mu.Lock()
	s.rel.info, s.rel.at = &info, time.Now()
	s.rel.mu.Unlock()
	return info
}

func (s *Server) getRelease(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, s.checkRelease(r.Context(), r.URL.Query().Get("fresh") != ""))
	return nil
}

// setReleaseRepo: PUT /api/v1/system/release-repo {"repo": "owner/name"};
// "" goes back to the default.
func (s *Server) setReleaseRepo(w http.ResponseWriter, r *http.Request) error {
	// Where releases come from decides what an approved update installs,
	// so only a person in the panel changes it.
	if !byPerson(r) {
		return errf(403, "people_only", "ask a person to change it on the panel's Update page", "only a person signed in to the panel can change where releases come from")
	}
	var req struct {
		Repo string `json:"repo"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	repo := strings.TrimSpace(req.Repo)
	if repo != "" && !repoRe.MatchString(repo) {
		return errf(400, "invalid", "write it as owner/name", "%q isn't a GitHub repository", req.Repo)
	}
	var b []byte
	if repo != "" {
		b, _ = json.Marshal(repo)
	}
	if err := s.st.SetSetting(r.Context(), keyReleaseRepo, b); err != nil {
		return err
	}
	writeJSON(w, 200, s.checkRelease(r.Context(), true))
	return nil
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// releaseSource resolves {"release": "latest" | "0.2.0" | "v0.2.0"} to the
// binary's stream and its published checksum.
func (s *Server) releaseSource(ctx context.Context, which string) (io.ReadCloser, string, string, error) {
	return s.releaseSourceFor(ctx, which, runtime.GOARCH)
}

// releaseSourceFor is releaseSource for another architecture (agents).
func (s *Server) releaseSourceFor(ctx context.Context, which, arch string) (io.ReadCloser, string, string, error) {
	asset := "passifyd-linux-" + arch
	repo := s.releaseRepo(ctx)
	var rel github.Release
	var err error
	if which == "" || which == "latest" {
		rel, err = s.gh.LatestRelease(ctx, repo)
	} else {
		rel, err = s.gh.ReleaseByTag(ctx, repo, "v"+strings.TrimPrefix(which, "v"))
	}
	if err != nil {
		return nil, "", "", err
	}
	var bin, sum *github.Asset
	for i, a := range rel.Assets {
		switch a.Name {
		case asset:
			bin = &rel.Assets[i]
		case asset + ".sha256":
			sum = &rel.Assets[i]
		}
	}
	if bin == nil || sum == nil {
		return nil, "", "", fmt.Errorf("release %s needs %s and %s.sha256", rel.Tag, asset, asset)
	}
	sr, err := s.gh.DownloadAsset(ctx, repo, sum.ID)
	if err != nil {
		return nil, "", "", err
	}
	raw, _ := io.ReadAll(io.LimitReader(sr, 4096))
	sr.Close()
	want := strings.ToLower(strings.Fields(string(raw) + " ")[0])
	if len(want) != 64 {
		return nil, "", "", fmt.Errorf("%s.sha256 in %s isn't a sha256 checksum", asset, rel.Tag)
	}
	body, err := s.gh.DownloadAsset(ctx, repo, bin.ID)
	if err != nil {
		return nil, "", "", err
	}
	return body, rel.URL, want, nil
}

// semver parses x.y.z (a leading v is fine); ok=false for anything else.
func semver(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// newerVersion: latest is a release newer than current, or current is a
// development build.
func newerVersion(latest, current string) bool {
	l, ok := semver(latest)
	if !ok {
		return false
	}
	c, ok := semver(current)
	if !ok {
		return true
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}
