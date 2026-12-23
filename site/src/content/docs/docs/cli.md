---
title: CLI
description: The passify command for deploys, logs, variables, scripts and the local loop.
---

`passify` signs in to a server once through the browser and keeps a token per server in your config directory. Release pages carry builds for Linux, macOS and Windows, or build it yourself:

```sh
go build -o passify ./cmd/passify
```

## Signing in

```sh
passify login https://passify.example.com
```

This opens the same OAuth consent page assistants use, with a one-off listener on `127.0.0.1` to catch the answer. The CLI's token opens the whole API, like the panel, and the consent page says so.

In CI, set `PASSIFY_SERVER` and `PASSIFY_TOKEN` (a [deploy token](/docs/security/#deploy-tokens), or the API token) instead of signing in. Add `--json` to any command for machine-readable output.

## Everyday commands

```sh
passify status                      # the server's Passify version, services, what needs attention
passify version                     # the CLI's version and the server's
passify deploy acme.production.api  # follows the deploy log; --rebuild, --no-wait
passify deploy acme.production.api --image ghcr.io/acme/api:1.5   # another tag of its image
passify logs acme.production.api -f
passify vars acme                   # set or missing per environment, never values
passify vars set acme production MODE=live
passify vars generate acme production SESSION_KEY IMGPROXY_KEY=hex:64   # random, never shown
passify domains acme.production.web   # its domains and addresses
passify domains add acme.production.web www.acme.com   # --port, --path, --no-https
passify domains remove acme.production.web www.acme.com
passify traffic acme.production.web
passify jobs acme.production.api    # cron jobs; jobs run <service> <job>
passify drill run                   # a restore drill now
passify registries add ghcr.io --username you < token.txt   # a private registry's login
passify tokens create "GitHub Actions" acme.production.api   # a token that can only deploy this
passify machines                    # servers
passify move acme.production.api eu-2             # --with-data takes its volumes along
passify uptime acme.production.web  # the last 30 days
passify domains password acme.production.web      # the visitors' password, read from the terminal
passify db upgrade acme.production.db 18 --yes          # also: db move, db old, db back
passify update --check              # what a newer Passify changes
passify update 1.6.4 --older        # go back; asks for --older because old versions ignore new settings
```

## Anything in the API

```sh
passify op --list volumes                         # find operations in the catalog
passify op services.volumes id=acme.production.api
passify run copy-vars.js                          # a script: api.call(name, args, body)
passify api GET /api/v1/system                    # a raw request
```

## The local loop

From a project folder:

```sh
passify link acme --create          # this folder is acme.production (.passify/link.json)
passify up                          # upload the folder, apply its passify.json, follow the deploys
passify up --plan                   # what it would change
passify run -- npm run dev          # a local command with the service's variables
passify env pull                    # the same variables into .env
passify stack export -o passify.json
passify stack link acme/app --branch main
passify templates                   # then: passify new umami stats
```

`passify up --plan` uploads the folder too (the server plans from what it would build), then changes nothing. It and `passify stack plan` exit with an error when the file can't be applied, so a CI job can check it.

`passify up` needs no Git. It packs the folder (leaving out `.git`, `node_modules`, `.env` files and whatever `.gitignore`, `.dockerignore` or `.passifyignore` name), uploads it, and builds on the server exactly as from a clone. A folder without `passify.json` deploys as one service: its Dockerfile (port from `EXPOSE`), a static site if it's only files, else Railpack.

`passify run` and `env pull` get values with references resolved. A database host is its name on the server's private network, so open a tunnel to reach it from your machine.
