---
title: Spec reference
description: Every field of a service spec.
---

A service spec is the JSON document behind every service. The panel edits it, the API and `passify.json` use it as-is.

## Top level

| Field | Type | |
|---|---|---|
| `kind` | `app` \| `static` \| `database` \| `compose` \| `bucket` | What it is |
| `image` | string | App from an image (instead of `git`) |
| `git` | object | `repo`, `branch` (default `main`), `watchPaths` |
| `build` | object | See [build](#build) |
| `static` | object | `output`, `spa`, `headers`. See [Static sites](/docs/services/static-sites/) |
| `database` | object | See [database](#database) |
| `compose` | object | `path` (in Git) or `inline` |
| `bucket` | object | `version`, `name`, `quota` (GiB), `region` (default `us-east-1`) |
| `env` | map | Variables; may use [references](/docs/variables/#references) |
| `command` | string[] | Overrides the image's command |
| `preDeploy` | string | Runs once per deploy before traffic switches |
| `cron` | object[] | `name`, `schedule`, `command`, `timeout`, `paused` |
| `ports` | object[] | `port`, `public`, `public6`. See [TCP ports](/docs/services/tcp-ports/) |
| `limits` | object | `cpus`, `memory` (MiB) |
| `volumes` | object[] | `name` (named volume) or `source` (host path), `target`, `readOnly` |
| `files` | object[] | `target`, `content`, `secret`, `mode` (default `0444`), `service` (compose) |
| `domains` | object[] | `host`, `paths`, `port`, `target`, `https`, `proxied`. See [Domains](/docs/domains/) |
| `health` | object | `path`, `port`, `timeout` (default 90 s), `stableFor` (default 5 s) |
| `stopGrace` | int | Seconds for the old container to finish (default 10) |
| `init` | bool | Run a tiny init as PID 1 that passes `SIGTERM` on (for apps that ignore it) |
| `autoDeploy` | bool | Deploy on push. On by default when a service is created from Git or switched to Git (from an upload or image), unless the request sets it to `false` |
| `server` | string | Which [server](/docs/multi-server/) runs it |

## build

| Field | |
|---|---|
| `builder` | `""` (auto), `dockerfile`, `railpack`, or `none` for a static site published as it is |
| `dockerfile` | Path from the repository root (default `Dockerfile`) |
| `context` | Build context (default `.`) |
| `target` | Multi-stage target |
| `args` | Build args |
| `secrets` | BuildKit secrets, never stored in the image |
| `command` | Railpack: overrides the build command |
| `start` | Railpack: overrides the start command |

## database

| Field | |
|---|---|
| `engine` | `postgres` (default), `mysql`, `mariadb`, `mongo`, `redis` |
| `version` | Image tag: `17`, `8.4`, `11`, `7-alpine` |
| `database` | First database (default: the service name; not Redis) |
| `user` | Admin user (default `postgres`, else `root`; not Redis) |
| `password` | Generated on create when empty |
| `databases` | Extra databases: `name`, `user`, `password` |
