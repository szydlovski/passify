# Passify

A small, opinionated deploy panel for your own servers: Git → Dockerfile (or
Railpack, with no Dockerfile at all) → container → HTTPS domain, plus static
sites served straight from the proxy, Compose stacks and databases (Postgres,
MySQL, MariaDB, MongoDB, Redis). The HTTP API is
the product; the panel, CLI and MCP server are clients of it.

See [docs/PLAN.md](docs/PLAN.md) for scope and decisions. The user docs and landing page live in [site/](site/) (`cd site && pnpm dev`).

## Run it locally

Needs Go 1.27+, Docker, and `git` on PATH.

```sh
go build -o passifyd ./cmd/passifyd
PASSIFY_HTTP_PORT=18080 PASSIFY_HTTPS_PORT=18443 ./passifyd
```

On first start it creates `data/` with the SQLite database, the master key
that seals secrets, and `data/api-token`. It also starts a `passify-caddy`
container.

| Variable | Default | |
|---|---|---|
| `PASSIFY_DATA` | `data` | state directory |
| `PASSIFY_LISTEN` | `127.0.0.1:7171` | API and panel address. Keep loopback on any server the internet reaches |
| `PASSIFY_PROXY_LISTEN` | Docker bridge gateway, same port | where the proxy container reaches the panel when `PASSIFY_LISTEN` is loopback; `off` disables it |
| `PASSIFY_TRUSTED_PROXIES` | | extra addresses/CIDRs allowed to set `X-Forwarded-For`/`-Proto` (loopback and Passify's own Caddy and cloudflared always are) |
| `PASSIFY_HTTP_PORT` / `PASSIFY_HTTPS_PORT` | `80` / `443` | public ports |
| `PASSIFY_ACME_EMAIL` | | Let's Encrypt account email |
| `PASSIFY_PANEL` | `web/dist` if built | directory of the built panel the daemon serves |
| `PASSIFY_GITHUB_TOKEN` | | fallback for private repos and ghcr.io; prefer connecting the GitHub App in Settings |
| `PASSIFY_WEBHOOK_SECRET` | | manual webhooks; the GitHub App brings its own secret |
| `PASSIFY_CADDY_ADMIN` | | unset: Caddy's admin API is a unix socket in `data/caddy-admin`. Set (e.g. `tcp`, or a URL) to publish it on `127.0.0.1:PASSIFY_ADMIN_PORT` instead, for Docker Desktop. Apps on the edge network can then reconfigure the proxy: development only |
| `PASSIFY_PROBE_DIRECT` | true in Docker | HTTP health probes by container IP |

## Running it on a server

One line on a fresh Ubuntu/Debian server (amd64 or arm64):

```sh
curl -fsSL https://github.com/szydlovski/passify/releases/latest/download/install.sh | sudo bash
```

It checks the machine first (architecture, memory, disk, whether something
else holds ports 80/443), installs Docker when missing, downloads the latest
release's `passifyd` and checks its sha256, and sets up `passify.service`
with a rollback unit. Running it again upgrades in place (the old binary
stays as `passifyd.prev`). `… | sudo bash -s -- --version X.Y.Z` installs a
given release, `sudo ./install.sh ./passifyd` a binary you built,
`PASSIFY_REPO=owner/name` a fork's releases. While the repository is
private, add a token that can read it: `… | sudo PASSIFY_GITHUB_TOKEN=… bash`.

**Updates.** Server → Passify shows when a newer release is out and installs
it (download, checksum, a `--version` check, swap, restart; a version that
doesn't start is put back by `passify-rollback.service`). Tick **Install new
releases automatically** to let Passify do it once a day in an hour you
pick, but only when nothing is running, the last restore drill passed and a
fresh backup of Passify succeeded right before; otherwise it waits a day and
says why (and alerts once per version). Development builds never update
themselves. Agents on other servers follow the main server's version by
themselves.

The panel
listens on `127.0.0.1:7171` only: it controls Docker, so it never goes on
the internet over plain HTTP. Reach it one of two ways:

- **SSH tunnel:** `ssh -L 7171:127.0.0.1:7171 you@server`, then open
  http://localhost:7171.
- **HTTPS domain:** set a panel domain in Settings. Caddy serves it with a
  certificate and reaches passifyd on the Docker bridge address
  (`PASSIFY_PROXY_LISTEN`), which only containers on the server can reach.
  If a host firewall (ufw) blocks traffic from containers to the host, allow
  the edge network to port 7171.

Only loopback, Passify's Caddy and cloudflared containers, and
`PASSIFY_TRUSTED_PROXIES` may say who the client is (`X-Forwarded-For`) or
that it used HTTPS (`X-Forwarded-Proto`); from anyone else those headers are
ignored. The sign-in backoff follows the real client address, so someone
else's wrong tokens don't lock you out.

**First run.** Overview shows a Get started checklist until each step is
done: connect GitHub, add backup storage, save the backup key, deploy a first
service. Hide closes it for good in that browser.

**Domains.** The Domains page lists every host the proxy answers for, with
one status each: Working, Local (`*.localhost`), DNS not managed, Stopped, or
a DNS problem. Open a domain for its routes (several services can share a
host; the longest matching path wins), HTTPS and DNS records. A domain works
once its DNS points at the server; Let's Encrypt certificates follow on their
own. With Cloudflare connected, Passify writes the records.

**Platform domain** (Settings → Server). Set one, say `apps.example.com`,
and every routed service also answers at
`<service>-<environment>-<project>.apps.example.com`, with no DNS work per
service: Passify keeps one `*.apps.example.com` record (DNS only, not
proxied) in the connected Cloudflare zone and gets one wildcard certificate
from Let's Encrypt through a DNS challenge, renewed 30 days before it
expires (`PASSIFY_ACME_EMAIL` sets the ACME contact). A service can use only
its platform address: Domains → Add platform address. Copies of an
environment and previews get their addresses here.

**Environments.** New environment can start as a copy of another: every
service's settings and the shared variables are copied, databases and
volumes start empty, and custom domains become platform addresses, with
variables that mention the old addresses rewritten to the new ones.

**Pull request previews** (project → Previews). Turn them on and every pull
request on a repo the project builds from gets `pr-<number>`, a copy of the
base environment (production by default). Services whose watched paths the
pull request touches are built from its branch; the rest reuse the base's
images. Databases start empty (an optional seed command runs once) or from
the base's latest app backup. GitHub gets a deployment with a View
deployment button and one pull request comment, kept up to date, listing the
addresses. Pushing redeploys; closing or merging removes the preview and its
data. Rules per project: at most N at once (3), removed some hours after the
last push (72), put to sleep after idle minutes (the next request wakes it),
and who may open them: people signed in to the panel (default), a shared
password, or anyone. Variable overrides can use `${{preview.url}}`,
`${{preview.host}}`, `${{preview.number}}` and `${{preview.branch}}`. The
GitHub App needs **Pull requests** and **Deployments** (read and write) and
the **Pull request** event; the Previews tab says what's missing.

**Sign-in.** There is one secret: the API token in `data/api-token` (keep it
in your password manager), plus Pipeville ID or another OpenID Connect
provider if you set one. Sessions are stored server-side: Settings → Signed-in browsers
signs out one browser, the others, or everyone. Rotating `data/api-token`
still signs everyone out. Sign-in with Pipeville ID needs the groups that may
use the panel (or an explicit "anyone the provider lets in").

**Backups** (Backups page) are two separate systems with the same pattern.
Both encrypt each file with the key in `data/backup.key`, read it back to
check it, and keep it on this server and/or in a storage location: an
S3-compatible bucket (R2, B2, AWS, RustFS) added once under Settings →
Integrations → Storage and picked by each system. Both may share one bucket
(files go under `<prefix>system/` and `<prefix>apps/`). **Copy the backup key off the server** (Backups → Show key):
without it the backups can't be read.

- **Passify itself**, automatic: every night (03:00 server time by default)
  a consistent copy of its data directory (`passify.db` via SQLite's
  `VACUUM INTO`, `master.key`, `api-token`, …). The last 3 runs stay in
  `data/backups/system/` as a best effort; pick a storage location so they survive
  losing the server (14 days by default). No app data is in it.
- **Client apps**, opt-in: nothing is backed up until you pick, per service,
  which databases (`pg_dump`, `mysqldump`, `mongodump`; Redis as its volume) and named volumes (a tar of the
  volume) to keep and at what hour. Large volumes you don't need stay out.
  They go to `data/backups/apps/`, a storage location, or both, with their own settings.
  A compose stack that runs an official `postgres`, `mysql`, `mariadb` or
  `mongo` image shows it on its Backups tab: **Adopt** it and its databases
  are dumped with the credentials from the stack's environment (named
  `<compose service>/<database>`) instead of a tar of their volume. The stack
  itself is not changed.

Restoring:

```sh
# Passify on a new server, from its data archive (system/<run>/data.tar.gz.pfyb)
sudo systemctl stop passify
sudo /opt/passify/passifyd backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/passify/data
sudo systemctl start passify
# then deploy the services, and restore their databases and volumes from the
# Backups page (try a database into a new one first; stop a service before
# restoring its volume)

# any single file, for pg_restore or tar
passifyd backup decrypt -key key.txt pg-acme.production.db-db.dump.pfyb db.dump
```

**Restore drills** (Backups → Restore drills) prove that backups come back.
Every Sunday at 05:00 (adjustable) and on demand (`passify drill run`),
Passify takes the newest copy of every backed-up file, reads it from S3 when
the run went offsite (the copy that matters once the server is gone),
decrypts it and restores it somewhere harmless: Passify's data archive is
unpacked to a temporary folder, its database must pass SQLite's integrity
check and every stored secret must open with the restored master key;
database dumps load into a throwaway server of the same engine and version
with no network (tables and rows counted); volume archives unpack in a
throwaway container (files counted). Everything is removed afterwards. A
failed drill sends a critical alert, and automatic updates wait for a
passing one. The release workflow runs the same drills against real
Postgres, MariaDB and MongoDB before it publishes anything.

**More servers** (Servers → Other servers → Add server). Other machines run
the same binary as an agent; Add server prints a one-line install
(`install.sh --agent <panel> <token> <binary>`, a `passify-agent` systemd
unit) and the plain `passifyd agent -server … -token …` command. An agent
reports CPU, memory, disks, network and Docker every 15 s, and joins a
WireGuard mesh with the main server and every other agent:

- **Placement.** A service's Settings → Server (or `"server": "<name>"` in
  its spec or `passify.json`, or `passify move <service> <server>`) runs an
  app, worker, database or bucket there. Compose stacks and static sites stay
  on the main server. The main server still builds images (they reach the
  other server through a registry only the mesh can pull from) and still
  serves every domain: Caddy sends the traffic over the mesh. Logs, the
  terminal, metrics, cron jobs, pre-deploy commands, backups and restores
  work the same on every server.
