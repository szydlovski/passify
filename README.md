# Passify

A small, opinionated deploy panel for your own servers: Git → Dockerfile →
container → HTTPS domain, plus Compose stacks and Postgres. The HTTP API is
the product; the panel, CLI and MCP server are clients of it.

See [docs/PLAN.md](docs/PLAN.md) for scope and decisions.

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
| `PASSIFY_PASSWORD` | | panel password (or first line of `data/panel-password`); the API token always signs in too |
| `PASSIFY_PANEL` | `web/dist` if built | directory of the built panel the daemon serves |
| `PASSIFY_GITHUB_TOKEN` | | fallback for private repos and ghcr.io; prefer connecting the GitHub App in Settings |
| `PASSIFY_WEBHOOK_SECRET` | | manual webhooks; the GitHub App brings its own secret |
| `PASSIFY_PROBE_DIRECT` | true in Docker | HTTP health probes by container IP |

## Running it on a server

`scripts/install.sh` sets Passify up on Ubuntu/Debian with systemd. The panel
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
else's wrong passwords don't lock you out.

**Sign-in.** Sessions are stored server-side: Settings → Signed-in browsers
signs out one browser, the others, or everyone. Rotating `data/api-token`
still signs everyone out. Sign-in with Pipeville ID needs the groups that may
use the panel (or an explicit "anyone the provider lets in").

**Backups** (Backups page). Every night (03:00 server time by default) Passify
saves a consistent copy of its data directory (`passify.db`, `master.key`,
`api-token`, …) and a `pg_dump` of every Postgres database, encrypts each
with the key in `data/backup.key`, reads it back to check it, keeps the last
3 runs in `data/backups/` and uploads them to S3-compatible storage (R2, B2,
AWS, RustFS) for 14 days. **Copy the backup key off the server** (Backups →
Show key): without it the backups can't be read.

Restoring:

```sh
# a whole server, from the data archive
sudo systemctl stop passify
sudo /opt/passify/passifyd backup restore-data -key key.txt -force data.tar.gz.pfyb /opt/passify/data
sudo systemctl start passify
# then deploy the services, and restore each database from the Backups page
# (try it into a new database first)

# any single file, for pg_restore or tar
passifyd backup decrypt -key key.txt pg-acme.production.db-db.dump.pfyb db.dump
```

Named volumes of non-Postgres services (ntfy, rustfs) are not in the backups
yet.

**Alerts** (Settings → Alerts) go to an ntfy topic and/or a JSON webhook:
failed deploys, rollbacks and restarts, failed backups, and less than 10 %
free disk on the data or Docker disk. **Image cleanup** runs daily (and from
the Server page): it keeps the image each service runs plus its two newest,
and removes the rest, dangling images and build cache unused for a week.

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
  "env":{"DATABASE_URL":"postgres://…@db:5432/app"},
  "domains":[{"host":"crm.example.dev","paths":["/api","/auth"],"port":7600}],
  "autoDeploy":true}}

# a database: password is generated; GET the service for its connection string
POST /api/v1/services {"project":"acme","name":"db","deploy":true,"spec":{"kind":"postgres","postgres":{"version":"17-alpine"}}}

# preview a change, then apply and deploy it
POST /api/v1/services/acme.production.api/plan {"spec":{…}}
PUT  /api/v1/services/acme.production.api/spec?deploy=1 {"revision":3,"spec":{…}}

POST /api/v1/services/{id}/deploy | stop | start | restart
POST /api/v1/services/{id}/rollback {"revision":2}
GET  /api/v1/services/{id}/logs?tail=200&follow=1
GET  /api/v1/operations/{op}            GET /api/v1/operations/{op}/logs
GET  /api/v1/events                     (SSE: operation updates and log lines)
```

Errors always look like
`{"error":{"code":"busy","message":"…","hint":"…","operationId":"op_…"}}`.

## MCP server for agents

`passify-mcp` lets Claude (or any MCP client) drive Passify over stdio. It
is a client of the API above, sends `X-Passify-Actor: Claude via MCP`, and
never shows secret values: env vars, build secrets/args and passwords come
back as `<hidden>`, and leaving `<hidden>` in a spec keeps the stored value.

Tools: `list_projects`, `list_services`, `get_service`, `create_service`,
`update_spec` (always plans first; `apply=true` saves, `deploy=true` rolls
out), `deploy` (`rebuild=true` skips the cache), `service_lifecycle`
(restart/stop/start), `rollback`, `get_operation` (`wait=true` follows to the
end), `service_logs`, `service_stats`, `domains`, and the destructive
`delete_service` and `dns_takeover`. `search_api` + `call_api` reach every
other route.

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

## Layout

```
cmd/passifyd        daemon entry point
cmd/passify-mcp     MCP server for agents (stdio)
internal/spec       service spec, validation, plan diff
internal/store      SQLite state, revisions, operations
internal/ops        operation runner and event hub
internal/engine     Docker: build, deploy, health, compose, routes
internal/proxy      Caddy config rendering and admin API
internal/api        HTTP API and GitHub webhook
internal/mcp        MCP tools over the HTTP API
```
