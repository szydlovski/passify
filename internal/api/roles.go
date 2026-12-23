package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"passify/internal/mcp"
	"passify/internal/store"
)

// Read-only access. Every way in carries a role: "admin" may do anything,
// "viewer" may look but never change. The role is enforced here, in front
// of every API handler, so the panel, the CLI and the MCP (which calls the
// API in-process) all obey it the same way.
//
// Who is a viewer:
//   - sessions signed in with the read-only token (Settings → Access), or
//     through the identity provider as a member of a read-only group only;
//   - that token sent as a Bearer (CLI, passify-mcp);
//   - apps approved as read-only on the consent page, or by a viewer.
//
// Viewers get GET requests (minus a few that hand out secrets or a shell)
// and the handful of POSTs that only compute a plan. Secret values in what
// they read come back as "<hidden>", as they do for agents.

const (
	settingViewerToken = "viewer-token"
	viewerTokenWho     = "read-only token"
	viewerMethod       = "viewer-token"
)

// viewerReadDenied are reads a viewer may not make: a shell in a container,
// the backup encryption key and backup files.
var viewerReadDenied = map[string]bool{
	"GET /api/v1/services/{id}/terminal":                 true,
	"GET /api/v1/backups/key":                            true,
	"GET /api/v1/backups/{kind}/runs/{run}/files/{file}": true,
	"GET /api/v1/services/{id}/env":                      true, // every resolved value
}

// viewerWrites are the non-GET requests a viewer may make: they change
// nothing (plans), or only concern the viewer (approving an app, which then
// is read-only too; having read what's new).
var viewerWrites = map[string]bool{
	"POST /api/v1/services/{id}/plan":                           true,
	"POST /api/v1/projects/{ref}/environments/{env}/stack/plan": true,
	"POST /api/v1/oauth/authorize":                              true,
	"POST /api/v1/system/whats-new/seen":                        true,
}

// viewerAllowed says whether a read-only identity may make this request.
func viewerAllowed(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return !viewerReadDenied[r.Pattern]
	}
	return viewerWrites[r.Pattern]
}

func readOnlyError() *apiError {
	return errf(403, "read_only", "this sign-in is read-only; ask an admin to make the change, or sign in with the API token",
		"read-only access can't change anything")
}

// ---------- redaction for viewers ----------

// redactWriter holds back a JSON answer so secret values can be hidden
// before it leaves; anything else (event streams, logs, files) streams
// through untouched.
type redactWriter struct {
	http.ResponseWriter
	status int
	buf    *bytes.Buffer
	passed bool
}