- **Names work across servers.** Every service gets its own address in the
  mesh (`10.209.<server>.<n>`), and its server relays that address's ports to
  the live container, so `db:5432` or `${{db.url}}` reaches a database on
  another server unchanged. A service that is deployed before the one it
  calls finds it anyway; when a service moves to another server, redeploy
  the services that call it by name (the deploy log lists them).
- **Moving.** Stateless services move with a redeploy: the new container
  starts on the new server, traffic switches, the old one is removed. A
  database, bucket or anything with volumes doesn't move by a spec edit:
  back it up, create a new service on the other server and restore there.
- **The mesh** is `10.209.0.0/16` on interface `passify0`: the kernel's
  WireGuard when there is one, otherwise WireGuard built into passifyd.
  Each server's Mesh card sets its UDP port (default 51820) and the
  `host:port` others send to over IPv4 and IPv6; empty ones are detected
  (public addresses on its interfaces, or where its reports come from).
  Behind NAT, enter the public address and the forwarded UDP port; a server
  with IPv6 is reached over IPv6 by every server that has it too. One
  reachable side is enough: a server behind NAT calls out and keeps the
  tunnel open. The agent's control API (Docker, probes, relays) listens only
  on its mesh address and needs a key only the main server has. Agents need
  root, Docker and `ip` (iproute2). Where iptables is present, Passify
  inserts `INPUT` rules for the WireGuard port and for traffic arriving on
  `passify0`, so a default-deny firewall such as ufw doesn't cut the mesh;
  a cloud provider's firewall still needs the UDP port opened by hand.
  `PASSIFY_MESH=off` turns it all off.
