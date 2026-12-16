package engine

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"passify/internal/ops"
	"passify/internal/proxy"
	"passify/internal/spec"
	"passify/internal/store"
)

// Static sites are built like apps, but only the built files are kept:
// they go to <data>/sites/<service id>/<build>/root, and the proxy serves
// them. No container runs. Each build stays on disk, so a rollback only
// points the route at an earlier one.
const (
	// SitesMount is where the proxy container sees <data>/sites.
	SitesMount = "/srv/passify-sites"
	// SitePrefix marks a static site's build in live_image.
	SitePrefix = "site:"
	// keepSites is how many earlier builds stay for instant rollbacks.
	keepSites = 5
	// maxSiteBytes stops a runaway output directory filling the disk.
	maxSiteBytes = 2 << 30
)

// SiteMeta is what Passify knows about one build of a site.
type SiteMeta struct {
	SPA bool `json:"spa"` // Railpack detected a single-page app; serving follows static.spa only

	AssetsDir string `json:"assetsDir,omitempty"` // files with hashed names: cached for a year
	Framework string `json:"framework,omitempty"`
	Commit    string `json:"commit,omitempty"`
	Files     int    `json:"files"`
	Bytes     int64  `json:"bytes"`
	BuiltAt   string `json:"builtAt"`
}

func (e *Engine) sitesDir() string { return filepath.Join(e.cfg.DataDir, "sites") }

func (e *Engine) siteDir(serviceID, build string) string {
	return filepath.Join(e.sitesDir(), serviceID, build)
}

// SiteBuild is the build a static service serves, from its live image.
func SiteBuild(liveImage string) string {
	b, _ := strings.CutPrefix(liveImage, SitePrefix)
	if b == liveImage {
		return ""
	}
	return b
}

// SiteExists reports whether a build of a site is still on disk.
func (e *Engine) SiteExists(serviceID, liveImage string) bool {
	b := SiteBuild(liveImage)
	if b == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(e.siteDir(serviceID, b), "root"))
	return err == nil
}

// Site reads a build's metadata.
func (e *Engine) Site(serviceID, build string) (SiteMeta, error) {
	var m SiteMeta
	raw, err := os.ReadFile(filepath.Join(e.siteDir(serviceID, build), "site.json"))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(raw, &m)
}

func (e *Engine) deployStatic(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int) error {
	var build string
	if r := Reuse(ctx); r != "" {
		build = SiteBuild(r)
		if !e.SiteExists(s.ID, r) {
			return fmt.Errorf("build %s is no longer on the server; deploy instead", build)
		}
		rep.Logf("serving %s, built for an earlier revision", build)
	} else {
		rep.Step("Fetch source")
		dir, sha, err := e.fetchSource(ctx, rep, s, sp.Git)
		if err != nil {
			return err
		}
		rep.Step("Build site")
		build = fmt.Sprintf("r%d-%s", rev, sha[:12])
		staging := filepath.Join(e.sitesDir(), s.ID, "."+build+".tmp")
		_ = os.RemoveAll(staging)
		if err := os.MkdirAll(filepath.Join(staging, "root"), 0o755); err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		meta, err := e.buildSite(ctx, rep, s, sp, dir, build, filepath.Join(staging, "root"))
		if err != nil {
			return err
		}
		rep.Step("Publish files")
		meta.Commit, meta.BuiltAt = sha, time.Now().UTC().Format(time.RFC3339)
		meta.Files, meta.Bytes = countFiles(filepath.Join(staging, "root"))
		if meta.Files == 0 {
			return errors.New("the build produced no files; check the output directory")
		}
		if _, err := os.Stat(filepath.Join(staging, "root", "index.html")); err != nil {
			rep.Logf("warning: no index.html at the top of the output")
		}
		raw, _ := json.MarshalIndent(meta, "", "  ")
		if err := os.WriteFile(filepath.Join(staging, "site.json"), raw, 0o644); err != nil {
			return err
		}
		final := e.siteDir(s.ID, build)
		_ = os.RemoveAll(final)
		if err := os.Rename(staging, final); err != nil {
			return err
		}
		rep.Logf("%d files, %s", meta.Files, humanBytes(meta.Bytes))
		e.cleanSource(s, rep.OpID())
	}
	target, err := e.ServerID(ctx, sp.Server)
	if err != nil {
		return err
	}
	if target != "" {
		return e.deploySiteServer(ctx, rep, s, sp, rev, build, target)
	}
	rep.Step("Switch traffic")
	if err := e.st.MarkDeployed(ctx, s.ID, rev, SitePrefix+build); err != nil {
		return err
	}
	_ = e.st.SetOpImage(ctx, rep.OpID(), SitePrefix+build)
	prev := e.Placement(s.ID)
	e.setPlaced(s.ID, "") // the proxy serves the files itself again
	if err := e.SyncRoutesLogged(ctx, rep, s.ID); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	} else if n := len(sp.Domains); n > 0 {
		rep.Logf("serving %s on %d domain(s)", build, n)
	}
	if prev != "" {
		// It was served from another server: stop the file server there.
		if from, err := e.on(ctx, prev); err != nil {
			rep.Logf("the old server can't be reached (%v); its file server stays there until you remove it", err)
		} else {
			rep.Logf("removing the site from %s", serverLabel(from.serverName(ctx)))
			if err := from.removeOthers(ctx, rep, s.ID, "", 10); err != nil {
				rep.Logf("could not clean up the old server: %v", err)
			}
		}
		e.setLive(s.ID, "")
		_ = e.st.DeleteMeshAddr(ctx, s.ID)
	}
	e.pruneSites(rep, s.ID, build)
	e.pruneFiles(s.ID, rev)
	return nil
}

