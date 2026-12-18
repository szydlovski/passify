---
title: GitHub and Cloudflare
description: Connect the GitHub App for repositories and pushes, and Cloudflare for DNS, wildcard certificates and tunnels.
---

## GitHub

**Settings → Integrations → Create GitHub App.** Passify creates a GitHub App for this server through GitHub's manifest flow, with its own webhook secret, then sends you to install it on the repositories you pick. GitHub lets only the App's owner (you, or the organization you name) install a private App. To reach another account's repositories too, such as an organization you belong to, tick **Also install it on other accounts**: GitHub then lists the App as public, but each install still grants only the repositories chosen there. An App you already made can be switched on GitHub, under the App's settings → Advanced → Make public. Change that selection any time from GitHub; the repository picker in New service follows it.

The app gives Passify:

- Clones of private repositories with short-lived installation tokens.
- Push webhooks for [deploy on push](/docs/services/apps/#deploy-on-push).
- Pull request events, deployments and comments for [previews](/docs/previews/) (needs the **Pull requests** and **Deployments** permissions and the **Pull request** event).

Webhooks need Passify to be reachable from GitHub: set the panel domain first, or give the app a public URL.

`PASSIFY_GITHUB_TOKEN` (a personal token) still works as a fallback for private repositories and ghcr.io.

## Image registries

**Settings → Integrations → Image registries** saves logins for private images: ghcr.io, Docker Hub or your own registry. Passify tries a login before saving it, stores it encrypted, and uses it for every pull: image services, base images of builds and compose stacks, on every server. From the CLI: `passify registries add ghcr.io --username you`, with the token on stdin.

For ghcr.io, use a personal access token (classic) with only `read:packages`. Without a saved login, Passify tries the GitHub connection.

When a registry refuses a login Passify has, the deploy fails. When the registry can't be reached, a deploy goes on with the copy the server already has.

## Cloudflare

**Settings → Network → DNS.** Add a Cloudflare API token with **Zone · Read** and **DNS · Edit** (and **Cloudflare Tunnel · Edit** for the tunnel). The panel links to a token form with those already filled in. You can add several connections for several accounts.

With Cloudflare connected, Passify:

- Writes `A` and `AAAA` records for every domain, and removes them when domains go away.
- Keeps the wildcard record and issues the wildcard certificate for the [platform domain](/docs/domains/#platform-domain).
- Can put a domain behind Cloudflare's proxy (`proxied`).

### Cloudflare Tunnel

The **Cloudflare Tunnel** card runs this server behind a tunnel: no open ports, Cloudflare serves HTTPS for that account's domains, and `cloudflared` runs as a container Passify manages. Turning it off moves the domains back to `A` records. Visitors who open a tunneled domain over plain `http://` are redirected to `https://`.
