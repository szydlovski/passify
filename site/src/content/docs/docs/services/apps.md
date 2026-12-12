---
title: Apps
description: Containers built from Git with a Dockerfile or Railpack, or pulled from an image.
---

An app is a container. It comes from one of two places:

- **Git**: a GitHub repository (`owner/name`), any HTTPS Git URL, or a folder uploaded by [`passify up`](/docs/cli/#the-local-loop).
- **An image**: `nginx:alpine`, `ghcr.io/you/app:1.4`, anything a registry serves.

## Building from Git

```json
{
  "kind": "app",
  "git": { "repo": "acme/shop", "branch": "main", "watchPaths": ["apps/api/**"] },
  "build": {
    "dockerfile": "apps/api/Dockerfile",
    "context": ".",
    "target": "api",
    "args": { "NODE_ENV": "production" },
    "secrets": { "NPM_TOKEN": "${{env.NPM_TOKEN}}" }
  },
  "autoDeploy": true
}
```

`build.builder` picks how:

| Builder | |
|---|---|
| *(empty)* | Auto: the Dockerfile when the repository has one, else Railpack |
| `dockerfile` | `docker build` with `build.dockerfile` (default `Dockerfile`) |
| `railpack` | [Railpack](https://railpack.com) detects the language and builds without a Dockerfile |

With Railpack, `build.command` overrides the detected build command and `build.start` the start command. Railpack apps get `PORT` set to the first domain's port.

**Build args** are passed through the environment, not the command line. **Build secrets** are BuildKit secrets: available to `RUN --mount=type=secret` and never stored in the image's history.

### Deploy on push

With `autoDeploy` on and the GitHub App installed, a push to the branch deploys. `watchPaths` limits that to pushes touching matching files (`*` and `**` globs), so services in a monorepo only rebuild when their part changes.

## Running

| Field | |
|---|---|
| `env` | Variables. Sealed at rest; can [reference](/docs/variables/#references) other services |
| `command` | Overrides the image's command, as a list |
| `domains` | Hosts and paths the proxy routes here, see [Domains](/docs/domains/) |
| `volumes` | Named volumes (`{"name": "uploads", "target": "/app/uploads"}`) or host bind mounts (`source`) |
| `files` | Files written into the container, e.g. a config file. `secret` hides the content in the panel |
| `health` | `path`, `port`, `timeout` and `stableFor` for the health check |
| `stopGrace` | Seconds the old container gets to finish requests (default 10) |
| `preDeploy` | A command run once per deploy before traffic switches, see [Workers and cron](/docs/services/workers-cron/#pre-deploy) |
| `limits` | `{"cpus": 0.5, "memory": 512}` (MiB) |
| `server` | Which [server](/docs/multi-server/) runs it |

An app with no domain is a **worker**: it runs, restarts on failure and has logs and metrics, but takes no HTTP traffic.

## Deployments and rollback

The **Deployments** tab lists what each deploy put live: revision, commit, image, who started it and how long it took. Roll back to any of them. When the image is still on the server, rollback is instant: nothing is fetched or built, the earlier image starts, passes its health check and takes the traffic.

Passify keeps the image each service runs plus its two newest, and removes the rest in a daily cleanup.

## Logs and terminal

The **Logs** tab streams the container's output (Docker's `json-file`, 10 MB × 3 per container). For history across restarts, turn on [log history](/docs/observability/#log-history). The service menu opens a terminal inside the running container.