// SiteServerPort is where a site's own file server listens, on a server
// other than the main one.
const SiteServerPort = 80

// deploySiteServer serves a site from another server: its files, built
// here as always, go into a small Caddy image that runs there, and the
// main proxy forwards the site's domains to it over the mesh. The build
// also stays here, so a rollback or a move back is still instant.
func (e *Engine) deploySiteServer(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, rev int, build, target string) error {
	x, err := e.on(ctx, target)
	if err != nil {
		return err
	}
	rep.Step("Package site")
	image, err := e.siteImage(ctx, rep, s, sp, build)
	if err != nil {
		return err
	}
	rep.Logf("serving from server %s", sp.Server)
	app := siteServerSpec(sp, image)
	if err := x.deploy(WithReuse(ctx, image), rep, s, app, rev); err != nil {
		return err
	}
	// deploy recorded the image; the service serves the build.
	if err := e.st.MarkDeployed(ctx, s.ID, rev, SitePrefix+build); err != nil {
		return err
	}
	_ = e.st.SetOpImage(ctx, rep.OpID(), SitePrefix+build)
	e.pruneSites(rep, s.ID, build)
	return nil
}

// siteServerSpec is the app that serves a site on another server.
func siteServerSpec(sp *spec.Service, image string) *spec.Service {
	app := &spec.Service{Kind: spec.KindApp, Image: image, Server: sp.Server, Limits: sp.Limits,
		Health: &spec.Health{StableFor: 2}}
	for _, d := range sp.Domains {
		d.Port = SiteServerPort
		app.Domains = append(app.Domains, d)
	}
	return app
}

// siteImage packs a build of a site with a Caddy that serves it like the
// proxy does. Built once per build and site settings.
func (e *Engine) siteImage(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, build string) (string, error) {
	dir := e.siteDir(s.ID, build)
	s.Spec, s.LiveImage = sp, SitePrefix+build
	site := e.staticRoute(s)
	if site == nil {
		return "", fmt.Errorf("build %s is not on the server", build)
	}
	site.Root = "/srv/site"
	cfg, _ := json.MarshalIndent(proxy.SiteServerConfig(*site, SiteServerPort), "", "  ")
	sum := sha256.Sum256(append([]byte(e.cfg.CaddyImage+"\n"), cfg...))
	tag := fmt.Sprintf("%s:site-%s-%x", imageRepo(s), build, sum[:4])
	if e.imageExists(ctx, tag) {
		rep.Logf("using %s", tag)
		return tag, nil
	}
	if err := os.WriteFile(filepath.Join(dir, "server.json"), cfg, 0o644); err != nil {
		return "", err
	}
	work, err := os.MkdirTemp("", "passify-site-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	dockerfile := "FROM " + e.cfg.CaddyImage + "\n" +
		"COPY root /srv/site\n" +
		"COPY server.json /etc/caddy/passify.json\n" +
		`CMD ["caddy", "run", "--config", "/etc/caddy/passify.json"]` + "\n"
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		return "", err
	}
	args := []string{"build", "--progress", "plain", "-f", filepath.Join(work, "Dockerfile"), "-t", tag}
	lbls := labels(s, 0)
	for _, k := range sortedKeys(lbls) {
		args = append(args, "--label", k+"="+lbls[k])
	}
	w := rep.Writer()
	err = run(ctx, w, dir, []string{"DOCKER_BUILDKIT=1"}, "docker", append(args, dir)...)
	w.Flush()
	if err != nil {
		return "", fmt.Errorf("package the site: %w", err)
	}
	return tag, nil
}

