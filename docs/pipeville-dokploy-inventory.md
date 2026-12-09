# Pipeville Suite on Dokploy: inventory

Read-only snapshot taken 2026-12-09 from Dokploy (project **Pipeville Suite**, `b_DDC_ZxXgjFljKhuMoEs`,
environment **production**, `yXFh49f-FKI5tgbcDxoPu`). Nothing in Dokploy was changed.

**Where env names come from.** The Dokploy MCP returns `env`, `buildArgs`, `buildSecrets`, the raw
`composeFile` and even the container `Config.Env` as `[REDACTED]`, so the exact set of variables in
Dokploy could not be read. Env names below come from the app's `Deploying` README section and its
`.env.example` in `pipeville-suite` (commit `36bf4e4`), and are marked **(documented)**. Treat them as
the expected set, not a dump of Dokploy. Compose YAML comes from `compose.getConvertedCompose`, which
is not redacted. No values for secrets appear anywhere in this file.

## Shared facts (every application)

- Source: GitHub app provider (`dokploy-2026-12-03-tqen0i`), repo `szydlovski/pipeville-suite`, branch `main`,
  build path `/`, trigger `push`, autodeploy **on**.
- Build type `dockerfile`, docker context `.` (repo root), no build stage, `cleanCache` false.
- Swarm `endpointSpecSwarm: {"Mode":"dnsrr"}` on every app (the README says Traefik answers 502 without it).
  No other swarm settings (health check, restart, placement, update, labels, networks) are set in Dokploy.
- Replicas 1. No `command`/`args` overrides. No CPU or memory limits. No custom networks
  (`networkIds: []`), on `dokploy-network`. No redirects, no basic-auth (`security`), no published ports.
- Preview deployments off. No rollback registry.
- Domains: all `https`, Let's Encrypt, `internalPath: /`, `stripPath: false`, no middlewares, no forwardAuth.
  The generated Traefik config is standard (`PathPrefix` rule, `redirect-to-https@file` on `web`).
  The only file middleware on the server is `redirect-to-https`.
- The health check comes from the image's `HEALTHCHECK`, not from Dokploy.

## Routing table

| Host | Path (PathPrefix) | Service | Container port |
| --- | --- | --- | --- |
| id.pipeville.dev | `/` | pipeville-id | 7400 |
| analytics.pipeville.dev | `/api` | pipeville-analytics | 3000 |
| analytics.pipeville.dev | `/s.js` | pipeville-analytics | 3000 |
| analytics.pipeville.dev | `/health` | pipeville-analytics | 3000 |
| analytics.pipeville.dev | `/` | analytics-spa | 8080 |
| monitoring.pipeville.dev | `/api` | pipeville-monitoring | 7500 |
| monitoring.pipeville.dev | `/auth` | pipeville-monitoring | 7500 |
| monitoring.pipeville.dev | `/` | monitoring-spa | 8080 |
| crm.pipeville.dev | `/api` | pipeville-crm | 7600 |
| crm.pipeville.dev | `/auth` | pipeville-crm | 7600 |
| crm.pipeville.dev | `/` | crm-spa | 8080 |
| logs.pipeville.dev | `/api` | pipeville-logs | 7800 |
| logs.pipeville.dev | `/auth` | pipeville-logs | 7800 |
| logs.pipeville.dev | `/` | logs-spa | 8080 |
| trail.pipeville.dev | `/api` | pipeville-trail | 7900 |
| mcp.pipeville.dev | `/` | pipeville-mcp | 7700 |
| docs.pipeville.dev | `/` | pipeville-docs | 8080 |
| notify.pipeville.dev | `/` | ntfy (compose service `ntfy`) | 80 |

Not routed (internal only): pipeville-db (`pipeville-id-db-hgqhcr:5432`), pipeville-nats
(`pipeville-nats:4222` on `dokploy-network`, plus `10.77.0.1:7422` published on the WireGuard IP),
pipeville-rustfs (`pipeville-rustfs:9000`, console `:9001`), pipeville-logs-agent.

Path routing relies on Traefik rule priority (longer rule wins), so `/api` beats `/` on the same host.
`PathPrefix` has no trailing slash, so `/api` also matches `/apiX` and `/health` matches `/healthz`.
trail.pipeville.dev has only `/api`; nothing serves its `/`.

