# Passify — build plan

**North star:** run every service that is on Dokploy today, with a better engine
and a panel that feels finished.

## What Dokploy runs today (inventory, 2026-12-09)

One server, 25 services: 17 apps, 5 Postgres, 3 Compose stacks (plus 1 Postgres
counted twice in the overview). No remote servers.

| Feature | Used by | Passify |
|---|---|---|
| GitHub source, branch | 17 apps, 2 compose | ✅ GitHub App (manifest flow, installation tokens); personal token as fallback |
| Dockerfile build, custom path | 17 apps | ✅ |
| Multi-stage `target` | 3 (crafters) | ✅ |
| Build args | 13 | ✅ passed via env, not argv |
| Build secrets | 7 | ✅ BuildKit secrets, never in image history |
| Env vars | 14 apps, 2 compose | ✅ sealed at rest (AES-GCM) |
| Domains, Let's Encrypt HTTPS | 24 | ✅ Caddy automatic HTTPS |
| Path routing on a shared host (SPA on `/`, API on `/api`, `/auth`) | 7 domains, 3 hosts | ✅ most specific path wins |
| Named volumes | 5 apps, 5 Postgres | ✅ tied to service id |
| Host bind mounts (`/proc/meminfo`, cgroups) | 1 | ✅ |
| Push auto-deploy + watch paths | 16 | ✅ webhook, `*`/`**` globs |
| Compose from Git (path) | 2 | ✅ persistent checkout, `.env` next to file |
| Compose inline (raw) | 1 (ntfy) | ✅ |
| Compose domain → service + port | 4 | ✅ |
| Postgres 16 / 17 / 18 | 5 | ✅ (18's new data dir handled) |
| Swarm `dnsrr`, replicas=1 | all | n/a: plain Docker, no Swarm |

Not used by anything, so not planned: other git hosts, nixpacks/railpack/static
builders, registries, preview deployments, redirects, basic auth, middlewares,
resource limits, replicas > 1, Dokploy backups, build servers, stack mode.

## Engine decisions

- **Plain Docker, no Swarm.** One container per app, named
  `project-env-service-xxxxx`, labelled with `dev.passify.*`.
- **Desired state + revisions.** Every spec edit is a new revision; deploys
  apply a revision; rollback re-applies an old one as a new revision.
- **Operations.** Every change is an `op_…` with steps and a log. One
  operation per service at a time; a second click gets `409 busy` with the
  running op id. `Idempotency-Key` makes retries safe.
- **Zero downtime.** Start new → health check → switch Caddy → drain → remove
  old. Stateful services (volumes, Postgres) stop the old one first and restart
  it if the new one fails. Verified: 357 requests during a redeploy, 0 errors.
- **Health.** Docker HEALTHCHECK if the image has one (Postgres gets
  `pg_isready`); else HTTP probe when the daemon runs in Docker; else "stays up
  5 s without restarting". Crashes show the container's last 40 log lines.
- **Networks.** `passify` (edge, Caddy + all services) and one network per
  environment where services find each other by name (`db`, `api`).
- **Proxy.** Whole Caddy config regenerated and loaded atomically on every
  change; re-pushed every minute. Stopped services answer 503, unknown hosts 404.
- **Logs.** Container logs rotate (10 MB × 3), so disks don't fill up.

## Milestones

Done: engine, panel (direction D), GitHub App with searchable repo picker,
compose file view/edit, line-level plan diffs, stop grace (`stopGrace`,
default 10 s), panel sign-in (password or API token, signed cookie), the
daemon serving the built panel, and Cloudflare DNS: several connections,
records created and kept for routed domains, tagged per installation so a
dev Passify never touches production records (conflicts need an explicit
take-over).

### Road to Pipeville Suite

Pipeville Suite on Dokploy: 10 apps (5 APIs, 4 SPAs, the MCP server), one
shared Postgres (`pipeville-db`), and 3 compose stacks (ntfy inline,
logs-agent and rustfs from Git). Every feature they use is in the matrix
above, so what is left is running Passify for real, not engine features.

1. **Passify on a server.** `passifyd` serves the built panel itself
   (embedded `web/dist`) and runs as a container or systemd unit, with Caddy
   on 80/443 and real Let's Encrypt (not yet verified end to end). Dokploy's
   Traefik owns 80/443 on the current server, so this goes on a fresh server.
2. **Pipeville ID sign-in** (OIDC) next to the password/token sign-in, which
   stays as the way in while the identity provider is down — Passify hosts it.
3. **GitHub App, for real.** Create it from Settings with the server's public
   URL so push webhooks work; check a private clone and an auto-deploy.
4. **Import from Dokploy.** One command per project: read each service
   through Dokploy's API and create the Passify spec with env, build args,
   secrets, domains and watch paths. Ten Pipeville apps by hand is error-prone.
5. **Move the data.** `pg_dump | pg_restore` for `pipeville-db`; volume copy
   for rustfs and ntfy. Short write freeze per service, then switch DNS.
6. **MCP server** (12 core tools + code mode), so agents drive deploys.
   Done: `cmd/passify-mcp` (stdio), see the README.

Done since: production hardening — panel on loopback by default (reached
through its HTTPS domain or an SSH tunnel), forwarded headers trusted only
from Passify's own proxies, server-side revocable sessions, provider sign-in
limited to groups, one sign-in token, encrypted backups in two systems
(Passify's own data nightly, client apps' chosen databases and volumes on
their own schedules; local and/or S3, verified restore path), notifications
by Web Push to the panel installed as a PWA, email (SMTP or Resend) and
webhook (failed operations, failed backups, low disk), and daily image
cleanup.

Then, not blocking the move: HTTP health probes (come free with 1), a Slack
channel for notifications, remote servers.

## Cutover

Run Passify on a fresh server, import a project, point its DNS at the new
server, then delete it from Dokploy. Start with something small (ntfy), then
Freebies, then Pipeville Suite last.