// buildSite produces a site's files in out.
func (e *Engine) buildSite(ctx context.Context, rep *ops.Reporter, s store.Service, sp *spec.Service, dir, build, out string) (SiteMeta, error) {
	var meta SiteMeta
	st := sp.Static
	if st == nil {
		st = &spec.Static{}
	}
	b := sp.Build
	if b == nil {
		b = &spec.Build{Dockerfile: "Dockerfile", Context: "."}
	}
	appDir := filepath.Join(dir, filepath.FromSlash(b.Context))
	tag := imageRepo(s) + ":site-" + build
	removeImage := func() {
		_, _ = e.docker.ImageRemove(context.WithoutCancel(ctx), tag, client.ImageRemoveOptions{Force: true, PruneChildren: true})
	}
	lbls := labels(s, 0)

	if resolveBuilder(dir, b) == spec.BuilderDockerfile {
		if st.Output == "" {
			return meta, errors.New("set the output directory: the folder in the image that holds the built site")
		}
		if err := e.buildImage(ctx, rep, dir, tag, b, lbls); err != nil {
			return meta, err
		}
		defer removeImage()
		src := st.Output
		if !path.IsAbs(src) {
			src = path.Join(e.imageWorkDir(ctx, tag), src)
		}
		rep.Logf("copying %s out of the image", src)
		return meta, e.extractDir(ctx, tag, src, out)
	}

	if b.Builder == spec.BuilderNone {
		from := appDir
		if o := st.Output; o != "" && o != "." {
			from = filepath.Join(appDir, filepath.FromSlash(o))
		}
		rep.Logf("no build: publishing the files as they are")
		meta.SPA = st.SPA != nil && *st.SPA
		if err := copyTree(from, out); err != nil {
			return meta, err
		}
		dropStackFiles(out)
		return meta, nil
	}
	if (st.Output == "" || st.Output == ".") && plainFiles(appDir) {
		rep.Logf("plain files: nothing to build, publishing ./")
		meta.SPA = st.SPA != nil && *st.SPA
		if err := copyTree(appDir, out); err != nil {
			return meta, err
		}
		dropStackFiles(out)
		return meta, nil
	}
	if b.Builder == spec.BuilderAuto {
		rep.Logf("building with Railpack")
	}
	extra := map[string]string{}
	if st.Output != "" && !path.IsAbs(st.Output) {
		extra["RAILPACK_SPA_OUTPUT_DIR"] = st.Output
		extra["RAILPACK_STATIC_FILE_ROOT"] = st.Output
	}
	work := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".railpack")
	defer os.RemoveAll(work)
	env := buildEnv(sp, extra)
	info, err := e.railpackPrepare(ctx, rep, appDir, work, sp, env)
	if err != nil {
		return meta, err
	}
	src := info.StaticDir()
	if st.Output != "" {
		src = st.Output
		if !path.IsAbs(src) {
			src = path.Join("/app", src)
		}
	}
	if src == "" {
		return meta, errors.New("Railpack found no static site here: set the output directory (e.g. dist), or deploy this as an app")
	}
	meta.SPA = info.Metadata["staticIndexFallback"] == "true"
	if meta.SPA && st.SPA == nil {
		rep.Logf("looks like a single-page app: set static.spa to true to serve index.html for unknown paths (they get a 404 now)")
	}
	meta.AssetsDir = info.Metadata["staticAssetsDir"]
	meta.Framework = info.Metadata["staticFramework"]

	if info.OnlyFiles() {
		rel := strings.TrimPrefix(path.Clean(src), "/app")
		from := filepath.Join(appDir, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
		rep.Logf("plain files: nothing to build, publishing %s", "."+rel+"/")
		if err := copyTree(from, out); err != nil {
			return meta, err
		}
		if filepath.Clean(from) == filepath.Clean(appDir) {
			dropStackFiles(out)
		}
		return meta, nil
	}
	if err := e.railpackBuild(ctx, rep, appDir, work, tag, s.ID, env, env, lbls); err != nil {
		return meta, err
	}
	defer removeImage()
	rep.Logf("copying %s out of the image", src)
	return meta, e.extractDir(ctx, tag, src, out)
}

// buildManifests are files that mean a folder needs building before it
// can be served.
var buildManifests = []string{"package.json", "Dockerfile", "requirements.txt", "pyproject.toml", "go.mod",
	"Gemfile", "composer.json", "Cargo.toml", "deno.json", "deno.jsonc", "mix.exs", "pom.xml", "build.gradle", "Staticfile"}