- Servers list in the CLI: `passify machines`.

**Log history** (Settings → Integrations → Log history). The Logs tab
streams recent output from Docker (`json-file`, 10 MB × 3 per container).
For history across restarts and deploys, one click deploys
[Vector](https://vector.dev) and [VictoriaLogs](https://docs.victoriametrics.com/victorialogs/)
as services of a `logs` project (or Vector alone, shipping to your own
VictoriaLogs or Loki). Vector reads the Docker logs of every Passify
container, and each service's Logs tab gets a History view that searches
them. Passify itself stores no logs.

**Notifications** (Settings → Notifications). The panel is a PWA: in each
browser where you press "Turn on notifications" (on iPhone, add Passify to
the Home Screen first) alerts arrive as Web Push notifications, encrypted
for that browser and signed with the server's own VAPID key, so no account
with a notification service is needed. Push needs the panel on HTTPS (its
domain) or `localhost` (the SSH tunnel). Alerts can also go by email, through
an SMTP server or Resend, and to a JSON webhook. They cover failed deploys,
rollbacks and restarts, failed backups, and less than 10 % free disk on the
data or Docker disk. "Send a test notification" sends one to every device,
email and webhook and shows how each went, so you can check your phone from
your computer. **Image cleanup** runs daily (and from
the Server page): it keeps the image each service runs plus its two newest,
and removes the rest, dangling images and build cache unused for a week.

## Metrics

passifyd samples the server every 15 s: CPU, load, memory, disk use of the
data and Docker directories, disk and network throughput, and CPU and memory
per service. Samples are kept a day, then as 5-minute averages for 30 days,
in Passify's own database (so they're in its backup). The Server page charts
them over 1 hour to 30 days and lists the services using the most;
`GET /api/v1/servers/local/metrics?range=24h` returns the same. Alerts (Settings
→ Alerts) fire when the 5-minute CPU or memory average reaches a threshold
(90 % by default) and when a container keeps restarting. Host numbers come
from `/proc`, so metrics are collected on Linux only.

