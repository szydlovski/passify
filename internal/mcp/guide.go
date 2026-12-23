package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The server instructions stay short (clients cut long ones off); the
// details live here, one topic at a time, read with find_operations topic.

type guideIn struct {
	Topic string `json:"topic,omitempty" jsonschema:"specs, addresses, databases, buckets, variables, uploads, changes, servers or operations; omit to list them"`
}

var guideTopics = map[string]string{
	"specs": `Service kinds and their spec:
- app: {kind:app, image:"nginx:1"} or {kind:app, git:{repo:"owner/name", branch?}, build?:{builder: dockerfile|railpack, command?, start?, context?, args?, secrets?}}. Git apps build with their Dockerfile, or with Railpack when there is none; build.command and build.start override what Railpack detects; Railpack apps get PORT = the first domain's port.
- static site: {kind:static, git:{repo}, static:{output?, spa?}}, built the same way, or build.builder "none" to publish the files as they are (as the panel's Drop page does). The proxy serves the files, no container; rolling back to a build still on the server is instant.
- worker: an app without domains.
- database: see the databases topic. bucket: see the buckets topic. compose: a compose stack from Git; compose.project names the project of a stack that already runs, to take it over with its volumes.
App extras: env {NAME: value or reference}, domains [{host, port, paths?}], preDeploy (a sh -c command run once per deploy in the new image before it gets traffic, e.g. migrations), cron ([{name, schedule:"*/15 * * * *" or "@daily", command, timeout?}] in one-off containers of the deployed image), ports ([{port, public?, public6?}] raw TCP published on the server; public 0 lets Passify pick one), limits ({cpus:0.5, memory:512} MiB), stopGrace (seconds before a stopping container is killed, default 10), init:true (a tiny init as PID 1 that passes SIGTERM on, for node/python/shell apps that ignore it and are otherwise killed on every deploy), volumes ([{name, target}], or {external, target} for a Docker volume that was there before), health ({path, port?}, asked before a new container gets traffic), aliases (extra names on the network), networks (existing Docker networks to join). Cron and port changes apply without a restart.
Several services can share a host on different paths (SPA on "/", API on "/api"); a host+path two services claim is refused.`,

	"addresses": `Domains: spec.domains [{host, port, paths?}]. Passify creates DNS records when it manages the zone (domains tool shows each record's state) and gets certificates once the domain points here. To move a live domain here without a gap, get its certificate first: call_operation proxy.certificates.issue {"host"} (needs the zone connected).
Automatic addresses: when the instance has a platform domain (overview shows it), every routed domain also answers at <service>-<environment>-<project>.<platform domain>; a domain entry with no host ({port}; compose also {port, target}) gets only that automatic address, and a static site with no domains at all gets it by itself. Apps, workers, databases, buckets and compose stacks with no domains get no address. Without a platform domain there are no automatic addresses.
The urls in overview and get_service list what a service answers at. ${{web.url}} gives another service a service's public address.
Options per domain, all off by default:
- redirect {to: "example.com", permanent?: true} sends visitors on, keeping path and query; that entry has no port. www to the bare domain: add {host: "www.example.com", redirect: {to: "example.com"}}. permanent is remembered by browsers, so leave it out until it's known to be right.
- access "password" or "signin" (a Passify sign-in) protects the domain; the generated address is then protected the same way unless an entry of its own says access "public". allow ["203.0.113.0/24"] lets only those addresses in; open ["/api/webhooks"] leaves path prefixes open to everyone. The password is never in the spec: a person sets it on the Domains tab or with passify domains password <service>; don't ask for it in the chat.
- headers {name: value} on every response; strictHttps true tells browsers to use only HTTPS there for a year.
- uptime {path?, status?} asks the address every minute and alerts after three failures and when it's back: call_operation services.uptime shows the history.`,

	"databases": `A database is dedicated or shared:
- dedicated {kind:database, database:{engine: postgres|mysql|mariadb|mongo|redis, version}}: its own server and volume, any engine, extra databases (database.databases [{name}]), ports, limits, other servers.
- shared {kind:database, database:{engine:"postgres", shared:true, connections?}}: a database and login of its own on the one Postgres server Passify runs for the instance. Cheap for small apps, but it shares that server's CPU, memory, version and restarts; no extra databases, ports, limits or other server; connections caps open connections (default 20).
Passify generates passwords (and names the shared database and its login). Other services use ${{db.url}} (postgres://, mysql://, mongodb:// or redis://; also .user .password .name .host .port, and ${{db.<database>.url}} for an extra database); get_service on the database lists them under provides.
A new major version of a dedicated Postgres, MySQL or MariaDB is refused as a plain spec change, because it can't read the old files: run services.database.upgrade {"version":"18"} with call_operation instead. It copies everything into a new volume, compares both and only then switches; the database is unavailable meanwhile, so ask the person first. The old data stays 7 days: services.kept lists it, services.kept.restore goes back to it.
A Postgres, MySQL or MariaDB inside a compose stack can become a database service of its own with its data: services.databases lists them, services.databases.move with {"plan":true} shows the changed compose file and what to check. Show that to the person, say that the stack is stopped during the copy, and ask first. When the file is in Git the stack stays stopped until a file without the database is deployed, so have that change ready to push.
Shared or dedicated is fixed once created: to switch, create the other kind and restore a backup into it.
Backups: the backups tool turns on a daily dump per database (backups service=X enabled=true); overview flags databases and buckets with none. Copies go to the server's storage locations (S3, SFTP or a mounted folder; operations storage.*), or to those named with storage=[…]; a location that is down gets its missing copies later.`,

	"buckets": `A bucket ({kind:bucket, bucket:{shared?, name?, quota?, region?}}) is S3-compatible storage.
- shared:true: a bucket and key of its own on the one storage server Passify runs for all shared buckets, on the main server. Costs no extra container. Passify names the bucket; no limits, ports or server of its own.
- without shared: a storage server of its own, on any server (spec.server), with limits.
Shared or dedicated is fixed once created. quota is in GiB (0 = none). Region is us-east-1 unless bucket.region says otherwise; use ${{files.region}} rather than assuming it.
Other services use ${{files.endpoint}}, ${{files.bucket}}, ${{files.accessKeyId}}, ${{files.secretAccessKey}}, ${{files.region}}, ${{files.publicEndpoint}}, ${{files.publicUrl}} (also the AWS_* and S3_* names, e.g. ${{files.AWS_SECRET_ACCESS_KEY}}). get_service on the bucket lists them under provides. A domain on port 3900 exposes the S3 API, on 3902 the files publicly.
Back it up with the backups tool (service=X enabled=true): a daily copy of its files, taken while it runs. A restore writes them into a running bucket, the same or another, over files with the same name; other files stay.`,

	"variables": `References: ${{env.NAME}} is a project variable of the service's environment; ${{db.url}}, ${{db.<database>.url}}, ${{svc.host}}, ${{web.url}}, ${{files.endpoint}}… point at other services of the same environment. They resolve at deploy time; get_service shows whether each resolves and what a service provides; create_service and update_spec plans report broken ones.
Secrets never pass through the conversation:
- Private images need a registry login (registries.list shows which exist): a person adds it under Settings → Integrations → Image registries, or with passify registries add; never ask for the token here. To deploy another tag of an image service: deploy with image. CI gets a deploy token limited to its services (Settings → Access → Deploy tokens).
- Secrets nobody has to know (session keys, signing salts, JWT keys): generate on create_service or update_spec, e.g. generate: {CMS_SECRET: "base64:32", IMGPROXY_KEY: "hex:64", SIGNING_KEY: "ed25519"}. Passify stores them as project variables of the environment (an existing value is kept) and points env at them. Formats: token (default), hex, base64, alphanumeric, each with optional :length (8-512; bytes for base64). Key pairs: ed25519 (PEM, or ed25519:base64 for the raw seed and public key), p256 (ES256, PEM), rsa / rsa:3072 / rsa:4096 (PEM): NAME holds the private key and NAME_PUBLIC the public key. The variables tool's generate does the same per environment without touching a spec.
- Values a person must supply (API keys from another dashboard): declare them with variables require: {NAME: "where it comes from"} and reference ${{env.NAME}}; the person fills them in on the project's Variables tab, and services that use them can't deploy until then. Never ask a person to paste a secret into the chat.
Secret values are shown as "<hidden>"; leave "<hidden>" in a spec to keep the stored value. The variables tool also copies, moves, promotes or links values between environments and services without revealing them.`,

	"uploads": `To deploy files from your machine or sandbox (a built site, a folder not in Git) use deploy upload=true (or create_service upload=true). It returns a single-use URL (15 min) and a shell command: fill in <folder> and run it. In a git checkout it sends what git would (tracked files, plus untracked ones .gitignore doesn't exclude); in an ignored build folder (dist/) or outside git, everything but .git and node_modules; never .env files. The upload answers with the deploy operation and warns if the archive held .env files or node_modules.
The upload becomes the service's source (Git pushes stop redeploying it). For a built static site upload the output folder with output='.'. Never base64 files into a tool call.
Where the passify CLI is installed and signed in, "passify deploy <service> --dir <folder>" (one existing service, honours .gitignore and .dockerignore) or "passify up <folder>" (a folder with passify.json) uploads, deploys and follows the log in one step.`,

	"changes": `To change a service: update_spec with patch (a JSON merge patch: objects merge, null removes a key, arrays replace), e.g. patch: {env: {API_URL: "https://…", OLD: null}}; or spec with the whole spec from get_service. Without apply you get the plan: the diff, its effect (none, routes, redeploy or rebuild) and warnings (broken references, data left behind on a server move). Then call again with apply=true, and deploy=true to roll it out.
Deploy, restart, stop, start, rollback and delete return an operation id; pass wait=true or use get_operation to follow it. Over the hosted MCP one call waits at most 45 s, then returns progress: call get_operation with wait=true again.
deploy is refused while an input the service references has no value.`,

	"servers": `spec.server ("name" from servers.list; empty = the main server) runs any service (app, worker, database, bucket, static site, compose stack) on another server joined over the WireGuard mesh. The main server still builds images and serves every domain, and services in one environment reach each other by name across servers (any TCP port the container listens on; shared Postgres too; a compose stack as <stack>-<service> on the ports its domains and TCP ports target).
Changing server starts the service fresh there and nothing is copied: volumes, database data and bucket files stay on the old server, and the update_spec plan lists them under warnings. To take the data along use services.move instead (call_operation with plan:true first: size, what it replaces, which services are deployed again); the service is away while its data is copied, and any failure starts it again where it was. Show the person what stays behind, or the plan of the move, before you do either. Bind-mounted folders and external volumes never move. Shared Postgres databases can't move to other servers.
A server with status unreachable or offline can't be driven: services on it show state unreachable, and calls about them fail at once. To give up on it, move its services to another server or delete them with force=true, then servers.remove.`,

	"operations": `Everything the other tools don't cover (environments, DNS providers, the Cloudflare tunnel, alerts, GitHub, updates, volumes, restores, servers…) is reachable with find_operations, then call_operation. Destructive operations need confirm=true after the person said yes.
For work that takes many calls (copy 12 variables and redeploy what changed), write one run_script.
Updating Passify itself (call_operation system.update with body {"release":"vX.Y.Z"}) restarts it: ask the person in the conversation first, naming the version and summing up what it changes (system.release, versions), and call it only after they say yes.`,
}

func (t *tools) guide(_ context.Context, _ *sdk.CallToolRequest, in guideIn) (*sdk.CallToolResult, any, error) {
	topic := strings.ToLower(strings.TrimSpace(in.Topic))
	if g, ok := guideTopics[topic]; ok {
		return text(g), nil, nil
	}
	names := make([]string, 0, len(guideTopics))
	for k := range guideTopics {
		names = append(names, k)
	}
	sort.Strings(names)
	if topic != "" && topic != "?" {
		return nil, nil, fmt.Errorf("no topic %q; topics: %s", topic, strings.Join(names, ", "))
	}
	return text("Topics: " + strings.Join(names, ", ") + ". Call find_operations with topic set to one of them."), nil, nil
}
