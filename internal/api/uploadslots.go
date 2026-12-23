package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"passify/internal/engine"
	"passify/internal/spec"
	"passify/internal/store"
)

// Upload slots let an agent deploy a folder without its bytes passing
// through the conversation: an authenticated call returns a short-lived,
// single-use URL for one service, and the agent sends a .tar.gz there from
// its shell (tar czf - . | curl -T - URL). The URL carries no API token and
// can do one thing only: replace that service's source with the archive
// and deploy it.

// slotTTL is how long an upload URL stays usable.
const slotTTL = 15 * time.Minute

type uploadSlot struct {
	ServiceID string
	Actor     string
	Expires   time.Time
	Context   *string // build.context after the upload; nil: the archive's top
	Output    *string // static.output after the upload; nil: unchanged
	busy      bool    // an upload is arriving now
}

type slotStore struct {
	mu    sync.Mutex
	slots map[string]*uploadSlot // by sha256 of the token
}

func slotKey(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (ss *slotStore) add(sl *uploadSlot) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token := "up_" + hex.EncodeToString(b)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.slots == nil {
		ss.slots = map[string]*uploadSlot{}
	}
	now := time.Now()
	for k, v := range ss.slots {
		if now.After(v.Expires) {
			delete(ss.slots, k)
		}
	}
	ss.slots[slotKey(token)] = sl
	return token
}

// take claims a slot for one upload. done(true) uses it up; done(false)
// frees it again, so a failed upload can be retried until it expires.
func (ss *slotStore) take(token string) (*uploadSlot, func(used bool), error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	k := slotKey(token)
	sl := ss.slots[k]
	switch {
	case sl == nil || time.Now().After(sl.Expires):
		delete(ss.slots, k)
		return nil, nil, errf(404, "no_upload_slot", "ask for a new upload URL (MCP deploy with upload=true, or POST /api/v1/services/{id}/upload-url)", "this upload URL is unknown, used or expired")
	case sl.busy:
		return nil, nil, errf(409, "busy", "wait for the other upload to finish", "an upload to this URL is already in progress")
	}
	sl.busy = true
	return sl, func(used bool) {
		ss.mu.Lock()
		defer ss.mu.Unlock()
		if used {
			delete(ss.slots, k)
		} else {
			sl.busy = false
		}
	}, nil
}

