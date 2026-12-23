package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"passify/internal/changelog"
)

// fakeReleases is GitHub with three published versions after 1.4.0 and some
// that don't count. list=false makes listing them fail.
func fakeReleases(t *testing.T, list *bool) *httptest.Server {
	rel := func(v, notes string, extra map[string]any) map[string]any {
		r := map[string]any{"tag_name": "v" + v, "name": "Passify " + v, "html_url": "https://github.com/o/passify/releases/v" + v, "body": notes,
			"assets": []map[string]any{{"id": 1, "name": assetName(), "size": 6}}}
		for k, x := range extra {
			r[k] = x
		}
		return r
	}
	long := "- " + strings.Repeat("Long. ", 2000) + "End."
	latest := rel("2.0.0", long, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			_ = json.NewEncoder(w).Encode(latest)
		case strings.HasSuffix(r.URL.Path, "/releases") && *list:
			_ = json.NewEncoder(w).Encode([]any{
				rel("2.1.0", "- Not out yet.", map[string]any{"draft": true}), rel("2.0.1", "- Preview.", map[string]any{"prerelease": true}),
				rel("1.5.0", "- Five.\r\n", nil), latest, // listed by date, not by version
				rel("1.10.0", "**Full Changelog**: https://github.com/o/passify/compare/x", nil),
				rel("1.4.0", "- Installed.", nil), rel("1.3.0", "- Old.", nil),
			})
		default:
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestReleaseShowsEveryVersionInBetween(t *testing.T) {
	f := fullServer(t)
	list := true
	f.gh.SetAPIBase(fakeReleases(t, &list).URL)
	var rel ReleaseInfo
	f.want(200, "GET", "/api/v1/system/release?fresh=1", nil, &rel)
	got := ""
	for _, v := range rel.Versions {
		got += v.Version + " "
	}
	if got != "2.0.0 1.10.0 1.5.0 " {
		t.Fatalf("versions %q", got)
	}
	if !strings.HasSuffix(rel.Versions[0].Notes, "End.") || rel.Versions[1].Notes != "" || rel.Versions[2].Notes != "- Five." {
		t.Errorf("notes are cut or not cleaned: %d chars, %q, %q", len(rel.Versions[0].Notes), rel.Versions[1].Notes, rel.Versions[2].Notes)
	}

	// The newest release's notes still show when the list fails.
	list = false
	f.want(200, "GET", "/api/v1/system/release?fresh=1", nil, &rel)
	if !rel.Available || rel.Error != "" || len(rel.Versions) != 1 || rel.Versions[0].Version != "2.0.0" {
		t.Errorf("without the list: %+v", rel.Error)
	}
}

// restartAs is the same server started again as another version whose
// changelog goes up to it.
func (f *full) restartAs(version string, sections ...string) {
	f.t.Helper()
	builtIn = func() []changelog.Section {
		out := []changelog.Section{}
		for _, v := range sections {
			out = append(out, changelog.Section{Version: v, Notes: "- Notes of " + v})
		}
		return out
	}
	f.s.version = version
	f.s.FinishUpdate(context.Background())
}

func (f *full) news(token string) string {
	f.t.Helper()
	rec := f.raw("GET", "/api/v1/system/whats-new", token, nil, nil)
	var v struct{ Versions []changelog.Section }
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 || v.Versions == nil {
		f.t.Fatalf("whats-new: %d %s", rec.Code, rec.Body)
	}
	out := []string{}
	for _, s := range v.Versions {
		out = append(out, s.Version)
	}
	return strings.Join(out, " ")
}

func (f *full) read(token string) {
	f.t.Helper()
	if rec := f.raw("POST", "/api/v1/system/whats-new/seen", token, nil, nil); rec.Code != 204 {
		f.t.Fatalf("seen: %d %s", rec.Code, rec.Body)
	}
}

func TestWhatsNewShowsOnce(t *testing.T) {
	defer func(old func() []changelog.Section) { builtIn = old }(builtIn)
	f := fullServer(t)
	ctx := context.Background()
	const admin = "tok_full"
	var tok struct{ Token string }
	f.want(200, "POST", "/api/v1/auth/viewer-token", nil, &tok)
	if tok.Token == "" {
		t.Fatal("no read-only token")
	}

	// A fresh installation has no news.
	f.restartAs("1.4.0", "1.4.0", "1.3.0")
	if got := f.news(admin); got != "" {
		t.Fatalf("fresh install: %q", got)
	}

	// An update by a version that keeps no such record: its own says from where.
	if err := f.st.SetSetting(ctx, keyVersion, nil); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(UpdateRecord{From: "1.4.0", To: "2.0.0", State: "restarting"})
	if err := f.st.SetSetting(ctx, keyUpdate, rec); err != nil {
		t.Fatal(err)
	}
	file := []string{"2.0.0", "1.6.0", "1.5.0", "1.4.0", "1.3.0"}
	f.restartAs("2.0.0", file...)
	if got := f.news(admin); got != "2.0.0 1.6.0 1.5.0" {
		t.Fatalf("after the update: %q", got)
	}
	f.read(admin)
	if got := f.news(admin); got != "" {
		t.Errorf("shown twice: %q", got)
	}
	if got := f.news(tok.Token); got != "2.0.0 1.6.0 1.5.0" {
		t.Errorf("someone else hasn't read them: %q", got)
	}

	// Restarting is not an update; a build from a file is, by its own notes.
	f.restartAs("2.0.0", file...)
	if got := f.news(admin); got != "" {
		t.Errorf("after a restart: %q", got)
	}
	f.restartAs("2.0.0-try.ab12cd3", append([]string{"2.1.0"}, file...)...)
	if got := f.news(admin); got != "2.1.0" {
		t.Errorf("build from a file: %q", got)
	}
	if got := f.news(tok.Token); got != "2.1.0 2.0.0 1.6.0 1.5.0" {
		t.Errorf("someone who missed the update before: %q", got)
	}
	f.read(tok.Token)

	// Back to an older version, then forward: only what wasn't read.
	f.read(admin)
	f.restartAs("1.6.0", file[1:]...)
	if got := f.news(admin); got != "" {
		t.Errorf("older version: %q", got)
	}
	f.restartAs("2.2.0", append([]string{"2.2.0", "2.1.0"}, file...)...)
	if got := f.news(admin); got != "2.2.0" {
		t.Errorf("forward again: %q", got)
	}
}

func TestWhatsNewWithoutARecord(t *testing.T) {
	defer func(old func() []changelog.Section) { builtIn = old }(builtIn)
	ctx := context.Background()

	// Replaced by hand: from what is unknown, so only the newest notes.
	f := fullServer(t)
	if _, err := f.st.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	f.restartAs("2.0.0", "2.0.0", "1.6.0")
	if got := f.news("tok_full"); got != "2.0.0" {
		t.Errorf("replaced by hand: %q", got)
	}
	// Two updates before anyone looked: both.
	f.restartAs("2.1.0", "2.1.0", "2.0.0", "1.6.0")
	f.restartAs("2.2.0", "2.2.0", "2.1.0", "2.0.0", "1.6.0")
	if got := f.news("tok_full"); got != "2.2.0 2.1.0" {
		t.Errorf("two updates: %q", got)
	}
	// Someone new, long after: nothing.
	b := fmt.Appendf(nil, `{"version":"2.2.0","from":"2.0.0","updated":true,"at":%q}`, time.Now().Add(-whatsNewFor-time.Hour).Format(time.RFC3339))
	if err := f.st.SetSetting(ctx, keyVersion, b); err != nil {
		t.Fatal(err)
	}
	if got := f.news("tok_full"); got != "" {
		t.Errorf("old news: %q", got)
	}

	var log struct{ Versions []changelog.Section }
	f.want(200, "GET", "/api/v1/system/changelog?from=2.0.0", nil, &log)
	if len(log.Versions) != 2 {
		t.Errorf("changelog from 2.0.0: %+v", log.Versions)
	}
	f.want(400, "GET", "/api/v1/system/changelog?from=yesterday", nil, nil)
}
