// Package spec defines the desired state of a service. A spec is the only
// thing the UI, CLI or an agent edits; the engine converges Docker to it.
package spec

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

type Kind string

const (
	KindApp      Kind = "app"
	KindCompose  Kind = "compose"
	KindDatabase Kind = "database"
	// KindStatic is a site built from Git and served as files by the proxy:
	// no container runs, and a rollback only switches which build is served.
	KindStatic Kind = "static"
	// KindBucket is S3-compatible object storage: a Garage server with one
	// bucket and one access key, reachable from the environment and,
	// through domains, from outside.
	KindBucket Kind = "bucket"
	// KindPostgres is the kind Postgres services had before databases got
	// engines. Upgrade turns it into KindDatabase with engine postgres.
	KindPostgres Kind = "postgres"
)

// Database engines.
const (
	EnginePostgres = "postgres"
	EngineMySQL    = "mysql"
	EngineMariaDB  = "mariadb"
	EngineRedis    = "redis"
	EngineMongo    = "mongo"
)

// Engines lists the supported engines in the order the panel offers them.
var Engines = []string{EnginePostgres, EngineMySQL, EngineMariaDB, EngineMongo, EngineRedis}

// Service is the full desired state of one deployable unit.
type Service struct {
	Kind Kind `json:"kind"`

	// App: exactly one of Image or Git.
	Image string `json:"image,omitempty"`
	Git   *Git   `json:"git,omitempty"`
	Build *Build `json:"build,omitempty"`

	// Compose.
	Compose *Compose `json:"compose,omitempty"`

	// Static: how a static site is served (KindStatic).
	Static *Static `json:"static,omitempty"`

	// Database: a database server run by Passify.
	Database *DB `json:"database,omitempty"`
	// Postgres is the pre-engine form of Database; Upgrade moves it there.
	Postgres *DB `json:"postgres,omitempty"`

	// Bucket: S3-compatible object storage run by Passify (KindBucket).
	Bucket *Bucket `json:"bucket,omitempty"`

	Env     map[string]string `json:"env,omitempty"`
	Command []string          `json:"command,omitempty"`
	// PreDeploy runs once per deploy, before the new version gets
	// traffic, in a one-off container of the new image with the service's
	// variables and volumes (database migrations). It runs with sh -c; a
	// failure stops the deploy and the old version keeps serving.
	PreDeploy string `json:"preDeploy,omitempty"`
	// Cron jobs run a command on a schedule in a one-off container of the
	// deployed image, with the service's variables, network and volumes.
	Cron []CronJob `json:"cron,omitempty"`
	// Ports are published as raw TCP on the server, for clients that
	// don't speak HTTP (databases, game servers, MQTT, SSH).
	Ports []Port `json:"ports,omitempty"`
	// Limits cap the CPU and memory of the service's containers.
	Limits  *Limits  `json:"limits,omitempty"`
	Volumes []Volume `json:"volumes,omitempty"`
	// Files are written by Passify and mounted read-only: config files,
	// certificates, keys. Their content lives in the (encrypted) spec, so
	// nothing has to be placed on the server by hand.
	Files   []File   `json:"files,omitempty"`
	Domains []Domain `json:"domains,omitempty"`
	Health  *Health  `json:"health,omitempty"`
	// StopGrace is how long, in seconds, a container gets to exit after
	// SIGTERM before it is killed. Default 10 (30 for Postgres).
	StopGrace int `json:"stopGrace,omitempty"`
	// Init runs a tiny init (Docker's tini) as PID 1, which passes SIGTERM
	// on and reaps zombies. Turn it on when the main process (often node,
	// python or a shell script) ignores SIGTERM as PID 1 and is killed
	// after StopGrace on every deploy. Not for images with their own init
	// (s6-overlay).
	Init bool `json:"init,omitempty"`

	// AutoDeploy redeploys on a push to Git.Branch that touches WatchPaths.
	AutoDeploy bool `json:"autoDeploy,omitempty"`

	// Aliases are extra names the service answers to inside its
	// environment (and on Networks), next to its own name: the old host
	// name of a service taken over from elsewhere, say. Not for compose
	// stacks, which name theirs in the compose file.
	Aliases []string `json:"aliases,omitempty"`
	// Networks are existing Docker networks the containers join besides
	// their environment's, by name: how a service reaches, and is reached
	// by, containers Passify doesn't run. Whoever is on them can talk to
	// the service, so like host mounts they are only set in the panel or
	// the API, never by a stack file or preview.
	Networks []string `json:"networks,omitempty"`

	// Server is the server the service runs on, by name (Servers in the
	// panel); empty: the main server. Apps, workers, databases and
	// buckets can run on any server; Compose stacks and static sites run
	// on the main server.
	Server string `json:"server,omitempty"`
}

