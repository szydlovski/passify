package engine

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/swarm"

	"passify/internal/spec"
)

func swarmService(name, image string, env []string, mounts ...mount.Mount) swarm.Service {
	one := uint64(1)
	var s swarm.Service
	s.Spec.Name = name
	s.Spec.Mode.Replicated = &swarm.ReplicatedService{Replicas: &one}
	s.Spec.TaskTemplate.ContainerSpec = &swarm.ContainerSpec{Image: image, Env: env, Mounts: mounts}
	s.Spec.TaskTemplate.Networks = []swarm.NetworkAttachmentConfig{{Target: "net"}}
	return s
}

func fakeDokploy() *dokploySource {
	files := map[string]string{
		"/etc/dokploy/traefik/dynamic/acme-api-abc123.yml": `
http:
  routers:
    acme-api-router-1:
      rule: Host(` + "`api.acme.test`) && PathPrefix(`/v1`)" + `
      service: acme-api-service-1
      middlewares: [redirect-to-https]
      entryPoints: [web]
    acme-api-router-websecure-1:
      rule: Host(` + "`api.acme.test`) && PathPrefix(`/v1`)" + `
      service: acme-api-service-1
      middlewares: []
      entryPoints: [websecure]
      tls: {certResolver: letsencrypt}
    plain:
      rule: Host(` + "`Plain.acme.test`)" + `
      service: acme-api-service-1
      middlewares: [secret-auth]
      entryPoints: [web]
    odd:
      rule: HostRegexp(` + "`.*`)" + `
      service: acme-api-service-1
      entryPoints: [web]
  services:
    acme-api-service-1:
      loadBalancer:
        servers: [{url: "http://acme-api-abc123:3000"}]
        passHostHeader: true
`,
		"/etc/dokploy/compose/acme-stack-x1y2z3/code/docker-compose.yml": "services: {web: {image: nginx}}\n",
		"/etc/dokploy/compose/acme-stack-x1y2z3/code/.env":               "# c\nA=1\nexport B=\"two\\nlines\"\nC='x #y'\nD=z # note\n",
		"/etc/dokploy/compose/acme-git-x1y2z3/code/.git/config":          "[remote \"origin\"]\n\turl = https://oauth2:tok@github.com/acme/infra.git\n",
		"/etc/dokploy/compose/acme-git-x1y2z3/code/.git/HEAD":            "ref: refs/heads/main\n",
	}
	stack := func(name, file, svc string, l map[string]string, m ...container.MountPoint) container.Summary {
		lb := map[string]string{composeProjLabel: name, composeServiceLabel: svc, composeFilesLabel: "/etc/dokploy/compose/" + name + "/code/" + file}
		for k, v := range l {
			lb[k] = v
		}
		return container.Summary{ID: name, Labels: lb, Mounts: m}
	}
	return &dokploySource{
		services: []swarm.Service{
			swarmService("acme-api-abc123", "ghcr.io/acme/api:main@sha256:aa", []string{"PORT=3000", "DATABASE_URL=postgres://api:pw1@acme-db-abc123:5432/api?sslmode=disable"}),
			swarmService("acme-jobs-abc123", "ghcr.io/acme/jobs:main", []string{"LOGS=postgresql://nosy:pw2@acme-db-abc123/logs", "OTHER=postgres://x:y@elsewhere/z"}),
			swarmService("acme-db-abc123", "timescale/timescaledb:latest-pg17", []string{"POSTGRES_USER=root", "POSTGRES_PASSWORD=pw0", "POSTGRES_DB=main", "TZ=UTC"},
				mount.Mount{Type: mount.TypeVolume, Source: "acme-db-abc123-data", Target: "/var/lib/postgresql/data"}),
		},
		containers: []container.Summary{
			{ID: "db", Labels: map[string]string{LabelSwarmService: "acme-db-abc123"}},
			{ID: "ours", Labels: map[string]string{LabelSwarmService: "acme-api-abc123", LabelManaged: "true"}},
			stack("acme-stack-x1y2z3", "docker-compose.yml", "web", map[string]string{
				"traefik.http.routers.r1.rule": "Host(`s.acme.test`)", "traefik.http.routers.r1.entrypoints": "websecure",
				"traefik.http.routers.r1.service": "r1", "traefik.http.services.r1.loadbalancer.server.port": "8080",
			}, container.MountPoint{Type: mount.TypeVolume, Name: "acme-stack-x1y2z3_data"}, container.MountPoint{Type: mount.TypeBind, Source: "/var/run/docker.sock"}),
			stack("acme-git-x1y2z3", "infra/compose.yml", "web", nil),
			stack("acme-files-x1y2z3", "docker-compose.yml", "web", nil, container.MountPoint{Type: mount.TypeBind, Source: "/etc/dokploy/compose/acme-files-x1y2z3/files/a.conf"}),
			{ID: "foreign", Labels: map[string]string{composeProjLabel: "mine", composeFilesLabel: "/home/me/compose.yml"}},
		},
		file: func(p string) ([]byte, error) {
			if s, ok := files[p]; ok {
				return []byte(s), nil
			}
			return nil, os.ErrNotExist
		},
		owners: func(ctr, admin, db string) map[string]string {
			if ctr != "db" || admin != "root" || db != "main" {
				return nil
			}
			return map[string]string{"main": "root", "api": "api", "logs": "logs", "old": "root"}
		},
	}
}

