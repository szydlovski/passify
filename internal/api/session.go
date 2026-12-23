package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"passify/internal/store"
)

// Panel sign-in. People sign in with the API token or an OpenID Connect
// provider (Pipeville ID, see oidc.go) and get a session cookie backed by a
// row in the database, so it can be revoked; agents keep sending the token
// as a Bearer. The token stays the way in when the provider itself is down.

const (
	sessionCookie = "passify_session"
	sessionTTL    = 30 * 24 * time.Hour
	// oidcSessionTTL: a provider session carries the role its groups gave
	// at sign-in, so it is asked again daily. Signing in again is one
	// redirect while the provider's own session lasts.
	oidcSessionTTL = 12 * time.Hour
)

type limiter struct {
	mu    sync.Mutex
	fails map[string]*failState
}

type failState struct {
	n     int
	until time.Time
	last  time.Time
}

// wait says how long an address must wait before its next attempt.
func (l *limiter) wait(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.fails[ip]; f != nil {
		return time.Until(f.until)
	}
	return 0
}

// take is wait for an attempt that starts now: it counts as failed until
// record says otherwise, so many at once don't slip through together.
func (l *limiter) take(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.fails[key]; f != nil {
		if d := time.Until(f.until); d > 0 {
			return d
		}
	}
	l.note(key, false)
	return 0
}

func (l *limiter) record(ip string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.note(ip, ok)
}

func (l *limiter) note(ip string, ok bool) {
	if ok {
		delete(l.fails, ip)
		return
	}
	now := time.Now()
	if len(l.fails) > 10000 {
		// Someone is spraying addresses: forget the quiet ones.
		for k, f := range l.fails {
			if now.Sub(f.last) > 15*time.Minute {
				delete(l.fails, k)
			}
		}
	}
	f := l.fails[ip]
	if f == nil {
		f = &failState{}
		l.fails[ip] = f
	}
	f.n++
	f.last = now
	// Free tries for typos, then a growing pause up to a minute.
	if f.n >= 5 {
		d := time.Duration(1<<min(f.n-5, 6)) * time.Second
		f.until = now.Add(d)
	}
}

// ---------- who is connecting ----------

// Requests reach passifyd straight from a browser (SSH tunnel, LAN) or
// through Passify's own proxy (Caddy, and cloudflared behind it). Only those
// proxies, loopback and PASSIFY_TRUSTED_PROXIES may say who the client is
// (X-Forwarded-For) or that it used HTTPS (X-Forwarded-Proto); from anyone
// else those headers are ignored.

func peerAddr(r *http.Request) (netip.Addr, string) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, host
	}
	return ip.Unmap(), ip.Unmap().String()
}

// trusted reports whether a peer may set X-Forwarded-* headers.
func (s *Server) trusted(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	return s.trustProxy != nil && s.trustProxy(ip)
}

// clientIP is the address of whoever is on the other end: the peer, or,
// when the peer is a trusted proxy, the nearest untrusted address in
// X-Forwarded-For (read right to left, since each proxy appends).
func (s *Server) clientIP(r *http.Request) string {
	ip, raw := peerAddr(r)
	if !s.trusted(ip) {
		return raw
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hops = append(hops, h)
			}
		}
	}
	client := raw
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(hops[i])
		if err != nil {
			break // garbage: stop at the last address we could vouch for
		}
		client = hop.Unmap().String()
		if !s.trusted(hop.Unmap()) {
			break
		}
	}
	return client
}

// isHTTPS reports whether the browser's connection used TLS: directly, or
// as a trusted proxy says.
func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	ip, _ := peerAddr(r)
	return s.trusted(ip) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// ---------- sessions ----------

// sessionStore keeps panel sessions (store.Store in the daemon).
type sessionStore interface {
	CreateSession(ctx context.Context, secretHash string, se store.Session) (store.Session, error)
	SessionByHash(ctx context.Context, secretHash string, now time.Time) (store.Session, error)
	SessionByID(ctx context.Context, id string, now time.Time) (store.Session, error)
	TouchSession(ctx context.Context, id string, at time.Time) error
	Sessions(ctx context.Context, now time.Time) ([]store.Session, error)
	DeleteSession(ctx context.Context, id string) error
	DeleteSessions(ctx context.Context, keepID string) (int, error)
	DeleteSessionsByMethod(ctx context.Context, method string) (int, error)
}

// sessionKey derives a signing key from the API token for short-lived
// signed values (the OIDC flow cookie).
func (s *Server) sessionKey() []byte {
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte("passify session v1"))
	return m.Sum(nil)
}

// tokenFP fingerprints the API token, so sessions made under an older
// token stop working when it is rotated.
func (s *Server) tokenFP() string {
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte("passify session fingerprint"))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

