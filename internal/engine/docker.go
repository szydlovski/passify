package engine

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"strings"

	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

type mountT = mount.Mount

func namedVolume(name, target string) mount.Mount {
	return mount.Mount{Type: mount.TypeVolume, Source: name, Target: target}
}

func bindMount(src, target string, ro bool) mount.Mount {
	return mount.Mount{Type: mount.TypeBind, Source: src, Target: target, ReadOnly: ro}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func jsonMarshal(v any) ([]byte, error) { return json.MarshalIndent(v, "", "  ") }

// pull fetches an image, writing one line per layer status change.
func (e *Engine) pull(ctx context.Context, ref string, w io.Writer) error {
	opts := client.ImagePullOptions{}
	if rest, ok := strings.CutPrefix(ref, "ghcr.io/"); ok {
		owner, _, _ := strings.Cut(rest, "/")
		if tok := e.githubToken(ctx, owner); tok != "" {
			auth, _ := json.Marshal(map[string]string{"username": "x-access-token", "password": tok})
			opts.RegistryAuth = base64.URLEncoding.EncodeToString(auth)
		}
	}
	resp, err := e.docker.ImagePull(ctx, ref, opts)
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer resp.Close()
	last := map[string]string{}
	sc := bufio.NewScanner(resp)
	for sc.Scan() {
		var m struct {
			ID, Status, Error string
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Error != "" {
			return fmt.Errorf("pull %s: %s", ref, m.Error)
		}
		// Skip the per-byte "Downloading" noise; keep state transitions.
		if m.Status == "Downloading" || m.Status == "Extracting" || last[m.ID] == m.Status {
			continue
		}
		last[m.ID] = m.Status
		if m.ID != "" {
			fmt.Fprintf(w, "%s: %s\n", m.ID, m.Status)
		} else {
			fmt.Fprintln(w, m.Status)
		}
	}
	return sc.Err()
}

func (e *Engine) imageExists(ctx context.Context, ref string) bool {
	_, err := e.docker.ImageInspect(ctx, ref)
	return err == nil
}

// ImageExists reports whether the server still has an image.
func (e *Engine) ImageExists(ctx context.Context, ref string) bool { return e.imageExists(ctx, ref) }

// builtBy is the builder label of an image Passify built, or "".
func (e *Engine) builtBy(ctx context.Context, ref string) string {
	res, err := e.docker.ImageInspect(ctx, ref)
	if err != nil || res.Config == nil {
		return ""
	}
	return res.Config.Labels[LabelBuilder]
}

// imageWorkDir is an image's working directory ("/" when unset).
func (e *Engine) imageWorkDir(ctx context.Context, ref string) string {
	res, err := e.docker.ImageInspect(ctx, ref)
	if err != nil || res.Config == nil || res.Config.WorkingDir == "" {
		return "/"
	}
	return res.Config.WorkingDir
}
