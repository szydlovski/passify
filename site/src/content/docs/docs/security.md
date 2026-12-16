---
title: Sign-in and security
description: The API token, OpenID Connect sign-in, sessions, and how Passify keeps the panel off the open internet.
---

## The API token

There's one secret: the API token in `data/api-token`. Keep it in your password manager. It signs in to the panel and authenticates the API and the CLI in CI. Rotating it (replace the file and restart) signs everyone out and ends every assistant's access.

## OpenID Connect

**Settings → Access** adds sign-in through any OpenID Connect provider. Passify runs the authorization code flow with PKCE as a confidential client. Pick the groups that may use the panel, or explicitly allow anyone the provider lets in.

## Read-only access

Every sign-in has a role: full access, or read-only. Read-only sign-ins see everything except secret values (they show as `<hidden>`) and can't change anything: deploys, edits, deletes, restarts, terminals, backup keys and downloads are refused with `403 read_only`. The check is in the API, so the panel, the CLI and the MCP all follow it.

You get read-only access by:

- **Read-only token.** Settings → Access → Read-only token makes a second token (`pfv_…`). Paste it on the sign-in screen, use it with `passify login <server> --token`, or as a Bearer for an agent. Replacing or turning it off signs out everyone who used it.
- **Read-only groups.** In the OpenID Connect settings, members of a read-only group sign in read-only. Someone in both an admin and a read-only group gets full access.
- **Read-only apps.** The consent page has a "Read-only" box (`passify login --read-only` ticks it). Anyone signed in read-only can only connect read-only apps.

## Deploy tokens

A deploy token (`pfd_…`) lets CI deploy the services you pick and follow those deploys. It can't read settings, variables or running services' logs, change anything else, or sign in to the panel or the MCP. For an image service it may choose the tag or digest, not a different image. Make one under **Settings → Access → Deploy tokens** or with `passify tokens create`; it's shown once, and removing it stops it at once.

In GitHub Actions, after the job that pushes the image:

```yaml
- run: passify deploy acme.production.api --image ghcr.io/acme/api:sha-${{ github.sha }}
  env:
    PASSIFY_SERVER: https://passify.example.com
    PASSIFY_TOKEN: ${{ secrets.PASSIFY_TOKEN }}
```

The step follows the deploy and fails when it fails. An image that can't be pulled always fails it, even when the server has an older copy.

## Sessions

Sessions are stored server-side. **Settings → Access → Signed-in browsers** signs out one browser, the others, or everyone. Sign-in attempts back off per real client address, so someone else's wrong tokens don't lock you out.

## Network exposure

- The panel listens on loopback by default. Reach it over an SSH tunnel or through the HTTPS panel domain.
- Only loopback, Passify's own Caddy and cloudflared containers, and `PASSIFY_TRUSTED_PROXIES` may set `X-Forwarded-For` or `X-Forwarded-Proto`. From anyone else those headers are ignored.
- Databases aren't published unless you add a [TCP port](/docs/services/tcp-ports/).

## Secrets at rest

Variables, build secrets and passwords are sealed with AES-GCM under `data/master.key`. Backups are encrypted with a separate `data/backup.key` that is never inside them.

## Assistants

Apps connected through [MCP](/docs/mcp/) act with your access but never see secret values. **Settings → Access** lists them and disconnects them.
