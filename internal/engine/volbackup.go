package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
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

// onVolume points the Docker command line at the server a service runs on,
// which is where its volumes are, with the helper image there. A volume's
// name alone never tells: another server may have one of the same name.
func (e *Engine) onVolume(ctx context.Context, serviceID, vol string) (context.Context, error) {
	x, ctx, err := e.atCLI(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	// Docker would create a missing one, empty.
	if err := runDocker(ctx, nil, io.Discard, "volume", "inspect", vol); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such volume") {
			return nil, fmt.Errorf("%w: %s", errNoVolume, vol)
		}
		return nil, err
	}
	return ctx, x.volumeHelper(ctx)
}

var errNoVolume = errors.New("the volume doesn't exist on the service's server")

// DumpVolume writes a tar.gz of a service's Docker volume to w.
func (e *Engine) DumpVolume(ctx context.Context, serviceID, vol string, w io.Writer) error {
	ctx, err := e.onVolume(ctx, serviceID, vol)
	if err != nil {
		return err
	}
	return runDocker(ctx, nil, w, "run", "--rm", "--network", "none", "-v", vol+":/v:ro", volumeHelperImage,
		"tar", "-C", "/v", "-czf", "-", ".")
}

// RestoreVolume replaces the contents of a service's Docker volume with the
// tar.gz in r. Nothing may be using the volume.
func (e *Engine) RestoreVolume(ctx context.Context, serviceID, vol string, r io.Reader) error {
	r, err := withFiles(r)
	if err != nil {
		return err
	}
	ctx, err = e.onVolume(ctx, serviceID, vol)
	if err != nil {
		return err
	}
	if err := volumeFree(ctx, vol); err != nil {
		return err
	}
	return runDocker(ctx, r, io.Discard, "run", "--rm", "-i", "--network", "none", "-v", vol+":/v", volumeHelperImage,
		"sh", "-c", "find /v -mindepth 1 -delete && tar -C /v -xzf -")
}

// withFiles looks for the first file in a tar.gz and returns the whole
// stream again. An archive without any must not empty a volume.
func withFiles(r io.Reader) (io.Reader, error) {
	var head bytes.Buffer
	gz, err := gzip.NewReader(io.TeeReader(r, &head))
	if err != nil {
		return nil, fmt.Errorf("read the backup: %w", err)
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("this backup holds no files; the volume was left as it is")
		}
		if err != nil {
			return nil, fmt.Errorf("read the backup: %w", err)
		}
		if path.Clean(h.Name) != "." {
			return io.MultiReader(&head, r), nil
		}
	}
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
