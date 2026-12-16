package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"passify/internal/spec"
)

// Reading what Dokploy runs on this server: Swarm services (apps and
// databases) and compose projects, on one overlay network, with Traefik in
// front (traefik.go). Everything comes from Docker and the files under
// /etc/dokploy, so it describes what runs, not what Dokploy's own database
// says. Taking the services over is in takeover.go.

const (
	dokployNetwork    = "dokploy-network"
	dokployDir        = "/etc/dokploy"
	composeProjLabel  = "com.docker.compose.project"
	composeFilesLabel = "com.docker.compose.project.config_files"
)

// DokployItem is one thing Dokploy runs here.
type DokployItem struct {
	// Name is Dokploy's name for it: the Swarm service or compose project,
	// which is also its host name on Dokploy's network.
	Name string `json:"name"`
	Kind string `json:"kind"` // app, database, compose
	// Suggested is a service name for it here.
	Suggested string   `json:"suggested"`
	Image     string   `json:"image,omitempty"`
	Running   bool     `json:"running"` // under Dokploy
	Domains   []string `json:"domains,omitempty"`
	Volumes   []string `json:"volumes,omitempty"`
	Databases []string `json:"databases,omitempty"`
	// Restart says the old program stops before the new one starts, since
	// both write to the same volume.
	Restart bool `json:"restart,omitempty"`
	// State: dokploy (not imported), imported, passify (taken over).
	State     string `json:"state"`
	ServiceID string `json:"serviceId,omitempty"`
	Service   string `json:"service,omitempty"` // project.environment.name
	// Warnings are for a person to read before taking it over; Blocked says
	// why it can't be imported at all.
	Warnings []string `json:"warnings,omitempty"`
	Blocked  string   `json:"blocked,omitempty"`
}

func (it *DokployItem) warn(f string, a ...any) {
	if w := fmt.Sprintf(f, a...); !slices.Contains(it.Warnings, w) {
		it.Warnings = append(it.Warnings, w)
	}
}

// dokploySource is what one scan read.
type dokploySource struct {
	services   []swarm.Service
	containers []container.Summary // running ones
	// file reads a file under /etc/dokploy; os.ErrNotExist when it isn't there.
	file func(path string) ([]byte, error)
	// owners returns database → owner of a running Postgres (nil: unknown).
	owners func(ctr, admin, db string) map[string]string
}

var errNoDokploy = errors.New("no Dokploy on this server: Docker isn't a Swarm manager with a " + dokployNetwork + " network")

func (e *Engine) dokploySource(ctx context.Context) (*dokploySource, error) {
	net, err := e.docker.NetworkInspect(ctx, dokployNetwork, client.NetworkInspectOptions{})
	if err != nil {
		return nil, errNoDokploy
	}
	res, err := e.docker.ServiceList(ctx, client.ServiceListOptions{})
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", errNoDokploy, err)
	}
	src := &dokploySource{}
	for _, s := range res.Items {
		onNet := slices.ContainsFunc(s.Spec.TaskTemplate.Networks, func(n swarm.NetworkAttachmentConfig) bool {
			return n.Target == net.Network.ID || n.Target == dokployNetwork
		})
		if onNet && s.Spec.Name != "dokploy" && !strings.HasPrefix(s.Spec.Name, "dokploy-") && s.Spec.TaskTemplate.ContainerSpec != nil {
			src.services = append(src.services, s)
		}
	}
	list, err := e.docker.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return nil, err
	}
	src.containers = list.Items
	src.file = func(p string) ([]byte, error) { return e.dokployFile(ctx, src, p) }
	src.owners = func(ctr, admin, db string) map[string]string {
		var out bytes.Buffer
		if err := dockerExec(ctx, ctr, map[string]string{"PFY_U": admin, "PFY_D": db}, nil, &out,
			`exec psql -U "$PFY_U" -d "$PFY_D" -AtF ' ' -c "select datname, pg_get_userbyid(datdba) from pg_database where not datistemplate and datname <> 'postgres'"`); err != nil {
			return nil
		}
		m := map[string]string{}
		for _, l := range strings.Split(out.String(), "\n") {
			if n, o, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
				m[n] = o
			}
		}
		return m
	}
	return src, nil
}

