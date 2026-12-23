package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"passify/internal/swapbin"
)

// Agents follow the main server's version: every report reply names it
// (VersionHeader), and when it is a release other than the agent's own,
// the agent downloads that passifyd from the main server, checks that it
// runs and reports the expected version, swaps it in (keeping .prev) and
// exits so systemd starts it. Only agents run by systemd update.

// VersionHeader carries the main server's version on report replies.
const VersionHeader = "X-Passify-Version"

// ShouldUpdate: the main server runs a release (x.y.z) other than ours.
func ShouldUpdate(ours, main string) bool {
	return main != "" && main != ours && isRelease(main)
}

func isRelease(v string) bool {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if _, err := strconv.Atoi(p); err != nil {
			return false
		}
	}
	return true
}

// executable and exit are the running binary and how it ends: variables,
// so a test can update a stand-in instead of itself.
var (
	executable = os.Executable
	exit       = os.Exit
)

// updateWait is how long to wait after so many failed attempts: a minute, for
// a main server that was just restarting, then twice as long each time, up to
// an hour.
func updateWait(tries int) time.Duration {
	if tries < 1 {
		return 0
	}
	return min(time.Minute<<min(tries-1, 6), time.Hour)
}

func (a *Agent) selfUpdate(ctx context.Context, version string) error {
	exe, err := executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", a.Server+"/api/v1/agent/binary?arch="+runtime.GOARCH+"&version="+version, nil)
	req.Header.Set("Authorization", "Bearer "+a.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(b)))
	}
	next := exe + ".new"
	f, err := os.OpenFile(next, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(res.Body, 512<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(next)
		return err
	}
	vctx, vcancel := context.WithTimeout(ctx, 15*time.Second)
	out, err := exec.CommandContext(vctx, next, "--version").Output()
	vcancel()
	if got := strings.TrimSpace(string(out)); err != nil || got != version {
		os.Remove(next)
		return fmt.Errorf("the downloaded binary says %q (%v), want %s", got, err, version)
	}
	if err := swapbin.Swap(exe, ""); err != nil {
		os.Remove(next)
		return err
	}
	a.Log.Info("updated; restarting", "from", a.Version, "to", version)
	go func() {
		time.Sleep(500 * time.Millisecond)
		exit(0)
	}()
	return nil
}