## Traffic analytics

Every request the proxy serves is counted per service from Caddy's access
log: requests by status class, server-error rate, bandwidth, latency (p50,
p95, p99 from a histogram), unique visitors, top paths (ids grouped as
`:id`) and referring sites. The service's **Traffic** tab and the project's
Traffic tab chart it over 1 hour to 30 days; `passify traffic
acme.production.web` prints it. Nothing leaves the server and no addresses
are stored: visitors are a HyperLogLog sketch per day over a hash salted
with a random value that is thrown away after two days. Bots and scripts are
counted but kept out of visitors. Caddy's own HTTP → HTTPS redirects are not
counted. Minutes are kept 48 hours, hours (with paths) and days 90 days.
Settings → Server turns it off.

## Appearance

Running several Passify instances for different purposes? Give each its own
look in **Settings → Appearance**: a name (shown in the sidebar, the browser
tab, the sign-in page, the installed app and alert emails, whose subject
starts with `[name]`), an icon (the Passify mark, one or two letters on a
color, or an uploaded image), and one of two themes, **Graphite** (dark) or
**Paper** (light), adjusted with an accent color and spacing and corner
sliders. Changes preview on the whole panel before you save them. The look is
served inside the page, so it is right from the first paint;
`GET /api/v1/appearance` returns it and `PUT /api/v1/appearance` sets it.

## Workers, cron jobs, pre-deploy, limits

- **Workers** are apps without a domain: queue consumers, bots, schedulers.
  New service → Worker, from a repository (with its own start command) or an image.
- **Cron jobs** (`"cron": [{"name","schedule","command","timeout"?,"paused"?}]`)
  run a command on a schedule in a one-off container of the deployed image,
  with the service's variables, volumes and network. Schedules are cron
  expressions in the server's time zone (`CRON_TZ=…` to pick another) or
  `@hourly`/`@daily`/`@every 10m`. A run still going makes the next skip.
  The Cron jobs tab shows the last runs with logs and has Run now;
  `passify jobs <service>` and `passify jobs run <service> <job>` too. A
  failed run sends the "operation failed" alert.
