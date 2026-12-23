package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/store"
)

// The registry that carries images to other servers keeps every image ever
// shipped. The daily cleanup forgets those that no service runs and no
// server keeps for a rollback, and frees their space.
//
// The registry is stopped meanwhile, and the work done by a second
// container on its volume: a running registry would go on believing in the
// layers that were removed, and a later push would skip them.

// registryCleanName is the container that cleans the registry's volume.
const registryCleanName = "passify-registry-clean"

// The arguments are the tags to forget, as paths. Forgetting a tag leaves
// its image without a name; garbage-collect removes such images and every
// layer nothing uses. Prints the size in KB before and after.
const registryCleanScript = `
cd /var/lib/registry || exit 1
size() { du -sk /var/lib/registry | cut -f1; }
echo "before $(size)"
for t; do rm -rf "docker/registry/v2/repositories/$t"; done
c=/etc/distribution/config.yml
[ -f $c ] || c=/etc/docker/registry/config.yml
registry garbage-collect --delete-untagged $c >/tmp/out 2>&1 || { tail -n 5 /tmp/out; exit 1; }
echo "after $(size)"
`

var registryHTTP = &http.Client{Timeout: 30 * time.Second}

// registryHas reports whether the registry can serve an image.
func registryHas(ctx context.Context, ref string) bool {
	repo, tag, ok := cutTag(strings.TrimPrefix(ref, mesh.Registry+"/"))
	if !ok {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://"+mesh.Registry+"/v2/"+repo+"/manifests/"+tag, nil)
	if err != nil {
		return false
	}
	for _, t := range []string{"application/vnd.oci.image.index.v1+json", "application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json", "application/vnd.docker.distribution.manifest.v2+json"} {
		req.Header.Add("Accept", t)
	}
	res, err := registryHTTP.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func cutTag(image string) (repo, tag string, ok bool) {
	i := strings.LastIndex(image, ":")
	if i <= 0 || strings.Contains(image[i:], "/") {
		return "", "", false
	}
	return image[:i], image[i+1:], true
}

// registryTags lists what the registry holds: repository → tags.
func registryTags(ctx context.Context) (map[string][]string, error) {
	get := func(path string, into any) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+mesh.Registry+path, nil)
		if err != nil {
			return 0, err
		}
		res, err := registryHTTP.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return res.StatusCode, fmt.Errorf("%s answered %s", path, res.Status)
		}
		return res.StatusCode, json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(into)
	}
	out := map[string][]string{}
	const page = 200
	for last := ""; ; {
		var cat struct {
			Repositories []string `json:"repositories"`
		}
		path := "/v2/_catalog?n=" + strconv.Itoa(page)
		if last != "" {
			path += "&last=" + last
		}
		if _, err := get(path, &cat); err != nil {
			return nil, err
		}
		for _, repo := range cat.Repositories {
			var list struct {
				Tags []string `json:"tags"`
			}
			code, err := get("/v2/"+repo+"/tags/list", &list)
			if err != nil && code != http.StatusNotFound { // 404: every tag is gone
				return nil, err
			}
			out[repo] = list.Tags
		}
		if len(cat.Repositories) < page {
			return out, nil
		}
		last = cat.Repositories[len(cat.Repositories)-1]
	}
}

// tagsToForget picks the registry's images that nothing in keep names, as
// paths under its repositories folder. Only images Passify built count.
func tagsToForget(have map[string][]string, keep map[string]bool) []string {
	var out []string
	for repo, tags := range have {
		if !strings.HasPrefix(repo, "passify/") {
			continue
		}
		for _, t := range tags {
			if !keep[repo+":"+t] {
				out = append(out, repo+"/_manifests/tags/"+t)
			}
		}
	}
	sort.Strings(out)
	return out
}

