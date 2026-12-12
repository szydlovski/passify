---
title: Sign-in and security
description: The API token, OpenID Connect sign-in, sessions, and how Passify keeps the panel off the open internet.
---

## The API token

There's one secret: the API token in `data/api-token`. Keep it in your password manager. It signs in to the panel and authenticates the API and the CLI in CI. Rotating it (replace the file and restart) signs everyone out and ends every assistant's access.

## OpenID Connect

**Settings → Access** adds sign-in through any OpenID Connect provider. Passify runs the authorization code flow with PKCE as a confidential client. Pick the groups that may use the panel, or explicitly allow anyone the provider lets in.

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