// CronJob is one scheduled command.
type CronJob struct {
	Name string `json:"name"`
	// Schedule is a cron expression in the server's time zone:
	// "*/15 * * * *", "0 3 * * *", or @hourly, @daily, @weekly,
	// @every 10m.
	Schedule string `json:"schedule"`
	// Command runs with sh -c in the service's image.
	Command string `json:"command"`
	// Timeout in seconds; a run still going after it is stopped.
	// Default 3600.
	Timeout int `json:"timeout,omitempty"`
	// Paused jobs stay in the spec but don't run on schedule (a run can
	// still be started by hand).
	Paused bool `json:"paused,omitempty"`
}

// JobTimeout is the timeout with its default.
func (j CronJob) JobTimeout() int {
	if j.Timeout > 0 {
		return j.Timeout
	}
	return 3600
}

// Port publishes a container port as raw TCP on the server. Passify
// itself listens and forwards each connection to the live container, so
// deploys switch over without freeing and re-binding the port.
type Port struct {
	// Port is the port inside the container.
	Port int `json:"port"`
	// Public is the server port on IPv4. 0: Passify picks one from the
	// IPv4 port range in Settings (the container port when no range is
	// set and it is free).
	Public int `json:"public,omitempty"`
	// Public6 is the server port on IPv6, when it should differ from
	// Public: a NAT server forwards only a few high IPv4 ports, but has
	// every IPv6 port, so a database can keep 5432 there. 0: same as Public.
	Public6 int `json:"public6,omitempty"`
	// Target is the compose service that receives the connections.
	Target string `json:"target,omitempty"`
}

// V6 is the IPv6 port.
func (p Port) V6() int {
	if p.Public6 > 0 {
		return p.Public6
	}
	return p.Public
}

// Limits cap a service's resources. Zero means no limit.
type Limits struct {
	// CPUs is how many CPU cores it may use, e.g. 0.5 or 2.
	CPUs float64 `json:"cpus,omitempty"`
	// Memory in MiB. The container is killed (and restarted) above it.
	Memory int `json:"memory,omitempty"`
}

