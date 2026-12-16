// Package catalog describes every operation of Passify's HTTP API: name,
// method, path, description. The MCP server and the CLI are generated from
// it, and a test keeps it in step with the API's router.
package catalog

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Route is one API operation.
type Route struct {
	Name        string `json:"name"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description"`
	Destructive bool   `json:"destructive,omitempty"`
}

// Routes is every authenticated API route an agent may call. {id} accepts a
// service id or "project.environment.name"; {ref} a project id or name.
var Routes = []Route{
	{"health", "GET", "/api/v1/health", "Liveness check; needs no token.", false},
	{"auth.session", "GET", "/api/v1/auth/session", "Panel sign-in state (cookie sessions; agents use the bearer token).", false},
	{"auth.provider.get", "GET", "/api/v1/auth/oidc", "Panel sign-in with an OpenID Connect provider: issuer, client ID, allowed groups, redirect URI. Never returns the secret.", false},
	{"auth.provider.set", "PUT", "/api/v1/auth/oidc", "Set up panel sign-in with an OpenID Connect provider. Body {name, issuer, clientId, clientSecret, groups, readOnlyGroups, allowAnyone}; groups get full access, readOnlyGroups read-only (someone in both: full); some group is required unless allowAnyone is true. A blank clientSecret keeps the saved one. Checks the issuer's discovery document.", true},
	{"auth.provider.remove", "DELETE", "/api/v1/auth/oidc", "Turn off panel sign-in with the OpenID Connect provider; password and token keep working.", true},
	{"auth.readonly_token.get", "GET", "/api/v1/auth/viewer-token", "Whether a read-only token exists (it signs in to the panel, CLI or MCP with role viewer: reads with secrets hidden, no changes).", false},
	{"auth.readonly_token.create", "POST", "/api/v1/auth/viewer-token", "Make or replace the read-only token; the answer shows it once. Replacing signs out whoever used the old one.", true},
	{"auth.readonly_token.remove", "DELETE", "/api/v1/auth/viewer-token", "Turn the read-only token off and sign out whoever used it.", true},
	{"deploy_tokens.list", "GET", "/api/v1/deploy-tokens", "Deploy tokens for CI: name, the services each may deploy, when it was last used. Never returns a token.", false},
	{"deploy_tokens.create", "POST", "/api/v1/deploy-tokens", `Make a token that can only deploy the named services and follow those deploys (pass it to CI as PASSIFY_TOKEN). Body {"name","services":["project.environment.name"]}. The answer shows it once.`, false},
	{"deploy_tokens.remove", "DELETE", "/api/v1/deploy-tokens/{id}", "Remove a deploy token; it stops working at once.", true},
	{"dokploy.list", "GET", "/api/v1/dokploy", "What Dokploy runs on this server and what became of it: apps, databases and stacks with their domains, volumes and warnings. state: dokploy (not imported), imported, passify (taken over).", false},
	{"dokploy.import", "POST", "/api/v1/dokploy/{name}/import", `Make a service from something Dokploy runs: image, variables, volumes, domains, database logins. Changes nothing that runs. Body {"project","environment","name"}; a missing project or environment is created, name defaults to the suggested one.`, false},
	{"dokploy.takeover", "POST", "/api/v1/dokploy/{name}/takeover", "Run an imported service here instead of in Dokploy, with the same image and data, reachable under its old name too. An app without a volume overlaps; anything that writes to a volume is down for a few seconds. If it fails, Dokploy runs it again.", true},
	{"dokploy.giveback", "POST", "/api/v1/dokploy/{name}/giveback", "Undo a takeover: Dokploy runs the service again and it stops here.", true},
	{"registries.list", "GET", "/api/v1/registries", "Saved logins for private image registries: host and user name, never the password.", false},
	{"registries.set", "PUT", "/api/v1/registries/{host}", `Save the login for a private registry (ghcr.io, docker.io, registry.example.com:5000), after trying it. Body {"username","password"}; password may be a token. Used for every pull: images, base images of builds, compose stacks.`, false},
	{"registries.remove", "DELETE", "/api/v1/registries/{host}", "Forget a registry login; private images there can't be pulled any more.", true},
	{"auth.sessions.list", "GET", "/api/v1/auth/sessions", "Signed-in panel browsers: who, how, from where, last seen.", false},
	{"auth.sessions.revoke", "DELETE", "/api/v1/auth/sessions/{id}", "Sign one panel browser out.", true},
	{"auth.apps.list", "GET", "/api/v1/auth/apps", "Connected apps (assistants approved over OAuth): name, who approved it, last used; and the MCP address to connect new ones.", false},
	{"auth.apps.disconnect", "DELETE", "/api/v1/auth/apps/{id}", "Disconnect an app: its tokens stop working at once.", true},
	{"auth.sessions.revoke_all", "POST", "/api/v1/auth/sessions/revoke", `Sign out every panel browser. Body {"keepCurrent"?}. Bearer-token agents are not affected.`, true},

	{"projects.list", "GET", "/api/v1/projects", "List projects with their environments.", false},
	{"projects.create", "POST", "/api/v1/projects", `Create a project (gets a "production" environment). Body {"name"}.`, false},
	{"projects.get", "GET", "/api/v1/projects/{ref}", "One project with all its services (spec + live status).", false},
	{"projects.delete", "DELETE", "/api/v1/projects/{ref}", "Delete an empty project. Fails while it still has services.", true},
	{"environments.create", "POST", "/api/v1/projects/{ref}/environments", `Add an environment to a project, empty or cloned. Body {"name","from"?,"overrides"?:{"NAME":"value"},"deploy"?}. from clones that environment: every service and shared variable; custom hosts become generated hosts under the platform domain (paths kept), and variables naming a mapped host get the new one. overrides set shared variables ("" removes one). deploy deploys the clone, databases first.`, false},
	{"environments.delete", "DELETE", "/api/v1/projects/{ref}/environments/{env}", "DESTRUCTIVE: remove an environment and all its services and containers; ?purge=1 also deletes their volumes (always for previews). Runs in the background.", true},
	{"projects.activity", "GET", "/api/v1/projects/{ref}/activity", "A project's activity feed: who changed or deployed what, when.", false},
	{"previews.get", "GET", "/api/v1/projects/{ref}/previews", "A project's pull request previews: settings (base environment, databases empty or from the latest backup, seed command, time limit, cap, sleep, protection, variable overrides), the repositories they follow, whether the GitHub App has what previews need, and each open preview (pull request, state, services, addresses, last request).", false},
	{"previews.settings", "PUT", "/api/v1/projects/{ref}/previews", `Set a project's preview rules. Body {"enabled","base","database":"empty"|"backup","seedService","seedCommand","ttlHours","max","sleepMinutes","protection":"signin"|"password"|"none","password","overrides":{"NAME":"value or ${{preview.url}}"}}. A blank password keeps the saved one. Opened pull requests in a repository the base builds from then get environment pr-<n>.`, false},
	{"previews.create", "POST", "/api/v1/projects/{ref}/previews", `Open or redeploy the preview of an open pull request now (the webhook does this on its own). Body {"number","repo"?}.`, false},
	{"previews.delete", "DELETE", "/api/v1/projects/{ref}/previews/{number}", "DESTRUCTIVE: remove a pull request's preview with its data now; GitHub is told. It comes back on the next push.", true},
	{"previews.wake", "POST", "/api/v1/projects/{ref}/previews/{number}/wake", "Start a sleeping preview.", false},
	{"previews.sleep", "POST", "/api/v1/projects/{ref}/previews/{number}/sleep", "Stop a preview's services until its next request.", false},
	{"environments.variables.get", "GET", "/api/v1/projects/{ref}/environments/{env}/variables", "Shared variables of an environment (used by services as ${{env.NAME}}) and which services use each.", false},
	{"environments.variables.replace", "PUT", "/api/v1/projects/{ref}/environments/{env}/variables", `Replace an environment's shared variables. Body {"vars":{...},"revision"?}. Returns which services to redeploy.`, false},
	{"variables.get", "GET", "/api/v1/projects/{ref}/variables", "Every shared variable of a project across its environments: set or missing, a fingerprint (equal values share one; values are never returned), which services use it, required inputs and the inputs still needed.", false},
	{"variables.set", "PUT", "/api/v1/projects/{ref}/variables", `Set or remove shared variables in any environments, leaving the rest. Body {"values":{"production":{"NAME":"…"}},"unset"?:{"production":["NAME"]}}. Returns the grid and which services to redeploy.`, false},
	{"variables.transfer", "POST", "/api/v1/projects/{ref}/variables/transfer", `Copy, move, promote or link variables without revealing them. Body {"mode":"copy|move|promote|link","from":{"environment","service"?},"to":{"environment","service"?},"names"?:[…],"rename"?,"overwrite"?,"namesOnly"?}. No service means the environment's shared variables. promote: service variable → shared, the service keeps ${{env.NAME}}. link: adds NAME=${{env.NAME}} to a service. namesOnly: copy names between environments as required inputs.`, false},
	{"variables.require", "PUT", "/api/v1/projects/{ref}/inputs/{name}", `Declare a required input: a shared variable a person fills in. Body {"description"} says where the value comes from. Services that reference it can't deploy until it has a value in their environment.`, false},
	{"variables.unrequire", "DELETE", "/api/v1/projects/{ref}/inputs/{name}", "Remove an input declaration; values already set stay.", false},

	{"stack.get", "GET", "/api/v1/projects/{ref}/environments/{env}/stack", "Whether an environment follows a stack file (passify.json): repository, branch, path, auto-apply on push, the last sync (commit, time, error) and which fields of each service come from the file.", false},
	{"stack.link", "PUT", "/api/v1/projects/{ref}/environments/{env}/stack", `Make an environment follow a stack file in a repository. Body {"repo":"owner/name","branch"?,"path"?:"passify.json","auto"?:true}; repo "" unlinks. While linked, the environment is managed by the file: creating, editing (services.save_spec, variables of a service), renaming and deleting the services it names are refused with code managed_by_file (deploys, restarts, rollbacks, logs, backups and project variables still work); unlink to edit by hand. Linking applies nothing; auto applies the file on every push that changes it, and pull request previews of the environment use the pull request's version.`, false},
	{"stack.plan", "POST", "/api/v1/projects/{ref}/environments/{env}/stack/plan", `What applying the stack file would do, without saving: per service create/update/unchanged with the diff, inputs and whether each has a value, services the file doesn't name. Body {}: the linked file; {"file": {...} or "text"}: that file; {"upload": id}: passify.json in an upload.`, false},
	{"stack.apply", "POST", "/api/v1/projects/{ref}/environments/{env}/stack/apply", `Apply the stack file: declare its inputs (generating those marked generate when they have no value), create the services it names, set the fields it names on existing ones (variables merge by name), and deploy what changed, databases first (deploy:false to only save). Body as stack.plan, plus "values":{"NAME":"…"} for inputs. Services the file doesn't name are left alone.`, false},
	{"stack.export", "GET", "/api/v1/projects/{ref}/environments/{env}/stack/export", "Write a stack file from what an environment runs: services, builds, domains, references and required inputs. Values never go in (database passwords, build secrets, secret files, variables holding values): notes lists what stays in Passify. ?format=file downloads passify.json.", false},
	{"uploads.create", "POST", "/api/v1/uploads", "Upload a folder as a .tar.gz body (application/octet-stream, up to 512 MB) for passify up. Returns its id; a service builds from it with git.repo \"upload:<id>\", and stack.apply reads passify.json from it with {\"upload\": id}. Kept two weeks after nothing uses it.", false},
	{"templates.list", "GET", "/api/v1/templates", "Templates to start a project from: built-in ones (Postgres + Adminer, Umami, Uptime Kuma, n8n, Ghost) and your own. Each has its services, the inputs it asks for, and the stack file.", false},
	{"templates.save", "POST", "/api/v1/templates", `Save your own template. Body {"id"?,"file"}: a stack file with a "name" (and "description"); inputs and ${{env.NAME}} references instead of secret values. stack.export gives a file to start from.`, false},
	{"templates.delete", "DELETE", "/api/v1/templates/{id}", "Remove one of your templates. Built-in ones stay.", true},
	{"templates.use", "POST", "/api/v1/templates/{id}/use", `Start from a template: creates the project if it doesn't exist and the template's services in an environment. Body {"project","environment"?,"values"?:{"NAME":"…"},"repo"?,"branch"?,"deploy"?}. Inputs without a value are generated when the template marks them, else left for you (those services wait). repo is where source-built services build from.`, false},
	{"services.env", "GET", "/api/v1/services/{id}/env", "A service's variables with references resolved: what its containers get (passify run and passify env pull use it). Values are hidden from agents.", false},

	{"services.list", "GET", "/api/v1/services", "List services with spec and live status. Query: project, environment.", false},
	{"services.create", "POST", "/api/v1/services", `Create a service. Body {"project","environment"?,"name","spec","deploy"?,"inputs"?:{"NAME":"where the value comes from"},"ignoreStackFile"?}. Refused (managed_by_file) in an environment that follows a passify.json, and (repo_has_stack_file) for a Git repository that has one: follow the file with stack.link instead, or pass ignoreStackFile true. inputs declares required project inputs first; a service whose ${{env.…}} references have no value yet is created but not deployed, and missingInputs lists them. "upload": true (or {"context","output"}) creates an app or static site with no git or image that waits for a folder: the answer's upload has a single-use URL that deploys it (see services.upload_url). A Postgres database is dedicated ({"kind":"database","database":{"engine":"postgres","version":"17-alpine"}}) or shared ({"kind":"database","database":{"engine":"postgres","shared":true}}: a database and login on the instance's shared Postgres server).`, false},
	{"services.get", "GET", "/api/v1/services/{id}", "One service: spec, live status, pending changes, running operation.", false},
	{"services.plan", "POST", "/api/v1/services/{id}/plan", `Preview a spec change without saving it: returns the diff and its effect. Body {"spec"}.`, false},
	{"services.save_spec", "PUT", "/api/v1/services/{id}/spec", `Save a new spec revision; ?deploy=1 deploys it. Body {"revision","spec"}; revision guards concurrent edits.`, false},
	{"services.revisions", "GET", "/api/v1/services/{id}/revisions", "Spec history: every revision, which is current and which is deployed.", false},
	{"services.compose", "GET", "/api/v1/services/{id}/compose", "The generated docker compose file for a service.", false},
	{"services.references", "GET", "/api/v1/services/{id}/references", "The ${{...}} references in a service's variables and build args, and whether each resolves (no values).", false},
	{"services.upload_url", "POST", "/api/v1/services/{id}/upload-url", "A short-lived (15 min), single-use URL that deploys a folder to this app or static site without sending its bytes through the API client: the answer has the command to run (tar of the folder without .env files, node_modules or what .gitignore excludes, piped to curl -T - URL). The archive replaces the service's source (Git pushes stop redeploying it) and is the build context unless body {\"context\"} names a folder in it; static sites take {\"output\"} (\".\" for finished files). The upload answers with the deploy operation. The URL needs no token, so don't share it.", false},
	{"services.deploy", "POST", "/api/v1/services/{id}/deploy", `Deploy the current revision; ?rebuild=1 builds without cache. Body (optional) {"image"}: for an image service, deploy this tag or digest, saved as a new revision; fails if it can't be pulled. Returns an operation.`, false},
	{"services.rename", "POST", "/api/v1/services/{id}/rename", `Rename a service. Body {"name"}. A deployed one is redeployed under the new name (its operation is returned); refused for compose services and while another service uses ${{old.…}}.`, false},
	{"services.rollback", "POST", "/api/v1/services/{id}/rollback", `Re-apply an earlier revision as a new one and deploy it. Body {"deployment": op id} (from services.deployments), or {"revision"}, or {} for the last deployment that ran something else. Instant (no fetch or build) while that build is still on the server.`, false},
	{"services.deployments", "GET", "/api/v1/services/{id}/deployments", "Successful deploys, newest first: revision, commit, image or site build, which is live, and whether going back to it is instant.", false},
	{"services.stop", "POST", "/api/v1/services/{id}/stop", "Stop a deployed service's containers. Returns an operation.", false},
	{"services.start", "POST", "/api/v1/services/{id}/start", "Start a stopped service. Returns an operation.", false},
	{"services.restart", "POST", "/api/v1/services/{id}/restart", "Restart a deployed service's containers. Returns an operation.", false},
	{"services.delete", "DELETE", "/api/v1/services/{id}", "DESTRUCTIVE: remove a service and its containers; ?purge=1 also deletes its volumes (data loss).", true},
	{"services.logs", "GET", "/api/v1/services/{id}/logs", "Container logs as plain text. Query: tail (default 200, max 5000).", false},
	{"services.stats", "GET", "/api/v1/services/{id}/stats", "Resource usage (CPU, memory, …) per container, sampled now.", false},
	{"services.traffic", "GET", "/api/v1/services/{id}/traffic", "Traffic analytics of a service from the proxy: requests by status class (2xx–5xx), error rate, bandwidth, latency (avg, p50, p95, p99), unique visitors (bots excluded), a series, top paths (ids grouped as :id) and referring sites. Query: range=1h|24h|7d|30d (default 24h).", false},
	{"projects.traffic", "GET", "/api/v1/projects/{ref}/traffic", "A project's traffic added up (as services.traffic) plus each service's totals and a requests sparkline. Query: range=1h|24h|7d|30d, environment=<name> to narrow it.", false},
	{"traffic.settings.get", "GET", "/api/v1/system/traffic", "Whether traffic analytics are collected (on by default).", false},
	{"traffic.settings.set", "PUT", "/api/v1/system/traffic", `Turn traffic analytics on or off. Body {"enabled"}. Off: the proxy stops logging requests (previews still log for idle detection) and nothing new is counted; history stays until it ages out.`, false},
	{"services.volumes", "GET", "/api/v1/services/{id}/volumes", "A service's Docker volumes.", false},
	{"services.containers", "GET", "/api/v1/services/{id}/containers", "A service's containers with state, health and image.", false},
	{"services.terminal", "GET", "/api/v1/services/{id}/terminal", "WebSocket shell into a container (not usable through call).", false},
	{"services.jobs", "GET", "/api/v1/services/{id}/jobs", "A service's cron jobs: schedule, command, next run, whether the saved job is deployed, the run going now and the last 10 runs (operations; their logs via operations.logs). Also the server's time zone, which schedules use.", false},
	{"services.jobs.run", "POST", "/api/v1/services/{id}/jobs/{job}/run", "Run a deployed cron job now, outside its schedule. Returns the run's operation. Refused while that job is already running.", false},
	{"system.ports.get", "GET", "/api/v1/system/ports", "Published TCP ports: settings (IPv4 port ranges Passify picks from, with the NAT's external numbers), the server's addresses, and every published port with its service, IPv4/IPv6 ports, external port and whether it is listening.", false},
	{"system.ports.set", "PUT", "/api/v1/system/ports", `Set the IPv4 port ranges published ports come from. Body {"ipv4":[{"from":20000,"to":20019,"external"?:40000}]}; [] = any free port. For a NAT server, list the ports the provider forwards; IPv6 ports are free to choose.`, false},

	{"operations.list", "GET", "/api/v1/operations", "Recent operations (deploys, restarts, …). Query: service, project, limit, job (a cron job's runs; * for all jobs; without it cron runs are left out).", false},
	{"operations.get", "GET", "/api/v1/operations/{id}", "One operation: state (queued, running, succeeded, failed), steps, error, actor.", false},
	{"operations.logs", "GET", "/api/v1/operations/{id}/logs", "An operation's log lines. Query: after (line number) to page.", false},
	{"operations.cancel", "POST", "/api/v1/operations/{id}/cancel", "Cancel a running operation.", false},

	{"proxy.routes", "GET", "/api/v1/routes", "Every proxy route Caddy serves.", false},
	{"proxy.certificates", "GET", "/api/v1/certificates", "TLS certificates by host: the ones the proxy got itself, and the ones Passify got through DNS (dns: true; state issuing or error says how the last attempt went).", false},
	{"proxy.certificates.issue", "POST", "/api/v1/certificates", `Get a host's certificate through its connected DNS zone, before the host's DNS points here, so a domain that moves to this server has HTTPS from the first second. Body {"host":"shop.example.com"}. Runs in the background (about a minute): proxy.certificates shows the outcome. Renewed 30 days before it expires while a service routes the host.`, false},
	{"proxy.certificates.remove", "DELETE", "/api/v1/certificates/{host}", "Forget a certificate Passify got through DNS; the proxy gets its own again while the host is routed.", true},
	{"servers.list", "GET", "/api/v1/servers", "Machines Passify knows: the local server (id local), then remote servers that run as agents (remote, status online|offline|waiting, lastSeen), each with services (how many specs name it) and mesh (WireGuard: address, endpoint4/endpoint6, handshake seconds, joined, error). A service runs on a remote server when its spec.server names it.", false},
	{"servers.add", "POST", "/api/v1/servers", `Add a remote server. Body {"name"}. Returns a one-time agent token, the command to run there (passifyd agent -server … -token …) and an install one-liner. The agent reports metrics every 15 s and joins the WireGuard mesh; then services can run there (spec.server).`, false},
	{"servers.remove", "DELETE", "/api/v1/servers/{id}", "Remove a remote server, its metrics and its place in the mesh; its agent token stops working. Refused while service specs name it.", true},
	{"servers.rename", "PATCH", "/api/v1/servers/{id}", `Rename a server. Body {"name"}. A remote server's name is what spec.server says: every revision of every service placed there follows the new name, so nothing moves or redeploys. Returns services (how many) and, when a stack file (passify.json) still names the old one, a warning to edit it. id local renames how the main server is shown (any text; "" goes back to its host name).`, false},
	{"servers.mesh", "PUT", "/api/v1/servers/{id}/mesh", `How other servers reach this one over WireGuard (id local for the main server). Body {"listenPort": UDP port (default 51820), "endpoint4": "host:port" over IPv4 (NAT: the forwarded port), "endpoint6": "[addr]:port", "noIPv6": bool}. Empty endpoints are detected.`, true},
	{"servers.metrics", "GET", "/api/v1/servers/{id}/metrics", "A server's history (local or a remote server id): CPU %, load, memory, disks, disk and network throughput, and CPU and memory per service. Query: range=1h|6h|24h|7d|30d; up to 360 averaged points, plus the latest sample.", false},
	{"platform.get", "GET", "/api/v1/system/platform-domain", "The platform domain: every routed service also answers at <service>-<environment>-<project>.<domain> (custom hosts too, keeping their paths), through one wildcard DNS record and a wildcard certificate Passify gets itself. Returns the domain, the certificate and DNS state, and the generated hosts.", false},
	{"platform.set", "PUT", "/api/v1/system/platform-domain", `Set the platform domain. Body {"domain":"apps.example.com"}; "" removes it. A connected DNS zone (Cloudflare) for it lets Passify write *.<domain> and get the wildcard certificate: a proxied CNAME to the Cloudflare Tunnel when the tunnel serves that zone (Cloudflare's free certificate covers only one level, so use the zone itself, e.g. example.com, or buy an Advanced Certificate), else DNS-only records at this server. Custom domains under it keep their own records. A static site with no domains answers at its generated host.`, false},
	{"platform.certificate.renew", "POST", "/api/v1/system/platform-domain/certificate", "Get a new wildcard certificate for the platform domain now (it renews on its own 30 days before expiry).", false},
	{"appearance.get", "GET", "/api/v1/appearance", "How this instance looks: its name (shown in the panel, tab, installed app and alert emails), theme (graphite = dark default, paper = light, neon = cyberpunk, ivory = minimal retro light, lagoon = deep teal), accent color, spacing and corner percentages, and its icon. Needs no sign-in.", false},
	{"appearance.set", "PUT", "/api/v1/appearance", `Rename or restyle this instance. Body {"name","theme":"graphite"|"paper"|"neon"|"ivory"|"lagoon","accent":"#rrggbb"|"" (theme default),"density":80-125,"radius":0-150}; the icon is kept.`, false},
	{"appearance.icon.set", "PUT", "/api/v1/appearance/icon", `Set the instance icon. Body {"png": base64 square PNG >= 192 px (512 is best), "kind":"letter"|"image","letter","color":"#rrggbb"} (letter and color for kind letter, so the panel can edit it).`, false},
	{"appearance.icon.clear", "DELETE", "/api/v1/appearance/icon", "Go back to the Passify icon.", false},
	{"system.shared_postgres", "GET", "/api/v1/system/shared-postgres", "The shared Postgres server that shared databases live on: whether it runs, its version, how many databases it holds and their size, and which services use it.", false},
	{"system.get", "GET", "/api/v1/system", "Passify itself: version, platform, whether it can update itself, the last update.", false},
	{"alerts.get", "GET", "/api/v1/system/alerts", "Where notifications go (devices subscribed in the panel with Web Push, email via SMTP or Resend, a webhook; secrets never shown), what raises one (failed operations, low disk), and the latest sent with per-destination results.", false},
	{"alerts.set", "PUT", "/api/v1/system/alerts", `Set notification settings. Body {"email":{"provider":"smtp"|"resend","from","to":[...],"smtp":{host,port,username,password,security:"starttls"|"tls"|"none"},"resendApiKey"}|null,"webhookUrl","failedOperations","diskFreePercent","cpuPercent","memoryPercent","restarts"}; blank secrets keep the saved ones; rules left out keep their values.`, false},
	{"alerts.test", "POST", "/api/v1/system/alerts/test", `Send a test notification to every destination, or only {"channel":"push"|"email"|"webhook"} or {"device":id}. Returns each destination's result.`, false},
	{"alerts.devices.add", "POST", "/api/v1/system/alerts/devices", `Subscribe a browser to push notifications. Body: its PushSubscription JSON {"endpoint","keys":{"p256dh","auth"}} plus "label"?. The panel does this; agents rarely need to.`, false},
	{"alerts.devices.remove", "DELETE", "/api/v1/system/alerts/devices/{id}", "Stop sending notifications to a device.", false},
	{"system.prune", "POST", "/api/v1/system/prune", "Remove old built images (keeps the running one and 2 newest per service), dangling images and build cache older than a week. Returns what was removed.", true},
	{"backups.get", "GET", "/api/v1/backups", "Both backup systems: Passify's own (system: schedule, destination, runs) and client apps (apps: destination, which services have something to back up and their policies, runs). S3 secrets are never shown.", false},
	{"backups.system.set", "PUT", "/api/v1/backups/system", `Backups of Passify itself (its data directory; always kept on this server too). Body {"enabled","hour","keepLocal","keepDays","storage":"<location id>"|""}.`, false},
	{"backups.apps.set", "PUT", "/api/v1/backups/apps", `Where client app backups go. Body {"local","keepLocal","keepDays","storage":"<location id>"|""}; at least one of local or storage.`, false},
	{"backups.policy.set", "PUT", "/api/v1/backups/apps/services/{id}", `What of one service is backed up, and when. Body {"enabled","hour","databases":[...],"volumes":[...]}; naming nothing removes the policy. Nothing of an app is backed up without one.`, false},
	{"services.databases", "GET", "/api/v1/services/{id}/databases", "Databases found in a compose stack (official postgres, mysql, mariadb or mongo images): engine, version, their databases, and whether each is adopted for logical backups.", false},
	{"services.databases.adopt", "PUT", "/api/v1/services/{id}/databases/{name}", `Adopt a compose stack's database service (name = its compose service) for logical backups, or release it. Body {"adopted":true|false}. Adopting adds its databases to the service's daily backup policy as "<name>/<db>" instead of its data volume; the stack itself is not changed.`, false},
	{"logs.get", "GET", "/api/v1/logs", "The log history integration: whether it is set up, which store (victorialogs or loki, run here or elsewhere), and the logs project's services.", false},
	{"logs.setup", "POST", "/api/v1/logs", `Set up (or change) log history: Vector ships every Passify container's output to a store. Body {"store":"victorialogs"|"loki","url":"<your store, empty = Passify runs VictoriaLogs>","retention":"30d","user","password"}. Creates and deploys services in the "logs" project.`, false},
	{"logs.remove", "DELETE", "/api/v1/logs", "Forget the log history integration. The logs project's services keep running until that project is deleted.", true},
	{"services.logs.history", "GET", "/api/v1/services/{id}/logs/history", "Search a service's log history (needs log history set up). Query: q (text the line contains), since (1h, 24h, 7d), limit (default 500). Newest first.", false},
	{"storage.list", "GET", "/api/v1/storage", "Storage locations (S3 buckets) that backups can use, with which backup systems use each. Secrets are never returned.", false},
	{"storage.create", "POST", "/api/v1/storage", `Add a storage location; it is checked by uploading, listing and deleting a small file first. Body {"name","endpoint","region","bucket","prefix","accessKeyId","secretAccessKey"}.`, false},
	{"storage.update", "PUT", "/api/v1/storage/{id}", `Change a storage location (checked first). Same body as storage.create; a blank secretAccessKey keeps the saved one.`, false},
	{"storage.test", "POST", "/api/v1/storage/test", `Check S3 settings without saving them. Body as storage.create, plus "id" to use that location's saved secret when secretAccessKey is blank.`, false},
	{"storage.delete", "DELETE", "/api/v1/storage/{id}", "Remove a storage location that no backup system uses. Files already in the bucket stay.", true},
	{"backups.run", "POST", "/api/v1/backups/run", `Start a backup now. Body {"kind":"system"} or {"kind":"apps","services":[ids]?} (no services: every enabled policy). Poll GET /api/v1/backups for the result.`, false},
	{"backups.key", "GET", "/api/v1/backups/key", "The key backups are encrypted with; needed to restore them on another server. Agents get it redacted.", false},
	{"backups.download", "GET", "/api/v1/backups/{kind}/runs/{run}/files/{file}", "Download one encrypted backup file still on the server.", false},
	{"backups.restore", "POST", "/api/v1/backups/restore", `DESTRUCTIVE unless newDatabase: restore a file from an app backup into a service. Body {"run","file","service"} plus {"database","newDatabase"?} for a pg-… dump or {"volume"} for a vol-… archive (service must be stopped). newDatabase=true creates the database first (a trial restore). Returns an operation.`, true},
	{"backups.drills.get", "GET", "/api/v1/backups/drills", "Restore drills: when they run (weekly by default), the history with each restored file's result (tables and rows, files, secrets opened) and whether automatic updates may go ahead (gate: the last drill passed within 8 days).", false},
	{"backups.drills.set", "PUT", "/api/v1/backups/drills", `When restore drills run. Body {"enabled","weekday":0-6 (0 = Sunday),"hour":0-23}.`, false},
	{"backups.drills.run", "POST", "/api/v1/backups/drills/run", "Start a restore drill now: the newest copy of every backed-up file is read (from S3 when it went offsite), decrypted and restored into throwaway containers with no network, then removed. Poll backups.drills.get for the result.", false},
	{"system.panel_domain.set", "PUT", "/api/v1/system/panel-domain", `Give the panel its own domain, routed by the proxy (and the tunnel). Body {"host"}; "" removes it.`, false},
	{"system.release", "GET", "/api/v1/system/release", "Whether a newer Passify release is on GitHub. Query: fresh=1.", false},
	{"system.release_repo.set", "PUT", "/api/v1/system/release-repo", `The GitHub repository releases come from. Body {"repo": "owner/name"}; "" = default.`, false},
	{"system.update", "POST", "/api/v1/system/update", `Install a new passifyd and restart. Body {"release":"v1.2.3"} (no body or {} = the latest release; the answer's "to" says which version), {"url","sha256"?} or the binary (application/octet-stream). Running operations block it. Assistants: get the person's explicit yes in the conversation for this exact version first, then call with confirm=true.`, true},
	{"system.autoupdate.get", "GET", "/api/v1/system/auto-update", "Automatic updates: whether they're on, the hour, the last daily check (current, waiting and why, installing, failed) and whether the restore-drill gate would let an update through now.", false},
	{"system.autoupdate.set", "PUT", "/api/v1/system/auto-update", `Turn automatic updates on or off. Body {"enabled","hour":0-23}. Once a day in that hour Passify installs a newer release itself, only if nothing is running, the last restore drill passed and a fresh backup of Passify succeeds first; a version that doesn't start is rolled back.`, true},
	{"events", "GET", "/api/v1/events", "Server-Sent Events stream of operation updates and log lines (not usable through call).", false},

	{"dns.get", "GET", "/api/v1/dns", "DNS overview: provider connections, the public address records point at, and per-host status.", false},
	{"dns.connections.add", "POST", "/api/v1/dns/connections", `Connect a DNS provider. Body {"provider":"cloudflare","name","token"}.`, false},
	{"dns.connections.remove", "DELETE", "/api/v1/dns/connections/{id}", "Disconnect a DNS provider. Passify stops managing its records.", true},
	{"dns.address.set", "PUT", "/api/v1/dns/address", `Set the public IPs records point at. Body {"ipv4","ipv6"}.`, false},
	{"dns.address.detect", "POST", "/api/v1/dns/address/detect", "Detect this server's public IPs.", false},
	{"dns.sync", "POST", "/api/v1/dns/sync", "Apply DNS records for every domain now.", false},
	{"dns.takeover", "POST", "/api/v1/dns/takeover", `DESTRUCTIVE: overwrite an existing DNS record Passify did not create so it points here. Body {"host"}.`, true},
	{"tunnel.get", "GET", "/api/v1/dns/tunnel", "Cloudflare Tunnel state: status, edge connections, hosts served through it.", false},
	{"tunnel.create", "POST", "/api/v1/dns/tunnel", `Create a Cloudflare Tunnel for a DNS connection and start cloudflared; that account's domains move to it. Body {"connectionId","name"?}.`, false},
	{"tunnel.restart_agent", "POST", "/api/v1/dns/tunnel/agent", "Make sure the cloudflared container is running with the current tunnel token.", false},
	{"tunnel.delete", "DELETE", "/api/v1/dns/tunnel", "Stop cloudflared and delete the tunnel; domains go back to A records (needs the public IP set).", true},
	{"dns.records.list", "GET", "/api/v1/dns/zones/{zone}/records", "Every DNS record in a connected zone, marking the ones Passify made.", false},
	{"dns.records.delete", "DELETE", "/api/v1/dns/zones/{zone}/records/{id}", "DESTRUCTIVE: delete one DNS record from a connected zone, even one Passify didn't make.", true},

	{"github.get", "GET", "/api/v1/github", "GitHub App connection state, with the push webhook's (hook). Query: fresh=1 to ask GitHub again.", false},
	{"github.manifest", "POST", "/api/v1/github/manifest", "Start creating the GitHub App (manifest flow).", false},
	{"github.connect", "POST", "/api/v1/github/connect", "Finish connecting the GitHub App.", false},
	{"github.repos", "GET", "/api/v1/github/repos", "Repositories the GitHub App can read.", false},
	{"github.detect", "GET", "/api/v1/github/detect", "Detect how to build a repository (Dockerfile, compose, …). Query: repo, branch.", false},
	{"github.webhook.set", "PUT", "/api/v1/github/webhook", "Point the GitHub App's push webhook at this Passify. Body: {publicUrl?}, default the panel domain. GitHub's own settings still need Active ticked (app page), then the Push event (Permissions & events, shown only once Active): the answer's hook gives the links.", false},
	{"github.disconnect", "DELETE", "/api/v1/github", "Disconnect the GitHub App. Private repositories stop building.", true},
}

