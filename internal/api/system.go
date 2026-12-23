package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"passify/internal/swapbin"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Passify updates itself by replacing its own binary and exiting; systemd
// starts the new one. If the new one keeps failing, the passify-rollback
// unit (installed by scripts/install.sh) puts the previous binary back.

const keyUpdate = "system.update"

// UpdateRecord is the last update, shown on the Server page.
type UpdateRecord struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	Actor   string    `json:"actor"`
	Source  string    `json:"source"` // "upload" or the URL
	SHA256  string    `json:"sha256"`
	State   string    `json:"state"` // restarting, done, rolled_back
	At      time.Time `json:"at"`
	DoneAt  time.Time `json:"doneAt,omitzero"`
	Message string    `json:"message,omitempty"`
}

type systemInfo struct {
	Version    string        `json:"version"`
	OS         string        `json:"os"`
	Arch       string        `json:"arch"`
	StartedAt  time.Time     `json:"startedAt"`
	Binary     string        `json:"binary"`
	Systemd    bool          `json:"systemd"` // started by systemd, so it can update itself
	CanUpdate  bool          `json:"canUpdate"`
	Why        string        `json:"why,omitempty"` // why it can't
	LastUpdate *UpdateRecord `json:"lastUpdate,omitempty"`
	// PanelDomain is the panel's own domain, routed by the proxy.
	PanelDomain string `json:"panelDomain,omitempty"`
	// PanelDomainBlocked says why a panel domain can't work here.
	PanelDomainBlocked string `json:"panelDomainBlocked,omitempty"`
}

func (s *Server) systemInfo(ctx context.Context) systemInfo {
	exe, _ := os.Executable()
	info := systemInfo{Version: s.version, OS: runtime.GOOS, Arch: runtime.GOARCH, StartedAt: s.started, Binary: exe,
		Systemd: os.Getenv("INVOCATION_ID") != ""}
	info.CanUpdate, info.Why = selfUpdatable()
	var rec UpdateRecord
	if raw, err := s.st.Setting(ctx, keyUpdate); err == nil && json.Unmarshal(raw, &rec) == nil && rec.To != "" {
		info.LastUpdate = &rec
	}
	info.PanelDomain = s.eng.PanelHost(ctx)
	if err := s.eng.PanelReachable(); err != nil {
		info.PanelDomainBlocked = err.Error()
	}
	return info
}

