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

Railpack finds Vite, Astro, Create React App, Angular or plain HTML and knows where their output goes, so most sites need no `static` block at all.

| Field | |
|---|---|
| `static.output` | The built directory, relative to the app (`dist`), or an absolute path in the built image |
| `static.spa` | Serve `index.html` for paths with no file, for client-side routers. Unset: what Railpack detected |
| `static.headers` | Extra response headers |

A folder with only files in it (an `index.html`, no build) deploys as a static site too, for example with `passify up`.

## Rollback

Passify keeps the last five builds of each site. Rolling back only points the proxy at an earlier build, so it takes a moment.

:::note
Static sites run on the main server, the one with the proxy.
:::