## Dependencies (who talks to whom)

- **Postgres `pipeville-db`** (host `pipeville-id-db-hgqhcr:5432`), one database and role per app:
  pipeville-id (`pipeville_id`), pipeville-analytics (`pipeville_analytics`), pipeville-monitoring
  (`pipeville_monitoring`, schema `monitoring`), pipeville-crm (`pipeville_crm`, schema `crm`),
  pipeville-logs (`pipeville_logs`, schema `logs`), pipeville-trail (`pipeville_trail`, schema `trail`).
- **NATS `pipeville-nats`** (`tls://pipeville-nats:4222`, nkey + CA bind-mounted from `/etc/pipeville-nats`):
  pipeville-crm (publisher, outbox), pipeville-trail (consumer of the `EVENTS` stream). Leaf node on
  FROG (Uptime) connects over WireGuard to `10.77.0.1:7422`.
- **RustFS `pipeville-rustfs`** (`http://pipeville-rustfs:9000`): pipeville-crm (bucket `crm`, logos).
- **ntfy** (`notify.pipeville.dev`): no Dokploy service is wired to it in the documented env; it is
  reached over its public URL by whatever sends notifications (not visible from Dokploy).
- **Pipeville ID / OIDC** (`https://id.pipeville.dev`): pipeville-analytics, pipeville-monitoring,
  pipeville-crm, pipeville-logs, pipeville-trail (token verification only), pipeville-docs,
  pipeville-mcp (token exchange). SPAs sign in through their API's `/auth` path (same origin).
- **pipeville-mcp** calls every API over its public URL (`https://{monitoring,analytics,crm,logs,trail}.pipeville.dev`,
  `uptime-server.pipeville.dev`) with exchanged Pipeville ID tokens.
- **pipeville-monitoring** calls the Dokploy API (`DOKPLOY_URL`), `dokploy-monitoring` at
  `http://172.17.0.1:4500` (default bridge gateway), Cloudflare and GitHub APIs; reads host cgroup/meminfo
  through bind mounts.
- **pipeville-logs-agent** posts to `https://logs.pipeville.dev` (public URL) and reads the Docker socket and `/var/log`.

---

## Applications

### pipeville-id (`ySgCQRoine4zw32QBr_90`, appName `pipeville-id-k99rsb`)

- Description: Pipeville ID: API, OIDC endpoints and the web UI in one container.
- Source: github `szydlovski/pipeville-suite@main`, build path `/`, context `.`, Dockerfile `apps/id/Dockerfile`, build type dockerfile, autodeploy on.
- Watch paths: `apps/id/**`, `packages/ui/src/**`, `packages/ui/scripts/**`, `packages/ui/package.json`, `packages/ui/tsconfig*.json`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 7400 (image `EXPOSE 7400`).
- Domains: `id.pipeville.dev` `/` → 7400.
- Mounts: none.
- Env names (documented, `apps/id/server/.env.example`): `ISSUER`, `DATABASE_URL`, `ENCRYPTION_KEY`, `COOKIE_SECRETS`, `NODE_ENV`, `PORT`, `SMTP_URL`, `MAIL_FROM`, `MAIL_TRANSPORT`, `APP_NAME`, `TRUST_PROXY`, `DEV_PAGES`, `FRONTEND_DIR` (image sets `/app/public`), `MIGRATE_ON_START`, `LOG_LEVEL`, `PASSWORD_MIN_LENGTH`, `SESSION_TTL_DAYS`, `KEY_RETENTION_DAYS`.
- Build args: none set (`buildArgs` null). Build secrets: none.
- References: `DATABASE_URL=postgres://<user>:<redacted>@pipeville-id-db-hgqhcr:5432/pipeville_id`; `ISSUER=https://id.pipeville.dev` (expected); `SMTP_URL=<redacted>`.
- Replicas 1. Health check (image): `GET http://127.0.0.1:$PORT/healthz` every 15s, timeout 3s, start 20s, 3 retries.
- Command: image default `node dist/index.js` (user `node`, workdir `/app`). Migrations on start.
- Networks: `dokploy-network` only.