func hasWarning(it DokployItem, part string) bool {
	return strings.Contains(strings.Join(it.Warnings, "\n"), part)
}

func TestDokployNames(t *testing.T) {
	got := fakeDokploy().names()
	want := []string{"acme-api-abc123", "acme-db-abc123", "acme-jobs-abc123", "acme-files-x1y2z3", "acme-git-x1y2z3", "acme-stack-x1y2z3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("names = %v", got)
	}
}

func TestDokployApp(t *testing.T) {
	it, sp, err := fakeDokploy().describe("acme-api-abc123")
	if err != nil || it.Blocked != "" {
		t.Fatal(err, it.Blocked)
	}
	if it.Kind != "app" || it.Suggested != "acme-api" || it.Restart || it.Running {
		t.Errorf("item = %+v", it)
	}
	if sp.Image != "ghcr.io/acme/api:main" || sp.Env["PORT"] != "3000" || sp.Aliases[0] != "acme-api-abc123" || sp.Networks[0] != dokployNetwork {
		t.Errorf("spec = %+v", sp)
	}
	if len(sp.Domains) != 2 {
		t.Fatalf("domains = %+v", sp.Domains)
	}
	a, b := sp.Domains[0], sp.Domains[1]
	if a.Host != "api.acme.test" || a.Port != 3000 || !reflect.DeepEqual(a.Paths, []string{"/v1"}) || a.HTTPS != nil {
		t.Errorf("first domain = %+v", a)
	}
	if b.Host != "plain.acme.test" || b.HTTPS == nil || *b.HTTPS {
		t.Errorf("second domain = %+v", b)
	}
	if !hasWarning(it, "secret-auth") || !hasWarning(it, "HostRegexp") {
		t.Errorf("warnings = %q", it.Warnings)
	}
	if err := sp.Validate(); err != nil {
		t.Error(err)
	}
}

func TestDokployDatabase(t *testing.T) {
	it, sp, _ := fakeDokploy().describe("acme-db-abc123")
	db := sp.Database
	if it.Kind != "database" || !it.Restart || !it.Running || sp.Kind != spec.KindDatabase || db == nil {
		t.Fatalf("item = %+v", it)
	}
	if db.Image() != "timescale/timescaledb:latest-pg17" || db.User != "root" || db.Password != "pw0" || db.Database != "main" {
		t.Errorf("database = %+v", db)
	}
	// Only the database whose owner's login is known is taken over.
	if want := []spec.Database{{Name: "api", User: "api", Password: "pw1"}}; !reflect.DeepEqual(db.Databases, want) {
		t.Errorf("databases = %+v", db.Databases)
	}
	if !hasWarning(it, "database logs") || !hasWarning(it, "logs, old") {
		t.Errorf("warnings = %q", it.Warnings)
	}
	if len(sp.Env) != 1 || sp.Env["TZ"] != "UTC" || sp.Volumes[0].External != "acme-db-abc123-data" {
		t.Errorf("spec = %+v", sp)
	}
	for _, s := range append(it.Warnings, it.Databases...) {
		if strings.Contains(s, "pw") {
			t.Errorf("a password is shown: %q", s)
		}
	}
	sp.Normalize("db")
	if err := sp.Validate(); err != nil {
		t.Error(err)
	}
}

func TestDokployStacks(t *testing.T) {
	src := fakeDokploy()
	it, sp, _ := src.describe("acme-stack-x1y2z3")
	if it.Blocked != "" || sp.Compose.Inline == "" || sp.Compose.Project != "acme-stack-x1y2z3" || !sp.Compose.Host {
		t.Errorf("stack = %+v %+v", it, sp.Compose)
	}
	if want := (map[string]string{"A": "1", "B": "two\nlines", "C": "x #y", "D": "z"}); !reflect.DeepEqual(sp.Env, want) {
		t.Errorf("env = %q", sp.Env)
	}
	if len(sp.Domains) != 1 || sp.Domains[0].Target != "web" || sp.Domains[0].Port != 8080 {
		t.Errorf("domains = %+v", sp.Domains)
	}
	if err := sp.Validate(); err != nil {
		t.Error(err)
	}
	_, sp, _ = src.describe("acme-git-x1y2z3")
	if sp.Git == nil || sp.Git.Repo != "acme/infra" || sp.Git.Branch != "main" || sp.Compose.Path != "infra/compose.yml" {
		t.Errorf("git stack = %+v %+v", sp.Git, sp.Compose)
	}
	if it, _, _ = src.describe("acme-files-x1y2z3"); it.Blocked == "" {
		t.Error("a stack with Dokploy's own files isn't blocked")
	}
	if _, _, err := src.describe("mine"); err == nil {
		t.Error("a stack that isn't Dokploy's was described")
	}
}
