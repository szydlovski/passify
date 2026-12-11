package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// Volume backups stream a gzipped tar of a named volume out of a throwaway
// container that mounts it read-only; restores stream one back in. A copy
// of a volume a running program writes to may catch it mid-write: databases
// are backed up with pg_dump instead, and restores need the service stopped.

const volumeHelperImage = "alpine:3"

// VolumeName is the Docker volume behind a service's named volume.
func VolumeName(serviceID, name string) string { return volumeName(serviceID, name) }

func (e *Engine) volumeHelper(ctx context.Context) error {
	if e.imageExists(ctx, volumeHelperImage) {
		return nil
	}
	return e.pull(ctx, volumeHelperImage, io.Discard)
}

// DumpVolume writes a tar.gz of the service's named volume to w.
func (e *Engine) DumpVolume(ctx context.Context, serviceID, name string, w io.Writer) error {
	if err := e.volumeHelper(ctx); err != nil {
		return err
	}
	vol := volumeName(serviceID, name)
	return runDocker(ctx, nil, w, "run", "--rm", "--network", "none", "-v", vol+":/v:ro", volumeHelperImage,
		"tar", "-C", "/v", "-czf", "-", ".")
}

// RestoreVolume replaces the contents of the service's named volume with
// the tar.gz in r. The service must be stopped.
func (e *Engine) RestoreVolume(ctx context.Context, serviceID, name string, r io.Reader) error {
	if live := e.Live(serviceID); live != "" {
		if c, err := e.serving(ctx, serviceID); err == nil && len(c) > 0 {
			return errors.New("stop the service first: its containers still use the volume")
		}
	}
	if err := e.volumeHelper(ctx); err != nil {
		return err
	}
	vol := volumeName(serviceID, name)
	return runDocker(ctx, r, io.Discard, "run", "--rm", "-i", "--network", "none", "-v", vol+":/v", volumeHelperImage,
		"sh", "-c", "find /v -mindepth 1 -delete && tar -C /v -xzf -")
}

func runDocker(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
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
