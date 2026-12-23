package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

// githubHook handles push events: every service with autoDeploy whose repo
// and branch match, and whose watch paths cover a changed file, deploys.
func (s *Server) githubHook(w http.ResponseWriter, r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
	if err != nil {
		return err
	}
	// Accept the GitHub App's webhook secret and the manual one.
	keys := []string{s.gh.WebhookSecret(r.Context()), s.hookKey}
	if keys[0] == "" && keys[1] == "" {
		return errf(503, "hooks_disabled", "connect GitHub in Settings with a public URL, or set PASSIFY_WEBHOOK_SECRET", "webhooks are not configured")
	}
	if !validSignature(body, r.Header.Get("X-Hub-Signature-256"), keys...) {
		return errf(401, "bad_signature", "the webhook secret in GitHub must match the GitHub App's or PASSIFY_WEBHOOK_SECRET", "signature mismatch")
	}
	// A captured delivery replayed (the signature covers only the body)
	// does nothing a second time.
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery != "" && s.deliveries.seenBefore(delivery, time.Now()) {
		writeJSON(w, 200, map[string]any{"duplicate": delivery})
		return nil
	}
	r = keepRequest(r)
	switch r.Header.Get("X-GitHub-Event") {
	case "ping":
		writeJSON(w, 200, map[string]any{"pong": true})
		return nil
	case "push":
	case "pull_request":
		err := s.pullRequestHook(w, r, body)
		if err != nil {
			s.deliveries.forget(delivery)
		}
		return err
	default:
		writeJSON(w, 202, map[string]any{"ignored": r.Header.Get("X-GitHub-Event")})
		return nil
	}
	var ev struct {
		Ref        string `json:"ref"`
		Deleted    bool   `json:"deleted"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Commits []struct {
			Added    []string `json:"added"`
			Modified []string `json:"modified"`
			Removed  []string `json:"removed"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return errf(400, "bad_request", "", "invalid push payload")
	}
	branch, ok := strings.CutPrefix(ev.Ref, "refs/heads/")
	if !ok || ev.Deleted {
		writeJSON(w, 202, map[string]any{"ignored": ev.Ref})
		return nil
	}
	var changed []string
	for _, c := range ev.Commits {
		changed = append(append(append(changed, c.Added...), c.Modified...), c.Removed...)
	}

	// Stack files first: services they change deploy with this push.
	fromStack, ok := s.syncStacksOnPush(r.Context(), ev.Repository.FullName, branch, changed)
	if !ok {
		s.deliveries.forget(delivery) // Redeliver may work
	}

	all, err := s.st.Services(r.Context(), store.ServiceFilter{})
	if err != nil {
		s.deliveries.forget(delivery)
		return err
	}
	type result struct {
		Service   string `json:"service"`
		Operation string `json:"operation,omitempty"`
		Skipped   string `json:"skipped,omitempty"`
		// Waiting is what the deploy waits for; it starts by itself.
		Waiting string `json:"waiting,omitempty"`
	}
	var results []result
	r.Header.Set("X-Passify-Actor", "GitHub push")
	r.Header.Del("Idempotency-Key")
	for _, lite := range all {
		v, err := s.st.Service(r.Context(), lite.ID)
		if err != nil || v.Spec == nil {
			continue
		}
		forced := fromStack[v.ID]
		if !forced && (v.Spec.Git == nil || !v.Spec.AutoDeploy) {
			continue
		}
		if !forced && (!sameRepo(v.Spec.Git.Repo, ev.Repository.FullName) || v.Spec.Git.Branch != branch) {
			continue
		}
		name := v.Project + "/" + v.Environment + "/" + v.Name
		if !forced && !watched(v.Spec.Git.WatchPaths, changed) {
			results = append(results, result{Service: name, Skipped: "no watched path changed"})
			continue
		}
		op, err := s.startDeploy(r, v, v.Revision, "deploy")
		if err != nil && mustWait(err) {
			waiting := err.Error()
			if _, err = s.deployLater(r.Context(), v, actor(r)); err == nil {
				results = append(results, result{Service: name, Waiting: waiting})
				continue
			}
		}
		if err != nil {
			results = append(results, result{Service: name, Skipped: err.Error()})
			continue
		}
		results = append(results, result{Service: name, Operation: op.ID})
	}
	writeJSON(w, 202, map[string]any{"results": results})
	return nil
}

func sameRepo(specRepo, fullName string) bool {
	r := strings.ToLower(strings.TrimSuffix(specRepo, ".git"))
	f := strings.ToLower(fullName)
	return r == f || strings.HasSuffix(r, "/"+f) || strings.HasSuffix(r, ":"+f)
}

// watched reports whether any changed file matches the patterns. No
// patterns means every change counts. Patterns are globs where * stays in
// one directory and ** crosses directories; a bare directory matches
// everything below it.
func watched(patterns, changed []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		re := globRegexp(p)
		for _, f := range changed {
			if re.MatchString(f) {
				return true
			}
		}
	}
	return false
}

func globRegexp(p string) *regexp.Regexp {
	p = strings.TrimPrefix(strings.TrimPrefix(p, "./"), "/")
	if !strings.ContainsAny(p, "*?") {
		p = strings.TrimSuffix(p, "/") + "/**|" + p // directory or exact file
	}
	var alts []string
	for _, part := range strings.Split(p, "|") {
		var b strings.Builder
		for i := 0; i < len(part); i++ {
			switch c := part[i]; {
			case c == '*' && i+1 < len(part) && part[i+1] == '*':
				i++
				if i+1 < len(part) && part[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?") // "**/" = any number of directories, including none
				} else {
					b.WriteString(".*")
				}
			case c == '*':
				b.WriteString("[^/]*")
			case c == '?':
				b.WriteString("[^/]")
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		alts = append(alts, b.String())
	}
	return regexp.MustCompile("^(?:" + strings.Join(alts, "|") + ")$")
}

func validSignature(body []byte, got string, keys ...string) bool {
	for _, k := range keys {
		if k == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(k))
		mac.Write(body)
		if hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(got)) {
			return true
		}
	}
	return false
}

// deliverySeen remembers recent webhook delivery ids.
type deliverySeen struct {
	mu  sync.Mutex
	ids map[string]time.Time
}

const deliveryWindow = 10 * time.Minute

// seenBefore records id and reports whether it came within the window.
func (d *deliverySeen) seenBefore(id string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ids == nil {
		d.ids = map[string]time.Time{}
	}
	if t, ok := d.ids[id]; ok && now.Sub(t) < deliveryWindow {
		return true
	}
	if len(d.ids) > 5000 {
		for k, t := range d.ids {
			if now.Sub(t) >= deliveryWindow {
				delete(d.ids, k)
			}
		}
	}
	d.ids[id] = now
	return false
}

// forget lets a delivery that wasn't fully carried out come again.
func (d *deliverySeen) forget(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.ids, id)
}