// Bucket is S3-compatible storage, served by Garage.
type Bucket struct {
	// Shared: a bucket and key on the one storage server all shared buckets
	// use, instead of a server of its own. Fixed once created.
	Shared bool `json:"shared,omitempty"`
	// Version is the Garage image tag. Default GarageVersion.
	Version string `json:"version,omitempty"`
	// Name of the bucket. Default: the service name.
	Name string `json:"name,omitempty"`
	// AccessKey and SecretKey are generated on create.
	AccessKey string `json:"accessKey,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
	// Quota in GiB; 0 is no quota.
	Quota int `json:"quota,omitempty"`
	// Region the S3 API answers as. New buckets get BucketRegion
	// (us-east-1, what most S3 clients assume when none is set); buckets
	// made before 1.2.1 keep "garage" until this is set.
	Region string `json:"region,omitempty"`
}

// RegionName is the region clients must sign requests for.
func (b *Bucket) RegionName() string {
	if b == nil || b.Region == "" {
		return LegacyBucketRegion
	}
	return b.Region
}

// Garage image and the ports its server listens on. A domain on
// BucketAPIPort serves the S3 API; on BucketWebPort, the bucket's files
// read-only to anyone (index.html for directories), like a static site.
const (
	GarageVersion = "v2.6.0"
	BucketAPIPort = 3900
	BucketWebPort = 3902
	BucketRegion  = "us-east-1"
	// LegacyBucketRegion is what buckets made before 1.2.1 answer as.
	LegacyBucketRegion = "garage"
	BucketDataDir      = "/var/lib/garage"
	// SharedBucketHost is where services reach the shared storage server.
	SharedBucketHost = "shared-storage.internal"
)

// SharedBucketName is a bucket's name on the shared storage server, unique
// there: the service's name and the end of its id.
func SharedBucketName(name, id string) string {
	_, short, _ := strings.Cut(id, "_")
	return strings.ToLower(name[:min(len(name), 40)] + "-" + short)
}

// Image is the Garage image.
func (b *Bucket) Image() string { return "dxflrs/garage:" + b.Version }

type Git struct {
	Repo       string   `json:"repo"`   // https URL, owner/name (GitHub), or a local path for testing
	Branch     string   `json:"branch"` // default "main"
	WatchPaths []string `json:"watchPaths,omitempty"`
}

// Builders.
const (
	BuilderAuto       = ""           // Dockerfile when the repository has one, else Railpack
	BuilderDockerfile = "dockerfile" // docker build with the Dockerfile
	BuilderRailpack   = "railpack"   // Railpack detects the language and builds without a Dockerfile
	BuilderNone       = "none"       // static sites only: publish the files as they are (Drop)
)

type Build struct {
	// Builder: "" (auto), "dockerfile", "railpack", or "none" (a static
	// site's files published as they are, without a build).
	Builder string `json:"builder,omitempty"`
	// Command overrides the build command Railpack detects (e.g. "npm run build").
	Command string `json:"command,omitempty"`
	// Start overrides the start command Railpack detects.
	Start      string            `json:"start,omitempty"`
	Dockerfile string            `json:"dockerfile,omitempty"` // relative to repo root, default "Dockerfile"
	Context    string            `json:"context,omitempty"`    // default "."
	Target     string            `json:"target,omitempty"`     // multi-stage target
	Args       map[string]string `json:"args,omitempty"`
	Secrets    map[string]string `json:"secrets,omitempty"` // passed as BuildKit secrets, never baked in
}

// Static says how a static site is served. Railpack detects most of it.
type Static struct {
	// Output is the directory holding the built site, relative to the
	// app's directory (e.g. "dist"), or an absolute path inside the built
	// image. Empty: Railpack's detected output directory.
	Output string `json:"output,omitempty"`
	// SPA serves index.html for paths with no file, for client-side
	// routers. Unset or false: unknown paths get a 404 (with 404.html
	// if there is one), whatever Railpack detected.
	SPA *bool `json:"spa,omitempty"`
	// Headers are extra response headers, e.g. Content-Security-Policy.
	Headers map[string]string `json:"headers,omitempty"`
}

type Compose struct {
	// Either a file inside Git (Path) or an inline document (Inline).
	Path   string `json:"path,omitempty"`
	Inline string `json:"inline,omitempty"`
	// Host lets the file reach the server itself: privileged, cap_add,
	// devices, host network/pid/ipc, bind mounts outside the checkout.
	// Whoever can change the file is then root on the server, so it is
	// only set in the panel or the API, never by a stack file or preview.
	Host bool `json:"host,omitempty"`
	// Project is the compose project name the stack runs under; empty:
	// <project>-<environment>-<service>. Naming the project of a stack that
	// already runs here takes it over with its volumes: the containers are
	// replaced in place. Only set in the panel or the API, like Host.
	Project string `json:"project,omitempty"`
}

// DB is a database server. Every engine has a version and an admin
// password; all but Redis also have a first database, an admin user and
// extra databases.
type DB struct {
	Engine   string `json:"engine,omitempty"`   // postgres (default), mysql, mariadb, mongo, redis
	Version  string `json:"version"`            // image tag: "17", "8.4", "11", "7-alpine"
	Database string `json:"database,omitempty"` // default: service name (not for redis)
	User     string `json:"user,omitempty"`     // default "postgres", else "root"; not for redis
	Password string `json:"password,omitempty"` // generated on create if empty
	// CustomImage runs a drop-in image of the engine instead of the official
	// one, with its tag: timescale/timescaledb:2.17.2-pg17,
	// pgvector/pgvector:pg17. Version then only says which version it is.
	CustomImage string `json:"image,omitempty"`
	// Databases are extra databases on the same server, each with its own
	// owner. Passify creates them (and their users) on every deploy if they
	// are missing, and keeps the passwords in step. Not for redis.
	Databases []Database `json:"databases,omitempty"`
	// Admin is who the dump tools log in as when it isn't the engine's
	// usual admin (MySQL databases adopted from compose with only a user).
	Admin string `json:"-"`
	// Shared puts the database on the Postgres server Passify runs for the
	// whole instance instead of a container of its own: one database and
	// one login for this service, which reach nothing else on that
	// server. Cheap for small apps; they share its CPU, memory, version
	// and restarts. Postgres only, fixed once created. Passify names the
	// database and its login (Database and User) so they are unique on
	// the server.
	Shared bool `json:"shared,omitempty"`
	// Connections caps how many connections a shared database's login may
	// open at once. Default SharedConnections.
	Connections int `json:"connections,omitempty"`
	// Volume is the named volume the data is in, "" for "data". Only an
	// upgrade to another major version changes it: the data is copied to a
	// new volume and the old one kept for a while.
	Volume string `json:"volume,omitempty"`
}

// The shared Postgres server: its version, the connection cap a shared
// database gets by default, and the host name services reach it at
// inside their environment.
const (
	SharedPostgresVersion = "17-alpine"
	SharedConnections     = 20
	// MaxSharedConnections keeps one login to a quarter of the shared
	// server's 400 connections, so one busy app can't shut the others out.
	MaxSharedConnections = 100
	SharedPostgresHost   = "shared-postgres.internal"
)

// SharedName is the database and login a shared database gets on the
// shared server: the service name and part of its id, so services with
// the same name in different environments or projects never collide.
func SharedName(service, id string) string {
	n := strings.ReplaceAll(service, "-", "_")
	if n == "" || !(n[0] >= 'a' && n[0] <= 'z' || n[0] == '_') {
		n = "db_" + n
	}
	_, short, _ := strings.Cut(id, "_")
	if len(n) > 50 {
		n = n[:50]
	}
	return strings.ToLower(n + "_" + short)
}

// IsShared reports whether a spec is a shared database.
func (s *Service) IsShared() bool {
	return s != nil && s.Database != nil && s.Database.Shared && (s.Kind == KindDatabase || s.Kind == KindPostgres)
}

// IsSharedBucket reports whether a spec is a bucket on the shared server.
func (s *Service) IsSharedBucket() bool {
	return s != nil && s.Kind == KindBucket && s.Bucket != nil && s.Bucket.Shared
}

// OnSharedServer reports whether a service lives on a server Passify runs
// for all of them, and has no container of its own.
func (s *Service) OnSharedServer() bool { return s.IsShared() || s.IsSharedBucket() }

// SQL reports whether the engine has databases and users.
func (d *DB) HasDatabases() bool { return d.Engine != EngineRedis }

// Upgrade rewrites a pre-engine Postgres spec as a database spec. Stored
// revisions are upgraded when read, so old and new compare equal.
func (s *Service) Upgrade() {
	if s.Kind == KindPostgres || (s.Postgres != nil && s.Database == nil) {
		if s.Postgres != nil {
			s.Database = s.Postgres
		}
		s.Kind, s.Postgres = KindDatabase, nil
	}
	if s.Kind == KindDatabase && s.Database != nil && s.Database.Engine == "" {
		s.Database.Engine = EnginePostgres
	}
}

// Image is what the server runs: CustomImage, or the official image for
// the engine and version.
func (d *DB) Image() string {
	if d.CustomImage != "" {
		return d.CustomImage
	}
	switch d.Engine {
	case EngineMySQL:
		return "mysql:" + d.Version
	case EngineMariaDB:
		return "mariadb:" + d.Version
	case EngineRedis:
		return "redis:" + d.Version
	case EngineMongo:
		return "mongo:" + d.Version
	}
	return "postgres:" + d.Version
}

// Port is where the engine listens inside the environment's network.
func (d *DB) Port() int {
	switch d.Engine {
	case EngineMySQL, EngineMariaDB:
		return 3306
	case EngineRedis:
		return 6379
	case EngineMongo:
		return 27017
	}
	return 5432
}

// URL is a connection URL to one of the server's databases (db) as user.
// Redis has no databases or users: its URL carries only the password.
// Mongo's admin user lives in the admin database, so its URLs say so.
func (d *DB) URL(host, db, user, password string) string {
	hostport := fmt.Sprintf("%s:%d", host, d.Port())
	switch d.Engine {
	case EngineRedis:
		return (&url.URL{Scheme: "redis", User: url.UserPassword("default", password), Host: hostport}).String()
	case EngineMongo:
		u := &url.URL{Scheme: "mongodb", User: url.UserPassword(user, password), Host: hostport, Path: "/" + db}
		if user == d.User {
			u.RawQuery = "authSource=admin"
		}
		return u.String()
	case EngineMySQL, EngineMariaDB:
		return (&url.URL{Scheme: "mysql", User: url.UserPassword(user, password), Host: hostport, Path: "/" + db}).String()
	}
	return (&url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: hostport, Path: "/" + db}).String()
}

// DataDir is where the official image keeps its data.
func (d *DB) DataDir() string {
	switch d.Engine {
	case EngineMySQL, EngineMariaDB:
		return "/var/lib/mysql"
	case EngineRedis:
		return "/data"
	case EngineMongo:
		return "/data/db"
	}
	return PostgresDataDir(d.Version)
}

type Database struct {
	Name     string `json:"name"`
	User     string `json:"user,omitempty"`     // default: same as name
	Password string `json:"password,omitempty"` // generated if empty
}

// File is one file mounted into the service's containers.
type File struct {
	Target  string `json:"target"`            // absolute path inside the container
	Content string `json:"content"`           // the file itself
	Secret  bool   `json:"secret,omitempty"`  // hide the content in the panel and in diffs
	Service string `json:"service,omitempty"` // compose only: which service gets it; empty = all
	Mode    string `json:"mode,omitempty"`    // octal, default "0444"
}

type Volume struct {
	Name   string `json:"name,omitempty"`   // named volume, owned by Passify
	Source string `json:"source,omitempty"` // host path, for bind mounts
	// External is an existing Docker volume, used as it is under its own
	// name. Passify never deletes it. Only set in the panel or the API.
	External string `json:"external,omitempty"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// Domain routes Host (+ optional path prefixes) to a container port.
// An empty Host is the service's platform URL,
// <service>-<environment>-<project>.<platform domain>, which needs no DNS
// work once a platform domain is set.
type Domain struct {
	Host  string   `json:"host"`
	Paths []string `json:"paths,omitempty"` // prefixes like "/api"; empty = everything
	Port  int      `json:"port"`
	// Compose only: which service inside the stack receives the traffic.
	Target string `json:"target,omitempty"`
	// HTTPS defaults to true; set false for *.localhost and LAN names.
	HTTPS *bool `json:"https,omitempty"`
	// Proxied puts the domain behind Cloudflare's proxy (orange cloud)
	// when Passify manages its DNS. Off by default: certificates are then
	// issued directly, with nothing in between.
	Proxied bool `json:"proxied,omitempty"`
	DomainOptions
}

func (d Domain) TLS() bool { return d.HTTPS == nil || *d.HTTPS }

// Platform reports whether the domain is the service's platform URL.
func (d Domain) Platform() bool { return d.Host == "" }

type Health struct {
	Path      string `json:"path,omitempty"`      // HTTP GET path; empty = wait for a stable container
	Port      int    `json:"port,omitempty"`      // defaults to the first domain's port
	Timeout   int    `json:"timeout,omitempty"`   // seconds to become healthy, default 60
	StableFor int    `json:"stableFor,omitempty"` // seconds running without restart, default 5
}

var (
	nameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	pgIdent = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	// aliasRe is a host name a container may answer to; dockerRe a Docker
	// volume or network name; composeRe a compose project name.
	aliasRe   = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_.-]{0,251}[A-Za-z0-9_])?$`)
	dockerRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,254}$`)
	composeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,99}$`)
	imageRe   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]{0,254}$`)
	fileMode  = regexp.MustCompile(`^0?[0-7]{3}$`)
	headerRe  = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	bucketRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	hostRe    = regexp.MustCompile(`^(\*\.)?[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)*\.?$`)
)