### pipeville-analytics (`6cJWpUxCZeX7XLfaBSTW4`, `pipeville-analytics-hvg0qf`)

- Description: Analytics API: collector, panel API and tracker script; owns `/api`, `/s.js`, `/health`.
- Source: github, Dockerfile `apps/analytics-api/Dockerfile`, context `.`, dockerfile build, autodeploy on.
- Watch paths: `apps/analytics-api/**`, `apps/analytics-tracker/**`, `packages/auth/**`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 3000.
- Domains: `analytics.pipeville.dev` `/api`, `/s.js`, `/health` → 3000.
- Mounts: volume `pipeville-analytics-geoip` → `/data` (GeoIP database download dir; image `VOLUME /data`).
- Env names (documented): `PORT`, `DATABASE_URL`, `ADMIN_TOKEN`, `SESSION_SECRET`, `PUBLIC_URL`, `TRACKER_PATH`, `WEB_DIST` (image: empty), `GEOIP_PATH`, `GEOIP_AUTO_UPDATE`, `GEOIP_DIR`, `TRUST_PROXY_HOPS` (=1 on Dokploy), `CLIENT_IP_HEADER`, `RATE_LIMIT_PER_MINUTE`, `SERVER_EVENT_RATE_LIMIT_PER_MINUTE`, `BATCH_SIZE`, `FLUSH_INTERVAL_MS`, `MAX_BUFFERED_EVENTS`, `MIGRATE_ON_START`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_REDIRECT_URI`, `OIDC_POST_LOGOUT_REDIRECT_URI`, `OIDC_ADMIN_GROUPS`, `TOKEN_AUDIENCE`, `OIDC_SESSION_HOURS`.
- Build args / build secrets: both fields are **set** in Dokploy (redacted; names not readable). The Dockerfile declares no `ARG`, so they are likely leftovers.
- References: `DATABASE_URL=postgres://<user>:<redacted>@pipeville-id-db-hgqhcr:5432/pipeville_analytics`; `PUBLIC_URL=https://analytics.pipeville.dev`; `OIDC_ISSUER=https://id.pipeville.dev`; `OIDC_REDIRECT_URI=https://analytics.pipeville.dev/api/auth/oidc/callback` (default).
- Health check (image): `wget http://127.0.0.1:3000/health` every 30s, timeout 3s, start 10s.
- Command: `node dist/index.js`. Networks: `dokploy-network`.
- Dokploy also stores `railpackVersion 0.15.4`, `herokuVersion 24` (unused with dockerfile build).

### pipeville-monitoring (`pBCMGZQ6cjSZdTj5Z1Q1K`, `pipeville-monitoring-eoxnqo`)

- Description: Monitoring API: collection runs, auth, scheduler; owns `/api` and `/auth`.
- Source: github, Dockerfile `apps/monitoring-api/Dockerfile`, context `.`, autodeploy on.
- Watch paths: `apps/monitoring-api/**`, `packages/auth/**`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 7500.
- Domains: `monitoring.pipeville.dev` `/api`, `/auth` → 7500.
- Mounts: bind `/sys/fs/cgroup` → `/host/sys/fs/cgroup`; bind `/proc/meminfo` → `/host/proc/meminfo` (Dokploy makes them read-write).
- Env names (documented): `NODE_ENV`, `PORT`, `APP_URL`, `DATABASE_URL`, `DB_SCHEMA`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_ADMIN_GROUPS`, `TOKEN_AUDIENCE`, `AUTH_MODE`, `AUTH_ALLOW_OPEN`, `SCHEDULER`, `DOKPLOY_URL`, `DOKPLOY_API_KEY`, `DOKPLOY_MONITORING_URL`, `CLOUDFLARE_API_TOKEN`, `GITHUB_TOKEN`.
- Build args / build secrets: set in Dokploy (redacted); Dockerfile has no `ARG`.
- References: `DATABASE_URL=postgres://<user>:<redacted>@pipeville-id-db-hgqhcr:5432/pipeville_monitoring`, `DB_SCHEMA=monitoring`; `APP_URL=https://monitoring.pipeville.dev`; `OIDC_ISSUER=https://id.pipeville.dev`; `DOKPLOY_MONITORING_URL=http://172.17.0.1:4500`; `DOKPLOY_URL=<Dokploy panel URL>` with `DOKPLOY_API_KEY=<redacted>`.
- Health check (image): `GET /api/health` every 15s, timeout 3s, start 20s, 3 retries.
- Command: `node dist/server/index.js`. Networks: `dokploy-network`.

