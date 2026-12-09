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
| `PASSIFY_LISTEN` | `127.0.0.1:7171` | API address |
| `PASSIFY_HTTP_PORT` / `PASSIFY_HTTPS_PORT` | `80` / `443` | public ports |
| `PASSIFY_ACME_EMAIL` | | Let's Encrypt account email |
| `PASSIFY_PASSWORD` | | panel password (or first line of `data/panel-password`); the API token always signs in too |
| `PASSIFY_PANEL` | `web/dist` if built | directory of the built panel the daemon serves |
| `PASSIFY_GITHUB_TOKEN` | | fallback for private repos and ghcr.io; prefer connecting the GitHub App in Settings |
| `PASSIFY_WEBHOOK_SECRET` | | manual webhooks; the GitHub App brings its own secret |
| `PASSIFY_PROBE_DIRECT` | true in Docker | HTTP health probes by container IP |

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
