package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Panel sign-in. People sign in with the panel password or the API token and
// get a signed session cookie; agents keep sending the token as a Bearer.
// An identity provider (Pipeville ID) comes later as a third way in; this
// stays as the way in when the provider itself is down.

const (
	sessionCookie = "passify_session"
	sessionTTL    = 30 * 24 * time.Hour
)

type limiter struct {
	mu    sync.Mutex
	fails map[string]*failState
}

type failState struct {
	n     int
	until time.Time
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

func (l *limiter) record(ip string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ok {
		delete(l.fails, ip)
		return
	}
	f := l.fails[ip]
	if f == nil {
		f = &failState{}
		l.fails[ip] = f
	}
	f.n++
	// Free tries for typos, then a growing pause up to a minute.
	if f.n >= 5 {
		d := time.Duration(1<<min(f.n-5, 6)) * time.Second
		f.until = time.Now().Add(d)
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// sessionKey derives the cookie signing key from the API token, so rotating
// the token signs everyone out.
func (s *Server) sessionKey() []byte {
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte("passify session v1"))
	return m.Sum(nil)
}

func (s *Server) signSession(exp time.Time) string {
	v := strconv.FormatInt(exp.Unix(), 10)
	m := hmac.New(sha256.New, s.sessionKey())
	m.Write([]byte(v))
	return v + "." + hex.EncodeToString(m.Sum(nil))
}

func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	v, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(v, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	m := hmac.New(sha256.New, s.sessionKey())
	m.Write([]byte(v))
	return hmac.Equal([]byte(hex.EncodeToString(m.Sum(nil))), []byte(sig))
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

func (s *Server) checkSecret(got string) (string, bool) {
	if got == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1 {
		return "token", true
	}
	if s.password != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.password)) == 1 {
		return "password", true
	}
	return "", false
}

func (s *Server) methods() []string {
	if s.password != "" {
		return []string{"password", "token"}
	}
	return []string{"token"}
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, map[string]any{"signedIn": s.validSession(r) || s.bearerOK(r), "methods": s.methods()})
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	ip := clientIP(r)
	if d := s.limit.wait(ip); d > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(d.Seconds())+1))
		return errf(429, "too_many_attempts", "", "too many wrong attempts; try again in %d s", int(d.Seconds())+1)
	}
	var req struct {
		Secret string `json:"secret"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	method, ok := s.checkSecret(strings.TrimSpace(req.Secret))
	s.limit.record(ip, ok)
	if !ok {
		hint := "the API token is in data/api-token"
		if s.password != "" {
			hint = "use the panel password, or the API token from data/api-token"
		}
		return errf(401, "wrong_secret", hint, "that password or token is not right")
	}
	exp := time.Now().Add(sessionTTL)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: s.signSession(exp), Path: "/", Expires: exp,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	s.log.Info("panel sign-in", "method", method, "ip", ip)
	writeJSON(w, 200, map[string]any{"signedIn": true})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(204)
	return nil
}

func (s *Server) bearerOK(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

// spa serves the built panel and falls back to index.html so client-side
// routes like /p/acme load on refresh. Hashed assets are cached for good.
func spa(panel fs.FS) http.Handler {
	files := http.FileServerFS(panel)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if st, err := fs.Stat(panel, p); p == "" || err != nil || st.IsDir() {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, panel, "index.html")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