### pipeville-crm (`3Oo4vzmGdFng3-OiUR_UO`, `pipeville-crm-n95p1c`)

- Description: CRM API: clients, projects, people, logos in RustFS; owns `/api` and `/auth`.
- Source: github, Dockerfile `apps/crm-api/Dockerfile`, context `.`, autodeploy on.
- Watch paths: `apps/crm-api/**`, `packages/auth/**`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`. (The repo README also lists `packages/events/**`; Dokploy does not have it.)
- Port: 7600.
- Domains: `crm.pipeville.dev` `/auth`, `/api` → 7600.
- Mounts: bind `/etc/pipeville-nats/tls/ca.pem` → `/run/secrets/nats-ca.pem`; bind `/etc/pipeville-nats/seeds/crm.seed` → `/run/secrets/nats-crm.nk`.
- Env names (documented): `NODE_ENV`, `PORT`, `APP_URL`, `DATABASE_URL`, `DB_SCHEMA`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `TOKEN_AUDIENCE`, `AUTH_MODE`, `AUTH_ALLOW_OPEN`, `S3_ENDPOINT`, `S3_REGION`, `S3_BUCKET`, `S3_ACCESS_KEY`, `S3_SECRET_KEY`, `NATS_URL`, `NATS_CA_FILE`, `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`).
- Build args / build secrets: set in Dokploy (redacted); Dockerfile has no `ARG`.
- References: `DATABASE_URL=postgres://<user>:<redacted>@pipeville-id-db-hgqhcr:5432/pipeville_crm`, `DB_SCHEMA=crm`; `APP_URL=https://crm.pipeville.dev`; `S3_ENDPOINT=http://pipeville-rustfs:9000`, `S3_BUCKET=crm`, `S3_ACCESS_KEY=<redacted>`, `S3_SECRET_KEY=<redacted>`; `NATS_URL=tls://pipeville-nats:4222`, `NATS_CA_FILE=/run/secrets/nats-ca.pem`, `NATS_NKEY_SEED_FILE=/run/secrets/nats-crm.nk`.
- Health check (image): `GET /api/health` every 15s, timeout 3s, start 20s, 3 retries.
- Command: `node dist/server/index.js`. Networks: `dokploy-network`.

### pipeville-logs (`9YZCpuxAE9xXUYxSCRYS3`, `pipeville-logs-avuuij`)

- Description: Logs API: projects, sources, entries, hosts, the agent API and the agent's Linux builds; owns `/api` and `/auth`.
- Source: github, Dockerfile `apps/logs-api/Dockerfile`, context `.`, build stage `""`, autodeploy on.
- Watch paths: `apps/logs-api/**`, `apps/logs-agent/**`, `packages/auth/**`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 7800.
- Domains: `logs.pipeville.dev` `/auth`, `/api` → 7800.
- Mounts: none.
- Env names (documented): `NODE_ENV`, `PORT`, `APP_URL`, `DATABASE_URL`, `DB_SCHEMA`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_ADMIN_GROUPS`, `TOKEN_AUDIENCE`, `AUTH_MODE`, `AUTH_ALLOW_OPEN`, `AGENT_DIR` (image `/app/agent`), `AGENT_SYNC_SECONDS`, `AGENT_INITIAL_TAIL`, `BATCH_SIZE`, `FLUSH_INTERVAL_MS`, `MAX_BUFFERED_ENTRIES`.
- Build args / build secrets: set in Dokploy (redacted).
- References: `DATABASE_URL=postgres://<user>:<redacted>@pipeville-id-db-hgqhcr:5432/pipeville_logs`, `DB_SCHEMA=logs`; `APP_URL=https://logs.pipeville.dev`; `OIDC_ISSUER=https://id.pipeville.dev`; `OIDC_ADMIN_GROUPS=admin`.
- Health check (image): `GET /api/health` every 15s, timeout 3s, start 20s, 3 retries.
- Command: `node dist/server/index.js`. Networks: `dokploy-network`.

### pipeville-trail (`bw2y1PwlIJBH6gnNZ9v01`, `pipeville-trail-5xbdwc`)

- Description: audit and activity log, first consumer of the event bus. API only.
- Source: github, Dockerfile `apps/trail-api/Dockerfile`, context `.`, autodeploy on.
- Watch paths: `apps/trail-api/**`, `packages/auth/**`, `packages/events/**`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 7900.
- Domains: `trail.pipeville.dev` `/api` → 7900.
- Mounts: bind `/etc/pipeville-nats/tls/ca.pem` → `/run/secrets/nats-ca.pem`; bind `/etc/pipeville-nats/seeds/trail.seed` → `/run/secrets/nats-trail.nk`.
- Env names (documented): `NODE_ENV`, `PORT`, `APP_URL`, `DATABASE_URL`, `DB_SCHEMA`, `OIDC_ISSUER`, `OIDC_READ_GROUPS`, `TOKEN_AUDIENCE`, `AUTH_MODE`, `AUTH_ALLOW_OPEN`, `NATS_URL`, `NATS_CA_FILE`, `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`), `TRAIL_CONSUMER`, `TRAIL_ENSURE_STREAM`.
- Build args / build secrets: none (null).
- References: `DATABASE_URL=postgres://<user>:<redacted>@pipeville-id-db-hgqhcr:5432/pipeville_trail`, `DB_SCHEMA=trail`; `APP_URL=https://trail.pipeville.dev`; `OIDC_ISSUER=https://id.pipeville.dev`; `NATS_URL=tls://pipeville-nats:4222`, `NATS_CA_FILE=/run/secrets/nats-ca.pem`, `NATS_NKEY_SEED_FILE=/run/secrets/nats-trail.nk`.
- Health check (image): `GET /api/health` every 15s, timeout 3s, start 20s, 3 retries.
- Command: `node dist/server/index.js`. Networks: `dokploy-network`.

### pipeville-mcp (`WHFjqOJrOIbsIQakizJiS`, `pipeville-mcp-2am7mg`)

- Description: one MCP server (code mode) for every Pipeville API, signed in with Pipeville ID; serves `/mcp`.
- Source: github, Dockerfile `apps/mcp/Dockerfile`, context `.`, autodeploy on.
- Watch paths: `apps/mcp/**`, `packages/auth/**`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 7700.
- Domains: `mcp.pipeville.dev` `/` → 7700 (whole host; the app serves `/mcp` plus OAuth metadata).
- Mounts: none.
- Env names (documented): `NODE_ENV`, `PORT`, `MCP_URL`, `PIPEVILLE_ID_URL`, `MCP_CLIENT_ID`, `MCP_CLIENT_SECRET`, optional `UPTIME_URL`, `MONITORING_URL`, `ANALYTICS_URL`, `CRM_URL`, `LOGS_URL`, `TRAIL_URL`, `<NAME>_RESOURCE`, `EXECUTE_TIMEOUT_MS`, `EXECUTE_MAX_REQUESTS`.
- Build args / build secrets: set in Dokploy (redacted).
- References: `MCP_URL=https://mcp.pipeville.dev/mcp`, `PIPEVILLE_ID_URL=https://id.pipeville.dev`; service URLs default to the production `https://*.pipeville.dev` hosts.
- Health check (image): `GET /health` every 15s, timeout 3s, start 10s, 3 retries.
- Command: `node dist/src/index.js`. Networks: `dokploy-network`.

### pipeville-docs (`_OPwf0mREEPD-xtAWmrER`, `pipeville-docs-vbxydo`)

- Description: internal docs (and the UI kit's site under `/ui/`), behind Pipeville ID sign-in. Dokploy's description still says "static, Caddy"; it is now a small Node server.
- Source: github, Dockerfile `apps/docs/Dockerfile`, context `.`, build stage `""`, autodeploy on.
- Watch paths: `apps/docs/**`, `packages/ui/src/**`, `packages/ui/scripts/**`, `packages/ui/package.json`, `packages/ui/tsconfig*.json`, `package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`, `tsconfig.base.json`, `.dockerignore`.
- Port: 8080.
- Domains: `docs.pipeville.dev` `/` → 8080.
- Mounts: none.
- Env names (documented): `APP_URL`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `SESSION_SECRET`, `PORT`, `DIST_DIR`.
- Build args / build secrets: set in Dokploy (redacted).
- References: `APP_URL=https://docs.pipeville.dev`, `OIDC_ISSUER=https://id.pipeville.dev`.
- Health check (image): `GET /healthz` every 15s, timeout 3s, start 10s, 3 retries.
- Command: `node dist-server/index.js`. Networks: `dokploy-network`.

### analytics-spa (`R8ZdDGoDGI8Vhlc4Gg6qp`, `analytics-spa-guaim7`)

- Description: Analytics panel (static, Caddy).
- Source: github, Dockerfile `docker/spa.Dockerfile`, context `.`, autodeploy on.
- Watch paths: `apps/analytics-spa/**`, `packages/ui/src/**`, `packages/ui/scripts/**`, `packages/ui/package.json`, `packages/ui/tsconfig*.json`, `docker/spa.*`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Port: 8080. Domains: `analytics.pipeville.dev` `/` → 8080. Mounts: none.
- Env: none (null). Build args: set (documented name `APP`, value `analytics-spa`). Build secrets: none.
- Health check (image): `wget http://127.0.0.1:8080/` every 15s, timeout 3s, start 5s, 3 retries.
- Command: image default (Caddy with `docker/spa.Caddyfile`). Networks: `dokploy-network`.

### monitoring-spa (`nqMInWWcFfyGtUIdpwkrl`, `monitoring-spa-2smbhz`)

- Same shape as analytics-spa. Build arg `APP=monitoring-spa`. Env none, build secrets none.
- Watch paths: `apps/monitoring-spa/**`, `apps/monitoring-api/shared/**`, `apps/monitoring-api/package.json`, UI kit (`packages/ui/src/**`, `packages/ui/scripts/**`, `packages/ui/package.json`, `packages/ui/tsconfig*.json`), `docker/spa.*`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Domains: `monitoring.pipeville.dev` `/` → 8080.

### crm-spa (`4QgLydfvy9sGIpa8EZWiE`, `crm-spa-ng9tb1`)

- Same shape. Build arg `APP=crm-spa`. Env none, build secrets none.
- Watch paths: `apps/crm-spa/**`, `apps/crm-api/shared/**`, `apps/crm-api/package.json`, UI kit (4 globs), `packages/app/**`, `docker/spa.*`, `tsconfig.base.json`, `package.json`, `pnpm-workspace.yaml`, `.dockerignore`.
- Domains: `crm.pipeville.dev` `/` → 8080.

### logs-spa (`IhImxGMjJsyoxRQbPXAs3`, `logs-spa-bgbc1t`)

- Same shape. Build arg `APP=logs-spa`. Unlike the other SPAs, **env and build secrets are set** (redacted; probably not used by the Caddy image). Build stage `""`.
- Watch paths: `apps/logs-spa/**`, `apps/logs-api/shared/**`, `packages/ui/**`, `packages/app/**`, `docker/spa.Dockerfile`, `package.json`, `pnpm-workspace.yaml`, `tsconfig.base.json`, `.dockerignore`.
- Domains: `logs.pipeville.dev` `/` → 8080.

## Database

### pipeville-db (`jHnsDuQoQznIneBR1OYZ1`, appName/host `pipeville-id-db-hgqhcr`)

- Type: Dokploy Postgres, image `postgres:17-alpine`.
- Initial database `pipeville_id`, user `pipeville` (password redacted). Other app databases and roles were
  created by hand: `pipeville_analytics`, `pipeville_monitoring`, `pipeville_crm`, `pipeville_logs`,
  `pipeville_trail` (Dokploy's description lists only `pipeville_id` and `pipeville_analytics`).
- Volume: `pipeville-id-db-hgqhcr-data` → `/var/lib/postgresql/data`.
- External port: none. Internal: `pipeville-id-db-hgqhcr:5432` on `dokploy-network`.
- Replicas 1, no custom command/args/env, no backups configured, no limits.

## Compose services

### ntfy (`5Sr9v0JADLZtWnCn_92Ff`, `ntfy-lsgpw6`)

- Source: **raw compose** (`docker-compose`), compose path `./docker-compose.yml`, autodeploy on, no watch paths, `createEnvFile` true, no Dokploy env.
- Domain: `notify.pipeville.dev` `/` → service `ntfy` port 80 (Dokploy injects the Traefik labels).
- Volumes: named `ntfy-data` → `/var/lib/ntfy`. Networks: `dokploy-network` + `default`.
- YAML (Dokploy-injected `traefik.*`/`dokploy.*` labels left out; no secrets in it):

```yaml
services:
  ntfy:
    image: binwiederhier/ntfy:v2.38.3
    command: serve
    restart: unless-stopped
    environment:
      TZ: Europe/Warsaw
      NTFY_BASE_URL: https://notify.pipeville.dev
      NTFY_LISTEN_HTTP: :80
      NTFY_BEHIND_PROXY: "true"
      NTFY_PROXY_FORWARDED_HEADER: CF-Connecting-IP
      NTFY_CACHE_FILE: /var/lib/ntfy/cache.db
      NTFY_CACHE_DURATION: 24h
      NTFY_AUTH_FILE: /var/lib/ntfy/user.db
      NTFY_AUTH_DEFAULT_ACCESS: deny-all
      NTFY_ATTACHMENT_CACHE_DIR: /var/lib/ntfy/attachments
      NTFY_ATTACHMENT_TOTAL_SIZE_LIMIT: 1G
      NTFY_ATTACHMENT_FILE_SIZE_LIMIT: 15M
      NTFY_UPSTREAM_BASE_URL: https://ntfy.sh
      NTFY_ENABLE_LOGIN: "true"
      NTFY_KEEPALIVE_INTERVAL: 45s
    volumes:
      - ntfy-data:/var/lib/ntfy
    healthcheck:
      test: ["CMD-SHELL", "wget -q --tries=1 http://localhost:80/v1/health -O - | grep -Eo '\"healthy\"\\s*:\\s*true' || exit 1"]
      interval: 60s
      timeout: 10s
      retries: 3
      start_period: 20s
    networks: [dokploy-network, default]
volumes:
  ntfy-data:
networks:
  dokploy-network:
    external: true
```

### pipeville-nats (`gY52C0pmDiDeac9hQgOls`, `pipeville-nats-hhzvxo`)

- Source: **raw compose**, path `./docker-compose.yml`, autodeploy on, no watch paths, no env, no domains.
- Host files: `/etc/pipeville-nats/hub.conf` and `/etc/pipeville-nats/tls/` (ro). Named volume `nats` → `/data`.
- Ports: `10.77.0.1:7422:7422` published on the WireGuard interface only (leaf nodes). Client port 4222 internal via alias `pipeville-nats`.
- No health check.

```yaml
services:
  nats:
    image: nats:2.12-alpine
    restart: unless-stopped
    command: ["-c", "/etc/nats/hub.conf"]
    ports:
      - 10.77.0.1:7422:7422
    volumes:
      - /etc/pipeville-nats/hub.conf:/etc/nats/hub.conf:ro
      - /etc/pipeville-nats/tls:/etc/nats/tls:ro
      - nats:/data
    networks:
      default: null
      dokploy-network:
        aliases: [pipeville-nats]
networks:
  dokploy-network:
    external: true
volumes:
  nats:
```

### pipeville-logs-agent (`cKTrueaks-t2ByvOlow1Y`, `pipeville-logs-agent-kcngll`)

- Source: **raw compose**, path `./docker-compose.yml`, autodeploy on, no domains. Dokploy env is set (one variable referenced: `LOGS_AGENT_KEY`).
- Image `ghcr.io/szydlovski/pipeville-logs-agent:latest`, `pull_policy: always` (Dokploy `pullImages` is false).
- Mounts: bind `/var/run/docker.sock` (ro), bind `/var/log` (ro). Networks: compose default only (not on `dokploy-network`).
- No health check.

```yaml
services:
  agent:
    image: ghcr.io/szydlovski/pipeville-logs-agent:latest
    pull_policy: always
    restart: unless-stopped
    environment:
      LOGS_URL: https://logs.pipeville.dev
      LOGS_AGENT_KEY: ${LOGS_AGENT_KEY}   # value in Dokploy env, <redacted>
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - /var/log:/var/log:ro
```

### pipeville-rustfs (`hc8_xZ6xLeYi3A_GtH-jz`, `pipeville-rustfs-teabnw`)

- Source: **github** compose, `szydlovski/pipeville-suite@main`, compose path `docker/rustfs.compose.yml`, watch paths `docker/rustfs.compose.yml`, autodeploy on, no domains. Dokploy env set (`RUSTFS_ACCESS_KEY`, `RUSTFS_SECRET_KEY`).
- Image `rustfs/rustfs:latest`. Volume `rustfs-data` → `/data`. Network `dokploy-network` alias `pipeville-rustfs`. S3 on 9000, console on 9001 (internal only).
- Health check: `curl -fs http://127.0.0.1:9000/health` every 15s, timeout 3s, 5 retries.
- First deploy of `412c07c` errored, the next two succeeded.

```yaml
services:
  rustfs:
    image: rustfs/rustfs:latest
    restart: unless-stopped
    environment:
      RUSTFS_ACCESS_KEY: ${RUSTFS_ACCESS_KEY:?set RUSTFS_ACCESS_KEY}
      RUSTFS_SECRET_KEY: ${RUSTFS_SECRET_KEY:?set RUSTFS_SECRET_KEY}
      RUSTFS_VOLUMES: /data
      RUSTFS_ADDRESS: :9000
      RUSTFS_CONSOLE_ENABLE: "true"
      RUSTFS_CONSOLE_ADDRESS: :9001
    volumes:
      - rustfs-data:/data
    networks:
      dokploy-network:
        aliases: [pipeville-rustfs]
    healthcheck:
      test: ["CMD-SHELL", "curl -fs http://127.0.0.1:9000/health || exit 1"]
      interval: 15s
      timeout: 3s
      retries: 5
volumes:
  rustfs-data:
networks:
  dokploy-network:
    external: true
```

## Things to watch when moving this to Passify

- **Several apps on one host, split by path prefix**, with no strip-prefix and Traefik's
  longest-rule priority deciding between the API and the SPA. Passify needs path-based routing with
  more than one service per host and a defined match order.
- **Swarm `dnsrr` endpoint mode** on every app; it exists only because Traefik answered 502 under
  Dokploy's swarm VIP. Irrelevant if Passify does not run swarm.
- **Host bind mounts:** `/sys/fs/cgroup`, `/proc/meminfo` (monitoring), `/etc/pipeville-nats/...` single
  files (crm, trail), `/var/run/docker.sock` and `/var/log` (logs agent), `/etc/pipeville-nats/hub.conf` and `tls/` (nats).
  Single-file bind mounts and the docker socket must be supported.
- **Port published on a specific host IP** (`10.77.0.1:7422`, the WireGuard address) for NATS leaf nodes.
- **Network aliases** on `dokploy-network` (`pipeville-nats`, `pipeville-rustfs`) that other apps use as hostnames;
  the Postgres host is Dokploy's generated name `pipeville-id-db-hgqhcr`, baked into every `DATABASE_URL`.
- **Reaching the default Docker bridge** (`172.17.0.1:4500`, dokploy-monitoring) from monitoring, and
  monitoring calling the Dokploy API itself: this ties monitoring to Dokploy.
- **Monorepo watch paths** per app (glob lists) to avoid rebuilding all 12 apps on each push;
  repo-root build context with per-app Dockerfiles; one shared SPA Dockerfile parameterised by build arg `APP`.
- **Compose sources of three kinds:** raw YAML (ntfy, nats, logs-agent) and a compose file from the repo (rustfs),
  with `${VAR:?}` interpolation from an env file (`createEnvFile`).
- **Health checks live in the images** (`HEALTHCHECK`), not in the platform.
- **Small drift in Dokploy:** build args/secrets set on APIs whose Dockerfiles declare no `ARG`; env and build
  secrets on logs-spa; the docs description still says Caddy; the DB description lists two databases instead
  of six; README watch paths for CRM and NATS differ from Dokploy's.
- **Not in Dokploy:** Uptime (API on FROG via GitHub Actions, SPA on Cloudflare Workers) and the NATS leaf on FROG.
