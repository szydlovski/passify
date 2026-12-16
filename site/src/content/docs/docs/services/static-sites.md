---
title: Static sites
description: Build a site from Git and let the proxy serve the files.
---

A static site is built like an app, then only the files are kept and Caddy serves them. No container runs for it.

```json
{
  "kind": "static",
  "git": { "repo": "acme/site" },
  "static": {
    "output": "dist",
    "spa": true,
    "headers": { "Content-Security-Policy": "default-src 'self'" }
  },
  "domains": [{ "host": "www.acme.com" }]
}
```

A site needs no domain: with a platform domain set, a static site without domains answers at `<service>-<environment>-<project>.<platform domain>` (see [Platform domain](/docs/domains/#platform-domain)).

Railpack finds Vite, Astro, Create React App, Angular or plain HTML and knows where their output goes, so most sites need no `static` block at all.

| Field | |
|---|---|
| `static.output` | The built directory, relative to the app (`dist`), or an absolute path in the built image |
| `static.spa` | Serve `index.html` for paths with no file, for client-side routers. Off unless set: unknown paths get a 404 (with `404.html` if there is one) |
| `static.headers` | Extra response headers |

## Uploading a built site

A folder that is already a finished site (an `index.html` at the top and nothing to build, no `package.json`) is published as it is, without a build step. Build it yourself and upload the output with [`passify up`](/docs/cli/#the-local-loop):

```sh
npm run build
cd dist
echo '{"services":{"www":{"kind":"static","domains":[{"host":"www.acme.com"}]}}}' > passify.json
passify link acme
passify up --plan     # what it would change
passify up
```

Passify's own `passify.json` and `.passifyignore` are left out of the published files. Without a `passify.json`, `passify up` creates one service for the folder; add its domain afterwards with `passify domains add acme.production.dist www.acme.com`.

## Drop

The panel's **Drop** page is the quickest way to put a folder online: drag a folder or a `.zip` onto it (or pick one, on a phone) and it's live at its generated address, `<name>-production-drops.<platform domain>`. Nothing is built: the files are published exactly as they are, even if there's a `package.json`. A single top folder is unwrapped, so the folder's own `index.html` becomes the home page, and a lone `.html` file becomes `index.html`.

Each drop is a static service in the `drops` project with `"build": {"builder": "none"}`. Drop a folder onto a site in the list (or use **Update**) to replace its files; earlier versions stay available for rollback. Add a custom domain or rename it from its service page like any other site.

## Rollback

Passify keeps the last five builds of each site. Rolling back only points the proxy at an earlier build, so it takes a moment.

:::note
A site can be served from another server too: see [More servers](/docs/multi-server/).
:::
