---
title: Stack file (passify.json)
description: Describe a project's services in the repository.
---

A repository can describe its services in `passify.json` at its root. Each service is a [spec](/docs/spec/) in the API's shape. The file sets the fields it names; fields it leaves out keep what the service had, and variables merge by name. Secrets live in the project's variables, never in the file.

```json
{
  "name": "acme",
  "inputs": {
    "STRIPE_KEY": "Stripe dashboard → Developers → API keys",
    "SESSION_KEY": { "description": "cookie signing key", "generate": true },
    "IMGPROXY_KEY": { "description": "imgproxy signing key", "generate": true, "format": "hex", "length": 64 }
  },
  "services": {
    "db":  { "database": { "engine": "postgres", "version": "17" } },
    "api": { "build": { "builder": "railpack", "context": "api" },
             "git": { "watchPaths": ["api/**"] },
             "env": { "DATABASE_URL": "${{db.url}}", "STRIPE_KEY": "${{env.STRIPE_KEY}}",
                      "PUBLIC_URL": "${{web.url}}" },
             "domains": [{ "host": "acme.example.com", "paths": ["/api"], "port": 8080 }] },
    "web": { "kind": "static", "domains": [{ "host": "acme.example.com" }] }
  }
}
```

- `kind` can be left out when it's obvious: `database` and `bucket` blocks say it, anything else is an `app`.
- A Postgres database is dedicated (its own server, as `db` above) or shared (`{ "database": { "engine": "postgres", "shared": true } }`: a database and login on the instance's shared Postgres server). See [Databases](/docs/services/databases/#shared-or-dedicated) for the trade-offs.
- Services that build from source build from the repository the file is in (or the folder `passify up` sent).
- **Secrets never go in the file.** Name them under `inputs` and reference them as `${{env.NAME}}`. Inputs with `generate` get a random value when left empty: `format` is `token` (the default: letters, digits, `-` and `_`), `hex`, `base64` or `alphanumeric`, and `length` counts characters (bytes for `base64`), 32 by default.
- `${{web.url}}` is a web service's public address, so services can point at each other in every environment and preview.

## Following a file

On an environment's **Services** tab, **follow** a repository's `passify.json`, review the plan (creates, updates with the diff, inputs still missing) and apply it.

With auto apply on, a push that changes the file applies it and deploys what changed. A pull request that edits the file gets a [preview](/docs/previews/) with the edit.

### The file manages the environment

While an environment follows a `passify.json`, the file is the only place its services change. The panel shows their settings read-only, and the panel, the [MCP server](/docs/mcp/) and the [CLI](/docs/cli/) refuse to create, edit, rename or delete them (error `managed_by_file`, pointing at the file). Everything that isn't configuration still works: deploys, restarts, stops, rollbacks, logs, the terminal, backups, cron runs, and the project's variables, where input values live.

- Services the environment had before it followed the file, and that the file doesn't name, are marked **not in passify.json**. Add them to the file to manage them, or delete them.
- To delete a service the file names, take it out of the file, apply, then delete it.
- Pull request previews aren't locked: they are throwaway copies.
- To edit by hand again, open the stack file settings (project **Settings** tab) and **Stop following**.

Creating a service from a GitHub repository that has a `passify.json` offers to follow the file instead. Through the API, MCP or CLI that create is refused with `repo_has_stack_file` unless it says `ignoreStackFile: true`.

## Export

**Export** writes a `passify.json` from what an environment runs, with references and input names only. It lists what stays in Passify: passwords, build secrets, variables holding values.

```sh
passify stack export -o passify.json
```

## Templates

A template is a stack file with inputs. **New service** offers the built-in ones (Postgres + Adminer, Umami, Uptime Kuma, n8n and Ghost) and you can save your own from Export.

```sh
passify templates
passify new umami stats
```

## Without Git

`passify up` packs the current folder, uploads it and applies its `passify.json`. A folder without one deploys as a single service: its Dockerfile (port from `EXPOSE`), a static site if it's only files, else Railpack. See [CLI](/docs/cli/#the-local-loop). An environment that follows a repository's file refuses `passify up` and any other file; stop following it first.
