---
title: Install on a server
description: Install Passify on Ubuntu or Debian with one command, and reach the panel safely.
---

## Requirements

- Ubuntu or Debian, **amd64 or arm64**, with root access.
- At least 1 GB of memory and a few GB of free disk (more for builds and images).
- Ports **80 and 443** free for the proxy.
- Docker is installed for you from Docker's apt repository when it's missing.

## One line

```sh
curl -fsSL https://github.com/szydlovski/passify/releases/latest/download/install.sh | sudo bash
```

The installer checks the machine first (architecture, memory, disk, whether something else holds ports 80 and 443) and says what's wrong before changing anything. Then it installs Docker if needed, downloads the latest release's `passifyd`, verifies its sha256 and sets up the services.

| Option | What it does |
|---|---|
| `… \| sudo bash -s -- --version X.Y.Z` | Installs a specific release |
| `sudo ./install.sh ./passifyd` | Installs a binary you built |
| `sudo ./install.sh https://…/passifyd` | Installs a binary from a URL |
| `PASSIFY_HTTP_PORT=8080 PASSIFY_HTTPS_PORT=8443` | Puts the proxy on other ports, next to a web server that keeps 80 and 443 for now. Change them later in `/etc/passify/passify.env` and restart Passify |
| `PASSIFY_REPO=owner/name` | Uses a fork's releases |
| `PASSIFY_GITHUB_TOKEN=…` | A token that can read the repository, while it's private |

Running it again upgrades in place. The previous binary stays as `passifyd.prev`.

## What it sets up

| Path | |
|---|---|
| `/opt/passify/passifyd` | The daemon, one file, panel included |
| `/opt/passify/data/` | Database, secrets key, API token, backups, files |
| `/etc/passify/passify.env` | Settings: ports, listen address, ACME email |
| `passify.service` | Runs passifyd and restarts it when it exits |
| `passify-rollback.service` | Puts `passifyd.prev` back if a new version keeps failing to start |

## Reach the panel

The panel listens on `127.0.0.1:7171` only. It controls Docker, so it never goes on the internet over plain HTTP. There are two ways in.

**SSH tunnel.** Works right away:

```sh
ssh -L 7171:127.0.0.1:7171 you@server
```

Then open http://localhost:7171.

**HTTPS domain.** Point a DNS record at the server, then set it as the panel domain in **Settings → Domains**. Caddy serves it with a Let's Encrypt certificate and reaches passifyd on the Docker bridge address, which only containers on the server can reach. If a host firewall such as ufw blocks traffic from containers to the host, allow the edge network to port 7171.

## Sign in

There is one secret: the API token in `/opt/passify/data/api-token`.

```sh
sudo cat /opt/passify/data/api-token
```

Paste it on the sign-in screen and keep it in your password manager. You can add sign-in through an OpenID Connect provider later, see [Sign-in and security](/docs/security/).

## First run

The Overview page shows a **Get started** checklist until each step is done:

1. Connect GitHub ([GitHub and Cloudflare](/docs/integrations/)).
2. Add backup storage ([Backups](/docs/backups/)).
3. Save the backup key somewhere off the server.
4. Deploy a first service ([Your first deploy](/docs/first-deploy/)).

## Configuration

These go in `/etc/passify/passify.env`. Restart with `sudo systemctl restart passify` after changing them.

| Variable | Default | |
|---|---|---|
| `PASSIFY_DATA` | `data` | State directory |
| `PASSIFY_LISTEN` | `127.0.0.1:7171` | API and panel address. Keep loopback on any server the internet reaches |
| `PASSIFY_PROXY_LISTEN` | Docker bridge gateway, same port | Where the proxy reaches the panel when `PASSIFY_LISTEN` is loopback; `off` disables it |
| `PASSIFY_TRUSTED_PROXIES` | | Extra addresses or CIDRs allowed to set `X-Forwarded-For` and `-Proto` |
| `PASSIFY_HTTP_PORT` / `PASSIFY_HTTPS_PORT` | `80` / `443` | Public ports |
| `PASSIFY_ACME_EMAIL` | | Let's Encrypt account email |
| `PASSIFY_GITHUB_TOKEN` | | Fallback for private repos and ghcr.io; prefer the GitHub App |
| `PASSIFY_WEBHOOK_SECRET` | | Manual webhooks; the GitHub App brings its own secret |
| `PASSIFY_MESH` | on | `off` turns off the WireGuard mesh for [more servers](/docs/multi-server/) |

## Run it locally

For development you can run Passify on your own machine. It needs Go, Docker and `git`:

```sh
go build -o passifyd ./cmd/passifyd
PASSIFY_HTTP_PORT=18080 PASSIFY_HTTPS_PORT=18443 ./passifyd
```

On first start it creates `data/` with the database, the master key that seals secrets and `data/api-token`, and starts a `passify-caddy` container. Domains ending in `.localhost` work without DNS; turn HTTPS off for them.