// plainFiles reports a folder that is a finished site: an index.html at
// the top and nothing to build. It is published as is, without starting
// Railpack only to hear the same.
func plainFiles(dir string) bool {
	if fi, err := os.Stat(filepath.Join(dir, "index.html")); err != nil || fi.IsDir() {
		return false
	}
	for _, f := range buildManifests {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return false
		}
	}
	return true
}

// dropStackFiles removes Passify's own files from a site published from
// the top of its source: they describe the deploy, they aren't the site.
func dropStackFiles(root string) {
	for _, f := range []string{"passify.json", ".passifyignore"} {
		_ = os.Remove(filepath.Join(root, f))
	}
}

// extractDir copies a directory out of an image into dst.
func (e *Engine) extractDir(ctx context.Context, image, src, dst string) error {
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{Image: image, Entrypoint: []string{"/nonexistent"}, Labels: map[string]string{LabelManaged: "true"}},
	})
	if err != nil {
		return fmt.Errorf("open the built image: %w", err)
	}
	defer e.docker.ContainerRemove(context.WithoutCancel(ctx), res.ID, client.ContainerRemoveOptions{Force: true})
	cp, err := e.docker.CopyFromContainer(ctx, res.ID, client.CopyFromContainerOptions{SourcePath: src})
	if err != nil {
		return fmt.Errorf("%s is not in the built image: %w", src, err)
	}
	defer cp.Content.Close()
	return untarStrip(cp.Content, dst)
}

// untarStrip unpacks a docker cp archive (one top directory) into dst,
// dropping the top directory. Links are skipped: the proxy must never
// follow one out of the site.
func untarStrip(r io.Reader, dst string) error {
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		_, rest, ok := strings.Cut(name, "/")
		if !ok || rest == "" {
			continue // the top directory itself
		}
		if rest == ".." || strings.HasPrefix(rest, "../") || path.IsAbs(rest) {
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(rest))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > maxSiteBytes {
				return fmt.Errorf("the site is larger than %s", humanBytes(maxSiteBytes))
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}

// copyTree copies a checkout's files (not .git, not links) into dst.
func copyTree(src, dst string) error {
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		return fmt.Errorf("output directory %s not found", filepath.Base(src))
	}
	var total int64
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel == "." {
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type().IsRegular():
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if total += fi.Size(); total > maxSiteBytes {
				return fmt.Errorf("the site is larger than %s", humanBytes(maxSiteBytes))
			}
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, in); err != nil {
				out.Close()
				return err
			}
			return out.Close()
		}
		return nil
	})
}

func countFiles(dir string) (n int, size int64) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n++
				size += fi.Size()
			}
		}
		return nil
	})
	return n, size
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// SiteBuilds lists a site's builds on disk, newest first.
func (e *Engine) SiteBuilds(serviceID string) []string {
	entries, _ := os.ReadDir(filepath.Join(e.sitesDir(), serviceID))
	type b struct {
		name string
		mod  time.Time
	}
	var bs []b
	for _, en := range entries {
		if !en.IsDir() || strings.HasPrefix(en.Name(), ".") {
			continue
		}
		fi, err := en.Info()
		if err != nil {
			continue
		}
		bs = append(bs, b{en.Name(), fi.ModTime()})
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].mod.After(bs[j].mod) })
	out := make([]string, len(bs))
	for i, x := range bs {
		out[i] = x.name
	}
	return out
}

// pruneSites keeps the live build and the newest few others.
func (e *Engine) pruneSites(rep *ops.Reporter, serviceID, live string) {
	kept := 0
	for _, b := range e.SiteBuilds(serviceID) {
		if b == live {
			continue
		}
		if kept < keepSites {
			kept++
			continue
		}
		if err := os.RemoveAll(e.siteDir(serviceID, b)); err == nil && rep != nil {
			rep.Logf("removed old build %s", b)
		}
	}
}

// removeSites deletes every build of a site.
func (e *Engine) removeSites(serviceID string) {
	_ = os.RemoveAll(filepath.Join(e.sitesDir(), serviceID))
}

// staticRoute is how the proxy serves a static service's live build.
func (e *Engine) staticRoute(s store.Service) *proxy.StaticSite {
	build := SiteBuild(s.LiveImage)
	if build == "" {
		return nil
	}
	meta, _ := e.Site(s.ID, build)
	st := s.Spec.Static
	if st == nil {
		st = &spec.Static{}
	}
	return &proxy.StaticSite{
		Root: path.Join(SitesMount, s.ID, build, "root"),
		// Unknown paths get a 404 unless the spec asks for the
		// single-page-app fallback; what Railpack detected is only a hint,
		// since a 200 home page on every typo hides broken links.
		SPA:       st.SPA != nil && *st.SPA,
		AssetsDir: meta.AssetsDir,
		Headers:   st.Headers,
	}
}