// ValidName reports whether s can be used as a project, environment or service name.
func ValidName(s string) bool { return nameRe.MatchString(s) }

// Normalize fills defaults in place. It is idempotent.
func (s *Service) Normalize(name string) {
	if s.Git != nil && s.Git.Branch == "" {
		s.Git.Branch = "main"
	}
	if (s.Kind == KindApp || s.Kind == KindStatic) && s.Git != nil {
		if s.Build == nil {
			s.Build = &Build{}
		}
		if s.Build.Dockerfile == "" {
			s.Build.Dockerfile = "Dockerfile"
		}
		if s.Build.Context == "" {
			s.Build.Context = "."
		}
	}
	s.Upgrade()
	s.normalizeDomains()
	if s.Kind == KindDatabase && s.Database != nil && s.Database.Shared {
		// Passify names the database and login (store.CreateService) and
		// keeps them; the server's version is the shared one.
		db := s.Database
		if db.Engine == EnginePostgres {
			db.Version = SharedPostgresVersion
		}
		if db.Connections == 0 {
			db.Connections = SharedConnections
		}
	} else if s.Kind == KindDatabase && s.Database != nil {
		db := s.Database
		db.Connections = 0
		if db.HasDatabases() {
			if db.User == "" {
				db.User = "postgres"
				if db.Engine != EnginePostgres {
					db.User = "root"
				}
			}
			if db.Database == "" {
				db.Database = strings.ReplaceAll(name, "-", "_")
			}
		} else {
			db.User, db.Database, db.Databases = "", "", nil
		}
		if len(s.Volumes) == 0 {
			s.Volumes = []Volume{{Name: db.DataVolume(), Target: db.DataDir()}}
		}
		if i := s.DataVolume(); i >= 0 && db.Volume != "" && s.Volumes[i].Name != "" {
			s.Volumes[i].Name = db.Volume
		}
		for i := range db.Databases {
			d := &db.Databases[i]
			d.Name = strings.TrimSpace(d.Name)
			if d.User == "" {
				d.User = d.Name
			}
		}
	}
	if s.Kind == KindBucket {
		if s.Bucket == nil {
			s.Bucket = &Bucket{}
		}
		if s.Bucket.Version == "" {
			s.Bucket.Version = GarageVersion
		}
		if s.Bucket.Name == "" {
			s.Bucket.Name = name
		}
		if s.Bucket.Shared {
			s.Bucket.Version, s.Bucket.Region = "", BucketRegion // the server's
		} else if len(s.Volumes) == 0 {
			s.Volumes = []Volume{{Name: "data", Target: BucketDataDir}}
		}
	}
	for i := range s.Cron {
		s.Cron[i].Name = strings.TrimSpace(s.Cron[i].Name)
		s.Cron[i].Schedule = strings.Join(strings.Fields(s.Cron[i].Schedule), " ")
		s.Cron[i].Command = strings.TrimSpace(s.Cron[i].Command)
	}
	s.PreDeploy = strings.TrimSpace(s.PreDeploy)
	if s.Limits != nil && *s.Limits == (Limits{}) {
		s.Limits = nil
	}
	if s.Kind == KindStatic {
		if s.Static == nil {
			s.Static = &Static{}
		}
		if o := strings.TrimSpace(s.Static.Output); o != "/" {
			s.Static.Output = strings.TrimSuffix(strings.TrimPrefix(o, "./"), "/")
		}
	}
	for i := range s.Domains {
		s.Domains[i].normalizeOptions()
		if s.Kind == KindStatic && s.Domains[i].Port == 0 && s.Domains[i].Serves() {
			s.Domains[i].Port = 80 // nothing listens: the proxy serves the files
		}
		s.Domains[i].Host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s.Domains[i].Host)), ".")
		sort.Strings(s.Domains[i].Paths)
	}
}