// setPanelDomain gives the panel a domain of its own (or removes it):
// PUT /api/v1/system/panel-domain {"host": "passify.example.com"}, "" removes.
func (s *Server) setPanelDomain(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Host string `json:"host"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	host := strings.ToLower(strings.TrimSpace(req.Host))
	if host != "" {
		if !hostRe.MatchString(host) {
			return errf(400, "invalid", "", "%q isn't a domain name", req.Host)
		}
		if o, ok := s.eng.PanelClash(r.Context(), host); ok {
			return errf(409, "domain_taken", "pick another name, or remove it from that service first",
				"%s is already routed to %s.%s.%s", host, o.Project, o.Environment, o.Name)
		}
	}
	if _, err := s.eng.SetPanelDomain(r.Context(), host); err != nil {
		return errf(400, "invalid", "", "%v", err)
	}
	s.log.Info("panel domain set", "host", host, "by", actor(r))
	s.notify("dns")
	writeJSON(w, 200, s.systemInfo(r.Context()))
	return nil
}

var hostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func (s *Server) getSystem(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, s.systemInfo(r.Context()))
	return nil
}

// FinishUpdate runs at boot: an update that was restarting is now done (or
// was rolled back, if this isn't the version it installed).
func (s *Server) FinishUpdate(ctx context.Context) {
	// This binary started, so whatever is installed now works: the
	// rollback unit must not swap it out on a later, unrelated failure.
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".pending")
		// Updates that were cut off while they arrived.
		left, _ := filepath.Glob(exe + ".new*")
		for _, f := range left {
			_ = os.Remove(f)
		}
	}
	s.noteVersion(ctx)
	raw, err := s.st.Setting(ctx, keyUpdate)
	if err != nil {
		return
	}
	var rec UpdateRecord
	if json.Unmarshal(raw, &rec) != nil || rec.State != "restarting" {
		return
	}
	rec.DoneAt = time.Now().UTC()
	if s.version == rec.To {
		rec.State, rec.Message = "done", "now running "+rec.To
	} else {
		rec.State, rec.Message = "rolled_back", fmt.Sprintf("%s didn't start; back on %s", rec.To, s.version)
	}
	b, _ := json.Marshal(rec)
	_ = s.st.SetSetting(ctx, keyUpdate, b)
	s.log.Info("update finished", "state", rec.State, "from", rec.From, "to", rec.To)
}

// updateRequest reads system.update's body: the binary itself (upload is
// the reader to install), or JSON naming a release or URL (req). No body at
// all, or {}, means the latest release: an empty upload would only fail
// later as "0 bytes".
func updateRequest(r *http.Request) (req *updateReq, upload io.Reader, err error) {
	br := bufio.NewReader(r.Body)
	_, peekErr := br.Peek(1)
	empty := peekErr == io.EOF
	if !empty && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return nil, br, nil
	}
	req = &updateReq{}
	if !empty {
		r.Body = io.NopCloser(br)
		if err := readJSON(r, req); err != nil {
			return nil, nil, err
		}
	}
	if req.Release == "" && req.URL == "" {
		req.Release = "latest"
	}
	return req, nil, nil
}

type updateReq struct{ URL, SHA256, Release string }

// update installs a new passifyd: the request body is the binary
// (application/octet-stream), or JSON {"release": "latest" | "x.y.z"} (from
// the release repository, checksum verified), or {"url", "sha256"}. A version
// older than the running one needs ?older=1.
func (s *Server) update(w http.ResponseWriter, r *http.Request) error {
	if ok, why := selfUpdatable(); !ok {
		return errf(409, "cannot_update", "", "%s", why)
	}
	if n := s.runner.Running(); n > 0 {
		return errf(409, "busy", "wait for running operations to finish", "%d %s still running", n, map[bool]string{true: "operation is", false: "operations are"}[n == 1])
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	src := "upload"
	req, body, err := updateRequest(r)
	if err != nil {
		return err
	}
	wantSum := ""
	if req != nil {
		if req.Release != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
			defer cancel()
			rc, url, sum, err := s.releaseSource(ctx, req.Release)
			if err != nil {
				return errf(502, "release", "", "%s", err)
			}
			defer rc.Close()
			body, src, wantSum = rc, url, sum
			goto write
		}
		if !strings.HasPrefix(req.URL, "https://") && !strings.HasPrefix(req.URL, "http://") {
			return errf(400, "invalid", "", "url must be http(s)")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		dl, _ := http.NewRequestWithContext(ctx, "GET", req.URL, nil)
		resp, err := http.DefaultClient.Do(dl)
		if err != nil {
			return errf(502, "download", "", "download: %s", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return errf(502, "download", "", "download: %s", resp.Status)
		}
		body, src, wantSum = resp.Body, req.URL, strings.ToLower(req.SHA256)
	}
write:
	rec, err := s.installBinary(r.Context(), exe, body, src, wantSum, actor(r), 30*time.Second, r.URL.Query().Get("older") == "1")
	if err != nil {
		return err
	}
	writeJSON(w, 202, rec)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(700 * time.Millisecond)
		os.Exit(0) // systemd (Restart=always) starts the new binary
	}()
	return nil
}

// installBinary writes a new passifyd from body next to exe, checks it
// (checksum when given, size, that it runs and names its version), swaps
// it in keeping the old one as .prev, and records the update. From then on
// no operation starts: the caller restarts. Operations that began while the
// file arrived get wait to finish; when they don't, nothing is installed.
// older allows a version from before the running one.
func (s *Server) installBinary(ctx context.Context, exe string, body io.Reader, src, wantSum, who string, wait time.Duration, older bool) (rec UpdateRecord, err error) {
	// Each its own file: another update may be arriving.
	f, err := os.CreateTemp(filepath.Dir(exe), filepath.Base(exe)+".new-*")
	if err != nil {
		return rec, err
	}
	next := f.Name()
	defer func() { _ = os.Remove(next) }() // it is gone when all went well
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, 512<<20))
	if err == nil {
		err = f.Chmod(0o755)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return rec, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if wantSum != "" && wantSum != sum {
		return rec, errf(400, "checksum", "", "sha256 is %s, expected %s", sum, wantSum)
	}
	if n < 1<<20 {
		return rec, errf(400, "invalid", "", "the file is %d bytes, too small to be a passifyd binary", n)
	}
	// The new binary must run and say which version it is.
	ver, err := swapbin.Version(ctx, next)
	if err != nil || ver == "" {
		return rec, errf(400, "invalid", "build it for linux/"+runtime.GOARCH, "the new binary doesn't run here: %v", err)
	}
	if !older {
		if err := s.refuseOlder(ctx, ver); err != nil {
			return rec, err
		}
	}

	s.installMu.Lock()
	defer s.installMu.Unlock()
	if s.installed != "" {
		return rec, errf(409, "restarting", "", "Passify is restarting for the update to %s", s.installed)
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := s.runner.Close(wctx); err != nil {
		return rec, errf(409, "busy", "wait for them to finish and update again", "not installed: %s, begun while the update arrived", err)
	}
	was, _ := s.st.Setting(ctx, keyUpdate)
	defer func() {
		if err != nil {
			s.runner.Reopen()
		}
	}()
	// Written down first: a version that can't be recorded isn't installed.
	rec = UpdateRecord{From: s.version, To: ver, Actor: who, Source: src, SHA256: sum, State: "restarting", At: time.Now().UTC()}
	b, _ := json.Marshal(rec)
	if err := s.st.SetSetting(ctx, keyUpdate, b); err != nil {
		return UpdateRecord{}, fmt.Errorf("not installed: %w", err)
	}
	// .pending marks the new binary as unproven until it boots (FinishUpdate
	// removes it). passify-rollback.service only restores .prev while it exists.
	if err = os.Rename(next, exe+".new"); err == nil {
		err = swapbin.Swap(exe, ver+"\n")
	}
	if err != nil {
		_ = os.Remove(exe + ".new")
		if len(was) == 0 {
			was = []byte("{}")
		}
		_ = s.st.SetSetting(context.WithoutCancel(ctx), keyUpdate, was)
		return UpdateRecord{}, err
	}
	s.installed = ver
	s.log.Info("update installed, restarting", "from", s.version, "to", ver, "by", rec.Actor)
	return rec, nil
}

// selfUpdatable says whether passifyd can replace itself here: Linux, and
// systemd to start the new binary. A variable, so tests can pretend.
var selfUpdatable = func() (bool, string) {
	switch {
	case runtime.GOOS != "linux":
		return false, "self-update runs on Linux servers; rebuild and restart passifyd here"
	case os.Getenv("INVOCATION_ID") == "":
		return false, "passifyd isn't running under systemd, so nothing would start the new version"
	}
	return true, ""
}