- **Pre-deploy** (`"preDeploy": "npx prisma migrate deploy"`) runs once per
  deploy, in a one-off container of the new image, before it gets traffic. If
  it fails, the deploy stops and the running version keeps serving.
- **Limits** (`"limits": {"cpus": 0.5, "memory": 512}`, MiB) cap an app,
  database or bucket, and its pre-deploy and cron runs.

## TCP ports

`"ports": [{"port": 5432, "public"?: 21001, "public6"?: 5432}]` publishes a
container port as raw TCP: passifyd listens and forwards each connection to
the running container, so deploys switch over without closing the port.
Leave `public` out and Passify picks one: from the IPv4 ranges in **Settings →
Server → TCP ports** when you set them, else the container's own port when
free. On a NAT server, list the ports your provider forwards there (with the
outside number when the NAT maps them differently, e.g. 40000-40019 →
20000-20019); IPv6 has every port, so `public6` can keep the usual one.
Changing ports restarts nothing. Clones and previews don't copy ports.

## Buckets

`{"kind": "bucket", "bucket": {"quota"?: 10}}` runs S3-compatible storage
(Garage, an internal detail: clients never see the name) with one bucket and a
generated key. Other services connect with `${{files.endpoint}}`, `${{files.bucket}}`,
`${{files.accessKeyId}}`, `${{files.secretAccessKey}}` and `${{files.region}}`
(path-style). A domain on port 3900 exposes the S3 API; on port 3902 it serves
the bucket's files read-only to anyone, like a CDN. Its data volume is backed
up like any other.

`{"kind": "database", "database": {"engine": "postgres", "shared": true}}` is
a shared database: a database and login of its own (named by Passify) on one
Postgres server Passify runs for the whole instance (`passify-postgres`,
created on first use, joined to each environment as
`shared-postgres.internal`). Cheap, but it shares that server's resources,
version and restarts; `connections` caps its logins (default 20). Fixed once
created.

## API in one minute

Send `Authorization: Bearer $(cat data/api-token)`. Agents should also send
`X-Passify-Actor: Claude via MCP` so the activity feed says who did what.
Services can be addressed by id or as `project.environment.name`.

```sh
# a project (gets a "production" environment)
POST /api/v1/projects {"name":"acme"}

# an app built from GitHub, deployed right away
POST /api/v1/services
{"project":"acme","name":"api","deploy":true,"spec":{
  "kind":"app",
  "git":{"repo":"owner/repo","branch":"main","watchPaths":["apps/api/**"]},
  "build":{"dockerfile":"apps/api/Dockerfile","target":"api","args":{"NODE_ENV":"production"}},
  "env":{"DATABASE_URL":"${{db.url}}"},
  "domains":[{"host":"crm.example.dev","paths":["/api","/auth"],"port":7600}],
  "autoDeploy":true}}

# no Dockerfile? Railpack detects the language and builds it ("builder" is
# optional: auto picks the Dockerfile when there is one, else Railpack).
# Railpack apps get PORT set to the first domain's port.
POST /api/v1/services
{"project":"acme","name":"web","deploy":true,"spec":{
  "kind":"app","git":{"repo":"owner/next-app"},"build":{"builder":"railpack","start":"npm start"},
  "domains":[{"host":"web.example.dev","port":3000}]}}

# a static site: built like an app (Railpack finds Vite, Astro, CRA, Angular
# or plain HTML), then only the files are kept and the proxy serves them
POST /api/v1/services
{"project":"acme","name":"site","deploy":true,"spec":{
  "kind":"static","git":{"repo":"owner/site"},
  "static":{"output":"dist","spa":true,"headers":{"Content-Security-Policy":"default-src 'self'"}},
  "domains":[{"host":"www.example.dev"}]}}

# a database: password is generated; GET the service for its connection string
POST /api/v1/services {"project":"acme","name":"db","deploy":true,"spec":{"kind":"database","database":{"engine":"postgres","version":"17-alpine"}}}

# preview a change, then apply and deploy it
POST /api/v1/services/acme.production.api/plan {"spec":{…}}
PUT  /api/v1/services/acme.production.api/spec?deploy=1 {"revision":3,"spec":{…}}

POST /api/v1/services/{id}/deploy | stop | start | restart
GET  /api/v1/services/{id}/deployments   (what each deploy put live; "instant": still on the server)
POST /api/v1/services/{id}/rollback {"deployment":"op_…"} | {"revision":2} | {}
GET  /api/v1/services/{id}/logs?tail=200&follow=1
GET  /api/v1/operations/{op}            GET /api/v1/operations/{op}/logs
GET  /api/v1/events                     (SSE: operation updates and log lines)
```