// createUploadURL: POST /api/v1/services/{id}/upload-url.
func (s *Server) createUploadURL(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadService(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.checkServiceLock(r.Context(), v, "change its source in the file (passify up sends a folder together with its passify.json)", false); err != nil {
		return err
	}
	var body struct {
		Context *string `json:"context"`
		Output  *string `json:"output"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &body); err != nil {
			return err
		}
	}
	out, err := s.newUploadSlot(r, v, body.Context, body.Output)
	if err != nil {
		return err
	}
	writeJSON(w, 201, out)
	return nil
}

// uploadBase says why sp can't get an upload URL, before anything is made
// for it, or the address its URL starts with.
func (s *Server) uploadBase(r *http.Request, name string, sp *spec.Service, output *string) (string, error) {
	switch sp.Kind {
	case spec.KindApp, spec.KindStatic:
	default:
		return "", errf(422, "not_buildable", "only apps and static sites build from source", "%s is a %s", name, sp.Kind)
	}
	if output != nil && sp.Kind != spec.KindStatic {
		return "", errf(422, "invalid", "output is for static sites", "%s is not a static site", name)
	}
	base := s.publicBase(r)
	if base == "" {
		return "", errf(409, "no_public_url", "set a panel domain in Settings first", "Passify needs a public address for upload URLs")
	}
	return base, nil
}

// newUploadSlot makes an upload URL for v and describes it.
func (s *Server) newUploadSlot(r *http.Request, v store.Service, ctxDir, output *string) (map[string]any, error) {
	base, err := s.uploadBase(r, target(v), v.Spec, output)
	if err != nil {
		return nil, err
	}
	sl := &uploadSlot{ServiceID: v.ID, Actor: actor(r), Expires: time.Now().Add(slotTTL), Context: ctxDir, Output: output}
	token := s.slots.add(sl)
	u := base + "/api/v1/uploads/" + token
	return map[string]any{
		"service":   target(v),
		"url":       u,
		"method":    "PUT",
		"expiresAt": sl.Expires.UTC().Format(time.RFC3339),
		"singleUse": true,
		"command":   UploadCommand(u),
		"next": "Send the folder as a .tar.gz to url (the command above, from a shell, with <folder> filled in; up to 512 MB). " +
			"In a git checkout it sends the files git would (tracked, plus untracked ones .gitignore doesn't exclude); in an ignored build folder or outside git, everything but .git and node_modules; never .env files. " +
			"Where the passify CLI is signed in, passify deploy <service> --dir <folder> does the same and also honours .dockerignore. " +
			"The answer names the deploy operation it started; follow it with get_operation. The URL works once and expires in 15 minutes.",
	}, nil
}

// uploadOptions is "upload" in a create request: true, or
// {"context","output"}.
type uploadOptions struct {
	Context *string `json:"context"`
	Output  *string `json:"output"`
}

func parseUploadOptions(raw json.RawMessage) (*uploadOptions, error) {
	t := strings.TrimSpace(string(raw))
	switch t {
	case "", "null", "false":
		return nil, nil
	case "true":
		return &uploadOptions{}, nil
	}
	var o uploadOptions
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, errf(400, "bad_request", "upload is true or {\"context\",\"output\"}", "invalid upload: %v", err)
	}
	return &o, nil
}

// publicBase is the panel's public address, for links people and agents
// open from outside.
func (s *Server) publicBase(r *http.Request) string {
	if s.eng != nil {
		if h := s.eng.PanelHost(r.Context()); h != "" {
			return "https://" + h
		}
	}
	if r.Context().Value(internalKey{}) != nil || r.Host == "" {
		return ""
	}
	scheme := "http"
	if ip, _ := peerAddr(r); r.TLS != nil || (s.trusted(ip) && r.Header.Get("X-Forwarded-Proto") == "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// receiveUpload: PUT (or POST) /api/v1/uploads/{token}. No API token: the
// slot in the path is the permission. It stores the archive, points the
// service at it and deploys.
func (s *Server) receiveUpload(w http.ResponseWriter, r *http.Request) error {
	sl, done, err := s.slots.take(r.PathValue("token"))
	if err != nil {
		return err
	}
	used := false
	defer func() { done(used) }()
	// The environment may have started following a file since the URL
	// was made: check again before reading the archive.
	if v, err := s.st.Service(r.Context(), sl.ServiceID); err == nil {
		if err := s.checkServiceLock(r.Context(), v, "change its source in the file (passify up sends a folder together with its passify.json)", false); err != nil {
			used = true // this URL can't succeed any more
			return err
		}
	}

	id, size, warnings, err := s.eng.SaveUploadChecked(http.MaxBytesReader(w, r.Body, engine.MaxUpload+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errf(413, "too_large", "leave dependencies and build caches out", "the upload is too large")
		}
		return errf(400, "bad_upload", "send the folder as a .tar.gz: tar czf - -C <folder> . | curl -fsS -T - URL", "%s", err)
	}
	for _, w := range warnings {
		s.log.Warn("upload: "+w, "service", sl.ServiceID)
	}
	ctx := context.WithValue(r.Context(), identityKey{}, identity{Kind: "upload", Actor: sl.Actor})
	r = r.WithContext(ctx)
	v, err := s.st.Service(ctx, sl.ServiceID)
	if err != nil {
		return errf(404, "not_found", "", "the service this URL was for is gone")
	}
	next, err := uploadSpec(v.Spec, id, sl)
	if err != nil {
		return err
	}
	if err := validSpec(next, v.Name); err != nil {
		return err
	}
	if v, err = s.st.UpdateSpec(ctx, v.ID, v.Revision, sl.Actor, next); err != nil {
		return err
	}
	used = true
	s.pruneUploads(ctx, id)
	op, err := s.startDeploy(r, v, v.Revision, "deploy")
	if err != nil {
		return err
	}
	out := map[string]any{
		"service":   target(v),
		"upload":    id,
		"size":      size,
		"revision":  v.Revision,
		"operation": op.ID,
		"next":      "deploying; follow it with get_operation " + op.ID,
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	writeJSON(w, 202, out)
	return nil
}

// UploadCommand is the shell command that sends <folder> to url: in a git
// checkout the files git knows of (tracked, plus untracked ones that
// .gitignore doesn't exclude); in a folder git ignores (a built dist/) or
// outside git, everything but .git and node_modules. .env files are left
// out either way.
func UploadCommand(url string) string {
	return "cd <folder> && if git rev-parse --git-dir >/dev/null 2>&1 && ! git check-ignore -q ./; " +
		"then git ls-files -coz --exclude-standard; else find . -type f ! -path './.git/*' ! -path '*/node_modules/*' -print0; fi " +
		"| grep -zvE '(^|/)\\.env(\\.[^/]*)?$' | tar czf - --null -T - | curl -fsS -T - '" + url + "'"
}

// uploadSpec is the service's spec building from upload id: the archive
// replaces the Git source (so pushes no longer redeploy it), and its top is
// the build context unless the slot said otherwise.
func uploadSpec(cur *spec.Service, id string, sl *uploadSlot) (*spec.Service, error) {
	b, err := json.Marshal(cur)
	if err != nil {
		return nil, err
	}
	var next spec.Service
	if err := json.Unmarshal(b, &next); err != nil {
		return nil, err
	}
	next.Git = &spec.Git{Repo: engine.UploadPrefix + id}
	next.AutoDeploy = false
	next.Image = ""
	ctxDir := ""
	if sl.Context != nil {
		ctxDir = strings.Trim(strings.TrimSpace(*sl.Context), "/")
	}
	if next.Build == nil {
		next.Build = &spec.Build{}
	}
	next.Build.Context = ctxDir
	if sl.Output != nil {
		if next.Static == nil {
			next.Static = &spec.Static{}
		}
		next.Static.Output = strings.TrimSpace(*sl.Output)
	}
	return &next, nil
}