// BackupPart joins the name of a service (or of what is in one) and of the
// part that is backed up into a file name that no other pair has: "a-b" and
// "c" must not end up as "a" and "b-c" do. "~" can't be in a service's name.
func BackupPart(owner, part string) string {
	if strings.Contains(part, "-") {
		return owner + "~" + part
	}
	return owner + "-" + part
}

// Dump is how one database of the server is backed up: the backup item
// kind and its file name. The prefix says which family can restore it.
func (d *DB) Dump(target, db string) (kind, name string) {
	switch d.Engine {
	case EngineMySQL, EngineMariaDB:
		return d.Engine, "my-" + BackupPart(target, db) + ".sql.pfyb"
	case EngineMongo:
		return EngineMongo, "mg-" + BackupPart(target, db) + ".archive.gz.pfyb"
	}
	return EnginePostgres, "pg-" + BackupPart(target, db) + ".dump.pfyb"
}

// DumpFamily names the engines that can restore a dump file, by its
// prefix, or "" for a file that isn't a database dump.
func DumpFamily(file string) string {
	switch {
	case strings.HasPrefix(file, "pg-"):
		return "Postgres"
	case strings.HasPrefix(file, "my-"):
		return "MySQL"
	case strings.HasPrefix(file, "mg-"):
		return "MongoDB"
	}
	return ""
}