A rollback whose build is still on the server is instant: nothing is fetched
or built. An app starts the earlier image (health check, then traffic); a
static site only points the proxy at the earlier build. Passify keeps the
last five builds of each static site and a few images per app.

Errors always look like
`{"error":{"code":"busy","message":"…","hint":"…","operationId":"op_…"}}`.

## MCP server for agents

passifyd serves MCP over Streamable HTTP at `/mcp`. To connect an assistant,
give it the address, e.g. `https://passify.example.com/mcp` (the Agents page
shows yours):

- Claude: Settings → Connectors → Add custom connector.
- Claude Code: `claude mcp add --transport http passify https://passify.example.com/mcp`.

The assistant registers itself and sends you to the panel to approve it
(OAuth 2.1: dynamic client registration, authorization code with PKCE).
It then acts with your access; its work shows up as "Claude for
you@example.com" in Deployments and activity, and the Agents page lists
connected apps and disconnects them. App tokens work only at `/mcp`, last an
hour and refresh for 30 days after last use; rotating the API token ends them
all. Agents can also send the API token as a bearer.

Secret values never reach the assistant: env vars, build secrets/args and
passwords come back as `<hidden>`, and leaving `<hidden>` in a spec keeps the
stored value.

15 tools: `overview` (what runs and what needs attention), `get_service`,
`create_service`, `update_spec` (always plans first; `apply=true` saves,
`deploy=true` rolls out), `deploy`, `service_action` (restart, stop, start,
rollback), `get_operation` (`wait=true` follows to the end), `service_logs`,
`variables` (set, require, copy/move/promote/link without values), `domains`,
`backups`, `delete_service`; `find_operations` and `call_operation` reach
every API operation by name; `run_script` runs a short JavaScript program
that calls operations itself (`api.call(name, args, body)`, `api.wait(op)`),
sandboxed, with a time limit. Destructive operations need `confirm=true` (or
`allowDestructive` for a script).

`passify-mcp` is the same server over stdio, for local use:

```sh
go build -o passify-mcp ./cmd/passify-mcp     # passify-mcp.exe on Windows
```

Configuration (environment or flags): `PASSIFY_URL` (default
`http://127.0.0.1:7171`), and the token from `PASSIFY_TOKEN`, a file in
`PASSIFY_TOKEN_FILE`, or `$PASSIFY_DATA/api-token` (`PASSIFY_DATA` defaults to
`data`, relative to where the server starts, so give an absolute path).

Claude Code:

```sh
claude mcp add passify --scope user \
  --env PASSIFY_DATA=/path/to/passify/data -- /path/to/passify/passify-mcp
```

