# Passify website

The landing page (`src/pages/index.astro`) and the docs (`src/content/docs/docs/`, served at `/docs`), built with [Astro](https://astro.build) and [Starlight](https://starlight.astro.build). Plain static output in `dist/`.

Needs Node 22.23.4 or newer.

```sh
pnpm install
pnpm dev        # http://localhost:4321
pnpm build      # dist/
```

## GitHub Pages

`.github/workflows/pages.yml` builds it after each release, or when started by hand, and publishes it at https://szydlovski.github.io/passify/. To serve from a sub-path, build with `SITE_URL` and `BASE_PATH` (e.g. `BASE_PATH=/passify`); without them the site lives at the root. Root links in the docs (`/docs/...`) get the base added after the build.

## Deploying it with Passify

It's a static site, so Passify serves it straight from the proxy:

```json
{
  "kind": "static",
  "git": { "repo": "szydlovski/passify", "branch": "main", "watchPaths": ["site/**"] },
  "build": { "builder": "railpack", "context": "site" },
  "static": { "output": "dist" },
  "domains": [{ "host": "passify.example.com" }],
  "autoDeploy": true
}
```

## Screenshots

`src/assets/shots/` are real panel screenshots from a local passifyd with demo data (project `acme`). Retake them after panel changes; keep the names.

## Editing docs

One Markdown file per page under `src/content/docs/docs/`. Add new pages to the sidebar in `astro.config.mjs`. The panel's labels change; check a page's "Settings → …" paths against `web/src/pages/settings.tsx` when you touch it.
