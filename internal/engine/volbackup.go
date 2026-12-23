package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/moby/moby/client"

	"passify/internal/spec"
	"passify/internal/store"
)

// Volume backups stream a gzipped tar of a named volume out of a throwaway
// container that mounts it read-only; restores stream one back in. A copy
// of a volume a running program writes to may catch it mid-write: databases
// are backed up with pg_dump instead, and restores need the service stopped.

const volumeHelperImage = "alpine:3"

// VolumeName is the Docker volume behind a service's named volume.
func VolumeName(serviceID, name string) string { return volumeName(serviceID, name) }

// ServiceVolumes maps the named volumes of a service that can be backed up
// to their Docker volumes: an app's named volumes, and every volume a
// compose stack made. Postgres services have none here: their databases
// are dumped instead, since a copy of a running server's files may not start.
func (e *Engine) ServiceVolumes(ctx context.Context, s store.Service) (map[string]string, error) {
	out := map[string]string{}
	if s.Spec == nil {
		return out, nil
	}
	switch s.Spec.Kind {
	case spec.KindDatabase:
		// SQL databases are dumped instead; Redis keeps its data volume.
		if s.Spec.Database == nil || s.Spec.Database.HasDatabases() {
			return out, nil
		}
		out["data"] = volumeName(s.ID, s.Spec.Database.DataVolume())
		if i := s.Spec.DataVolume(); i >= 0 {
			if v := dockerVolume(s.ID, s.Spec.Volumes[i]); v != "" {
				out["data"] = v
			}
		}
		return out, nil
	case spec.KindCompose:
		x, err := e.at(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		res, err := x.docker.VolumeList(ctx, client.VolumeListOptions{
			Filters: make(client.Filters).Add("label", "com.docker.compose.project="+composeProject(s)),
		})
		if err != nil {
			return nil, err
		}
		for _, v := range res.Items {
			name := v.Labels["com.docker.compose.volume"]
			if name == "" {
				name = v.Name
			}
			out[name] = v.Name
		}
		return out, nil
	}
	for _, v := range s.Spec.Volumes {
		if v.External != "" {
			out[v.External] = v.External
		} else if v.Name != "" {
			out[v.Name] = volumeName(s.ID, v.Name)
		}
	}
	return out, nil
}

func (e *Engine) volumeHelper(ctx context.Context) error {
	if e.imageExists(ctx, volumeHelperImage) {
		return nil
	}
	return e.pull(ctx, volumeHelperImage, io.Discard)
}

// DumpVolume writes a tar.gz of a Docker volume to w.
func (e *Engine) DumpVolume(ctx context.Context, vol string, w io.Writer) error {
	if id := e.volumeOwner(ctx, vol); id != "" {
		x, cctx, err := e.atCLI(ctx, id)
		if err != nil {
			return err
		}
		if x != e {
			return x.DumpVolume(cctx, vol, w)
		}
		ctx = cctx
	}
	if err := e.volumeHelper(ctx); err != nil {
		return err
	}
	return runDocker(ctx, nil, w, "run", "--rm", "--network", "none", "-v", vol+":/v:ro", volumeHelperImage,
		"tar", "-C", "/v", "-czf", "-", ".")
}

// RestoreVolume replaces the contents of a Docker volume with the tar.gz
// in r. Nothing may be using the volume.
func (e *Engine) RestoreVolume(ctx context.Context, vol string, r io.Reader) error {
	if id := e.volumeOwner(ctx, vol); id != "" {
		x, cctx, err := e.atCLI(ctx, id)
		if err != nil {
			return err
		}
		if x != e {
			return x.RestoreVolume(cctx, vol, r)
		}
		ctx = cctx
	}
	if err := volumeFree(ctx, vol); err != nil {
		return err
	}
	if err := e.volumeHelper(ctx); err != nil {
		return err
	}
	return runDocker(ctx, r, io.Discard, "run", "--rm", "-i", "--network", "none", "-v", vol+":/v", volumeHelperImage,
		"sh", "-c", "find /v -mindepth 1 -delete && tar -C /v -xzf -")
}

// volumeFree refuses when a running container uses the volume.
func volumeFree(ctx context.Context, vol string) error {
	var users strings.Builder
	if err := runDocker(ctx, nil, &users, "ps", "-q", "--filter", "volume="+vol); err != nil {
		return err
	}
	if strings.TrimSpace(users.String()) != "" {
		return errors.New("stop the service first: its containers still use the volume")
	}
	return nil
}

// volumeOwner is the service whose volume vol is, when that tells which
// server it is on: a Passify volume, or one of a compose stack placed on
// another server.
func (e *Engine) volumeOwner(ctx context.Context, vol string) string {
	if id := volumeService(vol); id != "" {
		return id
	}
	e.mu.Lock()
	var remote []string
	for id := range e.placed {
		remote = append(remote, id)
	}
	e.mu.Unlock()
	for _, id := range remote {
		s, err := e.st.Service(ctx, id)
		if err == nil && s.Kind == spec.KindCompose && strings.HasPrefix(vol, composeProject(s)+"_") {
			return id
		}
	}
	return ""
}

// volumeService is the service id in a Passify volume's name
// (pfy_<service id>_<name>), or "" for other volumes.
func volumeService(vol string) string {
	rest, ok := strings.CutPrefix(vol, "pfy_")
	if !ok {
		return ""
	}
	if i := strings.LastIndex(rest, "_"); i > 0 {
		return rest[:i]
	}
	return ""
}

func runDocker(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	defer dockerChanged()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = cliEnvOf(ctx)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("docker %s: %s", args[0], msg)
	}
	return nil
}