func hashSecret(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

// current returns the session a request's cookie belongs to.
func (s *Server) current(r *http.Request) (store.Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || s.sessions == nil || !strings.HasPrefix(c.Value, "pfs_") {
		return store.Session{}, false
	}
	now := time.Now()
	se, err := s.sessions.SessionByHash(r.Context(), hashSecret(c.Value), now)
	if err != nil || !s.live(se, now) {
		return store.Session{}, false
	}
	if now.Sub(se.LastSeen) > 5*time.Minute {
		_ = s.sessions.TouchSession(r.Context(), se.ID, now)
	}
	return se, true
}

// live reports whether an unexpired session still counts.
func (s *Server) live(se store.Session, now time.Time) bool {
	if subtle.ConstantTimeCompare([]byte(se.TokenFP), []byte(s.tokenFP())) != 1 {
		return false
	}
	return se.Method != "oidc" || now.Sub(se.CreatedAt) <= oidcSessionTTL // made before this limit, or simply old
}

// signer names the panel sign-in behind a request, for sign-ins on other
// hosts that end with it: a session, or the token an agent sent.
func (s *Server) signer(r *http.Request) (string, bool) {
	id, ok := s.identify(r, false)
	if !ok {
		return "", false
	}
	switch {
	case id.Kind == "session":
		se, ok := s.current(r)
		return "session." + se.ID, ok
	case id.Kind == "token" && id.ReadOnly:
		if t := s.viewerToken(r.Context()); t != nil {
			return "viewer." + t.Hash, true
		}
	case id.Kind == "token":
		return "token." + s.tokenFP(), true
	}
	return "", false
}

// stillSigned reports whether a signer's panel sign-in still counts.
func (s *Server) stillSigned(ctx context.Context, signer string) bool {
	kind, ref, _ := strings.Cut(signer, ".")
	switch kind {
	case "session":
		if s.sessions == nil {
			return false
		}
		now := time.Now()
		se, err := s.sessions.SessionByID(ctx, ref, now)
		return err == nil && s.live(se, now)
	case "viewer":
		t := s.viewerToken(ctx)
		return t != nil && t.Hash == ref
	case "token":
		return ref == s.tokenFP()
	}
	return false
}

// guessKey is who wrong passwords count for: an address, or the /64
// network of an IPv6 one, which a single customer usually has whole.
func guessKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, _ := a.WithZone("").Prefix(64)
	return p.String()
}

// session returns who a valid session cookie belongs to.
func (s *Server) session(r *http.Request) (string, bool) {
	se, ok := s.current(r)
	return se.Who, ok
}

// setSession signs the browser in for sessionTTL. who is a label for
// people (the provider's email, or the method), never trusted for more.
func (s *Server) setSession(w http.ResponseWriter, r *http.Request, method, who, role string) error {
	if s.sessions == nil {
		return errors.New("sessions are not available")
	}
	secret := "pfs_" + randomString(32)
	now := time.Now()
	ua := r.UserAgent()
	if len(ua) > 200 {
		ua = ua[:200]
	}
	ttl := sessionTTL
	if method == "oidc" {
		ttl = oidcSessionTTL
	}
	se := store.Session{Who: who, Method: method, Role: role, IP: s.clientIP(r), UserAgent: ua, TokenFP: s.tokenFP(),
		CreatedAt: now, LastSeen: now, ExpiresAt: now.Add(ttl)}
	if _, err := s.sessions.CreateSession(r.Context(), hashSecret(secret), se); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: secret, Path: "/", Expires: se.ExpiresAt,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.isHTTPS(r),
	})
	return nil
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// sameOrigin refuses cookie-authenticated requests sent by another site.
// SameSite=Strict already stops browsers from sending the cookie; this is
// the second lock.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

// checkSecret says how a typed secret signs in: "token" (the API token,
// admin) or viewerMethod (the read-only token).
func (s *Server) checkSecret(ctx context.Context, got string) (string, bool) {
	if got == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1 {
		return "token", true
	}
	if s.isViewerToken(ctx, got) {
		return viewerMethod, true
	}
	return "", false
}

