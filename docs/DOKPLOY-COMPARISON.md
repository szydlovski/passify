# Passify vs Dokploy — feature matrix

Status as of 2026-12-09. "Used" is what your Dokploy actually runs today (25
services across 6 projects). ✅ have · 🟡 partly · ❌ not yet · ➖ won't do.

## Sources and builds

| Dokploy | Used | Passify | Notes |
|---|---|---|---|
| GitHub provider | 17 apps, 2 compose | ✅ | GitHub App with repo search. |
| GitLab / Gitea / Bitbucket / plain Git | — | 🟡 | Any public `https://…git` URL clones today; private ones on other hosts need a token field. |
| Dockerfile (path, context, target) | 17 | ✅ | |
| Build args / build secrets | 13 / 7 | ✅ | Secrets go through BuildKit and never land in image layers. |
| Docker image (registry) | 0 | ✅ | ghcr.io private images through the GitHub App. Other private registries ❌. |
| Railpack | 0 | ❌ | Railway's successor to Nixpacks: BuildKit-based, good Node/Python/Go/static detection. **Best candidate** if we want "no Dockerfile" builds: it plugs into the same BuildKit we already use. |
| Nixpacks | 0 | ➖ | Railway's older builder, now in maintenance. Railpack replaces it. |
| Heroku / Paketo buildpacks | 0 | ➖ | Slow and heavyweight. Railpack covers the same need. |
| Static (serve a folder) | 0 | ❌ | Easy as a Railpack case, or a preset that wraps Caddy. |
| "Create env file" during build | — | ➖ | Copies runtime env into the build context. It leaks secrets into images, so build args and secrets are the right tools. |
| Compose from Git / raw | 2 / 1 | ✅ | Raw YAML is editable in the panel; YAML from Git is shown read-only. |
| Templates (one-click apps) | 0 | ❌ | Becomes "presets" in the new-service stepper. |

## Runtime

| Dokploy | Used | Passify | Notes |
|---|---|---|---|
| Deploy / Redeploy | all | ✅ | Zero-downtime with health checks. Dokploy stops and starts. |
| Reload (restart without rebuild) | — | ✅ | Called **Restart** here. |
| Rebuild (same commit, no cache) | — | ✅ | Added in this round. |
| Stop / Start | — | ✅ | Stopped domains answer 503, not a mystery error. |
| Rollback | — | ✅ | Any saved revision, as a new revision. |
| Container terminal | — | ✅ | Added in this round: `docker exec` over a WebSocket. |
| Logs | all | ✅ | Live. Levels are colored and filterable as of this round. |
| Monitoring (CPU, memory, I/O) | — | ✅ | Added in this round: live per-service stats. No long-term history yet. |
| Env vars | 16 | ✅ | Encrypted at rest. Table and raw `.env` editor added this round. |
| Volumes / bind mounts / file mounts | 10 | 🟡 | Named volumes and bind mounts work, and the new tab shows them. File mounts (write a config file into the container) ❌. |
| Ports (publish to host) | 0 | ❌ | Everything goes through the proxy today. Needed for non-HTTP things like a public Postgres. |
| Replicas, resource limits | 0 | ❌ | Not used. Limits are cheap to add when needed. |
| Swarm, cluster, build servers | 0 | ➖ | Plain Docker. Remote servers run as agents over a WireGuard mesh; the main server builds. |
| Preview deployments | 0 | ❌ | Later, possibly. |
| Schedules (cron jobs) | 0 | ❌ | Not needed now. |
| Patches (edit repo files before build) | 0 | ➖ | |

## Domains and network

| Dokploy | Used | Passify | Notes |
|---|---|---|---|
| Domains + Let's Encrypt | 24 | ✅ | Caddy issues and renews certificates. The new Domains tab shows issuer and expiry. |
| Path routing | 7 | ✅ | |
| DNS management (Cloudflare and others) | — | ✅ | Passify creates records. Dokploy only has a separate DNS provider screen. |
| Custom certificates | 0 | ❌ | Upload your own cert. Not needed with ACME. |
| Redirects, basic auth, Traefik middlewares | 0 | ❌ | Basic auth is the likeliest to be wanted (staging sites). |
| Forward auth (SSO in front of apps) | 0 | ❌ | Interesting once Pipeville ID is hosted here. |
| Edit raw Traefik config | 0 | ➖ | |

## Databases

| Dokploy | Used | Passify | Notes |
|---|---|---|---|
| Postgres | 5 | ✅ | 16–18, health check, generated password. |
| MySQL / MariaDB / Mongo / Redis / libSQL | 0 | ❌ | Each is a small preset. Redis first, then MySQL. Until then use an image or Compose. |
| External port for a database | 0 | ❌ | See Ports. |
| Backups to S3 + restore | 0 | ✅ | Passify itself nightly; client apps opt-in per database and volume. Local and/or S3. |
| Volume backups | 0 | ❌ | |

## Platform

| Dokploy | Used | Passify | Notes |
|---|---|---|---|
| Projects, environments | 6, 8 | ✅ | |
| Tags | 4 | ➖ | Only labels on projects. If wanted, they belong in Settings, not the main menu. |
| Users, roles, organizations, invitations | 1 user | ➖ | Single owner for now. Pipeville ID sign-in later. |
| API keys, API | yes | ✅ | Bearer token. MCP server (`passify-mcp`): 16 tools plus search-and-call over the full API. |
| Notifications (Slack, Discord, ntfy…) | 0 | ✅ | Web Push to the panel (a PWA), email via SMTP or Resend, webhook. Slack later. |
| Audit log | — | ✅ | Every operation records who did it. Project → Activity shows spec changes. |
| Remote servers | 0 | ✅ | Agents over a WireGuard mesh (v0.9): per-service placement, names work across servers. |
| Docker cleanup, disk usage | — | ❌ | Worth adding: old images pile up after many builds. |

## What actually blocks hosting your Dokploy services

Nothing in the tables above. Every feature your services use is ✅. What's left is
operational: running Passify on a server, importing from Dokploy, and moving the
data (see `PLAN.md`). The ❌ items are improvements, not blockers.