// dokployFile reads a file under /etc/dokploy: directly, or, when passifyd
// runs in a container of its own, out of Dokploy's, which mounts it.
func (e *Engine) dokployFile(ctx context.Context, src *dokploySource, p string) ([]byte, error) {
	if path.Clean(p) != p || !strings.HasPrefix(p, dokployDir+"/") {
		return nil, fmt.Errorf("%s is not one of Dokploy's files", p)
	}
	if b, err := os.ReadFile(p); err == nil {
		return b, nil
	}
	ctr := src.running("dokploy")
	if ctr == "" {
		if _, err := os.Stat(dokployDir); err == nil {
			return nil, fmt.Errorf("%s: %w", p, os.ErrNotExist)
		}
		return nil, fmt.Errorf("can't read %s: start Dokploy, its files are read through it", p)
	}
	res, err := e.docker.CopyFromContainer(ctx, ctr, client.CopyFromContainerOptions{SourcePath: p})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, os.ErrNotExist)
	}
	defer res.Content.Close()
	tr := tar.NewReader(res.Content)
	h, err := tr.Next()
	if err != nil {
		return nil, err
	}
	if h.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return io.ReadAll(io.LimitReader(tr, 4<<20))
}

// running is the id of a container of a Swarm service, "" for none. Ours
// carry Swarm's label too.
func (src *dokploySource) running(service string) string {
	for _, c := range src.containers {
		if c.Labels[LabelSwarmService] == service && c.Labels[LabelManaged] == "" {
			return c.ID
		}
	}
	return ""
}

func (src *dokploySource) service(name string) *swarm.Service {
	for i := range src.services {
		if src.services[i].Spec.Name == name {
			return &src.services[i]
		}
	}
	return nil
}

// stack is the running containers of a compose project Dokploy started.
func (src *dokploySource) stack(project string) []container.Summary {
	var out []container.Summary
	for _, c := range src.containers {
		if c.Labels[composeProjLabel] == project && strings.HasPrefix(c.Labels[composeFilesLabel], dokployDir+"/compose/") {
			out = append(out, c)
		}
	}
	return out
}

// names lists everything of Dokploy's: Swarm services, then stacks.
func (src *dokploySource) names() []string {
	var out, stacks []string
	for _, s := range src.services {
		out = append(out, s.Spec.Name)
	}
	for _, c := range src.containers {
		if p := c.Labels[composeProjLabel]; p != "" && !slices.Contains(stacks, p) && len(src.stack(p)) > 0 {
			stacks = append(stacks, p)
		}
	}
	slices.Sort(out)
	slices.Sort(stacks)
	return append(out, stacks...)
}

var dokploySuffix = regexp.MustCompile(`-[a-z0-9]{6}$`)

func suggestName(name string) string {
	return slug(dokploySuffix.ReplaceAllString(strings.ToLower(name), ""))
}

// describe reads one item and the spec it gets in Passify. The spec holds
// its variables' values; nothing else it returns does.
func (src *dokploySource) describe(name string) (DokployItem, *spec.Service, error) {
	if s := src.service(name); s != nil {
		it, sp := src.describeService(s)
		return it, sp, nil
	}
	if cs := src.stack(name); len(cs) > 0 {
		it, sp := src.describeStack(name, cs)
		return it, sp, nil
	}
	return DokployItem{}, nil, fmt.Errorf("Dokploy runs nothing called %s here", name)
}