// Family is DumpFamily's name for the engine.
func (d *DB) Family() string {
	switch d.Engine {
	case EngineMySQL, EngineMariaDB:
		return "MySQL"
	case EngineMongo:
		return "MongoDB"
	case EngineRedis:
		return "Redis"
	}
	return "Postgres"
}

// PostgresDataDir is where the official image keeps data. Postgres 18
// moved it, which is exactly the kind of detail users should not need to know.
func PostgresDataDir(version string) string {
	major := strings.SplitN(version, "-", 2)[0]
	major = strings.SplitN(major, ".", 2)[0]
	if n := atoi(major); n >= 18 {
		return "/var/lib/postgresql/" + major + "/docker"
	}
	return "/var/lib/postgresql/data"
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// Validate returns every problem at once, so an agent can fix them in one go.
func (s *Service) Validate() error {
	var errs []error
	add := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }
	if s.Server != "" {
		if !ValidName(s.Server) {
			add("server: %q is not a server name", s.Server)
		}
	}
	switch s.Kind {
	case KindApp:
		if (s.Image == "") == (s.Git == nil) {
			add("app: set exactly one of image or git")
		}
	case KindCompose:
		if s.Compose == nil || (s.Compose.Path == "") == (s.Compose.Inline == "") {
			add("compose: set exactly one of compose.path or compose.inline")
		}
		if s.Compose != nil && s.Compose.Path != "" && s.Git == nil {
			add("compose: compose.path needs git")
		}
	case KindDatabase, KindPostgres:
		if s.Database != nil && s.Database.Volume != "" && !nameRe.MatchString(s.Database.Volume) {
			add("database.volume: Passify sets it")
		}
		switch {
		case s.Database == nil || s.Database.Version == "":
			add("database: database.version is required")
		case !slices.Contains(Engines, s.Database.Engine) && s.Database.Engine != "":
			add("database: engine must be one of %s", strings.Join(Engines, ", "))
		case !s.Database.HasDatabases() && len(s.Database.Databases) > 0:
			add("database: redis has no extra databases")
		case s.Database.CustomImage != "" && !imageRe.MatchString(s.Database.CustomImage):
			add("database.image: %q is not an image reference", s.Database.CustomImage)
		case s.Database.CustomImage != "" && s.Database.Shared:
			add("database.shared: the shared server has one image; use a dedicated database for another")
		}
		if len(s.Domains) > 0 {
			add("database: databases cannot have public domains")
		}
		if d := s.Database; d != nil && d.Shared {
			if d.Engine != EnginePostgres {
				add("database.shared: only Postgres databases can be shared")
			}
			if len(d.Databases) > 0 {
				add("database.shared: a shared database has one database; create another shared database for another app")
			}
			if d.Connections < 0 || d.Connections > MaxSharedConnections {
				add("database.connections: between 1 and %d", MaxSharedConnections)
			}
			if s.Server != "" {
				add("database.shared: shared databases live on the main server; leave server empty")
			}
			if len(s.Ports) > 0 || len(s.Volumes) > 0 || len(s.Files) > 0 || len(s.Command) > 0 || s.Limits != nil || len(s.Env) > 0 {
				add("database.shared: ports, volumes, files, command, env and limits belong to a database's own server; use a dedicated database for them")
			}
		}
	case KindBucket:
		if s.Bucket == nil {
			add("bucket: bucket is required")
		} else if !bucketRe.MatchString(s.Bucket.Name) {
			add("bucket.name: 3-63 lowercase letters, digits, dots and dashes")
		}
		if s.Image != "" || s.Git != nil || s.Compose != nil || s.Database != nil {
			add("bucket: image, git, compose and database are not used by buckets")
		}
		if s.Bucket != nil && s.Bucket.Quota < 0 {
			add("bucket.quota: must be 0 (none) or more GiB")
		}
		if s.IsSharedBucket() {
			if s.Server != "" {
				add("bucket.shared: shared buckets live on the main server; leave server empty")
			}
			if len(s.Ports) > 0 || len(s.Volumes) > 0 || len(s.Files) > 0 || len(s.Command) > 0 || s.Limits != nil || len(s.Env) > 0 {
				add("bucket.shared: ports, volumes, files, command, env and limits belong to a bucket's own server; use a dedicated bucket for them")
			}
		}
		for i, d := range s.Domains {
			if d.Serves() && d.Port != BucketAPIPort && d.Port != BucketWebPort {
				add("domains[%d]: port must be %d (S3 API) or %d (public files)", i, BucketAPIPort, BucketWebPort)
			}
		}
	case KindStatic:
		if s.Git == nil {
			add("static: git is required")
		}
		if s.Image != "" || s.Compose != nil || s.Database != nil {
			add("static: image, compose and database are not used by static sites")
		}
		if len(s.Volumes) > 0 || len(s.Files) > 0 || len(s.Command) > 0 {
			add("static: volumes, files and command are not used by static sites")
		}
		if s.Build != nil && s.Build.Builder == BuilderNone && s.Static != nil && path.IsAbs(s.Static.Output) {
			add("static: static.output is a folder of the source with builder none")
		}
		if s.Build != nil && s.Build.Builder == BuilderDockerfile && (s.Static == nil || s.Static.Output == "") {
			add("static: static.output is required with the dockerfile builder")
		}
		if s.Static != nil {
			for k := range s.Static.Headers {
				if !headerRe.MatchString(k) {
					add("static.headers: %q is not a header name", k)
				}
			}
			if strings.Contains(s.Static.Output, "..") {
				add("static.output: must not contain ..")
			}
		}
	default:
		add("kind must be app, static, compose, database or bucket")
	}
	if s.PreDeploy != "" && s.Kind != KindApp {
		add("preDeploy: only apps run a pre-deploy command")
	}
	jobs := map[string]bool{}
	for i, j := range s.Cron {
		if s.Kind != KindApp {
			add("cron: only apps run cron jobs")
			break
		}
		if !nameRe.MatchString(j.Name) {
			add("cron[%d]: name: lowercase letters, digits and dashes", i)
		} else if jobs[j.Name] {
			add("cron[%d]: %s is listed twice", i, j.Name)
		}
		jobs[j.Name] = true
		if _, err := ParseSchedule(j.Schedule); err != nil {
			add("cron[%d]: schedule %q: %v", i, j.Schedule, err)
		}
		if j.Command == "" {
			add("cron[%d]: command is required", i)
		}
		if j.Timeout < 0 {
			add("cron[%d]: timeout must be positive", i)
		}
	}
	pub4, pub6 := map[int]bool{}, map[int]bool{}
	for i, p := range s.Ports {
		if s.Kind == KindStatic {
			add("ports: static sites have no container to publish")
			break
		}
		if p.Port <= 0 || p.Port > 65535 {
			add("ports[%d]: port must be 1-65535", i)
		}
		if p.Public < 0 || p.Public > 65535 || p.Public6 < 0 || p.Public6 > 65535 {
			add("ports[%d]: public ports must be 1-65535", i)
		}
		if s.Kind == KindCompose && p.Target == "" {
			add("ports[%d]: target (compose service) is required", i)
		}
		if s.Kind != KindCompose && p.Target != "" {
			add("ports[%d]: target is only for compose stacks", i)
		}
		if p.Public > 0 {
			if pub4[p.Public] {
				add("ports[%d]: public port %d is listed twice", i, p.Public)
			}
			pub4[p.Public] = true
		}
		if v := p.V6(); v > 0 {
			if pub6[v] && p.Public6 > 0 {
				add("ports[%d]: IPv6 port %d is listed twice", i, v)
			}
			pub6[v] = true
		}
	}
	if l := s.Limits; l != nil {
		if s.Kind == KindStatic || s.Kind == KindCompose {
			add("limits: set limits for compose stacks in the compose file (deploy.resources); static sites run no container")
		}
		if l.CPUs < 0 || l.CPUs > 1024 {
			add("limits.cpus: between 0.01 and 1024")
		}
		if l.Memory < 0 || (l.Memory > 0 && l.Memory < 6) {
			add("limits.memory: at least 6 MiB")
		}
	}
	if s.Build != nil && !slices.Contains([]string{BuilderAuto, BuilderDockerfile, BuilderRailpack, BuilderNone}, s.Build.Builder) {
		add("build.builder must be dockerfile, railpack or none (or empty for auto)")
	}
	if s.Build != nil && s.Build.Builder == BuilderNone && s.Kind != KindStatic {
		add("build.builder none is for static sites only")
	}
	if s.Git != nil && s.Git.Repo == "" {
		add("git.repo is required")
	}
	seen := map[string]bool{}
	for i, d := range s.Domains {
		if d.Host != "" && !hostRe.MatchString(d.Host) {
			add("domains[%d]: %q is not a host name", i, d.Host)
		}
		if d.Serves() && (d.Port <= 0 || d.Port > 65535) {
			add("domains[%d]: port must be 1-65535", i)
		}
		if s.Kind == KindCompose && d.Target == "" && d.Serves() {
			add("domains[%d]: target (compose service) is required", i)
		}
		d.checkOptions(add, fmt.Sprintf("domains[%d]", i))
		paths := d.Paths
		if len(paths) == 0 {
			paths = []string{"/"}
		}
		for _, p := range paths {
			if !strings.HasPrefix(p, "/") {
				add("domains[%d]: path %q must start with /", i, p)
			}
			k := d.Host + p
			if seen[k] {
				add("domains[%d]: %s%s is listed twice", i, d.Host, p)
			}
			seen[k] = true
		}
	}
	checkHosts(s.Domains, add)
	if s.Database != nil {
		dbs := map[string]bool{s.Database.Database: true}
		for i, d := range s.Database.Databases {
			if !pgIdent.MatchString(d.Name) {
				add("database.databases[%d]: name %q must be lowercase letters, digits and _", i, d.Name)
			}
			if !pgIdent.MatchString(d.User) {
				add("database.databases[%d]: user %q must be lowercase letters, digits and _", i, d.User)
			}
			if d.User == s.Database.User {
				add("database.databases[%d]: user %q is the server's admin user; give the database its own", i, d.User)
			}
			if dbs[d.Name] {
				add("database.databases[%d]: %s is listed twice", i, d.Name)
			}
			dbs[d.Name] = true
		}
	}
	files := map[string]bool{}
	for i, f := range s.Files {
		if !strings.HasPrefix(f.Target, "/") || strings.HasSuffix(f.Target, "/") {
			add("files[%d]: target must be an absolute file path", i)
		}
		if f.Service != "" && s.Kind != KindCompose {
			add("files[%d]: service is only for compose stacks", i)
		}
		if f.Mode != "" && !fileMode.MatchString(f.Mode) {
			add("files[%d]: mode must be octal like 0444 or 0400", i)
		}
		if k := f.Service + ":" + f.Target; files[k] {
			add("files[%d]: %s is listed twice", i, f.Target)
		} else {
			files[k] = true
		}
	}
	for i, v := range s.Volumes {
		if v.Target == "" || !strings.HasPrefix(v.Target, "/") {
			add("volumes[%d]: target must be an absolute path", i)
		}
		set := 0
		for _, x := range []string{v.Name, v.Source, v.External} {
			if x != "" {
				set++
			}
		}
		if set != 1 {
			add("volumes[%d]: set exactly one of name, source or external", i)
		}
		if v.External != "" && !dockerRe.MatchString(v.External) {
			add("volumes[%d]: external: %q is not a Docker volume name", i, v.External)
		}
	}
	container := (s.Kind == KindApp || s.Kind == KindDatabase || s.Kind == KindBucket) && !s.OnSharedServer()
	if !container && len(s.Aliases) > 0 {
		add("aliases: only services with a container of their own have aliases; a compose stack names its own in the compose file")
	}
	if !container && len(s.Networks) > 0 {
		add("networks: only services with a container of their own join networks; a compose stack joins them in the compose file")
	}
	for i, a := range s.Aliases {
		if !aliasRe.MatchString(a) {
			add("aliases[%d]: %q is not a host name", i, a)
		}
	}
	for i, n := range s.Networks {
		switch {
		case !dockerRe.MatchString(n):
			add("networks[%d]: %q is not a Docker network name", i, n)
		case slices.Contains([]string{"host", "none", "bridge", "passify"}, n) || strings.HasPrefix(n, "pfy-"):
			add("networks[%d]: %s can't be joined: it is Docker's own or belongs to Passify", i, n)
		}
	}
	if s.Compose != nil && s.Compose.Project != "" && !composeRe.MatchString(s.Compose.Project) {
		add("compose.project: lowercase letters, digits, - and _")
	}
	return errors.Join(errs...)
}

// Stateful services cannot run two copies at once (a volume is in use,
// or a database holds a lock), so they are replaced stop-then-start.
func (s *Service) Stateful() bool {
	if s.OnSharedServer() {
		return false
	}
	return s.Kind == KindDatabase || s.Kind == KindBucket || len(s.Volumes) > 0
}

// Grace is the stop timeout in seconds.
func (s *Service) Grace() int {
	switch {
	case s.StopGrace > 0:
		return s.StopGrace
	case s.Kind == KindDatabase:
		return 30
	}
	return 10
}