Claude Desktop (`claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "passify": {
      "command": "C:\\path\\to\\passify\\passify-mcp.exe",
      "env": { "PASSIFY_DATA": "C:\\path\\to\\passify\\data" }
    }
  }
}
```

Everything it starts shows up in Deployments with actor "Claude via MCP".

## Stack file (passify.json)

A repository can describe its services in `passify.json` at its root. Each
service is a spec in the API's shape; the file sets only the fields it names,
so what you add in the panel (a custom domain, a variable holding a secret)
stays. Variables merge by name. Secrets never go in the file: name them as
`inputs` and reference them as `${{env.NAME}}`.

```json
{
  "name": "acme",
  "inputs": {
    "STRIPE_KEY": "Stripe dashboard → Developers → API keys",
    "SESSION_KEY": { "description": "cookie signing key", "generate": true }
  },
  "services": {
    "db":  { "database": { "engine": "postgres", "version": "17" } },
    "api": { "build": { "builder": "railpack", "context": "api" },
             "git": { "watchPaths": ["api/**"] },
             "env": { "DATABASE_URL": "${{db.url}}", "STRIPE_KEY": "${{env.STRIPE_KEY}}",
                      "PUBLIC_URL": "${{web.url}}" },
             "domains": [{ "host": "acme.example.com", "paths": ["/api"], "port": 8080 }] },
    "web": { "kind": "static", "domains": [{ "host": "acme.example.com" }] }
  }
}
```

Services that build from source build from the repository the file is in
(or the folder `passify up` sent). `${{web.url}}` is a web service's public
address, so services can point at each other in every environment and preview.

- **Follow it.** On an environment's Services tab: follow a repository's
  passify.json, review the plan (create, update with the diff, inputs still
  missing) and apply it. With auto on, a push that changes the file applies
  it and deploys what changed. A pull request that edits the file gets a
  preview with the edit: services whose part changed build from the pull
  request, new ones are created, custom hosts become generated ones.
- **Export.** Writes passify.json from what an environment runs, with
  references and input names only; it lists what stays in Passify
  (passwords, build secrets, variables holding values).
- **From repo.** A service's settings say which fields come from the file:
  editing those in the panel lasts until the next apply.
- **Templates.** A stack file with inputs. Projects → From template has
  Postgres + Adminer, Umami, Uptime Kuma, n8n and Ghost; save your own from
  Export. Inputs marked `generate` get a random value when left empty.

## CLI

`passify` signs in to a server once through the browser (the same OAuth flow,
with a one-off listener on 127.0.0.1) and keeps a token per server in your
config directory. Release pages carry builds for Linux, macOS and Windows.

```sh
go build -o passify ./cmd/passify
passify login https://passify.example.com
passify status                      # services and what needs attention
passify deploy acme.production.api  # follows the deploy log; --rebuild, --no-wait
passify logs acme.production.api -f
passify domains acme.production.api # its domains; domains add|remove <service> <host>
passify vars acme                   # set or missing per environment, never values
passify vars set acme production MODE=live
passify op --list volumes           # any operation in the API catalog…
passify op services.volumes id=acme.production.api
passify run copy-vars.js            # a script: api.call(name, args, body)
passify api GET /api/v1/system      # a raw request

# the local loop, from a project folder
passify link acme --create          # this folder is acme.production (.passify/link.json)
passify up                          # upload the folder, apply its passify.json, follow the deploys
passify up --plan                   # what it would change
passify run -- npm run dev          # a local command with the service's variables
passify env pull                    # the same variables into .env
passify stack export -o passify.json
passify stack link acme/app --branch main
passify templates                   # then: passify new umami stats
```

`passify up` needs no Git: it packs the folder (leaving out `.git`,
`node_modules`, `.env` files and whatever `.gitignore`, `.dockerignore` or
`.passifyignore` name), uploads it, and builds on the server exactly as from
a clone. A folder without passify.json deploys as one service: its Dockerfile
(port from `EXPOSE`), a static site if it is only files, else Railpack.
`passify run` and `env pull` get values with references resolved; a database
host is its name on the server's private network, so open a tunnel to reach it
from your machine. Agents through MCP see those values hidden.

The CLI's token opens the whole API, like the panel, so the consent page
says so. In CI, set `PASSIFY_SERVER` and `PASSIFY_TOKEN` (the API token)
instead of signing in. Add `--json` for machine-readable output.

## Layout

```
cmd/passifyd        daemon entry point
cmd/passify         the CLI
cmd/passify-mcp     MCP server for agents over stdio (passifyd serves /mcp)
internal/spec       service spec, validation, plan diff
internal/stack      passify.json: parse, overlay on specs, export, templates
internal/store      SQLite state, revisions, operations
internal/ops        operation runner and event hub
internal/engine     Docker: build, deploy, health, compose, routes
internal/proxy      Caddy config rendering and admin API
internal/api        HTTP API, OAuth for MCP clients, GitHub webhook
internal/catalog    every API operation by name, for the MCP and the CLI
internal/mcp        MCP tools over the HTTP API
internal/cli        the passify command
internal/metrics    server metrics history and alert rules
```