func (src *dokploySource) describeService(s *swarm.Service) (DokployItem, *spec.Service) {
	cs, name := s.Spec.TaskTemplate.ContainerSpec, s.Spec.Name
	image, _, _ := strings.Cut(cs.Image, "@")
	it := DokployItem{Name: name, Kind: "app", Suggested: suggestName(name), Image: image, Running: src.running(name) != ""}
	sp := &spec.Service{Kind: spec.KindApp, Image: image, Env: map[string]string{}, Command: cs.Args,
		Aliases: []string{name}, Networks: []string{dokployNetwork}}
	for _, kv := range cs.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			sp.Env[k] = v
			if strings.Contains(v, "${{") {
				it.warn("the value of %s contains ${{, which Passify reads as a reference", k)
			}
		}
	}
	switch {
	case len(cs.Command) > 0:
		it.Blocked = "it replaces the image's entrypoint, which a Passify service can't do"
	case len(cs.Secrets)+len(cs.Configs) > 0:
		it.Blocked = "it uses Swarm secrets or configs; move them into variables or files first"
	case s.Spec.Mode.Replicated == nil:
		it.Blocked = "it isn't a replicated Swarm service"
	}
	if n := len(s.Spec.TaskTemplate.Networks); n > 1 {
		it.warn("it is on %d networks; only %s is kept", n, dokployNetwork)
	}
	if r := s.Spec.Mode.Replicated; r != nil && r.Replicas != nil && *r.Replicas > 1 {
		it.warn("Dokploy runs %d copies; Passify runs one", *r.Replicas)
	}
	if cs.User != "" || cs.Dir != "" {
		it.warn("its user or working directory was changed in Dokploy; Passify uses the image's")
	}
	if s.Spec.EndpointSpec != nil {
		for _, p := range s.Spec.EndpointSpec.Ports {
			it.warn("port %d is published as %d; add it as a TCP port after taking it over", p.TargetPort, p.PublishedPort)
		}
	}
	for _, m := range cs.Mounts {
		switch m.Type {
		case mount.TypeVolume:
			sp.Volumes = append(sp.Volumes, spec.Volume{External: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
			it.Volumes = append(it.Volumes, m.Source)
			it.Restart = it.Restart || !m.ReadOnly
		case mount.TypeBind:
			sp.Volumes = append(sp.Volumes, spec.Volume{Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
			if strings.HasPrefix(m.Source, dokployDir+"/") {
				it.warn("it mounts %s: keep that folder when you remove Dokploy", m.Source)
			}
		default:
			it.Blocked = fmt.Sprintf("it has a %s mount, which Passify doesn't support", m.Type)
		}
	}
	if l := s.Spec.TaskTemplate.Resources; l != nil && l.Limits != nil && (l.Limits.NanoCPUs > 0 || l.Limits.MemoryBytes > 0) {
		sp.Limits = &spec.Limits{CPUs: float64(l.Limits.NanoCPUs) / 1e9, Memory: int(l.Limits.MemoryBytes >> 20)}
	}
	if g := cs.StopGracePeriod; g != nil && g.Seconds() >= 1 {
		sp.StopGrace = int(g.Seconds())
	}
	if sp.Env["POSTGRES_USER"] != "" && sp.Env["POSTGRES_PASSWORD"] != "" && sp.Env["POSTGRES_DB"] != "" {
		src.postgres(&it, sp)
		return it, sp
	}
	if it.Restart {
		it.warn("it writes to a volume, so it is down for the few seconds between the old and the new container")
	}
	if strings.HasPrefix(image, name+":") {
		it.warn("Dokploy built this image here: give the service its Git repository before you deploy a new version")
	}
	sp.Domains = src.traefikFile(&it)
	it.Domains = domainNames(sp.Domains)
	return it, sp
}

// postgres turns an app's spec into a database service: the server's own
// login from its variables, the other databases from the connection
// strings other services use.
func (src *dokploySource) postgres(it *DokployItem, sp *spec.Service) {
	db := &spec.DB{Engine: spec.EnginePostgres, User: sp.Env["POSTGRES_USER"], Password: sp.Env["POSTGRES_PASSWORD"], Database: sp.Env["POSTGRES_DB"], Version: "latest"}
	for _, k := range []string{"POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_DB"} {
		delete(sp.Env, k)
	}
	if i := strings.LastIndex(sp.Image, ":"); i > strings.LastIndex(sp.Image, "/") {
		db.Version = sp.Image[i+1:]
	}
	if ImageRepository(sp.Image) != "docker.io/library/postgres" {
		db.CustomImage = sp.Image
	}
	it.Kind, it.Databases = "database", []string{db.Database}
	sp.Kind, sp.Image, sp.Database = spec.KindDatabase, "", db
	it.warn("its apps lose the database for the few seconds between the old and the new container")

	var owners map[string]string
	if ctr := src.running(it.Name); ctr != "" {
		owners = src.owners(ctr, db.User, db.Database)
	}
	for _, s := range src.services {
		for _, kv := range s.Spec.TaskTemplate.ContainerSpec.Env {
			_, v, _ := strings.Cut(kv, "=")
			if !strings.HasPrefix(v, "postgres://") && !strings.HasPrefix(v, "postgresql://") {
				continue
			}
			u, err := url.Parse(v)
			if err != nil || u.Hostname() != it.Name || u.User == nil {
				continue
			}
			pw, _ := u.User.Password()
			d := spec.Database{Name: strings.Trim(u.Path, "/"), User: u.User.Username(), Password: pw}
			if d.Name == "" || d.Password == "" || slices.Contains(it.Databases, d.Name) {
				continue
			}
			// Passify keeps each login's password and ownership in step on
			// every deploy: only take over what is true already.
			if owners[d.Name] != d.User {
				it.warn("database %s isn't known to belong to the login %s uses: it stays as it is, but Passify won't back it up", d.Name, s.Spec.Name)
				continue
			}
			db.Databases = append(db.Databases, d)
			it.Databases = append(it.Databases, d.Name)
		}
	}
	var unknown []string
	for n := range owners {
		if !slices.Contains(it.Databases, n) {
			unknown = append(unknown, n)
		}
	}
	if slices.Sort(unknown); len(unknown) > 0 {
		it.warn("not backed up by Passify, since no app names them with their owner's login: %s", strings.Join(unknown, ", "))
	}
}

// describeStack reads a compose project: its file as Dokploy runs it, or
// the Git repository it came from.
func (src *dokploySource) describeStack(name string, cs []container.Summary) (DokployItem, *spec.Service) {
	it := DokployItem{Name: name, Kind: "compose", Suggested: suggestName(name), Running: true, Restart: true}
	sp := &spec.Service{Kind: spec.KindCompose, Compose: &spec.Compose{Project: name}, Env: map[string]string{}}
	file := cs[0].Labels[composeFilesLabel]
	code := dokployDir + "/compose/" + name + "/code"
	if strings.Contains(file, ",") || !strings.HasPrefix(file, code+"/") {
		it.Blocked = "it runs from more than one compose file, or from outside its folder"
		return it, sp
	}
	if env, err := src.file(path.Dir(file) + "/.env"); err == nil {
		sp.Env = parseDotenv(string(env))
		for _, k := range sortedKeys(sp.Env) {
			if strings.Contains(sp.Env[k], "$") {
				it.warn("the value of %s contains a $: compare it after taking the stack over", k)
			}
		}
	}
	for _, c := range cs {
		svc := c.Labels[composeServiceLabel]
		if c.NetworkSettings != nil && c.NetworkSettings.Networks[dokployNetwork] != nil {
			sp.Compose.Host = true // joining a network that isn't its own needs it
		}
		for _, d := range traefikLabels(&it, c.Labels) {
			d.Target = svc
			sp.Domains = append(sp.Domains, d)
		}
		for _, m := range c.Mounts {
			switch {
			case m.Type == mount.TypeVolume:
				if strings.HasPrefix(m.Name, name+"_") && !slices.Contains(it.Volumes, m.Name) {
					it.Volumes = append(it.Volumes, m.Name)
				}
			case m.Type != mount.TypeBind:
			case strings.HasPrefix(m.Source, dokployDir+"/"):
				it.Blocked = "it mounts " + m.Source + ", a file Dokploy keeps: create the service by hand, with that file among its files"
			default:
				sp.Compose.Host = true
				it.warn("%s reaches the server itself through %s", svc, m.Source)
			}
		}
	}
	slices.Sort(it.Volumes)
	it.Domains = domainNames(sp.Domains)
	if conf, err := src.file(code + "/.git/config"); err == nil {
		head, _ := src.file(code + "/.git/HEAD")
		repo := gitRemote(string(conf))
		branch, ok := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: refs/heads/")
		if repo == "" || !ok {
			it.Blocked = "its Git repository or branch can't be read"
			return it, sp
		}
		sp.Git, sp.Compose.Path = &spec.Git{Repo: repo, Branch: branch}, strings.TrimPrefix(file, code+"/")
		it.warn("it is built again from %s@%s; pushes don't deploy it until you turn that on", repo, branch)
		if len(sp.Domains) > 0 {
			it.warn("Traefik stops finding it, since Dokploy adds the routes to its own copy of the file: take it over together with ports 80 and 443")
		}
		return it, sp
	}
	b, err := src.file(file)
	if err != nil {
		it.Blocked = err.Error()
		return it, sp
	}
	sp.Compose.Inline = string(b)
	it.warn("its containers are replaced in place: down for a few seconds")
	return it, sp
}

var gitURL = regexp.MustCompile(`(?m)^\s*url\s*=\s*(\S+)\s*$`)

// gitRemote is the repository of a .git/config, without any login in it.
func gitRemote(conf string) string {
	_, after, _ := strings.Cut(conf, `[remote "origin"]`)
	m := gitURL.FindStringSubmatch(after)
	if m == nil {
		return ""
	}
	u, err := url.Parse(m[1])
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Host == "github.com" {
		return strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	}
	u.User = nil
	return u.String()
}

// parseDotenv reads a compose .env file: NAME=value lines, with quotes
// (a quoted value may span lines), comments and "export".
func parseDotenv(text string) map[string]string {
	out := map[string]string{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for text != "" {
		var line string
		line, text, _ = strings.Cut(text, "\n")
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if v == "" || v[0] != '"' && v[0] != '\'' {
			if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
			out[k] = v
			continue
		}
		q, body := v[0], v[1:]
		end := closingQuote(body, q)
		for end < 0 && text != "" {
			line, text, _ = strings.Cut(text, "\n")
			body += "\n" + line
			end = closingQuote(body, q)
		}
		if end >= 0 {
			body = body[:end]
		}
		if q == '"' {
			body = strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\t`, "\t", `\"`, `"`, `\$`, `$`, `\\`, `\`).Replace(body)
		}
		out[k] = body
	}
	return out
}

func closingQuote(s string, q byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && q == '"' {
			i++
		} else if s[i] == q {
			return i
		}
	}
	return -1
}