func (s *Server) methods() []string { return []string{"token"} }

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) error {
	id, ok := s.identify(r, r.Context().Value(internalKey{}) != nil)
	out := map[string]any{"signedIn": ok, "methods": s.methods()}
	if ok {
		out["user"] = id.Who
		out["role"] = roleOf(id.ReadOnly)
	}
	if c, err := s.oidcConfig(r.Context()); err == nil && c != nil {
		out["provider"] = map[string]string{"name": c.Name, "issuer": c.Issuer}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	ip := s.clientIP(r)
	guess := guessKey(ip)
	if d := s.limit.wait(guess); d > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(d.Seconds())+1))
		return errf(429, "too_many_attempts", "", "too many failed sign-in attempts: try again in %d seconds", int(d.Seconds())+1)
	}
	var req struct {
		Secret string `json:"secret"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	method, ok := s.checkSecret(r.Context(), strings.TrimSpace(req.Secret))
	s.limit.record(guess, ok)
	if !ok {
		return errf(401, "wrong_secret", "the API token is in data/api-token on the server; a read-only token comes from Settings → Access", "wrong token")
	}
	who, role := "token", store.RoleAdmin
	if method == viewerMethod {
		who, role = viewerTokenWho, store.RoleViewer
	}
	if err := s.setSession(w, r, method, who, role); err != nil {
		return err
	}
	s.log.Info("panel sign-in", "method", method, "role", role, "ip", ip)
	writeJSON(w, 200, map[string]any{"signedIn": true, "role": role})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if se, ok := s.current(r); ok && sameOrigin(r) {
		_ = s.sessions.DeleteSession(r.Context(), se.ID)
	}
	clearSessionCookie(w)
	w.WriteHeader(204)
	return nil
}

type sessionView struct {
	store.Session
	Current bool `json:"current"`
}

// listSessions shows every signed-in browser:
// GET /api/v1/auth/sessions
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	cur, _ := s.current(r)
	all, err := s.sessions.Sessions(r.Context(), time.Now())
	if err != nil {
		return err
	}
	fp := s.tokenFP()
	out := []sessionView{}
	for _, se := range all {
		if se.TokenFP != fp {
			continue // made under an older API token: already dead
		}
		out = append(out, sessionView{Session: se, Current: se.ID == cur.ID})
	}
	writeJSON(w, 200, out)
	return nil
}

// revokeSession signs one browser out: DELETE /api/v1/auth/sessions/{id}
func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	if err := s.sessions.DeleteSession(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	s.log.Info("panel session revoked", "session", r.PathValue("id"), "by", actor(r), "ip", s.clientIP(r))
	w.WriteHeader(204)
	return nil
}

// revokeSessions signs out every browser:
// POST /api/v1/auth/sessions/revoke {"keepCurrent": true}
func (s *Server) revokeSessions(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		KeepCurrent bool `json:"keepCurrent"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &req); err != nil {
			return err
		}
	}
	keep := ""
	if cur, ok := s.current(r); ok && req.KeepCurrent {
		keep = cur.ID
	}
	n, err := s.sessions.DeleteSessions(r.Context(), keep)
	if err != nil {
		return err
	}
	if keep == "" {
		clearSessionCookie(w)
	}
	s.log.Info("panel sessions revoked", "count", n, "keptCurrent", keep != "", "by", actor(r), "ip", s.clientIP(r))
	writeJSON(w, 200, map[string]any{"revoked": n})
	return nil
}

// spa serves the built panel and falls back to index.html so client-side
// routes like /p/acme load on refresh. Hashed assets are cached for good.
func spa(panel fs.FS, index http.HandlerFunc) http.Handler {
	files := http.FileServerFS(panel)
	var packed packedFiles
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if st, err := fs.Stat(panel, p); p == "" || err != nil || st.IsDir() {
			// A tab from before an update may ask for a script this version
			// doesn't have. The page itself would be a confusing answer.
			if strings.HasPrefix(p, "assets/") {
				http.NotFound(w, r)
				return
			}
			index(w, r)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case p == "sw.js" || p == "manifest.json" || p == "favicon.svg" || strings.HasSuffix(p, ".png"):
			// A new version of the panel (or its icon) must reach browsers
			// and installed apps.
			w.Header().Set("Cache-Control", "no-cache")
		}
		if kind := packable[path.Ext(p)]; kind != "" && strings.HasPrefix(p, "assets/") {
			w.Header().Set("Vary", "Accept-Encoding")
			if small := packed.of(panel, p); small != nil && r.Header.Get("Range") == "" && takesGzip(r) {
				w.Header().Set("Content-Type", kind)
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(small)))
				if r.Method != http.MethodHead {
					_, _ = w.Write(small)
				}
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

// endProviderSessions signs out everyone who signed in with the identity
// provider: their roles came from groups that may no longer apply.
func (s *Server) endProviderSessions(ctx context.Context, why string) {
	if s.sessions == nil {
		return
	}
	if n, err := s.sessions.DeleteSessionsByMethod(ctx, "oidc"); err != nil {
		s.log.Warn("sign out provider sessions", "err", err)
	} else if n > 0 {
		s.log.Info("signed out provider sessions", "count", n, "why", why)
	}
}