// cleanRegistry removes images from the registry that no service runs and
// no server has any more. Returns how many, and the bytes freed.
func (e *Engine) cleanRegistry(ctx context.Context) (int, uint64, error) {
	if _, err := e.docker.ContainerInspect(ctx, registryName, client.ContainerInspectOptions{}); err != nil {
		if cerrdefs.IsNotFound(err) {
			return 0, 0, nil // no image ever went to another server
		}
		return 0, 0, err
	}
	// Wait for images on their way, but never make a deploy queue behind
	// a cleanup that is itself still waiting.
	for deadline := time.Now().Add(10 * time.Minute); !e.shipMu.TryLock(); {
		if time.Now().After(deadline) {
			return 0, 0, errors.New("images were being sent to servers all the time; tried again tomorrow")
		}
		select {
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	defer e.shipMu.Unlock()
	if err := e.ensureRegistry(ctx); err != nil {
		return 0, 0, err
	}

	keep := map[string]bool{}
	add := func(image string) { keep[strings.TrimPrefix(image, mesh.Registry+"/")] = true }
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return 0, 0, err
	}
	for _, s := range svcs {
		add(s.LiveImage)
	}
	for _, x := range e.allViews(ctx) {
		imgs, err := x.docker.ImageList(ctx, client.ImageListOptions{})
		if err != nil {
			if x == e {
				return 0, 0, err
			}
			continue // it has what it keeps
		}
		for _, im := range imgs.Items {
			for _, t := range im.RepoTags {
				add(t)
			}
		}
	}
	have, err := registryTags(ctx)
	if err != nil {
		return 0, 0, err
	}
	forget := tagsToForget(have, keep)

	stop := 10
	if _, err := e.docker.ContainerStop(ctx, registryName, client.ContainerStopOptions{Timeout: &stop}); err != nil {
		return 0, 0, err
	}
	defer func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := e.ensureRegistry(bg); err != nil {
			e.log.Warn("start the registry after its cleanup", "err", err)
		}
	}()
	freed, err := e.sweepRegistry(ctx, forget)
	if err != nil {
		return 0, 0, err
	}
	return len(forget), freed, nil
}

// sweepRegistry runs the cleanup on the stopped registry's volume.
func (e *Engine) sweepRegistry(ctx context.Context, forget []string) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	reg, err := e.docker.ContainerInspect(ctx, registryName, client.ContainerInspectOptions{})
	if err != nil {
		return 0, err
	}
	c, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: registryCleanName,
		Config: &container.Config{Image: reg.Container.Image, Entrypoint: []string{"sh", "-c", registryCleanScript, "clean"}, Cmd: forget,
			Env:    []string{"OTEL_TRACES_EXPORTER=none"},
			Labels: map[string]string{LabelManaged: "true", LabelKind: "registry"}},
		HostConfig: &container.HostConfig{NetworkMode: "none",
			Mounts: []mountT{namedVolume("passify_registry", "/var/lib/registry")}, LogConfig: logConfig()},
	})
	if err != nil {
		return 0, err
	}
	defer func() {
		_, _ = e.docker.ContainerRemove(context.WithoutCancel(ctx), c.ID, client.ContainerRemoveOptions{Force: true})
	}()
	wait := e.docker.ContainerWait(ctx, c.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := e.docker.ContainerStart(ctx, c.ID, client.ContainerStartOptions{}); err != nil {
		return 0, err
	}
	var code int64
	select {
	case err := <-wait.Error:
		return 0, err
	case r := <-wait.Result:
		code = r.StatusCode
	}
	var out bytes.Buffer
	if rc, err := e.docker.ContainerLogs(ctx, c.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true}); err == nil {
		_, _ = stdcopy.StdCopy(&out, &out, rc)
		rc.Close()
	}
	if code != 0 {
		return 0, fmt.Errorf("cleanup failed: %s", lastLine(out.String()))
	}
	var before, after uint64
	for _, l := range strings.Split(out.String(), "\n") {
		_, _ = fmt.Sscanf(l, "before %d", &before)
		_, _ = fmt.Sscanf(l, "after %d", &after)
	}
	if after > before {
		return 0, nil
	}
	return (before - after) << 10, nil
}
