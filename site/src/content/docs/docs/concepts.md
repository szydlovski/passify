---
title: Core concepts
description: Projects, environments, services, specs, revisions and operations.
---

## Projects and environments

A **project** groups the services that make up one product. Every project has at least one **environment**, `production` to start with. Environments are full copies of the stack: their own services, variables, network and domains. Add `staging`, or let [previews](/docs/previews/) create one per pull request.

Services in one environment find each other by name on a private Docker network: the `api` service reaches the database at `db:5432`.

Services are addressed by id (`svc_…`) or by name as `project.environment.service`, for example `acme.production.api`.

## Services and kinds

A **service** is one deployable unit. Its `kind` says what it is:

| Kind | What it runs |
|---|---|
| `app` | A container from Git or an image, with or without a domain. Without one it's a [worker](/docs/services/workers-cron/) |
| `static` | A [static site](/docs/services/static-sites/), files served by the proxy |
| `database` | A [database](/docs/services/databases/): Postgres, MySQL, MariaDB, MongoDB or Redis |
| `compose` | A [Compose stack](/docs/services/compose/) from Git or pasted in |
| `bucket` | [S3-compatible storage](/docs/services/buckets/) |

## Specs and revisions

A service's desired state is its **spec**, a JSON document (see the [spec reference](/docs/spec/)). Every edit saves a new **revision**. A deploy applies a revision; a rollback deploys an older one again.

Before you save, Passify can **plan** a change: it shows a line-by-line diff and whether the change needs a rebuild, a restart, or only a proxy update.

## Operations

Every change is an **operation** (`op_…`) with steps and a log: deploys, restarts, backups, restores. One operation runs per service at a time. A second request gets `409 busy` with the running operation's id instead of piling up. Pushes and applied `passify.json` files wait instead: once the service is free, its newest version deploys, once. Every operation records who started it: you in the panel, the API token, a push from GitHub, or an assistant through MCP.

## Zero-downtime deploys

Stateless apps start the new container next to the old one, wait for it to be healthy, switch the proxy, then drain and remove the old one. Services with volumes and databases stop the old container first (two copies must never write the same data) and start it again if the new one fails.

Health is checked with the image's own `HEALTHCHECK` when it has one (databases get one from Passify), else an HTTP probe when you set `health.path`, else "stays up for 5 seconds without restarting". The new version gets 90 seconds by default (`health.timeout`). When a container crashes, the deploy shows its last 40 log lines.

## Networks and the proxy

All services sit on Passify's `passify` edge network, where the Caddy proxy reaches them, and on one network per environment. The proxy's whole configuration is regenerated and loaded atomically on every change. Stopped services answer `503`; unknown hosts `404`.
