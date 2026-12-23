package engine

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/moby/moby/client"

	"passify/internal/mesh"
	"passify/internal/store"
)

// Every build leaves an image (passify/<project>-<env>-<name>:<sha>-r<rev>)
// and build cache behind. Left alone, they fill the disk. Cleanup keeps the
// image each service runs plus the newest few per service (for quick
// rollbacks), removes the rest and images of deleted services, then drops
// dangling images and build cache unused for a week.

// PruneReport says what a cleanup removed.
type PruneReport struct {
	ImagesRemoved  []string `json:"imagesRemoved"`
	SpaceReclaimed uint64   `json:"spaceReclaimed"`
	Errors         []string `json:"errors,omitempty"`
	// The registry that carries images to other servers.
	RegistryRemoved   int    `json:"registryRemoved"`
	RegistryReclaimed uint64 `json:"registryReclaimed"`
}

type builtImage struct {
	Tag     string
	Repo    string
	Created int64
	Size    int64
}

// imagesToRemove picks built images to delete: per repository, everything
// but the images in use and the keep newest; for repositories no service
// owns any more, everything but images in use.
func imagesToRemove(images []builtImage, inUse map[string]bool, owned map[string]bool, keep int) []builtImage {
	byRepo := map[string][]builtImage{}
	for _, im := range images {
		byRepo[im.Repo] = append(byRepo[im.Repo], im)
	}
	var out []builtImage
	for repo, ims := range byRepo {
		sort.Slice(ims, func(i, j int) bool {
			if ims[i].Created != ims[j].Created {
				return ims[i].Created > ims[j].Created
			}
			return ims[i].Tag > ims[j].Tag
		})
		n := keep
		if !owned[repo] {
			n = 0
		}
		// An image shipped to another server has a second name here, the
		// registry's: both stay or go, and count as one.
		used, kept := map[string]bool{}, map[string]bool{}
		for _, im := range ims {
			if inUse[im.Tag] {
				used[strings.TrimPrefix(im.Tag, mesh.Registry+"/")] = true
			}
		}
		for _, im := range ims {
			name := strings.TrimPrefix(im.Tag, mesh.Registry+"/")
			switch {
			case used[name], kept[name]:
			case len(kept) < n:
				kept[name] = true
			default:
				out = append(out, im)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tag < out[j].Tag })
	return out
}

// PruneImages removes old built images and unused build cache. keep is
// how many recent images to keep per service besides the running one.
func (e *Engine) PruneImages(ctx context.Context, keep int) (PruneReport, error) {
	rep := PruneReport{ImagesRemoved: []string{}}
	if e == e.main {
		for _, v := range e.allViews(ctx)[1:] {
			r, err := v.PruneImages(ctx, keep)
			if err != nil {
				rep.Errors = append(rep.Errors, v.serverName(ctx)+": "+err.Error())
				continue
			}
			rep.ImagesRemoved = append(rep.ImagesRemoved, r.ImagesRemoved...)
			rep.Errors = append(rep.Errors, r.Errors...)
			rep.SpaceReclaimed += r.SpaceReclaimed
		}
	}
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return rep, err
	}
	owned, inUse := map[string]bool{}, map[string]bool{}
	for _, s := range svcs {
		owned[imageRepo(s)] = true
		if s.LiveImage != "" {
			inUse[s.LiveImage] = true
		}
	}
	// Images of running or stopped containers stay too.
	ctrs, err := e.docker.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return rep, err
	}
	for _, c := range ctrs.Items {
		inUse[c.Image] = true
	}
	list, err := e.docker.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return rep, err
	}
	var built []builtImage
	for _, im := range list.Items {
		for _, tag := range im.RepoTags {
			i := strings.LastIndex(tag, ":")
			if i <= 0 || strings.Contains(tag[i:], "/") {
				continue
			}
			if repo := strings.TrimPrefix(tag[:i], mesh.Registry+"/"); strings.HasPrefix(repo, "passify/") {
				built = append(built, builtImage{Tag: tag, Repo: repo, Created: im.Created, Size: im.Size})
			}
		}
	}
	for _, im := range imagesToRemove(built, inUse, owned, keep) {
		res, err := e.docker.ImageRemove(ctx, im.Tag, client.ImageRemoveOptions{PruneChildren: true})
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", im.Tag, err))
			continue
		}
		rep.ImagesRemoved = append(rep.ImagesRemoved, im.Tag)
		for _, d := range res.Items {
			if d.Deleted != "" {
				rep.SpaceReclaimed += uint64(max(im.Size, 0))
				break
			}
		}
	}
	if pr, err := e.docker.ImagePrune(ctx, client.ImagePruneOptions{Filters: make(client.Filters).Add("dangling", "true")}); err != nil {
		rep.Errors = append(rep.Errors, "dangling images: "+err.Error())
	} else {
		rep.SpaceReclaimed += pr.Report.SpaceReclaimed
	}
	if br, err := e.docker.BuildCachePrune(ctx, client.BuildCachePruneOptions{Filters: make(client.Filters).Add("until", "168h")}); err != nil {
		rep.Errors = append(rep.Errors, "build cache: "+err.Error())
	} else {
		rep.SpaceReclaimed += br.Report.SpaceReclaimed
	}
	if e == e.main {
		n, freed, err := e.cleanRegistry(ctx)
		if err != nil {
			rep.Errors = append(rep.Errors, "registry: "+err.Error())
		}
		rep.RegistryRemoved, rep.RegistryReclaimed = n, freed
	}
	e.log.Info("image cleanup", "removed", len(rep.ImagesRemoved), "reclaimed", rep.SpaceReclaimed, "errors", len(rep.Errors))
	return rep, nil
}

// DockerRootDir is where Docker keeps images and volumes, for disk alerts.
func (e *Engine) DockerRootDir(ctx context.Context) string {
	res, err := e.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ""
	}
	return res.Info.DockerRootDir
}