func (w *redactWriter) WriteHeader(code int) {
	if w.status != 0 || w.passed {
		return
	}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		w.status, w.buf = code, &bytes.Buffer{}
		return
	}
	w.passed = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *redactWriter) Write(b []byte) (int, error) {
	if w.status == 0 && !w.passed {
		w.WriteHeader(200)
	}
	if w.buf != nil {
		return w.buf.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *redactWriter) Flush() {
	if w.buf == nil {
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (w *redactWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *redactWriter) finish() {
	if w.buf == nil {
		return
	}
	out := viewerRedactJSON(w.buf.Bytes())
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(out)
}

// ---------- the read-only token ----------

type viewerToken struct {
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"createdAt"`
}

type viewerCache struct {
	mu     sync.Mutex
	loaded bool
	tok    *viewerToken
}

func (s *Server) viewerToken(ctx context.Context) *viewerToken {
	s.viewer.mu.Lock()
	defer s.viewer.mu.Unlock()
	if s.viewer.loaded {
		return s.viewer.tok
	}
	if s.st == nil {
		return nil
	}
	var t *viewerToken
	if b, err := s.st.Setting(ctx, settingViewerToken); err == nil && len(b) > 0 {
		var v viewerToken
		if json.Unmarshal(b, &v) == nil && v.Hash != "" {
			t = &v
		}
	}
	s.viewer.tok, s.viewer.loaded = t, true
	return t
}

// isViewerToken says whether a secret is the read-only token.
func (s *Server) isViewerToken(ctx context.Context, got string) bool {
	if !strings.HasPrefix(got, "pfv_") {
		return false
	}
	t := s.viewerToken(ctx)
	return t != nil && subtle.ConstantTimeCompare([]byte(hashSecret(got)), []byte(t.Hash)) == 1
}

// GET /api/v1/auth/viewer-token: whether a read-only token exists.
func (s *Server) getViewerToken(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"exists": false}
	if t := s.viewerToken(r.Context()); t != nil {
		out["exists"], out["createdAt"] = true, t.CreatedAt
	}
	writeJSON(w, 200, out)
	return nil
}

// endViewerAccess signs out everyone who came in with the read-only token
// and disconnects the apps they approved.
func (s *Server) endViewerAccess(ctx context.Context) int {
	n, _ := s.st.DeleteSessionsByMethod(ctx, viewerMethod)
	_ = s.st.DeleteOAuthGrantsByWho(ctx, viewerTokenWho)
	return n
}

// POST /api/v1/auth/viewer-token: make (or replace) the read-only token.
// It is shown once; replacing it signs out whoever used the old one.
func (s *Server) createViewerToken(w http.ResponseWriter, r *http.Request) error {
	tok := "pfv_" + randomString(32)
	v := viewerToken{Hash: hashSecret(tok), CreatedAt: time.Now().UTC()}
	b, _ := json.Marshal(v)
	if err := s.st.SetSetting(r.Context(), settingViewerToken, b); err != nil {
		return err
	}
	s.viewer.mu.Lock()
	s.viewer.tok, s.viewer.loaded = &v, true
	s.viewer.mu.Unlock()
	n := s.endViewerAccess(r.Context())
	s.log.Info("read-only token created", "signedOut", n, "by", actor(r), "ip", s.clientIP(r))
	writeJSON(w, 200, map[string]any{"exists": true, "createdAt": v.CreatedAt, "token": tok})
	return nil
}

// DELETE /api/v1/auth/viewer-token: turn the read-only token off.
func (s *Server) deleteViewerToken(w http.ResponseWriter, r *http.Request) error {
	if err := s.st.SetSetting(r.Context(), settingViewerToken, nil); err != nil {
		return err
	}
	s.viewer.mu.Lock()
	s.viewer.tok, s.viewer.loaded = nil, true
	s.viewer.mu.Unlock()
	n := s.endViewerAccess(r.Context())
	s.log.Info("read-only token removed", "signedOut", n, "by", actor(r), "ip", s.clientIP(r))
	writeJSON(w, 200, map[string]any{"exists": false})
	return nil
}

func roleOf(readOnly bool) string {
	if readOnly {
		return store.RoleViewer
	}
	return store.RoleAdmin
}

// viewerRedactJSON hides what agents may see but read-only callers may
// not: on top of the secret values every agent gets hidden, the text of
// inline compose files (and its lines in plan and history diffs), which
// hold literal passwords as often as not, and the alert webhook URL,
// which is a credential for the chat it posts to.
func viewerRedactJSON(b []byte) []byte {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return b
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keeps "<hidden>" readable
	enc.SetIndent("", "  ")
	if err := enc.Encode(viewerHide("", mcp.Redact(v))); err != nil {
		return b
	}
	return buf.Bytes()
}

func viewerHide(parent string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		if p, ok := t["path"].(string); ok && strings.HasPrefix(p, "compose.inline") {
			for _, k := range []string{"from", "to"} {
				if s, ok := t[k].(string); ok && s != "" {
					t[k] = mcp.Hidden
				}
			}
		}
		for k, val := range t {
			switch {
			case parent == "compose" && k == "inline", k == "webhookUrl", k == "discordUrl":
				if s, ok := val.(string); ok && s != "" {
					t[k] = mcp.Hidden
				}
			default:
				t[k] = viewerHide(k, val)
			}
		}
		return t
	case []any:
		for i := range t {
			t[i] = viewerHide(parent, t[i])
		}
	}
	return v
}

// readOnly says whether the request comes from a read-only identity.
func readOnly(r *http.Request) bool {
	id, ok := identityOf(r.Context())
	return ok && id.ReadOnly
}