// Search ranks routes by how many query words appear in their method,
// path or description. An empty query lists everything.
func Search(query string) []Route {
	words := strings.Fields(strings.ToLower(query))
	type scored struct {
		r Route
		n int
		i int
	}
	var hits []scored
	for i, r := range Routes {
		hay := strings.ToLower(r.Name + " " + r.Method + " " + r.Path + " " + r.Description)
		n := 0
		for _, w := range words {
			if strings.Contains(hay, w) {
				n++
			}
		}
		if len(words) == 0 || n > 0 {
			hits = append(hits, scored{r, n, i})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].n != hits[b].n {
			return hits[a].n > hits[b].n
		}
		return hits[a].i < hits[b].i
	})
	out := make([]Route, len(hits))
	for i, h := range hits {
		out[i] = h.r
	}
	return out
}

var paramRe = regexp.MustCompile(`\{([a-z]+)\}`)

// Params lists a route's path parameters, e.g. [id] or [ref env].
func (r Route) Params() []string {
	var out []string
	for _, m := range paramRe.FindAllStringSubmatch(r.Path, -1) {
		out = append(out, m[1])
	}
	return out
}

// Fill puts args into the path parameters (escaped) and returns the path
// without the /api/v1 prefix, the args left over, and any missing parameter.
func (r Route) Fill(args map[string]string) (path string, rest map[string]string, missing []string) {
	rest = map[string]string{}
	used := map[string]bool{}
	path = strings.TrimPrefix(r.Path, "/api/v1")
	path = paramRe.ReplaceAllStringFunc(path, func(m string) string {
		k := m[1 : len(m)-1]
		v := strings.TrimSpace(args[k])
		if v == "" {
			missing = append(missing, k)
			return m
		}
		used[k] = true
		return url.PathEscape(v)
	})
	for k, v := range args {
		if !used[k] {
			rest[k] = v
		}
	}
	return path, rest, missing
}

// ByName finds an operation.
func ByName(name string) (Route, bool) {
	name = strings.TrimSpace(name)
	for _, r := range Routes {
		if r.Name == name {
			return r, true
		}
	}
	return Route{}, false
}

// Stream reports operations that answer with a stream or a download
// rather than one value.
func (r Route) Stream() bool {
	return r.Name == "services.terminal" || r.Name == "events" || r.Name == "backups.download"
}
