---
title: Your first deploy
description: From a GitHub repository to a live HTTPS address.
---

This walks through deploying an app from GitHub with the panel. The same thing works from the [CLI](/docs/cli/), the [API](/docs/api/) or a [stack file](/docs/stack-file/).

## 1. Connect GitHub

Open **Settings → Integrations** and press **Create GitHub App**. Passify creates a private GitHub App for this server through GitHub's manifest flow, then sends you to install it on the accounts and repositories you choose. Pushes to those repositories now reach Passify, and private repositories clone with short-lived installation tokens.

## 2. Create a project

**Projects → New project**, give it a name such as `acme`. A project starts with a `production` environment.

## 3. Add a service

In the project, press **New service** and pick **GitHub repository**. Choose the repository and branch.

- With a `Dockerfile` in the repository, Passify builds it. Set a different path, a build context or a multi-stage target if you need to.
- With no Dockerfile, Railpack detects the language (Node, Python, Go, Ruby, PHP, Java, and more) and builds an image anyway.

Add a domain: the host name and the port the app listens on. Leave **Deploy automatically when main changes** ticked.

## 4. Point DNS

Create an `A` (and `AAAA`) record for the host pointing at the server. With Cloudflare connected, Passify writes the records for you. With a [platform domain](/docs/domains/#platform-domain) set, every service also gets an address that needs no DNS work at all.

## 5. Deploy

Press **Deploy**. The deployment shows its steps live:

1. **Fetch source**: the branch's latest commit.
2. **Build image**.
3. **Start new container** next to any running version.
4. **Health check**: the image's health check, an HTTP probe, or a container that stays up.
5. **Switch traffic** in the proxy.
6. **Retire old container** after draining it.

Once the domain's DNS points at the server, Caddy gets a Let's Encrypt certificate on its own and the app answers on HTTPS.

## 6. Add a database

**New service → Database**, pick Postgres and a version. Then on the app's **Variables** tab add:

```
DATABASE_URL = ${{db.url}}
```

`db` is the database service's name. The reference resolves when a deploy starts, so the password never sits in your app's settings. Redeploy the app and it connects to the database over the environment's private network.

## What's next

- Push a commit: the app redeploys by itself.
- Open **Deployments** to roll back to any earlier version. While the image is still on the server, rollback is instant.
- Turn on [pull request previews](/docs/previews/).
- Pick what to [back up](/docs/backups/).
